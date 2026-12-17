package orca

import (
	"testing"
	"time"
)

func TestBookNoteClosedAndPersonaID(t *testing.T) {
	b := OpenBook("")
	now := time.Unix(1_700_000_000, 0)
	provider := "3029711c-1234-5678-90ab-cdef12345678"
	e := b.Note(Entry{Orca: "oc1", Agent: "claude", Provider: provider, Cwd: "/p"}, now)
	if e.Persona != provider {
		t.Fatalf("claude provider id = %q", e.Persona)
	}
	// A second note keeps the assigned persona id.
	e2 := b.Note(Entry{Orca: "oc1", Agent: "codex", Provider: "cx", Title: "T"}, now.Add(time.Minute))
	if e2.Persona != provider || e2.Title != "T" {
		t.Fatalf("second note = %+v", e2)
	}
	open := map[string]bool{}
	taken := map[string]string{}
	closed := b.Closed(open, taken, now.Add(2*time.Hour))
	if len(closed) != 1 || closed[0].Orca != "oc1" {
		t.Fatalf("closed = %+v", closed)
	}
}

func TestPersonaIDPrefersStartedPrefix(t *testing.T) {
	if got := PersonaID("persona-abc123", "codex", ""); got != "abc123" {
		t.Fatalf("started prefix id = %q", got)
	}
	// An Orca id that is not a runtime id and has no usable provider gets the orca- fallback.
	if got := PersonaID("oc/x", "codex", ""); got != "orca-oc/x" {
		t.Fatalf("fallback id = %q", got)
	}
	// A plain runtime-shaped Orca id is used as-is.
	if got := PersonaID("oc-x", "codex", ""); got != "oc-x" {
		t.Fatalf("runtime id = %q", got)
	}
}

func TestEntryChangedIgnoresSeen(t *testing.T) {
	a := Entry{Orca: "o", Seen: 1}
	b := Entry{Orca: "o", Seen: 2}
	if EntryChanged(a, b) {
		t.Fatal("Seen alone is not a change")
	}
	b.Title = "x"
	if !EntryChanged(a, b) {
		t.Fatal("title change must be detected")
	}
}
