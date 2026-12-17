package qedu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// DefaultBaseURL is the official Ministry of Science, Innovation and Universities QEDU origin.
	// Note: the legacy qedu.universidades.gob.es domain no longer resolves.
	DefaultBaseURL = "https://www.ciencia.gob.es"

	qeduEndpointPath   = "/home/qedu/main/zona02/0"
	defaultHTTPTimeout = 25 * time.Second
	defaultRetryDelay  = 400 * time.Millisecond
	maxRetryAfterSecs  = 5
	maxRetryAfterDelay = time.Duration(maxRetryAfterSecs) * time.Second
	maxRedirects       = 4
	maxResponseBytes   = 16 << 20 // 16 MiB decompressed cap (full GRADO+MASTER catalog is ~4.7 MiB)
	userAgent          = "qedu-cli/0.1 (+https://github.com/AbrahamCete/qedu-cli)"
)

type nonRetryableError struct {
	err error
}

func (e *nonRetryableError) Error() string { return e.err.Error() }
func (e *nonRetryableError) Unwrap() error { return e.err }

// ClientOption configures a Client.
type ClientOption func(*Client)

// WithBaseURL overrides the upstream origin (loopback-only when coming from env).
func WithBaseURL(raw string) ClientOption {
	return func(c *Client) {
		c.baseURL = strings.TrimRight(strings.TrimSpace(raw), "/")
	}
}

// WithHTTPClient injects a custom *http.Client (tests/custom transport).
func WithHTTPClient(hc *http.Client) ClientOption {
	return func(c *Client) {
		if hc != nil {
			c.httpClient = hc
		}
	}
}

// WithRetryDelay overrides the transient retry backoff (0 disables sleep in tests).
func WithRetryDelay(d time.Duration) ClientOption {
	return func(c *Client) {
		if d >= 0 {
			c.retryDelay = d
		}
	}
}

// WithNowFunc overrides the current clock for deterministic tests.
func WithNowFunc(fn func() time.Time) ClientOption {
	return func(c *Client) {
		if fn != nil {
			c.nowFunc = fn
		}
	}
}

func equalFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

// ValidateLoopbackBaseURL strictly validates a QEDU_BASE_URL override for local testing only.
// Rejects non-loopback hosts, Unicode lookalikes, unbracketed IPv6 authorities,
// userinfo, queries, ForceQuery, fragments, and empty ports.
func ValidateLoopbackBaseURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", &ValidationError{Message: "QEDU_BASE_URL must not be empty"}
	}
	if strings.Contains(trimmed, "#") {
		return "", &ValidationError{Message: "QEDU_BASE_URL must not contain a fragment"}
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", &ValidationError{Message: "QEDU_BASE_URL is not a valid URL"}
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", &ValidationError{Message: "QEDU_BASE_URL must use http or https"}
	}
	if u.User != nil {
		return "", &ValidationError{Message: "QEDU_BASE_URL must not include credentials"}
	}
	if u.RawQuery != "" || u.ForceQuery {
		return "", &ValidationError{Message: "QEDU_BASE_URL must not include query parameters"}
	}
	if u.Fragment != "" {
		return "", &ValidationError{Message: "QEDU_BASE_URL must not include a fragment"}
	}
	if u.Host == "" {
		return "", &ValidationError{Message: "QEDU_BASE_URL must include a loopback host"}
	}
	if strings.HasSuffix(u.Host, ":") {
		return "", &ValidationError{Message: "QEDU_BASE_URL must not contain an empty port"}
	}
	if strings.Count(u.Host, ":") > 1 && !strings.HasPrefix(u.Host, "[") {
		return "", &ValidationError{Message: "QEDU_BASE_URL IPv6 addresses must be enclosed in brackets"}
	}
	host := u.Hostname()
	port := u.Port()
	if port != "" {
		p, err := strconv.Atoi(port)
		if err != nil || p < 1 || p > 65535 {
			return "", &ValidationError{Message: "QEDU_BASE_URL has an invalid port"}
		}
	}
	if !isLoopbackHost(host) {
		return "", &ValidationError{Message: "QEDU_BASE_URL is restricted to loopback hosts (localhost, 127.0.0.1, ::1)"}
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func isLoopbackHost(host string) bool {
	if equalFoldASCII(host, "localhost") {
		return true
	}
	if strings.Contains(host, "%") {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Client is a hardened read-only HTTP client for Spain's QEDU portal.
type Client struct {
	baseURL    string
	httpClient *http.Client
	retryDelay time.Duration
	nowFunc    func() time.Time
}

// NewClient constructs a hardened read-only QEDU client.
func NewClient(opts ...ClientOption) *Client {
	c := &Client{
		baseURL:    DefaultBaseURL,
		retryDelay: defaultRetryDelay,
		nowFunc:    time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	if c.httpClient == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		c.httpClient = &http.Client{
			Transport:     tr,
			CheckRedirect: makeRedirectChecker(c.baseURL),
		}
	} else {
		cloned := *c.httpClient
		cloned.CheckRedirect = makeRedirectChecker(c.baseURL)
		c.httpClient = &cloned
	}
	return c
}

func canonicalPort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if equalFoldASCII(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

// makeRedirectChecker enforces strict 3-tuple RFC 6454 origin parity (scheme, host, port).
func makeRedirectChecker(baseRaw string) func(req *http.Request, via []*http.Request) error {
	baseU, _ := url.Parse(baseRaw)
	return func(req *http.Request, via []*http.Request) error {
		if len(via) > maxRedirects {
			return &nonRetryableError{err: &UpstreamError{Message: "upstream exceeded redirect limit"}}
		}
		orig := baseU
		if orig == nil && len(via) > 0 {
			orig = via[0].URL
		}
		if orig == nil || req.URL == nil {
			return &nonRetryableError{err: &UpstreamError{Message: "upstream redirect target could not be verified"}}
		}
		if !equalFoldASCII(orig.Scheme, req.URL.Scheme) {
			return &nonRetryableError{err: &UpstreamError{Message: "upstream attempted cross-scheme redirect (blocked)"}}
		}
		if !equalFoldASCII(orig.Hostname(), req.URL.Hostname()) || canonicalPort(orig) != canonicalPort(req.URL) {
			return &nonRetryableError{err: &UpstreamError{Message: "upstream attempted cross-origin redirect (blocked)"}}
		}
		if req.URL.User != nil {
			return &nonRetryableError{err: &UpstreamError{Message: "upstream redirect contained credentials (blocked)"}}
		}
		return nil
	}
}

func formatNivelesParam(nivel string) string {
	switch nivel {
	case "MASTER":
		return "'MASTER'"
	case "ALL":
		return "'GRADO','MASTER'"
	default:
		return "'GRADO'"
	}
}

// Search queries QEDU degrees/masters (`action=tarjeta`) and applies client-side filtering, sorting, and pagination.
func (c *Client) Search(ctx context.Context, query string, opts SearchOptions) (*SearchResult, error) {
	if err := ValidateSearchOptions(query, opts); err != nil {
		return nil, err
	}
	nivel, err := NormalizeSearchLevel(opts.Nivel)
	if err != nil {
		return nil, err
	}
	sortKey, err := NormalizeSearchSort(opts.Sort)
	if err != nil {
		return nil, err
	}

	form := url.Values{}
	form.Set("action", "tarjeta")
	form.Set("offset", "0")
	form.Set("consulta", strings.TrimSpace(query))
	form.Set("niveles", formatNivelesParam(nivel))
	form.Set("ambitos", "")

	body, err := c.postFormJSON(ctx, form, "qedu_search")
	if err != nil {
		return nil, err
	}
	if body[0] != '[' {
		return nil, &UpstreamError{Message: "QEDU search endpoint did not return a JSON array"}
	}
	var raw []rawTarjeta
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, &UpstreamError{Message: "QEDU search endpoint returned invalid JSON schema"}
	}

	normalized := normalizeTarjetas(raw)
	filtered := filterAndSortDegrees(normalized, opts, sortKey)
	totalMatching := len(filtered)

	start := opts.Offset
	if start > totalMatching {
		start = totalMatching
	}
	page := filtered[start:]
	if opts.Limit > 0 && len(page) > opts.Limit {
		page = page[:opts.Limit]
	}
	if page == nil {
		page = []DegreeSummary{}
	}

	return &SearchResult{
		Query:          strings.TrimSpace(query),
		Nivel:          nivel,
		Sort:           sortKey,
		PaginationMode: "client_side",
		UpstreamTotal:  len(normalized),
		TotalMatching:  totalMatching,
		Offset:         opts.Offset,
		Limit:          opts.Limit,
		Count:          len(page),
		Results:        page,
		Notes:          []string{PaginationNote},
		Source:         sourceQEDU,
	}, nil
}

// Detail fetches full degree details (`action=detalle`) for one (codTit, codCentro, codUniv) tuple.
func (c *Client) Detail(ctx context.Context, codTit, codCentro, codUniv string) (*DegreeDetail, error) {
	if err := ValidateDegreeIDs(codTit, codCentro, codUniv); err != nil {
		return nil, err
	}
	t := strings.TrimSpace(codTit)
	ce := strings.TrimSpace(codCentro)
	u := strings.TrimSpace(codUniv)

	form := url.Values{}
	form.Set("action", "detalle")
	form.Set("codTit", t)
	form.Set("codCentro", ce)
	form.Set("codUniv", u)

	body, err := c.postFormJSON(ctx, form, "qedu_detail")
	if err != nil {
		return nil, err
	}
	if isEmptyJSONPayload(body) {
		return nil, &NotFoundError{Message: fmt.Sprintf("degree not found for codTit=%s codCentro=%s codUniv=%s", t, ce, u)}
	}
	if body[0] != '{' {
		return nil, &UpstreamError{Message: "QEDU detail endpoint did not return a JSON object"}
	}
	var raw rawDetalle
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, &UpstreamError{Message: "QEDU detail endpoint returned invalid JSON schema"}
	}
	return normalizeDetail(t, ce, u, raw)
}

// Insertion fetches Social Security labor insertion statistics (`action=detalleIn`) for one degree.
func (c *Client) Insertion(ctx context.Context, codTit, codCentro, codUniv, nivel, ambito string) (*LaborInsertion, error) {
	if err := ValidateInsertionOptions(codTit, codCentro, codUniv, nivel, ambito); err != nil {
		return nil, err
	}
	normNivel, err := NormalizeInsertionLevel(nivel)
	if err != nil {
		return nil, err
	}
	t := strings.TrimSpace(codTit)
	ce := strings.TrimSpace(codCentro)
	u := strings.TrimSpace(codUniv)
	amb := strings.TrimSpace(ambito)

	form := url.Values{}
	form.Set("action", "detalleIn")
	form.Set("codTit", t)
	form.Set("codCentro", ce)
	form.Set("codUniv", u)
	form.Set("nivel", normNivel)
	form.Set("ambito", amb)

	body, err := c.postFormJSON(ctx, form, "qedu_insertion")
	if err != nil {
		return nil, err
	}
	if isEmptyJSONPayload(body) {
		return nil, &NotFoundError{Message: fmt.Sprintf("labor insertion data not available for codTit=%s codCentro=%s codUniv=%s", t, ce, u)}
	}
	if body[0] != '{' {
		return nil, &UpstreamError{Message: "QEDU insertion endpoint did not return a JSON object"}
	}
	var raw rawDetalleIn
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, &UpstreamError{Message: "QEDU insertion endpoint returned invalid JSON schema"}
	}
	return normalizeInsertion(t, ce, u, normNivel, amb, raw)
}

// CompareField fetches labor insertion comparison by sex for a field of study (`action=detalleAmb`).
func (c *Client) CompareField(ctx context.Context, ambito, nivel string) (*FieldComparison, error) {
	if err := ValidateCompareField(ambito, nivel); err != nil {
		return nil, err
	}
	normNivel, err := NormalizeCompareLevel(nivel)
	if err != nil {
		return nil, err
	}
	amb := strings.TrimSpace(ambito)

	form := url.Values{}
	form.Set("action", "detalleAmb")
	form.Set("ambito", amb)
	form.Set("nivel", normNivel)

	body, err := c.postFormJSON(ctx, form, "qedu_compare_field")
	if err != nil {
		return nil, err
	}
	if isEmptyJSONPayload(body) {
		return nil, &NotFoundError{Message: fmt.Sprintf("field comparison data not available for ambito=%s nivel=%s", amb, normNivel)}
	}
	if body[0] != '[' {
		return nil, &UpstreamError{Message: "QEDU field comparison endpoint did not return a JSON array"}
	}
	var raw []rawDetalleAmb
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, &UpstreamError{Message: "QEDU field comparison endpoint returned invalid JSON schema"}
	}
	return normalizeFieldComparison(amb, normNivel, raw)
}

func isEmptyJSONPayload(trimmed []byte) bool {
	return bytes.Equal(trimmed, []byte(`""`)) || bytes.Equal(trimmed, []byte("null"))
}

func (c *Client) postFormJSON(ctx context.Context, form url.Values, routeLabel string) ([]byte, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultHTTPTimeout)
		defer cancel()
	}

	endpoint := c.baseURL + qeduEndpointPath
	encoded := form.Encode()

	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		body, retryWait, err := c.doSinglePOST(ctx, endpoint, encoded, routeLabel)
		if err == nil {
			return body, nil
		}
		lastErr = err

		var nr *nonRetryableError
		if errors.As(err, &nr) {
			return nil, nr.err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if attempt == 0 {
			wait := retryWait
			if wait < 0 {
				return nil, err
			}
			if wait == 0 {
				wait = c.retryDelay
			}
			if wait > 0 {
				if dl, ok := ctx.Deadline(); ok && time.Until(dl) <= wait {
					return nil, err
				}
				timer := time.NewTimer(wait)
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					return nil, ctx.Err()
				}
			}
		}
	}
	return nil, lastErr
}

func (c *Client) doSinglePOST(ctx context.Context, endpoint, encodedBody, routeLabel string) ([]byte, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(encodedBody))
	if err != nil {
		return nil, -1, &nonRetryableError{err: &UpstreamError{Message: fmt.Sprintf("failed to build request for %s", routeLabel)}}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, -1, ctx.Err()
		}
		var nr *nonRetryableError
		if errors.As(err, &nr) {
			return nil, -1, nr
		}
		if isMalformedRedirectError(err) {
			return nil, -1, &nonRetryableError{err: &UpstreamError{Message: fmt.Sprintf("upstream returned malformed redirect target on %s", routeLabel)}}
		}
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			return nil, 0, context.DeadlineExceeded
		}
		return nil, 0, &UpstreamError{Message: fmt.Sprintf("network error fetching %s", routeLabel)}
	}
	defer resp.Body.Close()

	// Classify 403/429 immediately at headers without reading body or retrying.
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
		ra := strings.TrimSpace(resp.Header.Get("Retry-After"))
		return nil, -1, &nonRetryableError{err: &UpstreamError{
			StatusCode: resp.StatusCode,
			Blocked:    true,
			RetryAfter: ra,
			Message:    fmt.Sprintf("QEDU blocked or rate-limited %s (HTTP %d)", routeLabel, resp.StatusCode),
		}}
	}

	if resp.StatusCode == http.StatusServiceUnavailable {
		ra := strings.TrimSpace(resp.Header.Get("Retry-After"))
		wait, ok := parseBoundedRetryAfter(ra, c.nowFunc())
		if !ok {
			return nil, -1, &nonRetryableError{err: &UpstreamError{
				StatusCode: resp.StatusCode,
				RetryAfter: ra,
				Message:    fmt.Sprintf("QEDU service unavailable on %s (HTTP 503)", routeLabel),
			}}
		}
		return nil, wait, &UpstreamError{
			StatusCode: resp.StatusCode,
			RetryAfter: ra,
			Message:    fmt.Sprintf("QEDU service unavailable on %s (HTTP 503)", routeLabel),
		}
	}

	if resp.StatusCode == http.StatusInternalServerError || resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusGatewayTimeout {
		return nil, 0, &UpstreamError{
			StatusCode: resp.StatusCode,
			Message:    fmt.Sprintf("QEDU upstream server error on %s (HTTP %d)", routeLabel, resp.StatusCode),
		}
	}

	if resp.StatusCode != http.StatusOK {
		return nil, -1, &nonRetryableError{err: &UpstreamError{
			StatusCode: resp.StatusCode,
			Message:    fmt.Sprintf("QEDU returned unexpected HTTP %d on %s", resp.StatusCode, routeLabel),
		}}
	}

	limited := io.LimitReader(resp.Body, maxResponseBytes+1)
	body, err := io.ReadAll(limited)
	if err != nil {
		if ctx.Err() != nil {
			return nil, -1, ctx.Err()
		}
		return nil, 0, &UpstreamError{Message: fmt.Sprintf("interrupted response reading %s", routeLabel)}
	}
	if len(body) > maxResponseBytes {
		return nil, -1, &nonRetryableError{err: &UpstreamError{Message: fmt.Sprintf("QEDU response for %s exceeded %d-byte safety limit", routeLabel, maxResponseBytes)}}
	}
	if !utf8.Valid(body) {
		return nil, -1, &nonRetryableError{err: &UpstreamError{Message: fmt.Sprintf("QEDU response for %s contained invalid UTF-8", routeLabel)}}
	}

	trimmed := trimJSONWhitespace(body)
	if len(trimmed) == 0 || !json.Valid(trimmed) {
		return nil, -1, &nonRetryableError{err: &UpstreamError{Message: fmt.Sprintf("QEDU response for %s was not valid JSON", routeLabel)}}
	}
	return trimmed, 0, nil
}

func trimJSONWhitespace(b []byte) []byte {
	start := 0
	for start < len(b) && (b[start] == ' ' || b[start] == '\t' || b[start] == '\r' || b[start] == '\n') {
		start++
	}
	end := len(b)
	for end > start && (b[end-1] == ' ' || b[end-1] == '\t' || b[end-1] == '\r' || b[end-1] == '\n') {
		end--
	}
	return b[start:end]
}

func isMalformedRedirectError(err error) bool {
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		msg := strings.ToLower(urlErr.Err.Error())
		if strings.Contains(msg, "location") || strings.Contains(msg, "invalid url escape") || strings.Contains(msg, "missing protocol scheme") || strings.Contains(msg, "invalid port") {
			return true
		}
	}
	return false
}

// parseBoundedRetryAfter parses RFC 9110 Retry-After (unsigned delay-seconds or HTTP-date).
func parseBoundedRetryAfter(val string, now time.Time) (time.Duration, bool) {
	if val == "" {
		return 0, true
	}
	allDigits := true
	for i := 0; i < len(val); i++ {
		if val[i] < '0' || val[i] > '9' {
			allDigits = false
			break
		}
	}
	if allDigits {
		secs, err := strconv.ParseUint(val, 10, 64)
		if err != nil || secs > maxRetryAfterSecs {
			return -1, false
		}
		return time.Duration(secs) * time.Second, true
	}
	if t, err := http.ParseTime(val); err == nil {
		d := t.Sub(now)
		if d < 0 {
			return 0, true
		}
		if d > maxRetryAfterDelay {
			return -1, false
		}
		return d, true
	}
	return -1, false
}
