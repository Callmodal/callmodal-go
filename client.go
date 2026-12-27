// Package callmodal is the Go client for the CallModal API (https://api.callmodal.com).
//
// Create a client once and share it; it is safe for concurrent use:
//
//	client := callmodal.NewClient() // reads CALLMODAL_API_KEY and CALLMODAL_BASE_URL
//	call, err := client.Calls.Send(ctx, &callmodal.SendCallRequest{
//		PhoneNumber: "+14155550123",
//		Task:        callmodal.String("Confirm tomorrow's appointment."),
//	}, nil)
//
// Every method takes a context.Context first and a variadic list of RequestOption last. Resources live on the
// client as services (client.Calls, client.Pathways, client.Webhooks, ...); each method maps to exactly one
// operationId of the API document (see the method's doc comment). Requests are retried with exponential
// backoff on connection errors, timeouts and HTTP 408, 409 IDEMPOTENCY_IN_PROGRESS, 429, 500, 502, 503 and 504,
// honouring Retry-After; every POST carries an Idempotency-Key so retries are safe.
package callmodal

import (
	"net/http"
	"os"
	"strings"
	"time"
)

// Version is the SDK version, sent in the User-Agent and X-CM-Client headers.
const Version = "0.1.0"

// DefaultBaseURL is the production API.
const DefaultBaseURL = "https://api.callmodal.com"

const (
	defaultTimeout    = 30 * time.Second
	defaultMaxRetries = 2
	envAPIKey         = "CALLMODAL_API_KEY"
	envBaseURL        = "CALLMODAL_BASE_URL"
)

// Client is the CallModal API client. Use NewClient to create one.
type Client struct {
	services

	apiKey     string
	baseURL    string
	orgID      string
	httpClient *http.Client
	timeout    time.Duration
	maxRetries int
	headers    http.Header

	// seams for tests
	sleep     func(d time.Duration, done <-chan struct{}) bool
	random    func() float64
	newUUID   func() string
	now       func() time.Time
	userAgent string
}

// Option configures a Client.
type Option func(*Client)

// WithAPIKey sets the API key sent as "Authorization: Bearer <key>". The default is $CALLMODAL_API_KEY.
func WithAPIKey(key string) Option {
	return func(c *Client) { c.apiKey = key }
}

// WithBaseURL sets the API base URL. The default is $CALLMODAL_BASE_URL, else DefaultBaseURL.
func WithBaseURL(baseURL string) Option {
	return func(c *Client) { c.baseURL = strings.TrimRight(baseURL, "/") }
}

// WithOrgID acts on a sub-account: the id is sent as X-CM-Org-Id on every request.
func WithOrgID(orgID string) Option {
	return func(c *Client) { c.orgID = orgID }
}

// WithHTTPClient sets the http.Client used for every request (default: a new http.Client).
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) {
		if hc != nil {
			c.httpClient = hc
		}
	}
}

// WithTimeout sets the per-attempt timeout (default 30 s). Zero or less disables it; the context still applies.
func WithTimeout(d time.Duration) Option {
	return func(c *Client) { c.timeout = d }
}

// WithMaxRetries sets how many times a retryable failure is retried (default 2; 0 disables retries).
func WithMaxRetries(n int) Option {
	return func(c *Client) {
		if n >= 0 {
			c.maxRetries = n
		}
	}
}

// WithHeader adds a header sent on every request. Per-request headers (WithRequestHeader) win over it.
func WithHeader(name, value string) Option {
	return func(c *Client) { c.headers.Set(name, value) }
}

// NewClient builds a client. Without options it reads the API key from $CALLMODAL_API_KEY and the base URL from
// $CALLMODAL_BASE_URL (default DefaultBaseURL).
func NewClient(opts ...Option) *Client {
	c := &Client{
		apiKey:     os.Getenv(envAPIKey),
		baseURL:    DefaultBaseURL,
		httpClient: &http.Client{},
		timeout:    defaultTimeout,
		maxRetries: defaultMaxRetries,
		headers:    make(http.Header),
		sleep:      sleepContext,
		random:     randomFloat,
		newUUID:    newUUIDv4,
		now:        time.Now,
		userAgent:  defaultUserAgent(),
	}
	if env := strings.TrimSpace(os.Getenv(envBaseURL)); env != "" {
		c.baseURL = strings.TrimRight(env, "/")
	}
	for _, opt := range opts {
		opt(c)
	}
	c.initServices()
	return c
}

// BaseURL returns the base URL the client sends requests to.
func (c *Client) BaseURL() string { return c.baseURL }

// String returns a pointer to v, for optional string fields.
func String(v string) *string { return &v }

// Int64 returns a pointer to v, for optional integer fields.
func Int64(v int64) *int64 { return &v }

// Float64 returns a pointer to v, for optional number fields.
func Float64(v float64) *float64 { return &v }

// Bool returns a pointer to v, for optional boolean fields.
func Bool(v bool) *bool { return &v }

// Ptr returns a pointer to v, for optional fields of any other type (enums, nested structs).
func Ptr[T any](v T) *T { return &v }
