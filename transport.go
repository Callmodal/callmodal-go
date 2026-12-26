package callmodal

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	clientHeader          = "X-CM-Client"
	backoffBase           = 500 * time.Millisecond
	backoffCap            = 8 * time.Second
	maxRetryAfter         = 60 * time.Second
	idempotencyInProgress = "IDEMPOTENCY_IN_PROGRESS"
)

// request describes one API operation call before it is sent.
type request struct {
	method      string
	path        string
	operationID string
	params      any // pointer to a *Params struct with `query` and `header` tags, or nil
	jsonBody    any
	jsonSet     bool
	form        func(*multipart.Writer) error
	accept      string
}

// RequestOption changes a single request.
type RequestOption func(*requestConfig)

type requestConfig struct {
	idempotencyKey string
	headers        http.Header
	timeout        *time.Duration
	maxRetries     *int
	bearer         string
	origin         string
}

// WithIdempotencyKey sends this Idempotency-Key (on any method). POST requests get a random key otherwise, created
// once before the first attempt, so retries of one call share it.
func WithIdempotencyKey(key string) RequestOption {
	return func(rc *requestConfig) { rc.idempotencyKey = key }
}

// WithRequestHeader sets a header on this request only; it wins over client and SDK headers.
func WithRequestHeader(name, value string) RequestOption {
	return func(rc *requestConfig) { rc.headers.Set(name, value) }
}

// WithRequestTimeout overrides the client's per-attempt timeout for this request.
func WithRequestTimeout(d time.Duration) RequestOption {
	return func(rc *requestConfig) { rc.timeout = &d }
}

// WithRequestMaxRetries overrides the client's retry count for this request.
func WithRequestMaxRetries(n int) RequestOption {
	return func(rc *requestConfig) { rc.maxRetries = &n }
}

// WithBearerToken sends "Authorization: Bearer <token>" instead of the API key. The widget visitor operations
// (Widgets.MessagesList, Widgets.MessageCreate) authenticate with the session token this way.
func WithBearerToken(token string) RequestOption {
	return func(rc *requestConfig) { rc.bearer = token }
}

// WithOrigin sends an Origin header, which the widget visitor operations check against the widget's allowed
// domains. Browsers set Origin themselves; this is for server-side callers.
func WithOrigin(origin string) RequestOption {
	return func(rc *requestConfig) { rc.origin = origin }
}

func (c *Client) config(opts []RequestOption) *requestConfig {
	rc := &requestConfig{headers: make(http.Header)}
	for _, opt := range opts {
		if opt != nil {
			opt(rc)
		}
	}
	return rc
}

// preparedRequest is a request with its body bytes and headers fixed, ready to be sent several times.
type preparedRequest struct {
	method string
	url    string
	header http.Header
	body   []byte
}

func (c *Client) prepare(r *request, rc *requestConfig) (*preparedRequest, error) {
	query, header, err := encodeAnyParams(r.params)
	if err != nil {
		return nil, err
	}
	u := c.baseURL + r.path
	if enc := query.Encode(); enc != "" {
		u += "?" + enc
	}
	h := make(http.Header)
	accept := r.accept
	if accept == "" {
		accept = "application/json"
	}
	h.Set("Accept", accept)
	h.Set("User-Agent", c.userAgent)
	h.Set(clientHeader, "callmodal-go/"+Version)
	if c.apiKey != "" {
		h.Set("Authorization", "Bearer "+c.apiKey)
	}
	if c.orgID != "" {
		h.Set("X-CM-Org-Id", c.orgID)
	}
	for name, values := range c.headers {
		h[name] = append([]string(nil), values...)
	}
	var body []byte
	switch {
	case r.form != nil:
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		if err := r.form(w); err != nil {
			return nil, fmt.Errorf("callmodal: building the multipart body of %s: %w", r.operationID, err)
		}
		if err := w.Close(); err != nil {
			return nil, err
		}
		body = buf.Bytes()
		h.Set("Content-Type", w.FormDataContentType())
	case r.jsonSet:
		b, err := json.Marshal(r.jsonBody)
		if err != nil {
			return nil, fmt.Errorf("callmodal: encoding the body of %s: %w", r.operationID, err)
		}
		body = b
		h.Set("Content-Type", "application/json")
	}
	key := rc.idempotencyKey
	if key == "" && r.method == http.MethodPost {
		key = c.newUUID()
	}
	if key != "" {
		h.Set("Idempotency-Key", key)
	}
	for name, values := range header {
		h[name] = values
	}
	if rc.bearer != "" {
		h.Set("Authorization", "Bearer "+rc.bearer)
	}
	if rc.origin != "" {
		h.Set("Origin", rc.origin)
	}
	for name, values := range rc.headers {
		h[name] = append([]string(nil), values...)
	}
	return &preparedRequest{method: r.method, url: u, header: h, body: body}, nil
}

// attemptResult is the outcome of one HTTP attempt.
type attemptResult struct {
	resp       *http.Response
	body       []byte
	err        error
	retry      bool
	retryAfter time.Duration // < 0: use the backoff
}

// send runs the retry loop. With keepOpen the 2xx response is returned with its body unread (event streams);
// otherwise the body is read and closed and returned as bytes.
func (c *Client) send(ctx context.Context, r *request, opts []RequestOption, keepOpen bool, noRedirect bool) (*http.Response, []byte, error) {
	if ctx == nil {
		return nil, nil, errors.New("callmodal: nil context")
	}
	rc := c.config(opts)
	prep, err := c.prepare(r, rc)
	if err != nil {
		return nil, nil, err
	}
	maxRetries := c.maxRetries
	if rc.maxRetries != nil {
		maxRetries = *rc.maxRetries
	}
	timeout := c.timeout
	if rc.timeout != nil {
		timeout = *rc.timeout
	}
	hc := c.httpClient
	if noRedirect {
		copied := *hc
		copied.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		hc = &copied
	}
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		res := c.attempt(ctx, hc, prep, timeout, keepOpen, noRedirect)
		if !res.retry || attempt >= maxRetries {
			return res.resp, res.body, res.err
		}
		delay := res.retryAfter
		if delay < 0 {
			delay = backoffDelay(attempt, c.random)
		}
		if !c.sleep(delay, ctx.Done()) {
			return nil, nil, ctx.Err()
		}
	}
}

func (c *Client) attempt(ctx context.Context, hc *http.Client, prep *preparedRequest, timeout time.Duration, keepOpen, noRedirect bool) attemptResult {
	actx, cancel := context.WithCancel(ctx)
	var timedOut atomic.Bool
	var timer *time.Timer
	if timeout > 0 {
		timer = time.AfterFunc(timeout, func() {
			timedOut.Store(true)
			cancel()
		})
	}
	stopTimer := func() {
		if timer != nil {
			timer.Stop()
		}
	}
	var body io.Reader
	if prep.body != nil {
		body = bytes.NewReader(prep.body)
	}
	httpReq, err := http.NewRequestWithContext(actx, prep.method, prep.url, body)
	if err != nil {
		stopTimer()
		cancel()
		return attemptResult{err: fmt.Errorf("callmodal: building the request: %w", err)}
	}
	httpReq.Header = prep.header.Clone()
	resp, err := hc.Do(httpReq)
	if err != nil {
		stopTimer()
		cancel()
		return c.transportFailure(ctx, err, timedOut.Load(), timeout)
	}
	if noRedirect && resp.StatusCode >= 300 && resp.StatusCode < 400 {
		stopTimer()
		resp.Body.Close()
		cancel()
		return attemptResult{resp: resp}
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 && keepOpen {
		stopTimer()
		resp.Body = &cancelOnClose{ReadCloser: resp.Body, cancel: cancel}
		return attemptResult{resp: resp}
	}
	data, readErr := io.ReadAll(resp.Body)
	resp.Body.Close()
	stopTimer()
	cancel()
	if readErr != nil {
		return c.transportFailure(ctx, readErr, timedOut.Load(), timeout)
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return attemptResult{resp: resp, body: data}
	}
	apiErr := newAPIError(resp, data)
	if !isRetryable(resp.StatusCode, apiErr.Code) {
		return attemptResult{resp: resp, body: data, err: apiErr}
	}
	return attemptResult{resp: resp, body: data, err: apiErr, retry: true, retryAfter: parseRetryAfter(resp.Header.Get("Retry-After"), c.now())}
}

func (c *Client) transportFailure(ctx context.Context, err error, timedOut bool, timeout time.Duration) attemptResult {
	if ctx.Err() != nil {
		return attemptResult{err: ctx.Err()}
	}
	if timedOut {
		return attemptResult{err: &TimeoutError{Timeout: timeout, Err: err}, retry: true, retryAfter: -1}
	}
	return attemptResult{err: &ConnectionError{Err: err}, retry: true, retryAfter: -1}
}

type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c *cancelOnClose) Close() error {
	err := c.ReadCloser.Close()
	c.cancel()
	return err
}

func isRetryable(status int, code string) bool {
	switch status {
	case 408, 429, 500, 502, 503, 504:
		return true
	case 409:
		return code == idempotencyInProgress
	}
	return false
}

// backoffDelay is full-jitter exponential backoff: uniform in [0, min(8 s, 0.5 s * 2^attempt)).
func backoffDelay(attempt int, random func() float64) time.Duration {
	ceiling := float64(backoffBase) * math.Pow(2, float64(attempt))
	if ceiling > float64(backoffCap) {
		ceiling = float64(backoffCap)
	}
	return time.Duration(ceiling * random())
}

// retryAfterHeader reads a Retry-After value (delta-seconds or an HTTP date); it returns -1 when the value is absent,
// invalid or in the past.
func retryAfterHeader(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return -1
	}
	if secs, err := strconv.ParseFloat(value, 64); err == nil {
		if math.IsNaN(secs) || secs < 0 || secs > math.MaxInt64/float64(2*time.Second) {
			return -1
		}
		return time.Duration(secs * float64(time.Second))
	}
	if t, err := http.ParseTime(value); err == nil && !t.Before(now) {
		return t.Sub(now)
	}
	return -1
}

// parseRetryAfter is the wait a Retry-After value asks for, or -1 when there is none or it is longer than 60 s (the
// normal backoff applies then).
func parseRetryAfter(value string, now time.Time) time.Duration {
	if d := retryAfterHeader(value, now); d <= maxRetryAfter {
		return d
	}
	return -1
}

// doJSON sends the request and decodes a JSON answer into out (when non-nil). With envelope, the answer's `data`
// member is decoded (specs/31 section 1).
func (c *Client) doJSON(ctx context.Context, r *request, out any, envelope bool, opts []RequestOption) error {
	_, body, err := c.send(ctx, r, opts, false, false)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	if envelope {
		var env struct {
			Data json.RawMessage `json:"data"`
		}
		if err := decodeJSON(body, &env); err != nil {
			return err
		}
		body = env.Data
	}
	return decodeJSON(body, out)
}

// doStatusJSON sends the request and returns the success status with the raw JSON body.
func (c *Client) doStatusJSON(ctx context.Context, r *request, opts []RequestOption) (int, []byte, error) {
	resp, body, err := c.send(ctx, r, opts, false, false)
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, body, nil
}

// doRaw sends the request and returns the body bytes of the 2xx answer.
func (c *Client) doRaw(ctx context.Context, r *request, opts []RequestOption) ([]byte, error) {
	_, body, err := c.send(ctx, r, opts, false, false)
	if err != nil {
		return nil, err
	}
	return body, nil
}

// doRedirect sends the request without following redirects and returns the Location of the 3xx answer, so the
// API key never reaches the file host.
func (c *Client) doRedirect(ctx context.Context, r *request, opts []RequestOption) (string, error) {
	resp, _, err := c.send(ctx, r, opts, false, true)
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 300 || resp.StatusCode >= 400 {
		return "", &DecodeError{Message: fmt.Sprintf("expected a redirect, got HTTP %d", resp.StatusCode)}
	}
	loc := resp.Header.Get("Location")
	if loc == "" {
		return "", &DecodeError{Message: fmt.Sprintf("HTTP %d has no Location header", resp.StatusCode)}
	}
	return loc, nil
}

// DecodeError reports a 2xx answer the SDK could not read.
type DecodeError struct {
	Message string
	Body    []byte
	Err     error
}

func (e *DecodeError) Error() string {
	if e.Err != nil {
		return "callmodal: " + e.Message + ": " + e.Err.Error()
	}
	return "callmodal: " + e.Message
}

func (e *DecodeError) Unwrap() error { return e.Err }

func decodeJSON(body []byte, out any) error {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return &DecodeError{Message: "decoding the JSON answer", Body: body, Err: err}
	}
	return nil
}

// pathEscape percent-encodes one path segment; "+" is escaped too, so E.164 numbers survive every router.
func pathEscape(segment string) string {
	return strings.ReplaceAll(url.PathEscape(segment), "+", "%2B")
}

func defaultUserAgent() string {
	return fmt.Sprintf("callmodal-go/%s go/%s (%s; %s)", Version, strings.TrimPrefix(runtime.Version(), "go"), runtime.GOOS, runtime.GOARCH)
}

func sleepContext(d time.Duration, done <-chan struct{}) bool {
	if d <= 0 {
		select {
		case <-done:
			return false
		default:
			return true
		}
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-done:
		return false
	}
}

func randomFloat() float64 {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 1
	}
	return float64(binary.BigEndian.Uint64(b[:])>>11) / float64(1<<53)
}

// newUUIDv4 returns a random RFC 4122 version 4 UUID.
func newUUIDv4() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand never fails on supported platforms; fall back to the clock so a key is still unique.
		binary.BigEndian.PutUint64(b[:8], uint64(time.Now().UnixNano()))
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}
