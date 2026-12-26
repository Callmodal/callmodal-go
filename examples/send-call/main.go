// Command send-call places an outbound call, waits for it to finish by following its live events, and prints
// the summary and transcript.
//
//	CALLMODAL_API_KEY=... go run ./examples/send-call +14155550123
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"

	callmodal "callmodal.com/sdk/go"
)

func main() {
	if len(os.Args) != 2 {
		log.Fatal("usage: send-call <E.164 phone number>")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	client := callmodal.NewClient()
	sent, err := client.Calls.Send(ctx, &callmodal.SendCallRequest{
		PhoneNumber:   os.Args[1],
		Task:          callmodal.String("You are a friendly assistant confirming a dental appointment for tomorrow at 10am."),
		FirstSentence: callmodal.String("Hi, this is the clinic calling about tomorrow's appointment."),
		Record:        callmodal.Bool(true),
		MaxDuration:   callmodal.Float64(5),
	}, nil)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("call queued:", sent.CallID)

	stream, err := client.Calls.EventsStream(ctx, sent.CallID, nil)
	if err != nil {
		log.Fatal(err)
	}
	defer stream.Close()
	for stream.Next() {
		ev, err := stream.Event().LiveEvent()
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("[%s] %s\n", ev.Type, ev.Category)
		if ev.Type == "call.completed" {
			break
		}
	}
	if err := stream.Err(); err != nil {
		log.Fatal(err)
	}

	call, err := client.Calls.Get(ctx, sent.CallID)
	if err != nil {
		log.Fatal(err)
	}
	if call.Summary != nil {
		fmt.Println("summary:", *call.Summary)
	}
	text, err := client.Calls.TranscriptText(ctx, sent.CallID, callmodal.TranscriptFormatText)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(text)
}
