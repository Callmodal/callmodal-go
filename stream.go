package callmodal

import (
	"bufio"
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ServerSentEvent is one event of a server-sent event stream.
type ServerSentEvent struct {
	// Event is the event name ("message" when the server sent none).
	Event string
	// Data is the event's data lines joined with "\n".
	Data string
	// ID is the stream's last event id when the event was dispatched (sent as Last-Event-ID on reconnect).
	ID string
	// Retry is the reconnection delay the server asked for, or zero.
	Retry time.Duration
}

// Decode unmarshals the event's data as JSON into v.
func (e ServerSentEvent) Decode(v any) error {
	return decodeJSON([]byte(e.Data), v)
}

// CallLiveEvent is one event of Calls.EventsStream: the compat live event body (specs/19 section 5) plus Type, the
// SSE event name.
type CallLiveEvent struct {
	LiveEventWebhook
	// Type is the SSE event name.
	Type string `json:"-"`
}

// LiveEvent decodes a Calls.EventsStream event.
func (e ServerSentEvent) LiveEvent() (*CallLiveEvent, error) {
	out := &CallLiveEvent{Type: e.Event}
	if err := e.Decode(&out.LiveEventWebhook); err != nil {
		return nil, err
	}
	return out, nil
}

// OrgEvent decodes a Webhooks.EventsStream event (the envelope event body, specs/19 section 7).
func (e ServerSentEvent) OrgEvent() (*EnvelopeEventWebhook, error) {
	out := new(EnvelopeEventWebhook)
	if err := e.Decode(out); err != nil {
		return nil, err
	}
	return out, nil
}

// EventStream reads a server-sent event stream. It reconnects after a dropped connection, sending the last event
// id as Last-Event-ID and waiting the server's retry value (else the backoff); after more consecutive failures
// than the client's retry count it stops with a *ConnectionError. A clean close by the server ends the stream.
//
//	stream, err := client.Calls.EventsStream(ctx, callID, nil)
//	if err != nil { return err }
//	defer stream.Close()
//	for stream.Next() {
//		ev, err := stream.Event().LiveEvent()
//		...
//	}
//	if err := stream.Err(); err != nil { ... }
type EventStream struct {
	ctx     context.Context
	c       *Client
	req     *request
	opts    []RequestOption
	retries int

	mu     sync.Mutex
	body   io.ReadCloser
	closed bool

	decoder  *sseDecoder
	current  ServerSentEvent
	err      error
	failures int
}

func (c *Client) openEventStream(ctx context.Context, r *request, opts []RequestOption) (*EventStream, error) {
	r.accept = "text/event-stream"
	s := &EventStream{ctx: ctx, c: c, req: r, opts: opts, retries: c.maxRetries, decoder: newSSEDecoder("")}
	rc := c.config(opts)
	if rc.maxRetries != nil {
		s.retries = *rc.maxRetries
	}
	if _, header, err := encodeParams(r.params); err == nil {
		s.decoder.lastEventID = header.Get("Last-Event-ID")
	}
	if err := s.connect(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *EventStream) connect() error {
	opts := append([]RequestOption{}, s.opts...)
	opts = append(opts, WithRequestHeader("Cache-Control", "no-cache"))
	if s.decoder.lastEventID != "" {
		opts = append(opts, WithRequestHeader("Last-Event-ID", s.decoder.lastEventID))
	}
	resp, _, err := s.c.send(s.ctx, s.req, opts, true, false)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		resp.Body.Close()
		return nil
	}
	s.body = resp.Body
	s.decoder.reset(bufio.NewReader(resp.Body))
	return nil
}

// Next blocks until the next event arrives and reports whether there is one.
func (s *EventStream) Next() bool {
	for {
		if s.err != nil || s.isClosed() {
			return false
		}
		ev, err := s.decoder.next()
		if err == nil {
			s.current = ev
			s.failures = 0
			return true
		}
		if s.isClosed() {
			return false
		}
		if ctxErr := s.ctx.Err(); ctxErr != nil {
			s.err = ctxErr
			return false
		}
		if errors.Is(err, io.EOF) {
			return false
		}
		if !s.reconnect(err) {
			return false
		}
	}
}

// reconnect waits and reopens the stream after a dropped connection; it returns false once the stream must stop.
func (s *EventStream) reconnect(cause error) bool {
	s.closeBody()
	for {
		s.failures++
		if s.failures > s.retries {
			s.err = &ConnectionError{Err: cause}
			return false
		}
		delay := s.decoder.retry
		if delay <= 0 {
			delay = backoffDelay(s.failures-1, s.c.random)
		}
		if !s.c.sleep(delay, s.ctx.Done()) {
			s.err = s.ctx.Err()
			return false
		}
		err := s.connect()
		if err == nil {
			return true
		}
		var connErr *ConnectionError
		var timeoutErr *TimeoutError
		if !errors.As(err, &connErr) && !errors.As(err, &timeoutErr) {
			s.err = err
			return false
		}
		cause = err
	}
}

// Event returns the event Next moved to.
func (s *EventStream) Event() ServerSentEvent { return s.current }

// Err returns the error that ended the stream, if any (nil after a clean close or Close).
func (s *EventStream) Err() error { return s.err }

// LastEventID returns the id of the last event received.
func (s *EventStream) LastEventID() string { return s.decoder.lastEventID }

// Close stops the stream and releases the connection. It is safe to call more than once and concurrently with
// Next.
func (s *EventStream) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.closeBody()
	return nil
}

func (s *EventStream) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

func (s *EventStream) closeBody() {
	s.mu.Lock()
	body := s.body
	s.body = nil
	s.mu.Unlock()
	if body != nil {
		body.Close()
	}
}

// sseDecoder follows the WHATWG event-stream rules: lines end in CRLF, LF or CR; ":" lines are comments; data
// lines join with "\n"; a blank line dispatches; an event left unterminated at end of stream is discarded.
type sseDecoder struct {
	r           *bufio.Reader
	lastEventID string
	retry       time.Duration
	data        []string
	hasData     bool
	event       string
}

func newSSEDecoder(lastEventID string) *sseDecoder {
	return &sseDecoder{lastEventID: lastEventID}
}

func (d *sseDecoder) reset(r *bufio.Reader) {
	d.r = r
	d.data = nil
	d.hasData = false
	d.event = ""
}

func (d *sseDecoder) readLine() (string, error) {
	var sb strings.Builder
	for {
		b, err := d.r.ReadByte()
		if err != nil {
			return "", err
		}
		switch b {
		case '\n':
			return sb.String(), nil
		case '\r':
			if next, err := d.r.Peek(1); err == nil && next[0] == '\n' {
				_, _ = d.r.ReadByte()
			}
			return sb.String(), nil
		default:
			sb.WriteByte(b)
		}
	}
}

func (d *sseDecoder) next() (ServerSentEvent, error) {
	if d.r == nil {
		return ServerSentEvent{}, io.EOF
	}
	for {
		line, err := d.readLine()
		if err != nil {
			return ServerSentEvent{}, err
		}
		if line == "" {
			if !d.hasData {
				d.event = ""
				continue
			}
			ev := ServerSentEvent{Event: d.event, Data: strings.Join(d.data, "\n"), ID: d.lastEventID, Retry: d.retry}
			if ev.Event == "" {
				ev.Event = "message"
			}
			d.data = nil
			d.hasData = false
			d.event = ""
			return ev, nil
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		name, value, found := strings.Cut(line, ":")
		if !found {
			value = ""
		}
		value = strings.TrimPrefix(value, " ")
		switch name {
		case "data":
			d.data = append(d.data, value)
			d.hasData = true
		case "event":
			d.event = value
		case "id":
			if !strings.ContainsRune(value, 0) {
				d.lastEventID = value
			}
		case "retry":
			if ms, err := strconv.ParseUint(value, 10, 63); err == nil {
				d.retry = time.Duration(ms) * time.Millisecond
			}
		}
	}
}
