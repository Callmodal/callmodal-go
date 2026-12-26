// Package webhook verifies CallModal webhook signatures (specs/19 section 8) exactly as the server signs them.
//
// X-CM-Signature is "t=<unix seconds>,v1=<hex HMAC-SHA256(secret, "<t>." + raw body)>[,v1=...]", with one v1 per
// active secret while a secret rotates; any match is accepted when t is within the tolerance of now (default
// 5 minutes). Without it, the compat X-Webhook-Signature (hex HMAC-SHA256 of the raw body, no timestamp) is checked.
// Always verify the raw request bytes before parsing them:
//
//	func handler(w http.ResponseWriter, r *http.Request) {
//		body, _ := io.ReadAll(r.Body)
//		event, err := webhook.ConstructEvent(body, r.Header, os.Getenv("CALLMODAL_WEBHOOK_SECRET"))
//		if err != nil {
//			http.Error(w, "bad signature", http.StatusBadRequest)
//			return
//		}
//		...
//	}
package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	callmodal "callmodal.com/sdk/go"
)

// Header names of the signature scheme.
const (
	SignatureHeader       = "X-CM-Signature"
	CompatSignatureHeader = "X-Webhook-Signature"
	EventIDHeader         = "X-CM-Event-Id"
	EventTypeHeader       = "X-CM-Event-Type"
	TimestampHeader       = "X-CM-Timestamp"
)

// DefaultTolerance is the accepted clock skew between the signature timestamp and now.
const DefaultTolerance = 300 * time.Second

// ErrVerification is matched (errors.Is) by every verification failure.
var ErrVerification = errors.New("webhook verification failed")

// VerificationError says why a webhook was rejected.
type VerificationError struct {
	Reason string
	Err    error
}

func (e *VerificationError) Error() string { return "callmodal webhook: " + e.Reason }

// Is makes errors.Is(err, ErrVerification) true.
func (e *VerificationError) Is(target error) bool { return target == ErrVerification }

func (e *VerificationError) Unwrap() error { return e.Err }

const (
	reasonMalformed = "malformed " + SignatureHeader + " header"
	reasonNoMatch   = "no webhook signature matches the payload"
	reasonTolerance = "webhook timestamp is outside the tolerance window"
)

type config struct {
	tolerance time.Duration
	now       func() time.Time
}

// Option changes how Verify checks a signature.
type Option func(*config)

// WithTolerance sets the accepted clock skew (default DefaultTolerance).
func WithTolerance(d time.Duration) Option {
	return func(c *config) { c.tolerance = d }
}

// WithNow sets the clock used for the tolerance check (default time.Now).
func WithNow(now func() time.Time) Option {
	return func(c *config) { c.now = now }
}

var integer = regexp.MustCompile(`^-?[0-9]+$`)

func hexHMAC(secret string, message []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(message)
	return hex.EncodeToString(mac.Sum(nil))
}

func parseSignature(value string) (int64, []string, error) {
	var (
		timestamp int64
		haveTime  bool
		sigs      []string
	)
	for _, part := range strings.Split(value, ",") {
		key, item, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		item = strings.TrimSpace(item)
		switch key {
		case "t":
			if !integer.MatchString(item) {
				return 0, nil, &VerificationError{Reason: reasonMalformed}
			}
			t, err := strconv.ParseInt(item, 10, 64)
			if err != nil {
				return 0, nil, &VerificationError{Reason: reasonMalformed, Err: err}
			}
			timestamp, haveTime = t, true
		case "v1":
			if item != "" {
				sigs = append(sigs, item)
			}
		}
	}
	if !haveTime || len(sigs) == 0 {
		return 0, nil, &VerificationError{Reason: reasonMalformed}
	}
	return timestamp, sigs, nil
}

// Verify checks the signature of a webhook and returns its parsed JSON object. payload must be the raw request
// body, byte for byte.
func Verify(payload []byte, header http.Header, secret string, opts ...Option) (map[string]any, error) {
	cfg := config{tolerance: DefaultTolerance, now: time.Now}
	for _, opt := range opts {
		opt(&cfg)
	}
	if signed := header.Get(SignatureHeader); signed != "" {
		timestamp, sigs, err := parseSignature(signed)
		if err != nil {
			return nil, err
		}
		now := float64(cfg.now().UnixNano()) / 1e9
		if math.Abs(now-float64(timestamp)) > cfg.tolerance.Seconds() {
			return nil, &VerificationError{Reason: reasonTolerance}
		}
		message := append([]byte(strconv.FormatInt(timestamp, 10)+"."), payload...)
		expected := []byte(hexHMAC(secret, message))
		matched := false
		for _, sig := range sigs {
			if hmac.Equal(expected, []byte(sig)) {
				matched = true
			}
		}
		if !matched {
			return nil, &VerificationError{Reason: reasonNoMatch}
		}
	} else if compat := header.Get(CompatSignatureHeader); compat != "" {
		if !hmac.Equal([]byte(hexHMAC(secret, payload)), []byte(strings.TrimSpace(compat))) {
			return nil, &VerificationError{Reason: reasonNoMatch}
		}
	} else {
		return nil, &VerificationError{Reason: fmt.Sprintf("missing %s and %s headers", SignatureHeader, CompatSignatureHeader)}
	}
	var body any
	if err := json.Unmarshal(payload, &body); err != nil {
		return nil, &VerificationError{Reason: "webhook payload is not valid JSON", Err: err}
	}
	object, ok := body.(map[string]any)
	if !ok {
		return nil, &VerificationError{Reason: "webhook payload is not a JSON object"}
	}
	return object, nil
}

// Kind names the shape of a verified webhook body.
type Kind string

// Webhook shapes, chosen by the keys of the body (specs/26 Decision P18-T02a item 6).
const (
	KindEnvelope    Kind = "envelope"     // id + type + data: EnvelopeEventWebhook
	KindBatchStatus Kind = "batch_status" // batch_id + phase: BatchStatusWebhook
	KindLive        Kind = "live"         // category + seq: LiveEventWebhook
	KindCall        Kind = "call"         // anything else: the Call Object
)

// Event is a verified webhook. Exactly one of Envelope, BatchStatus, Live and Call is set, as Kind says.
type Event struct {
	Kind        Kind
	Envelope    *callmodal.EnvelopeEventWebhook
	BatchStatus *callmodal.BatchStatusWebhook
	Live        *callmodal.LiveEventWebhook
	Call        *callmodal.CallObject
	// Raw is the parsed JSON object.
	Raw map[string]any
}

func hasKeys(body map[string]any, keys ...string) bool {
	for _, k := range keys {
		if _, ok := body[k]; !ok {
			return false
		}
	}
	return true
}

// Classify tells the webhook shape from the keys of a body Verify returned.
func Classify(body map[string]any) Kind {
	switch {
	case hasKeys(body, "id", "type", "data"):
		return KindEnvelope
	case hasKeys(body, "batch_id", "phase"):
		return KindBatchStatus
	case hasKeys(body, "category", "seq"):
		return KindLive
	default:
		return KindCall
	}
}

// ConstructEvent verifies the webhook, then decodes it into the typed model its keys identify.
func ConstructEvent(payload []byte, header http.Header, secret string, opts ...Option) (*Event, error) {
	body, err := Verify(payload, header, secret, opts...)
	if err != nil {
		return nil, err
	}
	event := &Event{Kind: Classify(body), Raw: body}
	var target any
	switch event.Kind {
	case KindEnvelope:
		event.Envelope = new(callmodal.EnvelopeEventWebhook)
		target = event.Envelope
	case KindBatchStatus:
		event.BatchStatus = new(callmodal.BatchStatusWebhook)
		target = event.BatchStatus
	case KindLive:
		event.Live = new(callmodal.LiveEventWebhook)
		target = event.Live
	default:
		event.Call = new(callmodal.CallObject)
		target = event.Call
	}
	if err := json.Unmarshal(payload, target); err != nil {
		return nil, &VerificationError{Reason: "webhook payload does not match its " + string(event.Kind) + " model", Err: err}
	}
	return event, nil
}

// Sign returns the signature headers the server sends for body at timestamp, one v1 per secret (current first) and
// the compat header from the first secret. Use it to test your handler.
func Sign(secrets []string, body []byte, timestamp time.Time) http.Header {
	h := make(http.Header)
	if len(secrets) == 0 {
		return h
	}
	t := strconv.FormatInt(timestamp.Unix(), 10)
	message := append([]byte(t+"."), body...)
	parts := []string{"t=" + t}
	for _, secret := range secrets {
		parts = append(parts, "v1="+hexHMAC(secret, message))
	}
	h.Set(SignatureHeader, strings.Join(parts, ","))
	h.Set(CompatSignatureHeader, hexHMAC(secrets[0], body))
	h.Set(TimestampHeader, t)
	return h
}
