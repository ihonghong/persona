package codexspare

import (
	"reflect"
	"testing"
)

type fakePort struct {
	abandoned []string
	locked    []string
}

func (f *fakePort) AbandonFreshStart(id string) { f.abandoned = append(f.abandoned, id) }
func (f *fakePort) Lock(id string) func()       { f.locked = append(f.locked, id); return func() {} }

func TestBeforeColdStartDropsRecycledAdoptedSpare(t *testing.T) {
	f := &fakePort{}
	if got := BeforeColdStart(f, false, "codex", "spare-id"); got != "" {
		t.Fatalf("BeforeColdStart returned %q, want an empty id", got)
	}
	if !reflect.DeepEqual(f.abandoned, []string{"spare-id"}) {
		t.Fatalf("abandoned = %v, want [spare-id]", f.abandoned)
	}
}

func TestBeforeColdStartKeepsResumeAndOtherAgents(t *testing.T) {
	for _, tt := range []struct {
		resume bool
		agent  string
		id     string
	}{
		{resume: true, agent: "codex", id: "spare-id"},
		{resume: false, agent: "claude", id: "spare-id"},
		{resume: false, agent: "codex", id: ""},
	} {
		f := &fakePort{}
		if got := BeforeColdStart(f, tt.resume, tt.agent, tt.id); got != tt.id {
			t.Fatalf("BeforeColdStart(%v, %q, %q) = %q, want %q", tt.resume, tt.agent, tt.id, got, tt.id)
		}
		if len(f.abandoned) != 0 {
			t.Fatalf("BeforeColdStart(%v, %q, %q) abandoned %v", tt.resume, tt.agent, tt.id, f.abandoned)
		}
	}
}

func TestLockForTakesTheFinalConversationLock(t *testing.T) {
	f := &fakePort{}
	unlock := LockFor(f, "spare-id", "new-id")
	unlock()
	if !reflect.DeepEqual(f.locked, []string{"new-id"}) {
		t.Fatalf("locked = %v, want [new-id]", f.locked)
	}

	f = &fakePort{}
	unlock = LockFor(f, "same-id", "same-id")
	unlock()
	if len(f.locked) != 0 {
		t.Fatalf("LockFor locked %v when the id did not change", f.locked)
	}
}

// TestFreshSendAfterRecycledAdoptedSpare models the full path: the send holds
// the adopted spare's id and its lifecycle lock, the spare is recycled, the
// fresh start drops the never-run id, and the final lock names the new id.
func TestFreshSendAfterRecycledAdoptedSpare(t *testing.T) {
	f := &fakePort{}
	const spareID = "spare-id"
	const newID = "new-id"
	lockedID := spareID

	id := BeforeColdStart(f, false, "codex", spareID)
	if id != "" {
		t.Fatalf("recycled spare id survived the fresh-start guard: %q", id)
	}
	id = newID
	unlock := LockFor(f, lockedID, id)
	unlock()

	if !reflect.DeepEqual(f.abandoned, []string{spareID}) {
		t.Fatalf("abandoned = %v, want [%s]", f.abandoned, spareID)
	}
	if !reflect.DeepEqual(f.locked, []string{newID}) {
		t.Fatalf("locked = %v, want [%s]", f.locked, newID)
	}
}
