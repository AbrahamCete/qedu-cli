package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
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
	maxFrameBytes               = 10 << 20 // 10 MiB JSON payload per line (excluding trailing LF/CRLF)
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

	waitWorkers := func(deadline time.Time, boundedDrain bool) {
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		if !boundedDrain {
			sessionCancel()
			<-done
			return
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			sessionCancel()
			<-done
			return
		}
		timer := time.NewTimer(remaining)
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

	// shutdown enforces one shared bounded deadline across worker drain, queued sends,
	// and final writer flush on EOF, while preserving prompt SIGTERM termination.
	shutdown := func(drain time.Duration) error {
		boundedDrain := drain > 0
		var deadline time.Time
		if boundedDrain {
			deadline = time.Now().Add(drain)
		}
		waitWorkers(deadline, boundedDrain)
		close(outCh)

		if boundedDrain && ctx.Err() == nil {
			remaining := time.Until(deadline)
			if remaining > 0 {
				timer := time.NewTimer(remaining)
				defer timer.Stop()
				select {
				case <-writerDone:
					return getWriteErr()
				case <-ctx.Done():
					// Prompt SIGTERM fallback below.
				case <-timer.C:
					sessionCancel()
					if werr := getWriteErr(); werr != nil {
						return werr
					}
					return errors.New("stdout flush timed out during EOF shutdown")
				}
			} else {
				select {
				case <-writerDone:
					return getWriteErr()
				default:
					sessionCancel()
					if werr := getWriteErr(); werr != nil {
						return werr
					}
					return errors.New("stdout flush timed out during EOF shutdown")
				}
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
			if err := validateJSONStreaming(sessionCtx, v, maxJSONValidationDepth); err != nil {
				if sessionCtx.Err() != nil {
					return shutdown(0)
				}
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
		if rawJrpc, ok := raw["jsonrpc"]; !ok || qedu.HasUnpairedSurrogateEscape(rawJrpc) || json.Unmarshal(rawJrpc, &jrpc) != nil || jrpc != "2.0" {
			if err := send(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: "invalid request: jsonrpc must be \"2.0\""}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
			continue
		}
		var method string
		if rawMethod, ok := raw["method"]; !ok || qedu.HasUnpairedSurrogateEscape(rawMethod) || json.Unmarshal(rawMethod, &method) != nil || strings.TrimSpace(method) == "" {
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
					if err := validateJSONStreaming(sessionCtx, p, maxJSONValidationDepth); err == nil {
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
			if err := validateJSONStreaming(sessionCtx, params, maxJSONValidationDepth); err != nil {
				if sessionCtx.Err() != nil {
					return shutdown(0)
				}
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

// readFrames reads newline-delimited JSON-RPC frames while bounding JSON payload bytes
// to maxFrameBytes (excluding the trailing LF and optional preceding CR) and recovering
// cleanly after oversized lines.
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
					if buf.Len()+len(chunk) > maxFrameBytes+2 {
						tooLarge = true
						buf.Reset()
					} else {
						buf.Write(chunk)
					}
				}
				continue
			}
			if err != nil {
				if !tooLarge {
					if buf.Len()+len(chunk) > maxFrameBytes {
						tooLarge = true
						buf.Reset()
					} else {
						buf.Write(chunk)
					}
				}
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

			// Saw '\n': exclude trailing LF and optional preceding CR from payload cap.
			if !tooLarge {
				if len(chunk) > 0 && chunk[len(chunk)-1] == '\n' {
					chunk = chunk[:len(chunk)-1]
				}
				if buf.Len()+len(chunk) > maxFrameBytes+1 {
					tooLarge = true
					buf.Reset()
				} else {
					buf.Write(chunk)
					b := buf.Bytes()
					if len(b) > 0 && b[len(b)-1] == '\r' {
						buf.Truncate(len(b) - 1)
					}
					if buf.Len() > maxFrameBytes {
						tooLarge = true
						buf.Reset()
					}
				}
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

// canonicalRequestID validates and canonicalizes a JSON-RPC request/cancellation ID.
// Numeric IDs use bounded exact integer decoding so equivalent integral spellings
// (1, 1.0, 1e0) share the same canonical key while string IDs stay distinct and
// unpaired UTF-16 surrogate escapes are rejected.
func canonicalRequestID(raw json.RawMessage) (string, bool) {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", false
	}
	if trimmed[0] == '"' {
		if qedu.HasUnpairedSurrogateEscape(trimmed) {
			return "", false
		}
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return "", false
		}
		return "s:" + s, true
	}
	if (trimmed[0] >= '0' && trimmed[0] <= '9') || trimmed[0] == '-' {
		n, err := qedu.ParseExactJSONInt64(trimmed)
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
			if _, err := decodeString(v, "reason"); err != nil {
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

type jsonContainerFrame struct {
	kind      byte // '{' or '['
	expectKey bool
	seenKeys  map[string]struct{}
}

// validateJSONStreaming performs single-pass O(N) streaming validation of a JSON value:
// enforces bounded nesting depth (maxDepth), rejects duplicate object keys at every depth,
// avoids repeated subtree copying, and observes ctx cancellation periodically.
func validateJSONStreaming(ctx context.Context, raw []byte, maxDepth int) error {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 {
		return errors.New("empty JSON value")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()

	var stack []jsonContainerFrame
	tokensSeen := 0
	sawRoot := false

	for {
		if ctx != nil && tokensSeen&0xff == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			if !sawRoot || len(stack) != 0 {
				return errors.New("unexpected EOF in JSON value")
			}
			return nil
		}
		if err != nil {
			return err
		}
		tokensSeen++

		if delim, ok := tok.(json.Delim); ok {
			switch delim {
			case '{':
				if len(stack) > maxDepth {
					return errors.New("JSON nesting depth exceeded")
				}
				sawRoot = true
				stack = append(stack, jsonContainerFrame{
					kind:      '{',
					expectKey: true,
					seenKeys:  make(map[string]struct{}),
				})
			case '[':
				if len(stack) > maxDepth {
					return errors.New("JSON nesting depth exceeded")
				}
				sawRoot = true
				stack = append(stack, jsonContainerFrame{kind: '['})
			case '}':
				if len(stack) == 0 || stack[len(stack)-1].kind != '{' {
					return errors.New("mismatched closing brace")
				}
				stack = stack[:len(stack)-1]
				if len(stack) > 0 && stack[len(stack)-1].kind == '{' {
					stack[len(stack)-1].expectKey = true
				}
			case ']':
				if len(stack) == 0 || stack[len(stack)-1].kind != '[' {
					return errors.New("mismatched closing bracket")
				}
				stack = stack[:len(stack)-1]
				if len(stack) > 0 && stack[len(stack)-1].kind == '{' {
					stack[len(stack)-1].expectKey = true
				}
			default:
				return fmt.Errorf("unexpected JSON delimiter %q", delim)
			}
			continue
		}

		sawRoot = true
		if len(stack) > 0 && stack[len(stack)-1].kind == '{' {
			top := &stack[len(stack)-1]
			if top.expectKey {
				key, ok := tok.(string)
				if !ok {
					return errors.New("expected string key")
				}
				if _, dup := top.seenKeys[key]; dup {
					return fmt.Errorf("duplicate key %q", key)
				}
				top.seenKeys[key] = struct{}{}
				top.expectKey = false
			} else {
				top.expectKey = true
			}
		}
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
	if v, ok := fields["progressToken"]; ok && !isValidProgressToken(v) {
		return errors.New("_meta.progressToken must be a string or integer")
	}
	return nil
}

func isValidProgressToken(raw json.RawMessage) bool {
	tv := trimJSONWhitespace(raw)
	if len(tv) == 0 {
		return false
	}
	if tv[0] == '"' {
		if qedu.HasUnpairedSurrogateEscape(tv) {
			return false
		}
		var s string
		return json.Unmarshal(tv, &s) == nil
	}
	if (tv[0] >= '0' && tv[0] <= '9') || tv[0] == '-' {
		_, err := qedu.ParseExactJSONInt64(tv)
		return err == nil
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
			s, err := decodeString(v, "cursor")
			if err != nil {
				return errors.New("cursor must be a string")
			}
			if s != "" {
				return errors.New("invalid cursor: tools/list does not support pagination")
			}
		default:
			return fmt.Errorf("unexpected parameter %q", k)
		}
	}
	return nil
}

// validateClientCapabilities validates known MCP ClientCapabilities shapes
// (roots.listChanged bool, sampling/elicitation/experimental objects) while
// preserving unknown extension namespaces.
func validateClientCapabilities(raw json.RawMessage) error {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("capabilities must be a JSON object")
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return err
	}
	if rawRoots, ok := fields["roots"]; ok {
		tr := trimJSONWhitespace(rawRoots)
		if len(tr) == 0 || tr[0] != '{' {
			return errors.New("capabilities.roots must be a JSON object")
		}
		rootsFields, err := parseObjectNoDuplicateKeys(tr)
		if err != nil {
			return fmt.Errorf("capabilities.roots: %w", err)
		}
		if rawLC, okLC := rootsFields["listChanged"]; okLC {
			tlc := trimJSONWhitespace(rawLC)
			if !bytes.Equal(tlc, []byte("true")) && !bytes.Equal(tlc, []byte("false")) {
				return errors.New("capabilities.roots.listChanged must be a boolean")
			}
		}
	}
	for _, key := range []string{"sampling", "elicitation", "experimental"} {
		if rawVal, ok := fields[key]; ok {
			tv := trimJSONWhitespace(rawVal)
			if len(tv) == 0 || tv[0] != '{' {
				return fmt.Errorf("capabilities.%s must be a JSON object", key)
			}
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
	if !okProto {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: protocolVersion must be a non-empty string"}}, false
	}
	protoReq, err := decodeString(rawProto, "protocolVersion")
	if err != nil || strings.TrimSpace(protoReq) == "" {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: protocolVersion must be a non-empty string"}}, false
	}
	rawCaps, okCaps := fields["capabilities"]
	if !okCaps {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: capabilities must be a JSON object"}}, false
	}
	if err := validateClientCapabilities(rawCaps); err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: " + err.Error()}}, false
	}
	rawClient, okClient := fields["clientInfo"]
	trimmedClient := trimJSONWhitespace(rawClient)
	if !okClient || len(trimmedClient) == 0 || trimmedClient[0] != '{' {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo must be a JSON object"}}, false
	}
	clientFields, err := parseObjectNoDuplicateKeys(trimmedClient)
	if err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo: " + err.Error()}}, false
	}
	rn, okN := clientFields["name"]
	if !okN {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo.name must be a non-empty string"}}, false
	}
	clientName, err := decodeString(rn, "clientInfo.name")
	if err != nil || strings.TrimSpace(clientName) == "" {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo.name must be a non-empty string"}}, false
	}
	rv, okV := clientFields["version"]
	if !okV {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo.version must be a non-empty string"}}, false
	}
	clientVer, err := decodeString(rv, "clientInfo.version")
	if err != nil || strings.TrimSpace(clientVer) == "" {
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
			Description: "Search Spanish university degrees and masters on QEDU (Ministerio de Ciencia, Innovación y Universidades), with client-side accent-insensitive filtering (CCAA, province, university, public/private ownership, max cutoff grade), sorting, and pagination.",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"query"},
				"properties": map[string]any{
					"query":       map[string]any{"type": "string", "minLength": 1, "maxLength": 200, "pattern": `\S`, "description": "Degree or keyword search query (1..200 Unicode characters, must contain at least one letter or digit without control characters; e.g. 'medicina', 'ingenieria informatica')."},
					"nivel":       map[string]any{"type": "string", "enum": qedu.ValidSearchLevels, "description": "Degree level filter: GRADO (default), MASTER, or ALL (= GRADO + MASTER; double degrees and doctorates are separate portal levels)."},
					"ccaa":        map[string]any{"type": "string", "minLength": 1, "maxLength": 200, "pattern": `\S`, "description": "Optional autonomous community filter (1..200 Unicode characters, accent-insensitive substring containing letters or digits, e.g. 'Andalucia', 'Madrid')."},
					"provincia":   map[string]any{"type": "string", "minLength": 1, "maxLength": 200, "pattern": `\S`, "description": "Optional province filter (1..200 Unicode characters, accent-insensitive substring containing letters or digits, e.g. 'Sevilla', 'Barcelona')."},
					"universidad": map[string]any{"type": "string", "minLength": 1, "maxLength": 200, "pattern": `\S`, "description": "Optional university name filter (1..200 Unicode characters, accent-insensitive substring containing letters or digits)."},
					"tipo":        map[string]any{"type": "string", "enum": qedu.ValidUniversityTypes, "description": "Optional university ownership filter: publica or privada."},
					"max_nota":    map[string]any{"type": "number", "minimum": 0, "maximum": 14, "description": "Optional exact maximum cutoff grade (0..14). Entries without a numeric cutoff grade (N/A) are excluded when set."},
					"sort":        map[string]any{"type": "string", "enum": qedu.ValidSearchSorts, "description": "Client-side sort order: nota (default, highest cutoff first), titulo, or universidad."},
					"limit":       map[string]any{"type": "integer", "minimum": 0, "maximum": 5000, "description": "Maximum results to return (default 20; 0 returns all matching rows after offset; positive maximum is 5000)."},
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
					"cod_tit":    map[string]any{"type": "string", "minLength": 1, "maxLength": 32, "pattern": `^[0-9A-Za-z_-]{1,32}$`, "description": "QEDU degree code (codTit / cod_tit, e.g. '2501362')."},
					"cod_centro": map[string]any{"type": "string", "minLength": 1, "maxLength": 32, "pattern": `^[0-9A-Za-z_-]{1,32}$`, "description": "QEDU center code (codCentro / cod_centro, e.g. '41008362')."},
					"cod_univ":   map[string]any{"type": "string", "minLength": 1, "maxLength": 32, "pattern": `^[0-9A-Za-z_-]{1,32}$`, "description": "QEDU university code (codUniv / cod_univ, e.g. '017')."},
				},
			},
			Annotations: ro,
		},
		{
			Name:        "qedu_insertion",
			Description: "Fetch graduate Social Security labor insertion statistics 4 years after graduation for a Spanish university degree (affiliation rate, self-employed %, permanent contracts %, university contribution group %, and annual mean contribution base — base media de cotización, NOT average salary). Verifies the tuple, level, and field_code via qedu_detail first.",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"cod_tit", "cod_centro", "cod_univ"},
				"properties": map[string]any{
					"cod_tit":    map[string]any{"type": "string", "minLength": 1, "maxLength": 32, "pattern": `^[0-9A-Za-z_-]{1,32}$`, "description": "QEDU degree code (cod_tit)."},
					"cod_centro": map[string]any{"type": "string", "minLength": 1, "maxLength": 32, "pattern": `^[0-9A-Za-z_-]{1,32}$`, "description": "QEDU center code (cod_centro)."},
					"cod_univ":   map[string]any{"type": "string", "minLength": 1, "maxLength": 32, "pattern": `^[0-9A-Za-z_-]{1,32}$`, "description": "QEDU university code (cod_univ)."},
					"nivel":      map[string]any{"type": "string", "enum": qedu.ValidInsertionLevels, "description": "Optional degree level assertion: GRADO or MASTER (resolved automatically from qedu_detail when omitted; rejected if it contradicts degree details)."},
					"ambito":     map[string]any{"type": "string", "minLength": 1, "maxLength": 32, "pattern": `^[0-9A-Za-z_-]{1,32}$`, "description": "Optional field-of-study code assertion (resolved automatically from qedu_detail when omitted; rejected if it contradicts degree details)."},
				},
			},
			Annotations: ro,
		},
		{
			Name:        "qedu_compare_field",
			Description: "Compare Social Security labor insertion indicators 4 years after graduation by sex (Hombre, Mujer, Ambos sexos) across a QEDU field of study (ambito), including affiliation rate, self-employed %, university contribution group %, and annual mean contribution base (base media de cotización).",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"ambito"},
				"properties": map[string]any{
					"ambito": map[string]any{"type": "string", "minLength": 1, "maxLength": 32, "pattern": `^[0-9A-Za-z_-]{1,32}$`, "description": "QEDU field-of-study code (e.g. '721' for Medicina, '729' for Otras ciencias de la Salud)."},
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
	if qedu.HasUnpairedSurrogateEscape(trimmed) {
		return "", fmt.Errorf("argument %q contains an unpaired UTF-16 surrogate escape", name)
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return "", fmt.Errorf("argument %q must be a string", name)
	}
	return s, nil
}

func decodeStrictCode(fields map[string]json.RawMessage, name string, required bool) (string, error) {
	raw, ok := fields[name]
	if !ok {
		if required {
			return "", fmt.Errorf("%s is required", name)
		}
		return "", nil
	}
	s, err := decodeString(raw, name)
	if err != nil {
		return "", err
	}
	if qedu.HasInvalidInputText(s) || !qedu.IsValidCodeToken(s) {
		return "", fmt.Errorf("argument %q must match ^[0-9A-Za-z_-]{1,32}$", name)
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

func decodeBoundedCutoff(raw json.RawMessage, name string) (*big.Rat, float64, error) {
	trimmed := trimJSONWhitespace(raw)
	rat, v, err := qedu.ParseBoundedCutoff(trimmed)
	if err != nil {
		return nil, 0, fmt.Errorf("argument %q: %s", name, err.Error())
	}
	return rat, v, nil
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
	if qedu.HasInvalidInputText(s) {
		return "", fmt.Errorf("%s must not contain control characters", name)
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
		errObj := map[string]any{
			"code":    code,
			"message": upErr.Error(),
		}
		if upErr.StatusCode > 0 {
			errObj["status_code"] = upErr.StatusCode
		}
		if upErr.RetryAfter != "" {
			errObj["retry_after"] = upErr.RetryAfter
		}
		return toolJSONResponse(id, map[string]any{
			"error": errObj,
		}, true)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return toolJSONResponse(id, map[string]any{
			"error": map[string]any{
				"code":    "timeout",
				"message": "request timed out",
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
	if !okName {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: name must be a non-empty string"}}
	}
	toolName, err := decodeString(rawName, "name")
	if err != nil || strings.TrimSpace(toolName) == "" {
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
			if qedu.HasInvalidInputText(v) || strings.TrimSpace(v) == "" {
				return invalidParamsError(id, "ccaa must not be empty or contain control characters")
			}
			opts.CCAA = v
		}
		if r, ok := fields["provincia"]; ok {
			v, err := decodeString(r, "provincia")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
			if qedu.HasInvalidInputText(v) || strings.TrimSpace(v) == "" {
				return invalidParamsError(id, "provincia must not be empty or contain control characters")
			}
			opts.Provincia = v
		}
		if r, ok := fields["universidad"]; ok {
			v, err := decodeString(r, "universidad")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
			if qedu.HasInvalidInputText(v) || strings.TrimSpace(v) == "" {
				return invalidParamsError(id, "universidad must not be empty or contain control characters")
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
			rat, v, err := decodeBoundedCutoff(r, "max_nota")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
			opts.MaxNota = &v
			opts.MaxNotaExact = rat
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
		codTit, err := decodeStrictCode(fields, "cod_tit", true)
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		codCentro, err := decodeStrictCode(fields, "cod_centro", true)
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		codUniv, err := decodeStrictCode(fields, "cod_univ", true)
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
		codTit, err := decodeStrictCode(fields, "cod_tit", true)
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		codCentro, err := decodeStrictCode(fields, "cod_centro", true)
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		codUniv, err := decodeStrictCode(fields, "cod_univ", true)
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		// Keep omitted nivel distinct from explicit GRADO so Client.Insertion resolves
		// authoritative level and field_code from qedu_detail.
		nivel := ""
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
		ambito, err := decodeStrictCode(fields, "ambito", false)
		if err != nil {
			return invalidParamsError(id, err.Error())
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
		ambito, err := decodeStrictCode(fields, "ambito", true)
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
