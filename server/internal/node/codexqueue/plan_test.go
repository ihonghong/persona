package codexqueue_test

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/node/codexqueue"
)

func TestEntryJSONAndAccessors(t *testing.T) {
	var e codexqueue.Entry
	raw := `{"id":"q1","clientUserMessageId":" cid-1 ","input":[{"type":"text","text":"line 1"},{"type":"text","text":"line 2"}]}`
	if err := json.Unmarshal([]byte(raw), &e); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !e.HasID() || e.ID() != "q1" || e.ClientMsgID() != "cid-1" || e.Text() != "line 1\nline 2" || !e.TextOnly() {
		t.Fatalf("got hasID=%v id=%q cid=%q text=%q textOnly=%v", e.HasID(), e.ID(), e.ClientMsgID(), e.Text(), e.TextOnly())
	}

	var withImage codexqueue.Entry
	if err := json.Unmarshal([]byte(`{"id":"q2","client_id":"cid-2","input":[{"type":"text","text":"hi"},{"type":"image"}]}`), &withImage); err != nil {
		t.Fatalf("unmarshal image: %v", err)
	}
	if withImage.ClientMsgID() != "cid-2" || withImage.TextOnly() {
		t.Fatalf("got cid=%q textOnly=%v", withImage.ClientMsgID(), withImage.TextOnly())
	}

	var empty codexqueue.Entry
	if empty.HasID() || empty.TextOnly() {
		t.Fatalf("empty entry: hasID=%v textOnly=%v", empty.HasID(), empty.TextOnly())
	}

	synth := codexqueue.NewTextEntry("q3", "hello")
	if !synth.HasID() || synth.ID() != "q3" || synth.Text() != "hello" || !synth.TextOnly() {
		t.Fatalf("NewTextEntry: hasID=%v id=%q text=%q textOnly=%v", synth.HasID(), synth.ID(), synth.Text(), synth.TextOnly())
	}

	texts, cids := codexqueue.ExtractSnapshot([]codexqueue.Entry{e, withImage, empty, synth})
	if len(texts) != 3 || texts[0] != "line 1\nline 2" || texts[1] != "hi" || texts[2] != "hello" {
		t.Fatalf("ExtractSnapshot texts = %v", texts)
	}
	if len(cids) != 2 || !codexqueue.ContainsClientID(cids, "CID-1") || !codexqueue.ContainsClientID(cids, "cid-2") || codexqueue.ContainsClientID(cids, "") || codexqueue.ContainsClientID(cids, "missing") {
		t.Fatalf("ExtractSnapshot cids = %v", cids)
	}
}
