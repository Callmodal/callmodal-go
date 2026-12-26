package callmodal

import (
	"encoding/json"
	"testing"
)

func TestExtraFields(t *testing.T) {
	body, err := json.Marshal(NumberPurchaseRequest{ExtraFields: map[string]any{"prompt": "Take reservations.", "record": true}})
	if err != nil {
		t.Fatal(err)
	}
	var sent map[string]any
	if err := json.Unmarshal(body, &sent); err != nil {
		t.Fatal(err)
	}
	if sent["prompt"] != "Take reservations." || sent["record"] != true {
		t.Fatalf("sent %s", body)
	}
	var number InboundNumberView
	if err := json.Unmarshal([]byte(`{"phone_number":"+14155550123","record":true}`), &number); err != nil {
		t.Fatal(err)
	}
	if number.PhoneNumber != "+14155550123" || number.ExtraFields["record"] != true || len(number.ExtraFields) != 1 {
		t.Fatalf("number %+v", number)
	}
	// A named field wins over an extra of the same name.
	number.ExtraFields["phone_number"] = "other"
	body, err = json.Marshal(number)
	if err != nil {
		t.Fatal(err)
	}
	var again InboundNumberView
	if err := json.Unmarshal(body, &again); err != nil || again.PhoneNumber != "+14155550123" {
		t.Fatalf("again %+v %v", again, err)
	}
}

func TestExtraFieldsRejectBadJSON(t *testing.T) {
	var number InboundNumberView
	if err := json.Unmarshal([]byte(`[]`), &number); err == nil {
		t.Fatal("an array decoded into an object")
	}
	if _, err := json.Marshal(NumberPurchaseRequest{ExtraFields: map[string]any{"bad": func() {}}}); err == nil {
		t.Fatal("a function was encoded")
	}
}
