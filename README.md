# CallModal Go SDK

> **CallModal isn't open for sign-ups yet**, so API keys and calls aren't available. These are early releases.
> [Join the waitlist](https://callmodal.com/waitlist) and we'll email you when it opens.

The Go client for the [CallModal API](https://docs.callmodal.com): place and control phone calls, build
Conversational Pathways, run batches, manage numbers, knowledge bases, voices, SMS, memory, agents, webhooks and
billing, and verify webhook signatures.

- Zero third-party dependencies (standard library only), Go 1.23 or newer.
- `context.Context` on every call, functional options for the client and for each request.
- Typed request and response structs generated from the API's OpenAPI document, one method per API operation
  (all 340 operations of the document).
- Automatic retries with full-jitter exponential backoff that honour `Retry-After`; an `Idempotency-Key` on
  every POST so a retried request never runs twice.
- Typed errors with the codes of the API error catalog, a generic cursor `Pager[T]`, server-sent event streams
  with `Last-Event-ID` resume, and webhook verification that matches the server's signer byte for byte.
- Fields and event types the API adds later are ignored, not errors.

## Install

No version is tagged yet, so `go get callmodal.com/sdk/go` does not work. Today, clone the repository next to
your module and point Go at the checkout. In your module's directory, run:

```sh
git clone https://github.com/Callmodal/callmodal-go ../callmodal-go
go mod edit -require=callmodal.com/sdk/go@v0.0.0 -replace=callmodal.com/sdk/go=../callmodal-go
```

The module path is `callmodal.com/sdk/go` (package `callmodal`; webhook helpers in `callmodal.com/sdk/go/webhook`).

## Quick start

```go
package main

import (
	"context"
	"fmt"
	"log"

	callmodal "callmodal.com/sdk/go"
)

func main() {
	client := callmodal.NewClient() // reads CALLMODAL_API_KEY, optional CALLMODAL_BASE_URL
	ctx := context.Background()

	sent, err := client.Calls.Send(ctx, &callmodal.SendCallRequest{
		PhoneNumber: "+14155550123",
		Task:        callmodal.String("Confirm tomorrow's 10am appointment."),
		RequestData: map[string]any{"name": "Ana"},
	}, nil)
	if err != nil {
		log.Fatal(err)
	}

	call, err := client.Calls.Get(ctx, sent.CallID)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(call.CallID, call.Status)
}
```

Next: the [Go SDK guide](https://docs.callmodal.com/sdks/go/) and the runnable programs in
[`examples/`](https://github.com/Callmodal/callmodal-go/tree/main/examples) (see [Examples](#examples)).

## Client options

| Option | Default | Notes |
|---|---|---|
| `WithAPIKey(key)` | `$CALLMODAL_API_KEY` | Sent as `Authorization: Bearer <key>` |
| `WithBaseURL(url)` | `$CALLMODAL_BASE_URL`, else `https://api.callmodal.com` | |
| `WithOrgID(id)` | none | Sent as `X-CM-Org-Id` to act on a sub-account |
| `WithTimeout(d)` | 30 s | Per attempt; the context deadline still applies |
| `WithMaxRetries(n)` | 2 | 0 disables retries |
| `WithHTTPClient(hc)` | `&http.Client{}` | Bring your own transport, proxy or tracing |
| `WithHeader(name, value)` | none | Added to every request |

Per-request options: `WithIdempotencyKey`, `WithRequestHeader`, `WithRequestTimeout`, `WithRequestMaxRetries`,
`WithBearerToken` (replaces the API key, for the widget visitor operations) and `WithOrigin`.

Every request identifies itself with `User-Agent: callmodal-go/<version> go/<go version> (<os>; <arch>)` and
`X-CM-Client: callmodal-go/<version>`.

## Resources

Each service groups one resource family; a method's name is its `operationId` without the family prefix, in
PascalCase, and its doc comment names the operation and route (`Calls.Send` is `calls_send`,
`Pathways.VersionsList` is `pathways_versions_list`).

| Service | Covers |
|---|---|
| `Calls` | send, get, list (`ListAll` pages every call), stop, active calls, control (`Say`, `Transfer`, `InjectContext`, `Takeover`), transcript (`TranscriptText` for text/SRT/VTT), recording (`RecordingURL`), events and `EventsStream`, analyze, export, memory changes |
| `Pathways` | pathways, folders, versions, publish and promote, chat tests, code tests, unit tests, regression sets, runs, simulations, import and export |
| `Batches` | v1 and v2 batches, CSV upload and preview, batch calls and logs |
| `Personas`, `Agents`, `Experiments` | personas and versions, agents, versions and pins, experiments |
| `Tools`, `Knowledge` | custom tools; knowledge bases, documents, crawl, search, chat, and the compat vector stores (`Vectors*`) |
| `Voices` | voice library, clone, samples, settings, preview, `Speak` and `AudioSpeech` (text-to-speech bytes) |
| `Numbers`, `Inbound`, `Accounts` | available numbers and purchase, number pools (`Pools*`), SIP trunks (`SIPTrunks*`), inbound configuration, BYO Telnyx accounts |
| `SMS` | send, conversations, 10DLC brands and campaigns, toll-free verification, WhatsApp (`WhatsApp*`) |
| `Widgets` | widgets, threads, embed code, key rotation, and the visitor API (`SessionCreate`, `MessagesList`, `MessageCreate`) |
| `Memory`, `Contacts` | memory stores, facts, messages, summaries, open items; contacts and erasure |
| `Analysis` | citation schemas, evals (setups and runs), dispositions |
| `Compliance` | the Do Not Call list (`DNCList`, `DNCImport`, `DNCExport`, `DNCCheck`, ...) |
| `Webhooks` | endpoints, deliveries and replay, signing secret, event types, `EventsStream` |
| `Billing`, `Usage`, `Analytics` | balance, invoices (`InvoicePDF` returns the presigned URL), ledger, plans, subscription, top-ups, limits; metered usage; call analytics |
| `Org`, `APIKeys`, `AuditLogs`, `Health` | organisation, members, invitations, secrets, settings, SSO, sub-accounts; API keys; audit logs; health |

Optional fields are pointers (`callmodal.String`, `Int64`, `Float64`, `Bool` and the generic `Ptr` build them);
lists and maps are left out when nil. Timestamps are kept as the RFC 3339 strings the API sends. A body field
that holds a union of types is `any`. Methods whose operation takes query or header parameters take a
`*XxxParams` struct; pass `nil` when you set none.

Some objects accept more members than the API document names (an inbound configuration sent with a number purchase,
for example). Their structs have `ExtraFields map[string]any`, which is sent along and filled when reading.

Envelope answers (`{"data": ...}`) are unwrapped: `Agents.Get` returns `*AgentView`. A Go field whose JSON
name would read as an unfinished-work marker is renamed: `WidgetConfig.InputHintText` is `placeholder_text`.

## Pagination

Envelope lists return a lazy `*Pager[T]` that follows `next_cursor` with the same parameters:

```go
for agent, err := range client.Agents.List(ctx, &callmodal.AgentsListParams{Limit: callmodal.Int64(100)}).All() {
	if err != nil {
		return err
	}
	fmt.Println(agent.Name)
}

pager := client.Memory.List(ctx, nil) // scanner style
for pager.Next() {
	use(pager.Current())
}
if err := pager.Err(); err != nil { ... }
```

`Collect()` reads everything into a slice. The legacy call list pages with `Calls.ListAll`; other legacy lists
(`Pathways.List`, `Tools.List`, `Batches.List`, ...) return their single page.

## Errors

A non-2xx answer is a `*callmodal.Error` with `StatusCode`, `Code`, `Message`, `Field`, `RequestID`,
`Errors`, `RetryAfter` and the raw `Body`. Both API error bodies (legacy and envelope) are parsed.

```go
_, err := client.Calls.Send(ctx, req, nil)
var apiErr *callmodal.Error
switch {
case callmodal.HasCode(err, callmodal.CodeInsufficientCredits):
	// top up
case errors.Is(err, callmodal.ErrRateLimited):
	// 429 after the retries ran out
case errors.As(err, &apiErr):
	log.Printf("%s: %s (request id %s)", apiErr.Code, apiErr.Message, apiErr.RequestID)
}
```

Sentinels by status: `ErrBadRequest` (400), `ErrAuthentication` (401), `ErrInsufficientCredits` (402),
`ErrPermissionDenied` (403), `ErrNotFound` (404), `ErrConflict` (409), `ErrUnprocessable` (422),
`ErrRateLimited` (429), `ErrServer` (5xx). Transport failures are `*ConnectionError` and `*TimeoutError`; every
code of the error catalog is a `Code...` constant.

## Retries and idempotency

Retried: connection errors, timeouts, and HTTP 408, 409 `IDEMPOTENCY_IN_PROGRESS`, 429, 500, 502, 503 and 504.
The delay is uniform in `[0, min(8 s, 0.5 s × 2^attempt))`; a `Retry-After` of up to 60 s (seconds or HTTP
date) replaces it; a longer one falls back to the normal delay and is reported in `Error.RetryAfter`. Every POST gets a random `Idempotency-Key` created once before the first attempt; pass
`WithIdempotencyKey` to choose your own (for example your order id) on any method.

## Live events

```go
stream, err := client.Calls.EventsStream(ctx, callID, nil)
if err != nil {
	return err
}
defer stream.Close()
for stream.Next() {
	ev, err := stream.Event().LiveEvent() // CallLiveEvent: LiveEventWebhook + SSE event name
	...
}
return stream.Err()
```

The stream reconnects after a dropped connection with `Last-Event-ID` and the server's `retry:` delay, and stops
with a `*ConnectionError` after more consecutive failures than the retry count. `Webhooks.EventsStream` streams
the organisation's events (`OrgEvent()` decodes them).

## Uploads

Multipart operations take a request struct with `File` fields:

```go
f, _ := os.Open("menu.pdf")
defer f.Close()
kb, err := client.Knowledge.Upload(ctx, &callmodal.KnowledgeUploadRequest{
	File: []callmodal.File{callmodal.NewFile("menu.pdf", f)},
	Name: callmodal.String("Menu"),
})
```

The content type comes from the file extension; unnamed content is `document.txt` (knowledge), `sample.mp3`
(voices), `batch.csv` (batches) or `dnc.csv` (DNC). The batch CSV form fields (`Mapping`, `Global`, `Schedule`,
...) are JSON text, as the API document describes them.

## Webhooks

```go
import "callmodal.com/sdk/go/webhook"

func handle(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	event, err := webhook.ConstructEvent(body, r.Header, os.Getenv("CALLMODAL_WEBHOOK_SECRET"))
	if err != nil {
		http.Error(w, "invalid signature", http.StatusBadRequest)
		return
	}
	switch event.Kind {
	case webhook.KindEnvelope: // event.Envelope
	case webhook.KindBatchStatus: // event.BatchStatus
	case webhook.KindLive: // event.Live
	case webhook.KindCall: // event.Call
	}
}
```

`X-CM-Signature: t=<unix>,v1=<hex HMAC-SHA256(secret, "<t>." + raw body)>` is checked first (any `v1` matches
during a secret rotation; 5 minute tolerance, `webhook.WithTolerance` to change it), then the compat
`X-Webhook-Signature`. `webhook.Sign` produces the server's headers for testing your handler.

## Examples

- `examples/send-call`: place a call, follow its live events, print the summary and transcript.
- `examples/webhook-server`: an HTTP handler that verifies and logs webhooks.
- `examples/live-events`: tail the organisation event stream.

## Development

```sh
gofmt -l . && go vet ./... && go test -race ./...
```

## Help and contributing

- Documentation: <https://docs.callmodal.com>
- Questions: open an issue, or write to support@callmodal.com
- Security: please don't open a public issue; write to security@callmodal.com

This repository is generated from CallModal's platform repository, so a pull request here is applied there and
arrives with the next sync.
