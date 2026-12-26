package callmodal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// recorder captures every request a test server receives.
type recorder struct {
	mu       sync.Mutex
	requests []*http.Request
	bodies   [][]byte
}

func (r *recorder) add(req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests = append(r.requests, req)
	r.bodies = append(r.bodies, body)
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.requests)
}

// newTestClient returns a client for srv whose sleeps are recorded instead of slept.
func newTestClient(t *testing.T, srv *httptest.Server, opts ...Option) (*Client, *[]time.Duration) {
	t.Helper()
	var sleeps []time.Duration
	base := []Option{WithAPIKey("cm_test_key"), WithBaseURL(srv.URL), WithHTTPClient(srv.Client())}
	c := NewClient(append(base, opts...)...)
	c.sleep = func(d time.Duration, _ <-chan struct{}) bool {
		sleeps = append(sleeps, d)
		return true
	}
	c.random = func() float64 { return 0.5 }
	return c, &sleeps
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func TestHeaders(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.add(r)
		writeJSON(w, 200, `{"status":"success","call_id":"c1","message":"Call successfully queued."}`)
	}))
	defer srv.Close()
	c, _ := newTestClient(t, srv, WithOrgID("org_sub"), WithHeader("X-Extra", "1"))
	c.newUUID = func() string { return "uuid-1" }

	tests := []struct {
		name    string
		call    func() error
		method  string
		idemKey string
	}{
		{"post gets an idempotency key", func() error {
			_, err := c.Calls.Send(context.Background(), &SendCallRequest{PhoneNumber: "+14155550123", Task: String("Say hi.")}, nil)
			return err
		}, http.MethodPost, "uuid-1"},
		{"explicit key", func() error {
			_, err := c.Calls.Send(context.Background(), &SendCallRequest{PhoneNumber: "+14155550123"}, nil, WithIdempotencyKey("mine"))
			return err
		}, http.MethodPost, "mine"},
		{"get has none", func() error {
			_, err := c.Calls.Get(context.Background(), "c1")
			return err
		}, http.MethodGet, ""},
	}
	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.call(); err != nil {
				t.Fatal(err)
			}
			req := rec.requests[i]
			if req.Method != tc.method {
				t.Fatalf("method %s", req.Method)
			}
			if got := req.Header.Get("Authorization"); got != "Bearer cm_test_key" {
				t.Errorf("Authorization %q", got)
			}
			if got := req.Header.Get("X-CM-Org-Id"); got != "org_sub" {
				t.Errorf("X-CM-Org-Id %q", got)
			}
			if got := req.Header.Get("X-CM-Client"); got != "callmodal-go/"+Version {
				t.Errorf("X-CM-Client %q", got)
			}
			if got := req.Header.Get("User-Agent"); !strings.HasPrefix(got, "callmodal-go/"+Version+" go/") {
				t.Errorf("User-Agent %q", got)
			}
			if got := req.Header.Get("X-Extra"); got != "1" {
				t.Errorf("X-Extra %q", got)
			}
			if got := req.Header.Get("Idempotency-Key"); got != tc.idemKey {
				t.Errorf("Idempotency-Key %q, want %q", got, tc.idemKey)
			}
		})
	}
	var sent map[string]any
	if err := json.Unmarshal(rec.bodies[0], &sent); err != nil {
		t.Fatal(err)
	}
	if sent["phone_number"] != "+14155550123" || sent["task"] != "Say hi." || len(sent) != 2 {
		t.Fatalf("body %v", sent)
	}
}

func TestEnvAndDefaults(t *testing.T) {
	t.Setenv("CALLMODAL_API_KEY", "env_key")
	t.Setenv("CALLMODAL_BASE_URL", "https://api.test.invalid/")
	c := NewClient()
	if c.apiKey != "env_key" || c.BaseURL() != "https://api.test.invalid" {
		t.Fatalf("got %q %q", c.apiKey, c.BaseURL())
	}
	t.Setenv("CALLMODAL_BASE_URL", "")
	if got := NewClient().BaseURL(); got != DefaultBaseURL {
		t.Fatalf("default base URL %q", got)
	}
}

func TestRetries(t *testing.T) {
	tests := []struct {
		name       string
		statuses   []int
		bodies     []string
		retryAfter string
		maxRetries int
		wantCalls  int
		wantErr    error
		wantSleeps []time.Duration
	}{
		{"503 then success", []int{503, 200}, []string{`{}`, `{"status":"ok"}`}, "", 2, 2, nil, []time.Duration{250 * time.Millisecond}},
		{"retry-after seconds wins", []int{429, 200}, []string{`{"data":null,"errors":[{"error":"RATE_LIMITED","message":"slow"}]}`, `{"status":"ok"}`}, "3", 2, 2, nil, []time.Duration{3 * time.Second}},
		{"retry-after too long uses backoff", []int{429, 200}, []string{`{}`, `{"status":"ok"}`}, "120", 2, 2, nil, []time.Duration{250 * time.Millisecond}},
		{"idempotency in progress", []int{409, 200}, []string{`{"status":"error","message":"busy","errors":[{"error":"IDEMPOTENCY_IN_PROGRESS","message":"busy"}]}`, `{"status":"ok"}`}, "", 2, 2, nil, []time.Duration{250 * time.Millisecond}},
		{"plain conflict is final", []int{409}, []string{`{"status":"error","message":"no","errors":[{"error":"CONFLICT","message":"no"}]}`}, "", 2, 1, ErrConflict, nil},
		{"bad request is final", []int{400}, []string{`{"status":"error","message":"bad","errors":[{"error":"INVALID_INPUT","message":"bad","field":"phone_number"}]}`}, "", 2, 1, ErrBadRequest, nil},
		{"gives up after max retries", []int{500, 502, 504}, []string{`{}`, `{}`, `{}`}, "", 2, 3, ErrServer, []time.Duration{250 * time.Millisecond, 500 * time.Millisecond}},
		{"no retries", []int{503}, []string{`{}`}, "", 0, 1, ErrServer, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var n atomic.Int32
			keys := make(chan string, 4)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				i := int(n.Add(1)) - 1
				keys <- r.Header.Get("Idempotency-Key")
				if tc.retryAfter != "" {
					w.Header().Set("Retry-After", tc.retryAfter)
				}
				writeJSON(w, tc.statuses[i], tc.bodies[i])
			}))
			defer srv.Close()
			c, sleeps := newTestClient(t, srv, WithMaxRetries(tc.maxRetries))
			_, err := c.Calls.Stop(context.Background(), "call_1")
			if tc.wantErr == nil && err != nil {
				t.Fatalf("unexpected error %v", err)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("error %v, want %v", err, tc.wantErr)
			}
			if int(n.Load()) != tc.wantCalls {
				t.Fatalf("%d calls, want %d", n.Load(), tc.wantCalls)
			}
			if fmt.Sprint(*sleeps) != fmt.Sprint(tc.wantSleeps) {
				t.Fatalf("sleeps %v, want %v", *sleeps, tc.wantSleeps)
			}
			close(keys)
			first := <-keys
			for k := range keys {
				if k != first || k == "" {
					t.Fatalf("idempotency keys differ across retries: %q vs %q", first, k)
				}
			}
		})
	}
}

func TestErrorParsing(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		body      string
		header    string
		wantCode  string
		wantMsg   string
		wantField string
		wantReq   string
		sentinel  error
	}{
		{"legacy body", 404, `{"status":"error","message":"Call not found.","errors":[{"error":"CALL_NOT_FOUND","message":"Call not found."}],"request_id":"req_body"}`, "", CodeCallNotFound, "Call not found.", "", "req_body", ErrNotFound},
		{"envelope body", 400, `{"data":null,"errors":[{"error":"INVALID_INPUT","message":"limit must be <= 100","field":"limit"}],"request_id":"req_1"}`, "req_header", CodeInvalidInput, "limit must be <= 100", "limit", "req_header", ErrBadRequest},
		{"credits", 402, `{"data":null,"errors":[{"error":"INSUFFICIENT_CREDITS","message":"Top up."}]}`, "", CodeInsufficientCredits, "Top up.", "", "", ErrInsufficientCredits},
		{"not json", 403, `<html>denied</html>`, "", CodeUnknown, "HTTP 403", "", "", ErrPermissionDenied},
		{"auth", 401, `{"data":null,"errors":[{"error":"AUTH_FAILURE","message":"Invalid API key."}]}`, "", CodeAuthFailure, "Invalid API key.", "", "", ErrAuthentication},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.header != "" {
					w.Header().Set("X-Request-Id", tc.header)
				}
				writeJSON(w, tc.status, tc.body)
			}))
			defer srv.Close()
			c, _ := newTestClient(t, srv)
			_, err := c.Calls.Get(context.Background(), "missing")
			var apiErr *Error
			if !errors.As(err, &apiErr) {
				t.Fatalf("error %T %v", err, err)
			}
			if apiErr.StatusCode != tc.status || apiErr.Code != tc.wantCode || apiErr.Message != tc.wantMsg || apiErr.Field != tc.wantField || apiErr.RequestID != tc.wantReq {
				t.Fatalf("got %+v", apiErr)
			}
			if !errors.Is(err, tc.sentinel) {
				t.Fatalf("errors.Is(%v) false", tc.sentinel)
			}
			if !HasCode(err, tc.wantCode) {
				t.Fatalf("HasCode false")
			}
		})
	}
}

func TestConnectionErrorRetried(t *testing.T) {
	c := NewClient(WithAPIKey("k"), WithBaseURL("http://127.0.0.1:1"), WithMaxRetries(2))
	var sleeps int
	c.sleep = func(time.Duration, <-chan struct{}) bool { sleeps++; return true }
	_, err := c.Health.Get(context.Background())
	var connErr *ConnectionError
	if !errors.As(err, &connErr) {
		t.Fatalf("error %T %v", err, err)
	}
	if sleeps != 2 {
		t.Fatalf("sleeps %d", sleeps)
	}
}

func TestTimeout(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	c, _ := newTestClient(t, srv, WithTimeout(20*time.Millisecond), WithMaxRetries(1))
	_, err := c.Health.Get(context.Background())
	var timeoutErr *TimeoutError
	if !errors.As(err, &timeoutErr) {
		t.Fatalf("error %T %v", err, err)
	}
}

func TestContextCancelled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 503, `{}`)
	}))
	defer srv.Close()
	c, _ := newTestClient(t, srv)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Health.Get(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("error %v", err)
	}
}

func TestEnvelopeUnwrapAndPathEscape(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.add(r)
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/agents/"):
			writeJSON(w, 200, `{"data":{"agent_id":"ag 1","name":"Setter","description":"d","created_at":"t","updated_at":"t","env_pins":{}},"errors":null}`)
		default:
			writeJSON(w, 200, `{"status":"success","phone_number":"+14155550123"}`)
		}
	}))
	defer srv.Close()
	c, _ := newTestClient(t, srv)
	agent, err := c.Agents.Get(context.Background(), "ag 1")
	if err != nil {
		t.Fatal(err)
	}
	if agent.Name != "Setter" || agent.AgentID != "ag 1" {
		t.Fatalf("agent %+v", agent)
	}
	if _, err := c.Inbound.Update(context.Background(), "+14155550123", map[string]any{"prompt": "Hi", "voice": nil}); err != nil {
		t.Fatal(err)
	}
	if got := rec.requests[0].URL.EscapedPath(); got != "/v1/agents/ag%201" {
		t.Fatalf("path %q", got)
	}
	if got := rec.requests[1].URL.EscapedPath(); got != "/v1/inbound/%2B14155550123" {
		t.Fatalf("path %q", got)
	}
	if got := string(rec.bodies[1]); got != `{"prompt":"Hi","voice":null}` {
		t.Fatalf("body %s", got)
	}
}

func TestQueryEncoding(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.add(r)
		writeJSON(w, 200, `{"status":"success","calls":[],"count":0,"total_count":0,"next_cursor":null}`)
	}))
	defer srv.Close()
	c, _ := newTestClient(t, srv)
	_, err := c.Calls.List(context.Background(), &CallsListParams{Limit: Int64(50), Completed: Bool(true)})
	if err != nil {
		t.Fatal(err)
	}
	q := rec.requests[0].URL.Query()
	if q.Get("limit") != "50" || q.Get("completed") != "true" || len(q) != 2 {
		t.Fatalf("query %v", q)
	}
}

func TestParamsEncoding(t *testing.T) {
	type params struct {
		A *string        `query:"a"`
		B []string       `query:"b"`
		C map[string]any `query:"c"`
		D *int64         `query:"d"`
		E *float64       `query:"e"`
		H *string        `header:"X-H"`
		F time.Time      `query:"f"`
		N *string        `query:"n"`
	}
	q, h, err := encodeParams(&params{
		A: String("x"), B: []string{"1", "2"}, C: map[string]any{"k": 1}, D: Int64(7), E: Float64(1.5),
		H: String("hv"), F: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "a=x&b=1&b=2&c=%7B%22k%22%3A1%7D&d=7&e=1.5&f=2026-01-02T03%3A04%3A05Z"
	if got := q.Encode(); got != want {
		t.Fatalf("query %s", got)
	}
	if h.Get("X-H") != "hv" {
		t.Fatalf("header %v", h)
	}
	if q, _, err := encodeParams(nil); err != nil || len(q) != 0 {
		t.Fatalf("nil params: %v %v", q, err)
	}
	if _, _, err := encodeParams(42); err == nil {
		t.Fatal("want error for a non-struct")
	}
}

func TestHeaderParamAndBearerOverride(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.add(r)
		writeJSON(w, 200, `{"status":"success","call_id":"c","message":"ok"}`)
	}))
	defer srv.Close()
	c, _ := newTestClient(t, srv)
	_, err := c.Calls.Send(context.Background(), &SendCallRequest{PhoneNumber: "+14155550123"}, &CallsSendParams{EncryptedKey: String("ek_1")},
		WithBearerToken("session_tok"), WithOrigin("https://shop.test"), WithRequestHeader("X-Trace", "t1"))
	if err != nil {
		t.Fatal(err)
	}
	h := rec.requests[0].Header
	if h.Get("encrypted_key") != "ek_1" || h.Get("Authorization") != "Bearer session_tok" || h.Get("Origin") != "https://shop.test" || h.Get("X-Trace") != "t1" {
		t.Fatalf("headers %v", h)
	}
}

func TestPager(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.add(r)
		agent := func(id string) string {
			return fmt.Sprintf(`{"agent_id":%q,"name":"n","description":"d","created_at":"t","updated_at":"t","env_pins":{}}`, id)
		}
		if r.URL.Query().Get("cursor") == "" {
			writeJSON(w, 200, `{"data":[`+agent("a1")+`,`+agent("a2")+`],"errors":null,"pagination":{"next_cursor":"CUR","has_more":true}}`)
			return
		}
		writeJSON(w, 200, `{"data":[`+agent("a3")+`],"errors":null,"pagination":{"next_cursor":null,"has_more":false}}`)
	}))
	defer srv.Close()
	c, _ := newTestClient(t, srv)
	var ids []string
	for agent, err := range c.Agents.List(context.Background(), &AgentsListParams{Limit: Int64(2), Search: String("set")}).All() {
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, agent.AgentID)
	}
	if strings.Join(ids, ",") != "a1,a2,a3" {
		t.Fatalf("ids %v", ids)
	}
	if rec.count() != 2 {
		t.Fatalf("requests %d", rec.count())
	}
	second := rec.requests[1].URL.Query()
	if second.Get("cursor") != "CUR" || second.Get("limit") != "2" || second.Get("search") != "set" {
		t.Fatalf("second query %v", second)
	}
	if rec.requests[0].URL.Query().Has("cursor") {
		t.Fatal("first page sent a cursor")
	}
}

func TestPagerError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 403, `{"data":null,"errors":[{"error":"FORBIDDEN","message":"no"}]}`)
	}))
	defer srv.Close()
	c, _ := newTestClient(t, srv)
	items, err := c.Agents.List(context.Background(), nil).Collect()
	if len(items) != 0 || !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("items %v err %v", items, err)
	}
}

func TestCallsListAll(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.add(r)
		switch r.URL.Query().Get("cursor") {
		case "":
			writeJSON(w, 200, `{"status":"success","count":1,"total_count":2,"next_cursor":"n1","calls":[{"call_id":"c1"}]}`)
		case "n1":
			writeJSON(w, 200, `{"status":"success","count":1,"next_cursor":"n2","calls":[{"call_id":"c2"}]}`)
		default:
			writeJSON(w, 200, `{"status":"success","count":0,"next_cursor":null,"calls":[]}`)
		}
	}))
	defer srv.Close()
	c, _ := newTestClient(t, srv)
	calls, err := c.Calls.ListAll(context.Background(), &CallsListParams{Limit: Int64(1)}).Collect()
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[0].CallID != "c1" || calls[1].CallID != "c2" {
		t.Fatalf("calls %+v", calls)
	}
	if rec.count() != 3 || rec.requests[2].URL.Query().Get("limit") != "1" {
		t.Fatalf("requests %d", rec.count())
	}
}

func TestRedirectBinaryTextAndMultiStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/billing/invoices/in_1/pdf":
			http.Redirect(w, r, "https://files.test.invalid/in_1.pdf?sig=abc", http.StatusFound)
		case "/v1/speak":
			if r.Header.Get("Accept") != "*/*" {
				w.WriteHeader(406)
				return
			}
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write([]byte{0xff, 0xfb, 0x00})
		case "/v1/calls/export":
			w.Header().Set("Content-Type", "text/csv")
			_, _ = io.WriteString(w, "call_id\nc1\n")
		case "/v1/calls/c1/transcript":
			if r.URL.Query().Get("format") != "srt" {
				w.WriteHeader(400)
				return
			}
			_, _ = io.WriteString(w, "1\n00:00:00,000 --> 00:00:01,000\nHello\n")
		case "/v1/calls/c1/recording":
			http.Redirect(w, r, "https://files.test.invalid/c1.wav", http.StatusFound)
		case "/numbers/purchase":
			writeJSON(w, 202, `{"status":"pending","order_id":"o1","message":"Order pending."}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	c, _ := newTestClient(t, srv)
	ctx := context.Background()

	loc, err := c.Billing.InvoicePDF(ctx, "in_1")
	if err != nil || loc != "https://files.test.invalid/in_1.pdf?sig=abc" {
		t.Fatalf("location %q %v", loc, err)
	}
	audio, err := c.Voices.Speak(ctx, &SpeakRequest{})
	if err != nil || len(audio) != 3 {
		t.Fatalf("audio %v %v", audio, err)
	}
	csv, err := c.Calls.Export(ctx, nil)
	if err != nil || csv != "call_id\nc1\n" {
		t.Fatalf("csv %q %v", csv, err)
	}
	srt, err := c.Calls.TranscriptText(ctx, "c1", TranscriptFormatSRT)
	if err != nil || !strings.Contains(srt, "Hello") {
		t.Fatalf("srt %q %v", srt, err)
	}
	rec, err := c.Calls.RecordingURL(ctx, "c1", "")
	if err != nil || rec != "https://files.test.invalid/c1.wav" {
		t.Fatalf("recording %q %v", rec, err)
	}
	res, err := c.Numbers.Purchase(ctx, &NumberPurchaseRequest{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != 202 || res.NumberOrderPendingResponse == nil || res.NumberPurchasedResponse != nil {
		t.Fatalf("result %+v", res)
	}
}

func TestMultipartUpload(t *testing.T) {
	type part struct{ name, filename, contentType, body string }
	var parts []part
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil {
			t.Error(err)
		}
		mr := multipart.NewReader(r.Body, params["boundary"])
		for {
			p, err := mr.NextPart()
			if err != nil {
				break
			}
			b, _ := io.ReadAll(p)
			parts = append(parts, part{p.FormName(), p.FileName(), p.Header.Get("Content-Type"), string(b)})
		}
		writeJSON(w, 201, `{"data":{"kb_id":"KB-1","documents":[]},"errors":null}`)
	}))
	defer srv.Close()
	c, _ := newTestClient(t, srv)
	_, err := c.Knowledge.Upload(context.Background(), &KnowledgeUploadRequest{
		File: []File{FileFromString("menu.md", "# Menu"), {Reader: strings.NewReader("plain")}},
		Name: String("Menu"),
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []part{
		{"file", "menu.md", "text/markdown", "# Menu"},
		{"file", "document.txt", "text/plain", "plain"},
		{"name", "", "", "Menu"},
	}
	if len(parts) != len(want) {
		t.Fatalf("parts %+v", parts)
	}
	for i := range want {
		got := parts[i]
		if got.name != want[i].name || got.filename != want[i].filename || got.body != want[i].body ||
			(want[i].contentType != "" && got.contentType != want[i].contentType) {
			t.Fatalf("part %d: %+v, want %+v", i, got, want[i])
		}
	}
}

func TestControlBodiesCarryType(t *testing.T) {
	tests := []struct {
		body CallsControlBody
		want string
	}{
		{CallControlSay{Text: "Hi"}, `{"text":"Hi","type":"say"}`},
		{CallControlInjectContext{Text: "VIP"}, `{"text":"VIP","type":"inject_context"}`},
		{CallControlTransfer{PhoneNumber: "+14155550100"}, `{"phone_number":"+14155550100","type":"transfer"}`},
		{CallControlTakeover{PhoneNumber: "+14155550100"}, `{"phone_number":"+14155550100","type":"takeover"}`},
	}
	for _, tc := range tests {
		b, err := json.Marshal(tc.body)
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != tc.want {
			t.Fatalf("got %s, want %s", b, tc.want)
		}
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		in   string
		want time.Duration
	}{
		{"", -1},
		{"2", 2 * time.Second},
		{"0.5", 500 * time.Millisecond},
		{"61", -1},
		{"-1", -1},
		{"soon", -1},
		{"NaN", -1},
		{"1e300", -1},
		{now.Add(10 * time.Second).Format(http.TimeFormat), 10 * time.Second},
		{now.Add(-10 * time.Second).Format(http.TimeFormat), -1},
	}
	for _, tc := range tests {
		if got := parseRetryAfter(tc.in, now); got != tc.want {
			t.Errorf("parseRetryAfter(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestErrorKeepsLongRetryAfter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "3600")
		writeJSON(w, 429, `{"data":null,"errors":[{"error":"DAILY_CAP_REACHED","message":"Daily cap."}]}`)
	}))
	defer srv.Close()
	c, sleeps := newTestClient(t, srv, WithMaxRetries(1))
	_, err := c.Health.Get(context.Background())
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.RetryAfter != time.Hour {
		t.Fatalf("error %+v", err)
	}
	if len(*sleeps) != 1 || (*sleeps)[0] != 250*time.Millisecond {
		t.Fatalf("sleeps %v, want one normal backoff", *sleeps)
	}
}

func TestBackoff(t *testing.T) {
	one := func() float64 { return 1 }
	tests := []struct {
		attempt int
		want    time.Duration
	}{{0, 500 * time.Millisecond}, {1, time.Second}, {3, 4 * time.Second}, {4, 8 * time.Second}, {10, 8 * time.Second}}
	for _, tc := range tests {
		if got := backoffDelay(tc.attempt, one); got != tc.want {
			t.Errorf("attempt %d: %v, want %v", tc.attempt, got, tc.want)
		}
	}
}

func TestUUID(t *testing.T) {
	id := newUUIDv4()
	if len(id) != 36 || id[14] != '4' || !strings.ContainsRune("89ab", rune(id[19])) {
		t.Fatalf("uuid %s", id)
	}
	if newUUIDv4() == id {
		t.Fatal("uuids repeat")
	}
}
