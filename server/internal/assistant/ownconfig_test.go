package assistant

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// manager.json's supervision_batch_minutes is read with supervise_batch.go's bound, which managerjson_wire.go hands
// ownconfig: through readOwnConfig and readCommandGatePolicy, the bound reads and one past it does not.
func TestOwnConfigReadsWithTheSupervisionBatchBound(t *testing.T) {
	file := filepath.Join(t.TempDir(), "manager.json")
	for _, minutes := range []int{maxSupervisionBatchMinutes, maxSupervisionBatchMinutes + 1} {
		if err := os.WriteFile(file, []byte(fmt.Sprintf(`{"assistant":{"supervision_batch_minutes":%d}}`, minutes)), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := readOwnConfig(file)
		_, gateErr := readCommandGatePolicy(file)
		if want := minutes <= maxSupervisionBatchMinutes; (err == nil) != want || (gateErr == nil) != want {
			t.Fatalf("supervision_batch_minutes %d: %v, %v", minutes, err, gateErr)
		}
	}
}

// A manager.json that stops reading while the manager runs keeps the sections it last read: the next hello does not
// fall back to the bare defaults. And a manager does not start with one whose hello sections do not fit.
func TestOwnConfigKeepsTheLastThatRead(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "manager.json")
	if err := os.WriteFile(file, []byte(`{"assistant":{"owner":"Example"},"kb":{"enabled":false}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	b := NewBusHub(BusOptions{ConfigFile: file, Logf: t.Logf})
	if h := b.setHello(Hello{}); h.Owner != "Example" || h.KB == nil || !h.KB.Off {
		t.Fatalf("first hello %+v", h)
	}
	if err := os.WriteFile(file, []byte(`{"assistant":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if h := b.setHello(Hello{}); h.Owner != "Example" || h.KB == nil || !h.KB.Off {
		t.Fatalf("after a bad edit %+v", h)
	}
	if err := os.WriteFile(file, []byte(`{"assistant":{"owner":"Other"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if h := b.setHello(Hello{}); h.Owner != "Other" || h.KB.Off {
		t.Fatalf("fixed %+v", h)
	}
	if err := os.WriteFile(file, []byte(`{"agents":{"triage":"often"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := moveConfig(dir, file, nil, t.Logf); err == nil {
		t.Fatal("a manager started with agents of the wrong shape")
	}
}

func (b *BusHub) setHello(h Hello) Hello {
	b.sourceMu.Lock()
	defer b.sourceMu.Unlock()
	h, _ = b.mergeHello(context.Background(), nil, h, false)
	b.markHelloed()
	return h
}

// kb.speaker_turns_import defaults to false, is read once when the manager starts, and does not change if
// manager.json is edited while running or when a new hello arrives.
func TestSpeakerTurnsImportReadAtStart(t *testing.T) {
	file := filepath.Join(t.TempDir(), "manager.json")
	bOff := NewBusHub(BusOptions{ConfigFile: file, Logf: t.Logf})
	svcOff := New(Options{Hub: bOff, Logf: t.Logf})
	if bOff.speakerTurnsImport || svcOff.speakerTurnsImport.Load() || (recordingHost{s: svcOff}).SpeakerTurnsImport() {
		t.Fatal("kb.speaker_turns_import defaulted to true")
	}
	// Editing manager.json after start and processing a hello must not flip the switch on.
	if err := os.WriteFile(file, []byte(`{"kb":{"speaker_turns_import":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	bOff.setHello(Hello{})
	if bOff.speakerTurnsImport || svcOff.speakerTurnsImport.Load() || (recordingHost{s: svcOff}).SpeakerTurnsImport() {
		t.Fatal("editing manager.json after start turned kb.speaker_turns_import on")
	}

	// Starting a fresh manager with kb.speaker_turns_import: true enables it, and clearing manager.json while
	// running does not turn it off until restart.
	bOn := NewBusHub(BusOptions{ConfigFile: file, Logf: t.Logf})
	svcOn := New(Options{Hub: bOn, Logf: t.Logf})
	if !bOn.speakerTurnsImport || !svcOn.speakerTurnsImport.Load() || !(recordingHost{s: svcOn}).SpeakerTurnsImport() {
		t.Fatal("kb.speaker_turns_import: true was not read at start")
	}
	if err := os.WriteFile(file, []byte(`{"kb":{"speaker_turns_import":false}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	bOn.setHello(Hello{})
	if !bOn.speakerTurnsImport || !svcOn.speakerTurnsImport.Load() || !(recordingHost{s: svcOn}).SpeakerTurnsImport() {
		t.Fatal("editing manager.json after start turned kb.speaker_turns_import off")
	}
}
