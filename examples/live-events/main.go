// Command live-events tails the organisation's event stream (the same events webhooks deliver), resuming after
// a dropped connection with Last-Event-ID.
//
//	CALLMODAL_API_KEY=... go run ./examples/live-events call.completed call.started
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"

	callmodal "callmodal.com/sdk/go"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	client := callmodal.NewClient()

	params := &callmodal.WebhooksEventsStreamParams{}
	if len(os.Args) > 1 {
		params.Types = callmodal.String(strings.Join(os.Args[1:], ","))
	}
	stream, err := client.Webhooks.EventsStream(ctx, params)
	if err != nil {
		log.Fatal(err)
	}
	defer stream.Close()
	for stream.Next() {
		ev, err := stream.Event().OrgEvent()
		if err != nil {
			log.Printf("skipping an event: %v", err)
			continue
		}
		fmt.Printf("%s %s\n", ev.ID, ev.Type)
	}
	if err := stream.Err(); err != nil && ctx.Err() == nil {
		log.Fatal(err)
	}
}
