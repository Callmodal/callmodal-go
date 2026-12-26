package webhook

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type vector struct {
	Name              string   `json:"name"`
	Secrets           []string `json:"secrets"`
	Timestamp         int64    `json:"timestamp"`
	Body              string   `json:"body"`
	XCMSignature      string   `json:"x_cm_signature"`
	XWebhookSignature string   `json:"x_webhook_signature"`
}

// builtin is the specs/19 section 11 vector, so the package tests stand alone outside the repository.
var builtin = vector{
	Name:              "single_secret_builtin",
	Secrets:           []string{"whsec_test"},
	Timestamp:         1700000000,
	Body:              `{"a":1}`,
	XCMSignature:      "t=1700000000,v1=38877139021993b830af32feea6e18a8da83eb2f6e49ee50bd9e4cf4ca4d3789",
	XWebhookSignature: "51426af50a41dd7ff2cd3f116594734766d4018d15d6fb07169aee5d2959adf5",
}

// vectors returns the shared vectors of openapi/fixtures (the server signer asserts the same file) plus builtin.
func vectors(t *testing.T) []vector {
	t.Helper()
	out := []vector{builtin}
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "openapi", "fixtures", "webhook_signature_vectors.json"))
	if os.IsNotExist(err) {
		return out
	}
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Vectors []vector `json:"vectors"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Vectors) == 0 {
		t.Fatal("no shared vectors")
	}
	return append(out, file.Vectors...)
}

func at(ts int64) Option {
	return WithNow(func() time.Time { return time.Unix(ts, 0) })
}

func TestSharedVectors(t *testing.T) {
	for _, v := range vectors(t) {
		t.Run(v.Name, func(t *testing.T) {
			signed := Sign(v.Secrets, []byte(v.Body), time.Unix(v.Timestamp, 0))
			if got := signed.Get(SignatureHeader); got != v.XCMSignature {
				t.Fatalf("Sign X-CM-Signature %s, want %s", got, v.XCMSignature)
			}
			if got := signed.Get(CompatSignatureHeader); got != v.XWebhookSignature {
				t.Fatalf("Sign X-Webhook-Signature %s, want %s", got, v.XWebhookSignature)
			}
			for _, secret := range v.Secrets {
				h := http.Header{}
				h.Set(SignatureHeader, v.XCMSignature)
				if _, err := Verify([]byte(v.Body), h, secret, at(v.Timestamp+10)); err != nil {
					t.Fatalf("secret %s: %v", secret, err)
				}
			}
			h := http.Header{}
			h.Set(CompatSignatureHeader, v.XWebhookSignature)
			if _, err := Verify([]byte(v.Body), h, v.Secrets[0]); err != nil {
				t.Fatalf("compat: %v", err)
			}
		})
	}
}

func TestVerifyFailures(t *testing.T) {
	v := builtin
	tests := []struct {
		name   string
		header map[string]string
		body   string
		secret string
		now    int64
		reason string
	}{
		{"wrong secret", map[string]string{SignatureHeader: v.XCMSignature}, v.Body, "whsec_other", v.Timestamp, reasonNoMatch},
		{"tampered body", map[string]string{SignatureHeader: v.XCMSignature}, `{"a":2}`, "whsec_test", v.Timestamp, reasonNoMatch},
		{"too old", map[string]string{SignatureHeader: v.XCMSignature}, v.Body, "whsec_test", v.Timestamp + 301, reasonTolerance},
		{"from the future", map[string]string{SignatureHeader: v.XCMSignature}, v.Body, "whsec_test", v.Timestamp - 301, reasonTolerance},
		{"no timestamp", map[string]string{SignatureHeader: "v1=abc"}, v.Body, "whsec_test", v.Timestamp, reasonMalformed},
		{"bad timestamp", map[string]string{SignatureHeader: "t=12a,v1=abc"}, v.Body, "whsec_test", v.Timestamp, reasonMalformed},
		{"no v1", map[string]string{SignatureHeader: "t=1700000000,v0=abc"}, v.Body, "whsec_test", v.Timestamp, reasonMalformed},
		{"compat mismatch", map[string]string{CompatSignatureHeader: "00"}, v.Body, "whsec_test", v.Timestamp, reasonNoMatch},
		{"no headers", map[string]string{}, v.Body, "whsec_test", v.Timestamp, "missing X-CM-Signature and X-Webhook-Signature headers"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := http.Header{}
			for k, val := range tc.header {
				h.Set(k, val)
			}
			_, err := Verify([]byte(tc.body), h, tc.secret, at(tc.now))
			var vErr *VerificationError
			if !errors.As(err, &vErr) || vErr.Reason != tc.reason || !errors.Is(err, ErrVerification) {
				t.Fatalf("error %v, want reason %q", err, tc.reason)
			}
		})
	}
}

func TestVerifyBodyChecks(t *testing.T) {
	now := time.Unix(1700000000, 0)
	for _, body := range []string{`not json`, `[1,2]`} {
		h := Sign([]string{"s"}, []byte(body), now)
		if _, err := Verify([]byte(body), h, "s", at(now.Unix())); !errors.Is(err, ErrVerification) {
			t.Fatalf("%s: error %v", body, err)
		}
	}
}

func TestToleranceOption(t *testing.T) {
	v := builtin
	h := http.Header{}
	h.Set(SignatureHeader, v.XCMSignature)
	if _, err := Verify([]byte(v.Body), h, "whsec_test", at(v.Timestamp+600), WithTolerance(time.Hour)); err != nil {
		t.Fatal(err)
	}
}

func TestConstructEvent(t *testing.T) {
	now := time.Unix(1700000000, 0)
	tests := []struct {
		body string
		kind Kind
	}{
		{`{"id":"evt_1","type":"call.completed","created_at":"2026-12-01T00:00:00Z","data":{"call_id":"c1"}}`, KindEnvelope},
		{`{"batch_id":"b1","phase":"completed"}`, KindBatchStatus},
		{`{"call_id":"c1","category":"transcript","seq":3}`, KindLive},
		{`{"id":"evt_2","type":"added.later","data":{},"added_later":{"x":1}}`, KindEnvelope},
		{`{"batch_id":"b1","phase":"completed","added_later":1}`, KindBatchStatus},
		{`{"call_id":"c1","category":"call","seq":4,"added_later":[]}`, KindLive},
		{`{"call_id":"c1","status":"completed","added_later":null}`, KindCall},
		{`{"call_id":"0193c5d2-7a41-7c3e-9b1f-2d8e4a6c0f13","status":"completed"}`, KindCall},
	}
	for _, tc := range tests {
		t.Run(string(tc.kind), func(t *testing.T) {
			h := Sign([]string{"whsec_test"}, []byte(tc.body), now)
			ev, err := ConstructEvent([]byte(tc.body), h, "whsec_test", at(now.Unix()))
			if err != nil {
				t.Fatal(err)
			}
			if ev.Kind != tc.kind {
				t.Fatalf("kind %s", ev.Kind)
			}
			set := 0
			for _, p := range []bool{ev.Envelope != nil, ev.BatchStatus != nil, ev.Live != nil, ev.Call != nil} {
				if p {
					set++
				}
			}
			if set != 1 || ev.Raw == nil {
				t.Fatalf("event %+v", ev)
			}
		})
	}
}
