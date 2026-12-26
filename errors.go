package callmodal

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// ErrorCode is a machine-readable code of the API error catalog (for example CodeNotFound, CodeRateLimited).
type ErrorCode = string

// CodeUnknown is used when an error body carries no code (for example a proxy's HTML error page).
const CodeUnknown ErrorCode = "UNKNOWN_ERROR"

// Sentinel errors classify an *Error by HTTP status; test them with errors.Is:
//
//	if errors.Is(err, callmodal.ErrNotFound) { ... }
var (
	ErrBadRequest          = errors.New("callmodal: bad request")           // 400
	ErrAuthentication      = errors.New("callmodal: authentication failed") // 401
	ErrInsufficientCredits = errors.New("callmodal: insufficient credits")  // 402
	ErrPermissionDenied    = errors.New("callmodal: permission denied")     // 403
	ErrNotFound            = errors.New("callmodal: not found")             // 404
	ErrConflict            = errors.New("callmodal: conflict")              // 409
	ErrUnprocessable       = errors.New("callmodal: unprocessable request") // 422 (IDEMPOTENCY_KEY_REUSED)
	ErrRateLimited         = errors.New("callmodal: rate limited")          // 429
	ErrServer              = errors.New("callmodal: server error")          // >= 500
)

// ErrorDetail is one item of the `errors` array of an error body.
type ErrorDetail struct {
	Code    ErrorCode      `json:"error"`
	Message string         `json:"message"`
	Field   string         `json:"field,omitempty"`
	Details map[string]any `json:"details,omitempty"`
}

// Error is a non-2xx answer of the API. Both error bodies of specs/31 section 1 are parsed: the envelope body
// {"data": null, "errors": [...]} and the legacy body {"status": "error", "message": ..., "errors": [...]}.
type Error struct {
	// StatusCode is the HTTP status.
	StatusCode int
	// Code is the first error item's code (an ErrorCode constant), or CodeUnknown.
	Code ErrorCode
	// Message is the human-readable message.
	Message string
	// Field is the dotted path of the invalid input, when the error is about one field.
	Field string
	// RequestID is the X-Request-Id of the answer; quote it to support.
	RequestID string
	// Errors lists every error item of the body.
	Errors []ErrorDetail
	// RetryAfter is the Retry-After header as a duration, or zero. Waits over 60 s are reported here but not slept by
	// the automatic retries, which use their normal backoff instead.
	RetryAfter time.Duration
	// Body is the raw answer body.
	Body []byte
	// Header is the answer's headers.
	Header http.Header
}

func (e *Error) Error() string {
	msg := fmt.Sprintf("callmodal: %s (HTTP %d): %s", e.Code, e.StatusCode, e.Message)
	if e.Field != "" {
		msg += " [field " + e.Field + "]"
	}
	if e.RequestID != "" {
		msg += " (request id " + e.RequestID + ")"
	}
	return msg
}

// Is matches the sentinel error of the status class, so errors.Is(err, ErrNotFound) works on *Error.
func (e *Error) Is(target error) bool {
	switch target {
	case ErrBadRequest:
		return e.StatusCode == http.StatusBadRequest
	case ErrAuthentication:
		return e.StatusCode == http.StatusUnauthorized
	case ErrInsufficientCredits:
		return e.StatusCode == http.StatusPaymentRequired
	case ErrPermissionDenied:
		return e.StatusCode == http.StatusForbidden
	case ErrNotFound:
		return e.StatusCode == http.StatusNotFound
	case ErrConflict:
		return e.StatusCode == http.StatusConflict
	case ErrUnprocessable:
		return e.StatusCode == http.StatusUnprocessableEntity
	case ErrRateLimited:
		return e.StatusCode == http.StatusTooManyRequests
	case ErrServer:
		return e.StatusCode >= 500
	}
	return false
}

// HasCode reports whether err is an *Error whose Code is code.
func HasCode(err error, code ErrorCode) bool {
	var apiErr *Error
	return errors.As(err, &apiErr) && apiErr.Code == code
}

// ConnectionError reports that the API could not be reached or the connection dropped (retried automatically).
type ConnectionError struct {
	Err error
}

func (e *ConnectionError) Error() string { return "callmodal: connection error: " + e.Err.Error() }
func (e *ConnectionError) Unwrap() error { return e.Err }

// TimeoutError reports that an attempt exceeded the per-attempt timeout (retried automatically).
type TimeoutError struct {
	Timeout time.Duration
	Err     error
}

func (e *TimeoutError) Error() string {
	return fmt.Sprintf("callmodal: request timed out after %s", e.Timeout)
}
func (e *TimeoutError) Unwrap() error { return e.Err }

func newAPIError(resp *http.Response, body []byte) *Error {
	e := &Error{
		StatusCode: resp.StatusCode,
		Code:       CodeUnknown,
		Message:    fmt.Sprintf("HTTP %d", resp.StatusCode),
		Body:       body,
		Header:     resp.Header,
		RequestID:  resp.Header.Get("X-Request-Id"),
	}
	if d := retryAfterHeader(resp.Header.Get("Retry-After"), time.Now()); d >= 0 {
		e.RetryAfter = d
	}
	var parsed struct {
		Message   *string       `json:"message"`
		Errors    []ErrorDetail `json:"errors"`
		RequestID *string       `json:"request_id"`
	}
	if json.Unmarshal(body, &parsed) != nil {
		return e
	}
	e.Errors = parsed.Errors
	if parsed.Message != nil && *parsed.Message != "" {
		e.Message = *parsed.Message
	}
	if len(parsed.Errors) > 0 {
		first := parsed.Errors[0]
		if first.Code != "" {
			e.Code = first.Code
		}
		if first.Message != "" {
			e.Message = first.Message
		}
		e.Field = first.Field
	}
	if e.RequestID == "" && parsed.RequestID != nil {
		e.RequestID = *parsed.RequestID
	}
	return e
}
