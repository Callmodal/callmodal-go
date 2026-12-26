package callmodal_test

import (
	"context"
	"errors"
	"fmt"
	"log"

	callmodal "callmodal.com/sdk/go"
)

func ExampleNewClient() {
	// Reads CALLMODAL_API_KEY (and CALLMODAL_BASE_URL when set).
	client := callmodal.NewClient()
	_ = client

	// Or configure explicitly; WithOrgID acts on a sub-account.
	sub := callmodal.NewClient(
		callmodal.WithAPIKey("cm_live_key"),
		callmodal.WithOrgID("0192f3a4-5b6c-7d8e-9f01-23456789abcd"),
		callmodal.WithMaxRetries(4),
	)
	_ = sub
}

func ExampleCallsService_Send() {
	client := callmodal.NewClient()
	ctx := context.Background()
	call, err := client.Calls.Send(ctx, &callmodal.SendCallRequest{
		PhoneNumber: "+14155550123",
		Task:        callmodal.String("Confirm tomorrow's 10am appointment and offer to reschedule."),
		RequestData: map[string]any{"name": "Ana"},
		Record:      callmodal.Bool(true),
	}, nil)
	if err != nil {
		var apiErr *callmodal.Error
		if errors.As(err, &apiErr) {
			log.Fatalf("%s (request id %s)", apiErr.Code, apiErr.RequestID)
		}
		log.Fatal(err)
	}
	fmt.Println(call.CallID)
}

func ExamplePager() {
	client := callmodal.NewClient()
	for agent, err := range client.Agents.List(context.Background(), nil).All() {
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(agent.AgentID, agent.Name)
	}
}

func ExampleHasCode() {
	client := callmodal.NewClient()
	_, err := client.Calls.Send(context.Background(), &callmodal.SendCallRequest{PhoneNumber: "+14155550123"}, nil)
	switch {
	case callmodal.HasCode(err, callmodal.CodeInsufficientCredits):
		fmt.Println("top up the balance")
	case errors.Is(err, callmodal.ErrRateLimited):
		fmt.Println("slow down")
	}
}
