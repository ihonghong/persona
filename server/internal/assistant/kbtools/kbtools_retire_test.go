package kbtools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/kb"
)

func retireHostWithMemory(t *testing.T) *fakeHost {
	t.Helper()
	h := newHost(t)
	if err := h.e.Store.PutProject(&kb.Project{Slug: "proj", Name: "Proj", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err := h.e.AppendProjectMemory("proj", kb.ProjectMemoryRecord{
		ID: "pit-1", Type: kb.ProjectMemoryPitfall, Conclusion: "Stale pitfall text",
	}); err != nil {
		t.Fatal(err)
	}
	return h
}

// A retire_memory call writes the tombstone and reports it in the receipt.
func TestKBUpdateRetireMemoryReceipt(t *testing.T) {
	h := retireHostWithMemory(t)
	out, err := New(h).Tool(context.Background(), "kb_update", json.RawMessage(
		`{"kind":"projects","id":"proj","retire_memory":[{"id":"pit-1","reason":"no longer true"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `Retired 1 project memory record(s) in project "proj"`) ||
		!strings.Contains(out, "pit-1 -> tombstone memory-retired-") ||
		!strings.Contains(out, "they no longer reach snapshots or dispatches") {
		t.Fatalf("receipt missing retire details:\n%s", out)
	}
	mem, ok := h.e.ProjectMemoryForDispatch("proj", 5, 5, 5)
	if !ok || len(mem.Pitfalls) != 0 {
		t.Fatalf("pitfall still dispatched: %+v ok=%v", mem.Pitfalls, ok)
	}
}

// A bound direction lead's tombstones are stamped leader.
func TestKBUpdateRetireMemoryLeaderTag(t *testing.T) {
	h := retireHostWithMemory(t)
	h.retireFacts = CallerFacts{conversation: "lead", isLeader: true, boundProject: "proj"}
	if _, err := New(h).Tool(context.Background(), "kb_update", json.RawMessage(
		`{"kind":"projects","id":"proj","retire_memory":[{"id":"pit-1"}]}`)); err != nil {
		t.Fatal(err)
	}
	tomb := latestRetireTombstone(t, h.e, "proj")
	if tomb.Verification != kb.ProjectMemoryLeader {
		t.Fatalf("tombstone by = %q, want leader", tomb.Verification)
	}
}

// Unknown ids are listed per item under "Not retired" without failing the whole batch.
func TestKBUpdateRetireMemoryListsMissing(t *testing.T) {
	h := retireHostWithMemory(t)
	out, err := New(h).Tool(context.Background(), "kb_update", json.RawMessage(
		`{"kind":"projects","id":"proj","retire_memory":[{"id":"pit-1"},{"id":"ghost"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Retired 1") || !strings.Contains(out, "Not retired:") ||
		!strings.Contains(out, "ghost: project memory record not found") {
		t.Fatalf("partial receipt wrong:\n%s", out)
	}
}

// A denied caller fails before any tombstone is written.
func TestKBUpdateRetireMemoryScopeDenied(t *testing.T) {
	h := retireHostWithMemory(t)
	h.retireFacts = CallerFacts{conversation: "worker"} // neither main nor leader
	if _, err := New(h).Tool(context.Background(), "kb_update", json.RawMessage(
		`{"kind":"projects","id":"proj","retire_memory":[{"id":"pit-1"}]}`)); err == nil ||
		!errors.Is(err, ErrRetireForbidden) {
		t.Fatalf("denied scope error = %v", err)
	}
	mem, _ := h.e.ProjectMemoryForDispatch("proj", 5, 5, 5)
	if len(mem.Pitfalls) != 1 {
		t.Fatalf("denied call wrote a tombstone: %+v", mem.Pitfalls)
	}
}

// retire_memory is projects-only and capped at ten items.
func TestKBUpdateRetireMemoryValidation(t *testing.T) {
	h := newHost(t)
	if _, err := New(h).Tool(context.Background(), "kb_update", json.RawMessage(
		`{"kind":"chats","id":"c1","retire_memory":[{"id":"x"}]}`)); err == nil ||
		!strings.Contains(err.Error(), "only to kind=projects") {
		t.Fatalf("non-project error = %v", err)
	}
	items := make([]string, 11)
	for i := range items {
		items[i] = `{"id":"x"}`
	}
	args := `{"kind":"projects","id":"proj","retire_memory":[` + strings.Join(items, ",") + `]}`
	if _, err := New(h).Tool(context.Background(), "kb_update", json.RawMessage(args)); err == nil ||
		!strings.Contains(err.Error(), "at most 10") {
		t.Fatalf("cap error = %v", err)
	}
}

// A mixed payload retires and still applies the ordinary entity fields, with both receipts.
func TestKBUpdateRetireMemoryMixedWithFields(t *testing.T) {
	h := retireHostWithMemory(t)
	out, err := New(h).Tool(context.Background(), "kb_update", json.RawMessage(
		`{"kind":"projects","id":"proj","goal":"Ship it","retire_memory":[{"id":"pit-1"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Retired 1") || !strings.Contains(out, "Saved projects/proj.") {
		t.Fatalf("mixed receipt missing parts:\n%s", out)
	}
	p, ok := h.e.Store.Project("proj")
	if !ok || p.Goal != "Ship it" {
		t.Fatalf("ordinary field not applied: %+v ok=%v", p, ok)
	}
}

// AuthorizeRetire is the role matrix the root adapter feeds: main any project, bound lead only its exact slug,
// another lead/worker/empty caller denied. Authorization is exact stable-slug equality with no name fallback.
func TestAuthorizeRetireRoleMatrix(t *testing.T) {
	cases := []struct {
		name    string
		slug    string
		facts   CallerFacts
		wantBy  string
		wantErr bool
	}{
		{"main any project", "anything", CallerFacts{conversation: "m", isMain: true}, kb.ProjectMemoryOwner, false},
		{"bound lead slug", "proj", CallerFacts{conversation: "l", isLeader: true, boundProject: "proj"}, kb.ProjectMemoryLeader, false},
		{"bound lead display name is not a slug match", "proj", CallerFacts{conversation: "l", isLeader: true, boundProject: "Proj Name"}, "", true},
		{"upper-case slug is not normalized", "alpha", CallerFacts{conversation: "l", isLeader: true, boundProject: "ALPHA"}, "", true},
		{"normalized path value is not a slug match", "beta", CallerFacts{conversation: "l", isLeader: true, boundProject: "../beta"}, "", true},
		{"other lead", "proj", CallerFacts{conversation: "l2", isLeader: true, boundProject: "other"}, "", true},
		{"worker", "proj", CallerFacts{conversation: "w"}, "", true},
		{"no caller", "proj", CallerFacts{}, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			by, err := AuthorizeRetire(tc.slug, tc.facts)
			if tc.wantErr {
				if !errors.Is(err, ErrRetireForbidden) {
					t.Fatalf("err = %v, want ErrRetireForbidden", err)
				}
				return
			}
			if err != nil || by != tc.wantBy {
				t.Fatalf("AuthorizeRetire = %q, %v; want %q", by, err, tc.wantBy)
			}
		})
	}
}

// TestM1CrossProjectNameFallbackBlocks reproduces the three reviewer attack paths. Each must be denied and write no
// tombstone; the old findProject name/normalization fallback allowed all three.
func TestM1CrossProjectNameFallbackBlocks(t *testing.T) {
	t.Run("rename another project to the bound name", func(t *testing.T) {
		h := retireAttackHost(t)
		h.retireFacts = CallerFacts{conversation: "lead-alpha", isLeader: true, boundProject: "alpha"}
		// The lead may issue an ordinary kb_update rename on another project; that must not grant retire rights.
		if _, err := New(h).Tool(context.Background(), "kb_update", json.RawMessage(
			`{"kind":"projects","id":"beta","name":"Alpha"}`)); err != nil {
			t.Fatalf("rename failed: %v", err)
		}
		if _, err := retireTool(h, "beta", "beta-pit"); !errors.Is(err, ErrRetireForbidden) {
			t.Fatalf("renamed target retire err = %v, want forbidden", err)
		}
		assertNoTombstone(t, h, "beta")
	})

	t.Run("display name equals the bound slug", func(t *testing.T) {
		h := retireAttackHost(t)
		if err := h.e.Store.PutProject(&kb.Project{Slug: "gamma", Name: "alpha", Status: "active"}); err != nil {
			t.Fatal(err)
		}
		if err := h.e.AppendProjectMemory("gamma", kb.ProjectMemoryRecord{
			ID: "gamma-pit", Type: kb.ProjectMemoryPitfall, Conclusion: "gamma pit",
		}); err != nil {
			t.Fatal(err)
		}
		h.retireFacts = CallerFacts{conversation: "lead-alpha", isLeader: true, boundProject: "alpha"}
		if _, err := retireTool(h, "gamma", "gamma-pit"); !errors.Is(err, ErrRetireForbidden) {
			t.Fatalf("display-name collision retire err = %v, want forbidden", err)
		}
		assertNoTombstone(t, h, "gamma")
	})

	t.Run("bound value normalizes to another slug", func(t *testing.T) {
		h := retireAttackHost(t)
		h.retireFacts = CallerFacts{conversation: "lead-beta", isLeader: true, boundProject: "../beta"}
		if _, err := retireTool(h, "beta", "beta-pit"); !errors.Is(err, ErrRetireForbidden) {
			t.Fatalf("path-normalized binding retire err = %v, want forbidden", err)
		}
		assertNoTombstone(t, h, "beta")
	})
}

func retireAttackHost(t *testing.T) *fakeHost {
	t.Helper()
	h := newHost(t)
	for _, p := range []*kb.Project{
		{Slug: "alpha", Name: "Alpha", Status: "active"},
		{Slug: "beta", Name: "Beta", Status: "active"},
	} {
		if err := h.e.Store.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}
	for _, slug := range []string{"alpha", "beta"} {
		if err := h.e.AppendProjectMemory(slug, kb.ProjectMemoryRecord{
			ID: slug + "-pit", Type: kb.ProjectMemoryPitfall, Conclusion: slug + " pit",
		}); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

func retireTool(h *fakeHost, slug, id string) (string, error) {
	return New(h).Tool(context.Background(), "kb_update", json.RawMessage(
		`{"kind":"projects","id":"`+slug+`","retire_memory":[{"id":"`+id+`"}]}`))
}

func assertNoTombstone(t *testing.T, h *fakeHost, slug string) {
	t.Helper()
	for _, r := range h.e.ProjectMemory(slug, 50) {
		if r.Type == kb.ProjectMemoryRetired {
			t.Fatalf("denied retire wrote a tombstone in %s: %+v", slug, r)
		}
	}
}

func latestRetireTombstone(t *testing.T, e *kb.Engine, slug string) kb.ProjectMemoryRecord {
	t.Helper()
	all := e.ProjectMemory(slug, 50)
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].Type == kb.ProjectMemoryRetired {
			return all[i]
		}
	}
	t.Fatalf("no tombstone for %s", slug)
	return kb.ProjectMemoryRecord{}
}
