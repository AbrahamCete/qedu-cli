package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/AbrahamCete/qedu-cli/internal/qedu"
)

const (
	defaultProtocolVersion      = "2025-06-18"
	maxFrameBytes               = 10 << 20 // 10 MiB per JSON-RPC line
	maxConcurrentToolCalls      = 4
	maxInflightToolCalls        = 16
	defaultToolTimeout          = 25 * time.Second
	eofDrainTimeout             = 5 * time.Second
	defaultWriteShutdownTimeout = 150 * time.Millisecond
	writerQueueCapacity         = maxInflightToolCalls + 16
	maxJSONValidationDepth      = 64
	defaultMCPSearchLimit       = 20
)

var supportedProtocolVersions = map[string]bool{
	"2024-11-05": true,
	"2025-06-18": true,
}

var mcpAllowedSearchLevels = map[string]bool{
	"GRADO":  true,
	"MASTER": true,
	"ALL":    true,
}

var mcpAllowedInsertionLevels = map[string]bool{
	"GRADO":  true,
	"MASTER": true,
}

var mcpAllowedCompareLevels = map[string]bool{
	"G": true,
	"M": true,
}

var mcpAllowedTypes = map[string]bool{
	"publica": true,
	"privada": true,
}

var mcpAllowedSorts = map[string]bool{
	"nota":        true,
	"titulo":      true,
	"universidad": true,
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type toolAnnotations struct {
	ReadOnlyHint    bool `json:"readOnlyHint"`
	DestructiveHint bool `json:"destructiveHint"`
	IdempotentHint  bool `json:"idempotentHint"`
	OpenWorldHint   bool `json:"openWorldHint"`
}

type toolDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema map[string]any  `json:"inputSchema"`
	Annotations toolAnnotations `json:"annotations"`
}

type toolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolCallResult struct {
	Content []toolContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

type readEvent struct {
	line     []byte
	tooLarge bool
	err      error
}

type inflightEntry struct {
	token          uint64
	cancel         context.CancelFunc
	clientCanceled *atomic.Bool
}

type serveOptions struct {
	toolTimeout          time.Duration
	eofDrainTimeout      time.Duration
	writeShutdownTimeout time.Duration
}

func defaultServeOptions() serveOptions {
	return serveOptions{
		toolTimeout:          defaultToolTimeout,
		eofDrainTimeout:      eofDrainTimeout,
		writeShutdownTimeout: defaultWriteShutdownTimeout,
	}
}

// ServeStdio runs a strictly read-only MCP JSON-RPC 2.0 server over stdin/stdout.
func ServeStdio(ctx context.Context, client *qedu.Client, version string, stdin io.Reader, stdout io.Writer) error {
	return serveStdio(ctx, client, version, stdin, stdout, defaultServeOptions())
}

func serveStdio(ctx context.Context, client *qedu.Client, version string, stdin io.Reader, stdout io.Writer, opts serveOptions) error {
	if client == nil {
		client = qedu.NewClient()
	}
	if version == "" {
		version = "dev"
	}
	if opts.toolTimeout <= 0 {
		opts.toolTimeout = defaultToolTimeout
	}
	if opts.eofDrainTimeout <= 0 {
		opts.eofDrainTimeout = eofDrainTimeout
	}
	if opts.writeShutdownTimeout <= 0 {
		opts.writeShutdownTimeout = defaultWriteShutdownTimeout
	}

	sessionCtx, sessionCancel := context.WithCancel(ctx)
	defer sessionCancel()

	var writeErrMu sync.Mutex
	var fatalWriteErr error
	setWriteErr := func(err error) {
		writeErrMu.Lock()
		if fatalWriteErr == nil {
			fatalWriteErr = err
		}
		writeErrMu.Unlock()
	}
	getWriteErr := func() error {
		writeErrMu.Lock()
		defer writeErrMu.Unlock()
		return fatalWriteErr
	}

	outCh := make(chan []byte, writerQueueCapacity)
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		for payload := range outCh {
			if _, err := stdout.Write(payload); err != nil {
				setWriteErr(err)
				sessionCancel()
				return
			}
		}
	}()

	send := func(resp rpcResponse) error {
		if err := getWriteErr(); err != nil {
			return err
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(resp); err != nil {
			return err
		}
		payload := buf.Bytes()
		select {
		case outCh <- payload:
			return nil
		case <-writerDone:
			if err := getWriteErr(); err != nil {
				return err
			}
			return io.ErrClosedPipe
		case <-sessionCtx.Done():
			return getWriteErr()
		}
	}

	events := make(chan readEvent, 1)
	go readFrames(sessionCtx, stdin, events)

	var inflightMu sync.Mutex
	inflight := map[string]inflightEntry{}
	var tokenSeq atomic.Uint64
	sem := make(chan struct{}, maxConcurrentToolCalls)
	var wg sync.WaitGroup
	initialized := false

	waitWorkers := func(drain time.Duration) {
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		if drain <= 0 {
			sessionCancel()
			<-done
			return
		}
		timer := time.NewTimer(drain)
		defer timer.Stop()
		select {
		case <-done:
		case <-ctx.Done():
			sessionCancel()
			<-done
		case <-timer.C:
			sessionCancel()
			<-done
		}
	}

	shutdown := func(drain time.Duration) error {
		waitWorkers(drain)
		close(outCh)
		if drain > 0 && sessionCtx.Err() == nil {
			select {
			case <-writerDone:
				return getWriteErr()
			case <-ctx.Done():
			}
		}
		timer := time.NewTimer(opts.writeShutdownTimeout)
		defer timer.Stop()
		select {
		case <-writerDone:
		case <-timer.C:
		}
		return getWriteErr()
	}

	for {
		var ev readEvent
		var ok bool
		select {
		case <-sessionCtx.Done():
			return shutdown(0)
		case ev, ok = <-events:
			if !ok {
				return shutdown(opts.eofDrainTimeout)
			}
		}

		if ev.err != nil {
			if werr := shutdown(0); werr != nil {
				return werr
			}
			return ev.err
		}
		if ev.tooLarge {
			if err := send(rpcResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &rpcError{Code: -32600, Message: fmt.Sprintf("invalid request: frame exceeds %d-byte limit", maxFrameBytes)},
			}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
			continue
		}

		trimmed := trimJSONWhitespace(ev.line)
		if len(trimmed) == 0 {
			continue
		}
		if !utf8.Valid(trimmed) {
			if err := send(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "parse error: invalid UTF-8"}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
			continue
		}
		if !json.Valid(trimmed) {
			if err := send(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "parse error: malformed JSON"}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
			continue
		}
		if trimmed[0] != '{' {
			if err := send(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: "invalid request: expected JSON object"}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
			continue
		}

		raw, err := parseObjectNoDuplicateKeys(trimmed)
		if err != nil {
			if err := send(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: "invalid request: " + err.Error()}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
			continue
		}
		extErr := error(nil)
		for k, v := range raw {
			if k == "jsonrpc" || k == "method" || k == "id" || k == "params" {
				continue
			}
			if err := validateNoDuplicateKeysRecursive(v, 0); err != nil {
				extErr = err
				break
			}
		}
		if extErr != nil {
			if err := send(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: "invalid request: " + extErr.Error()}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
			continue
		}

		var jrpc string
		if rawJrpc, ok := raw["jsonrpc"]; !ok || json.Unmarshal(rawJrpc, &jrpc) != nil || jrpc != "2.0" {
			if err := send(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: "invalid request: jsonrpc must be \"2.0\""}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
			continue
		}
		var method string
		if rawMethod, ok := raw["method"]; !ok || json.Unmarshal(rawMethod, &method) != nil || strings.TrimSpace(method) == "" {
			if err := send(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: "invalid request: method must be a non-empty string"}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
			continue
		}

		idRaw, hasID := raw["id"]
		if !hasID {
			if method == "notifications/cancelled" {
				if p, ok := raw["params"]; ok {
					if key, ok := parseCancelledNotificationParams(p); ok {
						inflightMu.Lock()
						if entry, exists := inflight[key]; exists {
							entry.clientCanceled.Store(true)
							entry.cancel()
						}
						inflightMu.Unlock()
					}
				}
			}
			continue
		}

		idKey, validID := canonicalRequestID(idRaw)
		if !validID {
			if err := send(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: "invalid request: id must be a string or integer"}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
			continue
		}

		inflightMu.Lock()
		_, dupInflight := inflight[idKey]
		inflightMu.Unlock()
		if dupInflight {
			if err := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32600, Message: "invalid request: duplicate in-flight request id"}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
			continue
		}

		params, hasParams := raw["params"]
		if hasParams {
			if err := validateNoDuplicateKeysRecursive(params, 0); err != nil {
				if serr := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32602, Message: "invalid params: " + err.Error()}}); serr != nil {
					if werr := shutdown(0); werr != nil {
						return werr
					}
					return serr
				}
				continue
			}
		}

		switch method {
		case "initialize":
			if initialized {
				if err := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32600, Message: "invalid request: server already initialized"}}); err != nil {
					if werr := shutdown(0); werr != nil {
						return werr
					}
					return err
				}
				continue
			}
			resp, okInit := handleInitialize(idRaw, version, params, hasParams)
			if okInit {
				initialized = true
			}
			if err := send(resp); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}

		case "ping":
			if hasParams {
				if err := validateEmptyObjectParams(params); err != nil {
					if serr := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32602, Message: "invalid ping params: " + err.Error()}}); serr != nil {
						if werr := shutdown(0); werr != nil {
							return werr
						}
						return serr
					}
					continue
				}
			}
			if err := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Result: map[string]any{}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}

		case "tools/list":
			if !initialized {
				if err := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32600, Message: "invalid request: server not initialized"}}); err != nil {
					if werr := shutdown(0); werr != nil {
						return werr
					}
					return err
				}
				continue
			}
			if hasParams {
				if err := validateToolsListParams(params); err != nil {
					if serr := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32602, Message: "invalid tools/list params: " + err.Error()}}); serr != nil {
						if werr := shutdown(0); werr != nil {
							return werr
						}
						return serr
					}
					continue
				}
			}
			if err := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Result: map[string]any{"tools": listTools()}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}

		case "tools/call":
			if !initialized {
				if err := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32600, Message: "invalid request: server not initialized"}}); err != nil {
					if werr := shutdown(0); werr != nil {
						return werr
					}
					return err
				}
				continue
			}
			if !hasParams {
				if err := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: missing params"}}); err != nil {
					if werr := shutdown(0); werr != nil {
						return werr
					}
					return err
				}
				continue
			}

			reqCtx, cancel := context.WithTimeout(sessionCtx, opts.toolTimeout)
			tok := tokenSeq.Add(1)
			clientCanceled := &atomic.Bool{}

			inflightMu.Lock()
			if _, dup := inflight[idKey]; dup {
				inflightMu.Unlock()
				cancel()
				if err := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32600, Message: "invalid request: duplicate in-flight request id"}}); err != nil {
					if werr := shutdown(0); werr != nil {
						return werr
					}
					return err
				}
				continue
			}
			if len(inflight) >= maxInflightToolCalls {
				inflightMu.Unlock()
				cancel()
				if err := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32000, Message: "server busy: too many concurrent tool calls"}}); err != nil {
					if werr := shutdown(0); werr != nil {
						return werr
					}
					return err
				}
				continue
			}
			inflight[idKey] = inflightEntry{token: tok, cancel: cancel, clientCanceled: clientCanceled}
			inflightMu.Unlock()

			idCopy := append(json.RawMessage(nil), idRaw...)
			paramsCopy := append(json.RawMessage(nil), params...)

			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() {
					cancel()
					inflightMu.Lock()
					if cur, exists := inflight[idKey]; exists && cur.token == tok {
						delete(inflight, idKey)
					}
					inflightMu.Unlock()
				}()

				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-reqCtx.Done():
					if !clientCanceled.Load() && sessionCtx.Err() == nil && errors.Is(reqCtx.Err(), context.DeadlineExceeded) {
						_ = send(toolJSONResponse(idCopy, map[string]any{
							"error": map[string]any{
								"code":    "timeout",
								"message": "tool call timed out waiting for execution slot",
							},
						}, true))
					}
					return
				}

				resp := handleToolCall(reqCtx, client, idCopy, paramsCopy)
				if clientCanceled.Load() || sessionCtx.Err() != nil {
					return
				}
				if errors.Is(reqCtx.Err(), context.DeadlineExceeded) {
					_ = send(toolJSONResponse(idCopy, map[string]any{
						"error": map[string]any{
							"code":    "timeout",
							"message": "tool call timed out",
						},
					}, true))
					return
				}
				if reqCtx.Err() != nil {
					return
				}
				_ = send(resp)
			}()

		default:
			if err := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32601, Message: fmt.Sprintf("method not found: %s", method)}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
		}
	}
}

func readFrames(ctx context.Context, r io.Reader, out chan<- readEvent) {
	defer close(out)
	br := bufio.NewReaderSize(r, 64*1024)
	var buf bytes.Buffer

	for {
		buf.Reset()
		tooLarge := false
		for {
			chunk, err := br.ReadSlice('\n')
			if errors.Is(err, bufio.ErrBufferFull) {
				if !tooLarge {
					if buf.Len()+len(chunk) > maxFrameBytes {
						tooLarge = true
						buf.Reset()
					} else {
						buf.Write(chunk)
					}
				}
				continue
			}
			if !tooLarge {
				if buf.Len()+len(chunk) > maxFrameBytes {
					tooLarge = true
					buf.Reset()
				} else {
					buf.Write(chunk)
				}
			}
			if err != nil {
				if errors.Is(err, io.EOF) {
					if tooLarge {
						select {
						case out <- readEvent{tooLarge: true}:
						case <-ctx.Done():
						}
					} else if buf.Len() > 0 {
						line := append([]byte(nil), buf.Bytes()...)
						select {
						case out <- readEvent{line: line}:
						case <-ctx.Done():
						}
					}
					return
				}
				select {
				case out <- readEvent{err: err}:
				case <-ctx.Done():
				}
				return
			}
			ev := readEvent{tooLarge: tooLarge}
			if !tooLarge {
				ev.line = append([]byte(nil), buf.Bytes()...)
			}
			select {
			case out <- ev:
			case <-ctx.Done():
				return
			}
			break
		}
	}
}

func trimJSONWhitespace(b []byte) []byte {
	start := 0
	for start < len(b) && isJSONWhitespace(b[start]) {
		start++
	}
	end := len(b)
	for end > start && isJSONWhitespace(b[end-1]) {
		end--
	}
	return b[start:end]
}

func isJSONWhitespace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

func canonicalRequestID(raw json.RawMessage) (string, bool) {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", false
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return "", false
		}
		return "s:" + s, true
	}
	if (trimmed[0] >= '0' && trimmed[0] <= '9') || trimmed[0] == '-' {
		if bytes.ContainsAny(trimmed, ".eE") {
			return "", false
		}
		n, err := strconv.ParseInt(string(trimmed), 10, 64)
		if err != nil {
			return "", false
		}
		return "n:" + strconv.FormatInt(n, 10), true
	}
	return "", false
}

func parseCancelledNotificationParams(raw json.RawMessage) (string, bool) {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return "", false
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return "", false
	}
	var reqIDRaw json.RawMessage
	var hasReqID bool
	for k, v := range fields {
		switch k {
		case "requestId":
			reqIDRaw = v
			hasReqID = true
		case "reason":
			tv := trimJSONWhitespace(v)
			if len(tv) == 0 || tv[0] != '"' {
				return "", false
			}
			var s string
			if err := json.Unmarshal(tv, &s); err != nil {
				return "", false
			}
		case "_meta":
			if err := validateMetaObject(v); err != nil {
				return "", false
			}
		default:
			return "", false
		}
	}
	if !hasReqID {
		return "", false
	}
	return canonicalRequestID(reqIDRaw)
}

func parseObjectNoDuplicateKeys(raw []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, errors.New("expected JSON object")
	}
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, errors.New("expected string key")
		}
		if _, exists := fields[key]; exists {
			return nil, fmt.Errorf("duplicate key %q", key)
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, err
		}
		fields[key] = val
	}
	endTok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return nil, errors.New("unterminated JSON object")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, errors.New("unexpected trailing tokens")
	}
	return fields, nil
}

func validateNoDuplicateKeysRecursive(raw []byte, depth int) error {
	if depth > maxJSONValidationDepth {
		return errors.New("JSON nesting depth exceeded")
	}
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 {
		return errors.New("empty JSON value")
	}
	switch trimmed[0] {
	case '{':
		fields, err := parseObjectNoDuplicateKeys(trimmed)
		if err != nil {
			return err
		}
		for _, v := range fields {
			if err := validateNoDuplicateKeysRecursive(v, depth+1); err != nil {
				return err
			}
		}
		return nil
	case '[':
		var elems []json.RawMessage
		if err := json.Unmarshal(trimmed, &elems); err != nil {
			return err
		}
		for _, el := range elems {
			if err := validateNoDuplicateKeysRecursive(el, depth+1); err != nil {
				return err
			}
		}
		return nil
	default:
		if !json.Valid(trimmed) {
			return errors.New("invalid JSON value")
		}
		return nil
	}
}

func validateMetaObject(raw json.RawMessage) error {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("_meta must be a JSON object")
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return err
	}
	for k, v := range fields {
		if err := validateNoDuplicateKeysRecursive(v, 1); err != nil {
			return err
		}
		if k == "progressToken" && !isValidProgressToken(v) {
			return errors.New("_meta.progressToken must be a string or number")
		}
	}
	return nil
}

func isValidProgressToken(raw json.RawMessage) bool {
	tv := trimJSONWhitespace(raw)
	if len(tv) == 0 {
		return false
	}
	if tv[0] == '"' {
		var s string
		return json.Unmarshal(tv, &s) == nil
	}
	if (tv[0] >= '0' && tv[0] <= '9') || tv[0] == '-' {
		return json.Valid(tv)
	}
	return false
}

func validateEmptyObjectParams(raw json.RawMessage) error {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("params must be a JSON object")
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return err
	}
	for k, v := range fields {
		if k != "_meta" {
			return fmt.Errorf("unexpected parameter %q", k)
		}
		if err := validateMetaObject(v); err != nil {
			return err
		}
	}
	return nil
}

func validateToolsListParams(raw json.RawMessage) error {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("params must be a JSON object")
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return err
	}
	for k, v := range fields {
		switch k {
		case "_meta":
			if err := validateMetaObject(v); err != nil {
				return err
			}
		case "cursor":
			tv := trimJSONWhitespace(v)
			if len(tv) == 0 || tv[0] != '"' {
				return errors.New("cursor must be a string")
			}
			var s string
			if err := json.Unmarshal(tv, &s); err != nil {
				return errors.New("cursor must be a string")
			}
		default:
			return fmt.Errorf("unexpected parameter %q", k)
		}
	}
	return nil
}

func handleInitialize(id json.RawMessage, version string, rawParams json.RawMessage, hasParams bool) (rpcResponse, bool) {
	if !hasParams {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: params object is required"}}, false
	}
	trimmed := trimJSONWhitespace(rawParams)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: expected JSON object"}}, false
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: " + err.Error()}}, false
	}
	if rawMeta, ok := fields["_meta"]; ok {
		if err := validateMetaObject(rawMeta); err != nil {
			return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: " + err.Error()}}, false
		}
	}
	rawProto, okProto := fields["protocolVersion"]
	var protoReq string
	if !okProto || len(trimJSONWhitespace(rawProto)) == 0 || trimJSONWhitespace(rawProto)[0] != '"' || json.Unmarshal(rawProto, &protoReq) != nil || strings.TrimSpace(protoReq) == "" {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: protocolVersion must be a non-empty string"}}, false
	}
	rawCaps, okCaps := fields["capabilities"]
	trimmedCaps := trimJSONWhitespace(rawCaps)
	if !okCaps || len(trimmedCaps) == 0 || trimmedCaps[0] != '{' {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: capabilities must be a JSON object"}}, false
	}
	if err := validateNoDuplicateKeysRecursive(trimmedCaps, 0); err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: capabilities: " + err.Error()}}, false
	}
	rawClient, okClient := fields["clientInfo"]
	trimmedClient := trimJSONWhitespace(rawClient)
	if !okClient || len(trimmedClient) == 0 || trimmedClient[0] != '{' {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo must be a JSON object"}}, false
	}
	if err := validateNoDuplicateKeysRecursive(trimmedClient, 0); err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo: " + err.Error()}}, false
	}
	clientFields, err := parseObjectNoDuplicateKeys(trimmedClient)
	if err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo: " + err.Error()}}, false
	}
	var clientName string
	if rn, ok := clientFields["name"]; !ok || len(trimJSONWhitespace(rn)) == 0 || trimJSONWhitespace(rn)[0] != '"' || json.Unmarshal(rn, &clientName) != nil || strings.TrimSpace(clientName) == "" {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo.name must be a non-empty string"}}, false
	}
	var clientVer string
	if rv, ok := clientFields["version"]; !ok || len(trimJSONWhitespace(rv)) == 0 || trimJSONWhitespace(rv)[0] != '"' || json.Unmarshal(rv, &clientVer) != nil || strings.TrimSpace(clientVer) == "" {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo.version must be a non-empty string"}}, false
	}

	proto := defaultProtocolVersion
	if supportedProtocolVersions[protoReq] {
		proto = protoReq
	}
	return rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result: map[string]any{
			"protocolVersion": proto,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "qedu-cli", "version": version},
		},
	}, true
}

func listTools() []toolDefinition {
	ro := toolAnnotations{
		ReadOnlyHint:    true,
		DestructiveHint: false,
		IdempotentHint:  true,
		OpenWorldHint:   true,
	}

	return []toolDefinition{
		{
			Name:        "qedu_search",
			Description: "Search Spanish university degrees and masters on QEDU (Ministerio de Ciencia, Innovación y Universidades), with client-side accent-insensitive filtering (CCAA, province, university, public/private, max cutoff grade), sorting, and pagination.",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"query"},
				"properties": map[string]any{
					"query":       map[string]any{"type": "string", "minLength": 1, "pattern": `\S`, "description": "Degree or keyword search query (e.g. 'medicina', 'ingenieria informatica', 'derecho')."},
					"nivel":       map[string]any{"type": "string", "enum": qedu.ValidSearchLevels, "description": "Degree level filter: GRADO (default), MASTER, or ALL."},
					"ccaa":        map[string]any{"type": "string", "description": "Optional autonomous community filter (accent-insensitive substring, e.g. 'Andalucia', 'Madrid')."},
					"provincia":   map[string]any{"type": "string", "description": "Optional province filter (accent-insensitive substring, e.g. 'Sevilla', 'Barcelona')."},
					"universidad": map[string]any{"type": "string", "description": "Optional university name filter (accent-insensitive substring)."},
					"tipo":        map[string]any{"type": "string", "enum": qedu.ValidUniversityTypes, "description": "Optional university ownership filter: publica or privada."},
					"max_nota":    map[string]any{"type": "number", "minimum": 0, "maximum": 14, "description": "Optional maximum cutoff grade (0..14). Entries without a numeric cutoff grade (N/A) are excluded when set."},
					"sort":        map[string]any{"type": "string", "enum": qedu.ValidSearchSorts, "description": "Client-side sort order: nota (default, highest cutoff first), titulo, or universidad."},
					"limit":       map[string]any{"type": "integer", "minimum": 0, "maximum": 5000, "description": "Maximum results to return (default 20; 0 returns all matching rows)."},
					"offset":      map[string]any{"type": "integer", "minimum": 0, "maximum": 100000, "description": "Client-side pagination offset (default 0)."},
				},
			},
			Annotations: ro,
		},
		{
			Name:        "qedu_detail",
			Description: "Fetch full QEDU degree details (places, ECTS credits, EUR price per credit, current and previous cutoff grades, field-of-study code, and official university URL) using the (cod_tit, cod_centro, cod_univ) codes returned by qedu_search.",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"cod_tit", "cod_centro", "cod_univ"},
				"properties": map[string]any{
					"cod_tit":    map[string]any{"type": "string", "minLength": 1, "pattern": `^[0-9A-Za-z_-]{1,32}$`, "description": "QEDU degree code (codTit / cod_tit, e.g. '2501362')."},
					"cod_centro": map[string]any{"type": "string", "minLength": 1, "pattern": `^[0-9A-Za-z_-]{1,32}$`, "description": "QEDU center code (codCentro / cod_centro, e.g. '41008362')."},
					"cod_univ":   map[string]any{"type": "string", "minLength": 1, "pattern": `^[0-9A-Za-z_-]{1,32}$`, "description": "QEDU university code (codUniv / cod_univ, e.g. '017')."},
				},
			},
			Annotations: ro,
		},
		{
			Name:        "qedu_insertion",
			Description: "Fetch graduate Social Security labor insertion statistics for a specific Spanish university degree (affiliation rate, self-employed %, permanent contracts %, university contribution group %, and mean contribution base — base media de cotización, NOT average salary).",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"cod_tit", "cod_centro", "cod_univ"},
				"properties": map[string]any{
					"cod_tit":    map[string]any{"type": "string", "minLength": 1, "pattern": `^[0-9A-Za-z_-]{1,32}$`, "description": "QEDU degree code (cod_tit)."},
					"cod_centro": map[string]any{"type": "string", "minLength": 1, "pattern": `^[0-9A-Za-z_-]{1,32}$`, "description": "QEDU center code (cod_centro)."},
					"cod_univ":   map[string]any{"type": "string", "minLength": 1, "pattern": `^[0-9A-Za-z_-]{1,32}$`, "description": "QEDU university code (cod_univ)."},
					"nivel":      map[string]any{"type": "string", "enum": qedu.ValidInsertionLevels, "description": "Degree level: GRADO (default) or MASTER."},
					"ambito":     map[string]any{"type": "string", "pattern": `^[0-9A-Za-z_-]{1,32}$`, "description": "Optional field-of-study code (field_code / ambito from qedu_detail, e.g. '721')."},
				},
			},
			Annotations: ro,
		},
		{
			Name:        "qedu_compare_field",
			Description: "Compare Social Security labor insertion indicators by sex (Hombre, Mujer, Ambos sexos) across a QEDU field of study (ambito), including affiliation rate, self-employed %, university contribution group %, and mean contribution base (base media de cotización).",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"ambito"},
				"properties": map[string]any{
					"ambito": map[string]any{"type": "string", "minLength": 1, "pattern": `^[0-9A-Za-z_-]{1,32}$`, "description": "QEDU field-of-study code (e.g. '721' for Medicina, '729' for Otras ciencias de la Salud)."},
					"nivel":  map[string]any{"type": "string", "enum": qedu.ValidCompareLevels, "description": "Level code: G (Grado, default) or M (Master)."},
				},
			},
			Annotations: ro,
		},
	}
}

func parseStrictArgs(raw json.RawMessage, allowed map[string]bool) (map[string]json.RawMessage, error) {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 {
		return map[string]json.RawMessage{}, nil
	}
	if trimmed[0] != '{' {
		return nil, errors.New("arguments must be a JSON object")
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return nil, err
	}
	for k, v := range fields {
		if !allowed[k] {
			return nil, fmt.Errorf("unknown argument %q", k)
		}
		if bytes.Equal(trimJSONWhitespace(v), []byte("null")) {
			return nil, fmt.Errorf("argument %q must not be null", k)
		}
	}
	return fields, nil
}

func decodeString(raw json.RawMessage, name string) (string, error) {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", fmt.Errorf("argument %q must be a string", name)
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return "", fmt.Errorf("argument %q must be a string", name)
	}
	return s, nil
}

func decodeIntegral(raw json.RawMessage, name string, minVal, maxVal int) (int, error) {
	trimmed := trimJSONWhitespace(raw)
	n, err := qedu.ParseExactJSONInt64(trimmed)
	if err != nil {
		return 0, fmt.Errorf("argument %q must be an integer", name)
	}
	if n < int64(minVal) || n > int64(maxVal) {
		return 0, fmt.Errorf("argument %q must be an integer between %d and %d", name, minVal, maxVal)
	}
	return int(n), nil
}

func decodeFiniteFloat(raw json.RawMessage, name string, minVal, maxVal float64) (float64, error) {
	trimmed := trimJSONWhitespace(raw)
	v, err := qedu.ParseExactJSONFloat64(trimmed)
	if err != nil {
		return 0, fmt.Errorf("argument %q must be a finite number", name)
	}
	if v < minVal || v > maxVal {
		return 0, fmt.Errorf("argument %q must be between %.0f and %.0f", name, minVal, maxVal)
	}
	return v, nil
}

func decodeRequiredNonBlank(fields map[string]json.RawMessage, name string) (string, error) {
	raw, ok := fields[name]
	if !ok {
		return "", fmt.Errorf("%s is required", name)
	}
	s, err := decodeString(raw, name)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(s) == "" {
		return "", fmt.Errorf("%s must not be blank", name)
	}
	return s, nil
}

func invalidParamsError(id json.RawMessage, msg string) rpcResponse {
	return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid arguments: " + msg}}
}

func toolJSONResponse(id json.RawMessage, payload any, isError bool) rpcResponse {
	b, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32603, Message: "failed to encode tool response"}}
	}
	return rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result: toolCallResult{
			Content: []toolContent{{Type: "text", Text: string(b)}},
			IsError: isError,
		},
	}
}

func mapDomainError(id json.RawMessage, err error) rpcResponse {
	var valErr *qedu.ValidationError
	if errors.As(err, &valErr) {
		return invalidParamsError(id, valErr.Message)
	}
	var nfErr *qedu.NotFoundError
	if errors.As(err, &nfErr) {
		return toolJSONResponse(id, map[string]any{
			"error": map[string]any{
				"code":    "not_found",
				"message": nfErr.Message,
			},
		}, true)
	}
	var upErr *qedu.UpstreamError
	if errors.As(err, &upErr) {
		code := "upstream_error"
		if upErr.Blocked {
			code = "rate_limited"
		}
		return toolJSONResponse(id, map[string]any{
			"error": map[string]any{
				"code":        code,
				"message":     upErr.Error(),
				"status_code": upErr.StatusCode,
				"retry_after": upErr.RetryAfter,
			},
		}, true)
	}
	return toolJSONResponse(id, map[string]any{
		"error": map[string]any{
			"code":    "internal_error",
			"message": err.Error(),
		},
	}, true)
}

func handleToolCall(ctx context.Context, client *qedu.Client, id json.RawMessage, rawParams json.RawMessage) rpcResponse {
	trimmed := trimJSONWhitespace(rawParams)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: expected JSON object"}}
	}
	topFields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: " + err.Error()}}
	}
	for k, v := range topFields {
		switch k {
		case "name", "arguments":
		case "_meta":
			if err := validateMetaObject(v); err != nil {
				return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: " + err.Error()}}
			}
		default:
			return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: fmt.Sprintf("invalid tools/call params: unknown field %q", k)}}
		}
	}
	rawName, okName := topFields["name"]
	var toolName string
	if !okName || len(trimJSONWhitespace(rawName)) == 0 || trimJSONWhitespace(rawName)[0] != '"' || json.Unmarshal(rawName, &toolName) != nil || strings.TrimSpace(toolName) == "" {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: name must be a non-empty string"}}
	}
	rawArgs := topFields["arguments"]

	switch toolName {
	case "qedu_search":
		allowed := map[string]bool{
			"query": true, "nivel": true, "ccaa": true, "provincia": true,
			"universidad": true, "tipo": true, "max_nota": true, "sort": true,
			"limit": true, "offset": true,
		}
		fields, err := parseStrictArgs(rawArgs, allowed)
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		query, err := decodeRequiredNonBlank(fields, "query")
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		opts := qedu.SearchOptions{Nivel: "GRADO", Sort: "nota", Limit: defaultMCPSearchLimit}
		if r, ok := fields["nivel"]; ok {
			v, err := decodeString(r, "nivel")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
			if !mcpAllowedSearchLevels[v] {
				return invalidParamsError(id, "nivel must be GRADO, MASTER, or ALL")
			}
			opts.Nivel = v
		}
		if r, ok := fields["ccaa"]; ok {
			v, err := decodeString(r, "ccaa")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
			if strings.TrimSpace(v) == "" {
				return invalidParamsError(id, "ccaa must not be empty")
			}
			opts.CCAA = v
		}
		if r, ok := fields["provincia"]; ok {
			v, err := decodeString(r, "provincia")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
			if strings.TrimSpace(v) == "" {
				return invalidParamsError(id, "provincia must not be empty")
			}
			opts.Provincia = v
		}
		if r, ok := fields["universidad"]; ok {
			v, err := decodeString(r, "universidad")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
			if strings.TrimSpace(v) == "" {
				return invalidParamsError(id, "universidad must not be empty")
			}
			opts.Universidad = v
		}
		if r, ok := fields["tipo"]; ok {
			v, err := decodeString(r, "tipo")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
			if !mcpAllowedTypes[v] {
				return invalidParamsError(id, "tipo must be publica or privada")
			}
			opts.Tipo = v
		}
		if r, ok := fields["max_nota"]; ok {
			v, err := decodeFiniteFloat(r, "max_nota", 0, 14)
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
			opts.MaxNota = &v
		}
		if r, ok := fields["sort"]; ok {
			v, err := decodeString(r, "sort")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
			if !mcpAllowedSorts[v] {
				return invalidParamsError(id, "sort must be nota, titulo, or universidad")
			}
			opts.Sort = v
		}
		if r, ok := fields["limit"]; ok {
			v, err := decodeIntegral(r, "limit", 0, 5000)
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
			opts.Limit = v
		}
		if r, ok := fields["offset"]; ok {
			v, err := decodeIntegral(r, "offset", 0, 100000)
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
			opts.Offset = v
		}
		if err := qedu.ValidateSearchOptions(query, opts); err != nil {
			return mapDomainError(id, err)
		}
		res, err := client.Search(ctx, query, opts)
		if err != nil {
			return mapDomainError(id, err)
		}
		return toolJSONResponse(id, res, false)

	case "qedu_detail":
		fields, err := parseStrictArgs(rawArgs, map[string]bool{"cod_tit": true, "cod_centro": true, "cod_univ": true})
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		codTit, err := decodeRequiredNonBlank(fields, "cod_tit")
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		codCentro, err := decodeRequiredNonBlank(fields, "cod_centro")
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		codUniv, err := decodeRequiredNonBlank(fields, "cod_univ")
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		if err := qedu.ValidateDegreeIDs(codTit, codCentro, codUniv); err != nil {
			return mapDomainError(id, err)
		}
		detail, err := client.Detail(ctx, codTit, codCentro, codUniv)
		if err != nil {
			return mapDomainError(id, err)
		}
		return toolJSONResponse(id, detail, false)

	case "qedu_insertion":
		fields, err := parseStrictArgs(rawArgs, map[string]bool{"cod_tit": true, "cod_centro": true, "cod_univ": true, "nivel": true, "ambito": true})
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		codTit, err := decodeRequiredNonBlank(fields, "cod_tit")
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		codCentro, err := decodeRequiredNonBlank(fields, "cod_centro")
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		codUniv, err := decodeRequiredNonBlank(fields, "cod_univ")
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		nivel := "GRADO"
		if r, ok := fields["nivel"]; ok {
			v, err := decodeString(r, "nivel")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
			if !mcpAllowedInsertionLevels[v] {
				return invalidParamsError(id, "nivel must be GRADO or MASTER")
			}
			nivel = v
		}
		var ambito string
		if r, ok := fields["ambito"]; ok {
			v, err := decodeString(r, "ambito")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
			if strings.TrimSpace(v) == "" {
				return invalidParamsError(id, "ambito must not be empty")
			}
			ambito = v
		}
		if err := qedu.ValidateInsertionOptions(codTit, codCentro, codUniv, nivel, ambito); err != nil {
			return mapDomainError(id, err)
		}
		ins, err := client.Insertion(ctx, codTit, codCentro, codUniv, nivel, ambito)
		if err != nil {
			return mapDomainError(id, err)
		}
		return toolJSONResponse(id, ins, false)

	case "qedu_compare_field":
		fields, err := parseStrictArgs(rawArgs, map[string]bool{"ambito": true, "nivel": true})
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		ambito, err := decodeRequiredNonBlank(fields, "ambito")
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		nivel := "G"
		if r, ok := fields["nivel"]; ok {
			v, err := decodeString(r, "nivel")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
			if !mcpAllowedCompareLevels[v] {
				return invalidParamsError(id, "nivel must be G or M")
			}
			nivel = v
		}
		if err := qedu.ValidateCompareField(ambito, nivel); err != nil {
			return mapDomainError(id, err)
		}
		cmp, err := client.CompareField(ctx, ambito, nivel)
		if err != nil {
			return mapDomainError(id, err)
		}
		return toolJSONResponse(id, cmp, false)

	default:
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: fmt.Sprintf("unknown tool: %s", toolName)}}
	}
}
