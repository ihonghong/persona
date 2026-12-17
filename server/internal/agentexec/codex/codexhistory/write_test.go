package codexhistory

import (
	"encoding/json"
	"testing"
)

// TestEnvelopeKeyOrder locks the historical map-envelope JSON key order
// (encoding/json sorted map keys): payload, timestamp, type.
func TestEnvelopeKeyOrder(t *testing.T) {
	b, err := json.Marshal(envelope{Payload: taskStartedPayload{TurnID: "t1", Type: "task_started"}, Timestamp: "2026-01-01T00:00:00Z", Type: "event_msg"})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"payload":{"turn_id":"t1","type":"task_started"},"timestamp":"2026-01-01T00:00:00Z","type":"event_msg"}`
	if string(b) != want {
		t.Fatalf("envelope order/bytes changed:\n got %s\nwant %s", b, want)
	}
}

func TestClosingPayloadOmitsEmpty(t *testing.T) {
	b, err := json.Marshal(closingPayload{TurnID: "t", Type: "turn_aborted"})
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"turn_id":"t","type":"turn_aborted"}` {
		t.Fatalf("unexpected closing payload %s", b)
	}
}
