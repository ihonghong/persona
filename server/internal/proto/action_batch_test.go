package proto_test

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestMessagePreviewWireOmitsEmptyFields(t *testing.T) {
	ix := proto.Interaction{MessagePreview: &proto.ApprovalMessagePreview{Body: "x"}}
	b, err := json.Marshal(ix.MessagePreview)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"body":"x"}` {
		t.Errorf("wire = %s", b)
	}
}

func TestBatchItemWireCompatibility(t *testing.T) {
	through := proto.LarkLetThrough{Kind: proto.LarkThroughCard, InteractionID: "card"}
	for _, item := range []int{0, 2} {
		through.BatchItem = item
		b, err := json.Marshal(through)
		var fields map[string]any
		if err != nil || json.Unmarshal(b, &fields) != nil {
			t.Fatal("invalid let-through payload")
		}
		value, ok := fields["batch_item"]
		if ok != (item > 0) || ok && value != float64(item) {
			t.Fatal(string(b))
		}
	}
}
