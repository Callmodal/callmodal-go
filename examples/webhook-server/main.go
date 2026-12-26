// Command webhook-server receives CallModal webhooks, verifies their signature, and logs each event.
//
//	CALLMODAL_WEBHOOK_SECRET=whsec_... go run ./examples/webhook-server
package main

import (
	"io"
	"log"
	"net/http"
	"os"

	"callmodal.com/sdk/go/webhook"
)

func main() {
	secret := os.Getenv("CALLMODAL_WEBHOOK_SECRET")
	if secret == "" {
		log.Fatal("set CALLMODAL_WEBHOOK_SECRET to the signing secret (Webhooks.SigningSecretGet)")
	}
	http.HandleFunc("/callmodal/webhook", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, 5<<20))
		if err != nil {
			http.Error(w, "read error", http.StatusBadRequest)
			return
		}
		event, err := webhook.ConstructEvent(body, r.Header, secret)
		if err != nil {
			log.Printf("rejected: %v", err)
			http.Error(w, "invalid signature", http.StatusBadRequest)
			return
		}
		switch event.Kind {
		case webhook.KindEnvelope:
			log.Printf("event %s %s", event.Envelope.ID, event.Envelope.Type)
		case webhook.KindBatchStatus:
			log.Printf("batch %s is %s", event.BatchStatus.BatchID, event.BatchStatus.Phase)
		case webhook.KindLive:
			log.Printf("live %s event: %s", event.Live.Category, event.Live.Message)
		case webhook.KindCall:
			log.Printf("call %s finished", event.Call.CallID)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	log.Println("listening on :8080")
	log.Fatal(http.ListenAndServe(":8080", nil))
}
