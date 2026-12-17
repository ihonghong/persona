package transcript_test

import (
	"encoding/json"
	"strings"
	"testing"

	agytranscript "github.com/nwverse/persona/server/internal/agentexec/agy/transcript"
)

// TestMarshalStepExcludesBookkeepingFields pins the original JSON surface: the
// sequence/key/branch/rendered-hash/background-start values are unexported
// bookkeeping state persisted only through the checkpoint's separate Meta
// section, never repeated inside each serialized step.
func TestMarshalStepExcludesBookkeepingFields(t *testing.T) {
	var rendered [32]byte
	for i := range rendered {
		rendered[i] = byte(i + 1)
	}
	index := 0
	step := agytranscript.NewAgyStep().
		SetIndex(&index).
		SetType("GENERIC").
		SetContent("hello").
		SetSeq(7).
		SetKey("step-key").
		SetBranch("feature").
		SetRendered(rendered).
		SetBackgroundStart("2026-01-01T00:00:00Z")

	data, err := json.Marshal(step)
	if err != nil {
		t.Fatalf("json.Marshal(AgyStep): %v", err)
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatalf("unmarshal step JSON: %v", err)
	}
	for _, key := range []string{"Seq", "Key", "Branch", "Rendered", "BackgroundStart"} {
		if _, ok := fields[key]; ok {
			t.Errorf("step JSON must not contain internal bookkeeping field %q: %s", key, data)
		}
	}

	// The ordinary tagged surface still serializes.
	if _, ok := fields["type"]; !ok {
		t.Errorf("step JSON missing tagged field %q: %s", "type", data)
	}
	if !strings.Contains(string(data), `"content":"hello"`) {
		t.Errorf("step JSON lost content: %s", data)
	}
}
