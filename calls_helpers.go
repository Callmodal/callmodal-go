package callmodal

import (
	"context"
	"encoding/json"
	"net/http"
)

// The call control bodies (calls_control) are told apart by their "type" member; MarshalJSON fills it in when
// it is left nil, so callers only set the fields that matter.

// MarshalJSON sends the body with "type": "say".
func (b CallControlSay) MarshalJSON() ([]byte, error) {
	type plain CallControlSay
	if b.Type == nil {
		b.Type = String("say")
	}
	return json.Marshal(plain(b))
}

// MarshalJSON sends the body with "type": "inject_context".
func (b CallControlInjectContext) MarshalJSON() ([]byte, error) {
	type plain CallControlInjectContext
	if b.Type == nil {
		b.Type = String("inject_context")
	}
	return json.Marshal(plain(b))
}

// MarshalJSON sends the body with "type": "transfer".
func (b CallControlTransfer) MarshalJSON() ([]byte, error) {
	type plain CallControlTransfer
	if b.Type == nil {
		b.Type = String("transfer")
	}
	return json.Marshal(plain(b))
}

// MarshalJSON sends the body with "type": "takeover".
func (b CallControlTakeover) MarshalJSON() ([]byte, error) {
	type plain CallControlTakeover
	if b.Type == nil {
		b.Type = String("takeover")
	}
	return json.Marshal(plain(b))
}

// Say speaks text into an active call (calls_control, type "say").
func (s *CallsService) Say(ctx context.Context, callID, text string, opts ...RequestOption) (*CallControlResponse, error) {
	return s.Control(ctx, callID, CallControlSay{Text: text}, opts...)
}

// InjectContext adds text to the agent's context on an active call (calls_control, type "inject_context").
func (s *CallsService) InjectContext(ctx context.Context, callID, text string, opts ...RequestOption) (*CallControlResponse, error) {
	return s.Control(ctx, callID, CallControlInjectContext{Text: text}, opts...)
}

// Transfer transfers an active call to phoneNumber (calls_control, type "transfer"). mode is optional ("" leaves
// the server default).
func (s *CallsService) Transfer(ctx context.Context, callID, phoneNumber, mode string, opts ...RequestOption) (*CallControlResponse, error) {
	body := CallControlTransfer{PhoneNumber: phoneNumber}
	if mode != "" {
		body.Mode = String(mode)
	}
	return s.Control(ctx, callID, body, opts...)
}

// Takeover hands an active call to a human at phoneNumber (calls_control, type "takeover").
func (s *CallsService) Takeover(ctx context.Context, callID, phoneNumber string, opts ...RequestOption) (*CallControlResponse, error) {
	return s.Control(ctx, callID, CallControlTakeover{PhoneNumber: phoneNumber}, opts...)
}

// TranscriptText returns the transcript as text in format TranscriptFormatText, TranscriptFormatSRT or
// TranscriptFormatVTT (calls_transcript). Use Transcript for the JSON form.
func (s *CallsService) TranscriptText(ctx context.Context, callID string, format TranscriptFormat, opts ...RequestOption) (string, error) {
	req := &request{
		method:      http.MethodGet,
		path:        "/v1/calls/" + pathEscape(callID) + "/transcript",
		operationID: "calls_transcript",
		params:      &CallsTranscriptParams{Format: &format},
		accept:      "text/plain, application/x-subrip, text/vtt",
	}
	b, err := s.c.doRaw(ctx, req, opts)
	return string(b), err
}

// RecordingURL returns the presigned URL of a call recording without following the API's redirect, so the API key
// never reaches the storage host (calls_recording without format=json). channel is "mixed", "caller", "agent" or
// "" for the server default.
func (s *CallsService) RecordingURL(ctx context.Context, callID, channel string, opts ...RequestOption) (string, error) {
	params := &CallsRecordingParams{}
	if channel != "" {
		params.Channel = String(channel)
	}
	req := &request{
		method:      http.MethodGet,
		path:        "/v1/calls/" + pathEscape(callID) + "/recording",
		operationID: "calls_recording",
		params:      params,
	}
	return s.c.doRedirect(ctx, req, opts)
}
