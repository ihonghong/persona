package knowledge

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
)

func TestRenderKBGetMemorySection(t *testing.T) {
	st, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &kb.Engine{Store: st}
	if err := st.PutProject(&kb.Project{Slug: "proj", Name: "Proj"}); err != nil {
		t.Fatal(err)
	}
	records := []kb.ProjectMemoryRecord{
		{ID: "out-1", Type: kb.ProjectMemoryOutcome, Conclusion: "Result one", RecordedAt: "2026-12-10T01:00:00Z"},
		{ID: "dec-1", Type: kb.ProjectMemoryDecision, Question: "Store", Decision: "Postgres", RecordedAt: "2026-12-11T01:00:00Z"},
		{ID: "pit-1", Type: kb.ProjectMemoryPitfall, Conclusion: "Watch the lock", RecordedAt: "2026-12-12T01:00:00Z"},
	}
	if err := e.AppendProjectMemoryBatch("proj", records); err != nil {
		t.Fatal(err)
	}
	if _, err := e.RetireProjectMemory("proj", "pit-1", "stale", kb.ProjectMemoryOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	loc := time.FixedZone("UTC+8", 8*3600)
	d := &kb.Detail{ID: "proj", Path: st.Dir}
	out := RenderKBGet(e, kb.KindProject, d, "memory", 0, 0, loc, i18n.Default, "", nil, nil, nil)
	for _, want := range []string{
		"dec-1 · decision · 2026-12-11 · Store -> Postgres",
		"out-1 · outcome · 2026-12-10 · Result one",
		`retire_memory=[{"id": "<id>"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("memory section missing %q\n%s", want, out)
		}
	}
	if strings.Contains(out, "pit-1") || strings.Contains(out, "Watch the lock") {
		t.Fatalf("retired pitfall leaked into memory section:\n%s", out)
	}

	// Non-project kinds get an explanatory line instead of memory rows.
	other := RenderKBGet(e, kb.KindChat, d, "memory", 0, 0, loc, i18n.Default, "", nil, nil, nil)
	if !strings.Contains(other, "only for kind=projects") {
		t.Fatalf("non-project memory section = %q", other)
	}

	// Pagination: limit 1 returns the newest entry and a more hint.
	page := RenderKBGet(e, kb.KindProject, d, "memory", 1, 0, loc, i18n.Default, "", nil, nil, nil)
	if !strings.Contains(page, "dec-1") || strings.Contains(page, "out-1") || !strings.Contains(page, "offset=1") {
		t.Fatalf("memory pagination wrong:\n%s", page)
	}
}

func TestKBGetRecentCharsAcceptsMemorySection(t *testing.T) {
	sec, chars, err := KBGetRecentChars(" memory ", nil)
	if err != nil || sec != "memory" || chars != 0 {
		t.Fatalf("memory section normalization = %q %d %v", sec, chars, err)
	}
}
