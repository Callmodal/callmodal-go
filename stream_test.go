package callmodal

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSSEDecoder(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  []ServerSentEvent
	}{
		{"basic", "event: call.started\nid: 1\ndata: {\"a\":1}\n\n", []ServerSentEvent{{Event: "call.started", ID: "1", Data: `{"a":1}`}}},
		{"crlf and cr", "data: a\r\ndata: b\r\rdata: c\r\n\r\n", []ServerSentEvent{{Event: "message", Data: "a\nb"}, {Event: "message", Data: "c"}}},
		{"comments and empty", ": keepalive\n\n\ndata\n\n", []ServerSentEvent{{Event: "message", Data: ""}}},
		{"retry and no space", "retry: 1500\ndata:x\n\n", []ServerSentEvent{{Event: "message", Data: "x", Retry: 1500 * time.Millisecond}}},
		{"unterminated is discarded", "data: done\n\ndata: half", []ServerSentEvent{{Event: "message", Data: "done"}}},
		{"id with NUL ignored", "id: 7\ndata: a\n\nid: x\x00y\ndata: b\n\n", []ServerSentEvent{{Event: "message", Data: "a", ID: "7"}, {Event: "message", Data: "b", ID: "7"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := newSSEDecoder("")
			d.reset(bufio.NewReader(strings.NewReader(tc.input)))
			var got []ServerSentEvent
			for {
				ev, err := d.next()
				if err != nil {
					if !errors.Is(err, io.EOF) {
						t.Fatal(err)
					}
					break
				}
				got = append(got, ev)
			}
			if fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestEventStreamReconnects(t *testing.T) {
	var connections atomic.Int32
	lastIDs := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := connections.Add(1)
		lastIDs <- r.Header.Get("Last-Event-ID")
		if r.Header.Get("Accept") != "text/event-stream" {
			w.WriteHeader(406)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		if n == 1 {
			_, _ = io.WriteString(w, "retry: 10\nevent: transcript\nid: 4\ndata: {\"call_id\":\"c1\",\"category\":\"transcript\",\"seq\":4,\"message\":\"hi\"}\n\n")
			flusher.Flush()
			// drop the connection mid-stream
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Error("no hijacker")
				return
			}
			conn, _, _ := hj.Hijack()
			conn.Close()
			return
		}
		_, _ = io.WriteString(w, "event: call.completed\nid: 5\ndata: {\"call_id\":\"c1\",\"category\":\"call\",\"seq\":5}\n\n")
		flusher.Flush()
	}))
	defer srv.Close()
	c, sleeps := newTestClient(t, srv)
	stream, err := c.Calls.EventsStream(context.Background(), "c1", &CallsEventsStreamParams{LastEventID: String("3")})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	var types []string
	for stream.Next() {
		ev, err := stream.Event().LiveEvent()
		if err != nil {
			t.Fatal(err)
		}
		types = append(types, ev.Type)
	}
	if err := stream.Err(); err != nil {
		t.Fatal(err)
	}
	if strings.Join(types, ",") != "transcript,call.completed" {
		t.Fatalf("types %v", types)
	}
	if got := <-lastIDs; got != "3" {
		t.Fatalf("first Last-Event-ID %q", got)
	}
	if got := <-lastIDs; got != "4" {
		t.Fatalf("resume Last-Event-ID %q", got)
	}
	if stream.LastEventID() != "5" {
		t.Fatalf("last id %q", stream.LastEventID())
	}
	if len(*sleeps) != 1 || (*sleeps)[0] != 10*time.Millisecond {
		t.Fatalf("sleeps %v (want the server retry value)", *sleeps)
	}
}

func TestEventStreamOpenError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 404, `{"status":"error","message":"Call not found.","errors":[{"error":"CALL_NOT_FOUND","message":"Call not found."}]}`)
	}))
	defer srv.Close()
	c, _ := newTestClient(t, srv)
	if _, err := c.Calls.EventsStream(context.Background(), "nope", nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("error %v", err)
	}
}

func TestEventStreamGivesUp(t *testing.T) {
	var connections atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if connections.Add(1) > 1 {
			hj := w.(http.Hijacker)
			conn, _, _ := hj.Hijack()
			conn.Close()
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		hj := w.(http.Hijacker)
		conn, _, _ := hj.Hijack()
		conn.Close()
	}))
	defer srv.Close()
	c, _ := newTestClient(t, srv, WithMaxRetries(1))
	stream, err := c.Webhooks.EventsStream(context.Background(), &WebhooksEventsStreamParams{})
	if err != nil {
		t.Fatal(err)
	}
	for stream.Next() {
		t.Fatal("unexpected event")
	}
	var connErr *ConnectionError
	if !errors.As(stream.Err(), &connErr) {
		t.Fatalf("error %T %v", stream.Err(), stream.Err())
	}
}

func TestEventStreamClose(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"e1\",\"type\":\"call.completed\",\"data\":{}}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	c, _ := newTestClient(t, srv)
	stream, err := c.Webhooks.EventsStream(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !stream.Next() {
		t.Fatalf("no event: %v", stream.Err())
	}
	ev, err := stream.Event().OrgEvent()
	if err != nil {
		t.Fatal(err)
	}
	if ev.ID != "e1" {
		t.Fatalf("event %+v", ev)
	}
	done := make(chan bool)
	go func() { done <- stream.Next() }()
	time.Sleep(20 * time.Millisecond)
	_ = stream.Close()
	select {
	case more := <-done:
		if more || stream.Err() != nil {
			t.Fatalf("after Close: next=%v err=%v", more, stream.Err())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Next did not return after Close")
	}
}

// The API may add fields to event bodies at any time; they must not break decoding.
func TestEventsIgnoreUnknownFields(t *testing.T) {
	live, err := ServerSentEvent{Event: "call.completed", Data: `{"category":"call","seq":1,"message":"done","added_later":{"x":[1]}}`}.LiveEvent()
	if err != nil || live.Message != "done" {
		t.Fatalf("live %+v %v", live, err)
	}
	org, err := ServerSentEvent{Data: `{"id":"e1","type":"added.later","data":{},"added_later":true}`}.OrgEvent()
	if err != nil || org.ID != "e1" || org.Type != "added.later" {
		t.Fatalf("org %+v %v", org, err)
	}
}
