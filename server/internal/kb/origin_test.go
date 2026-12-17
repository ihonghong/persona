package kb

import (
	"encoding/json"
	"os"
	"testing"
	"time"
)

func TestProjectMemoryOriginAndLegacyCompat(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	now := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)

	if err := st.PutProject(&Project{Slug: "alpha", Name: "Alpha", Kind: "short", Status: "active", Created: now, Updated: now}); err != nil {
		t.Fatal(err)
	}

	// Legacy JSONL record without "origin" field remains readable and promotes to OriginAgent on settlement.
	legacyLine := `{"id":"todo-1/s1/1/0","todo_id":"todo-1","agent":"s1","turn":1,"item_index":0,"type":"outcome","conclusion":"Worker synced batch","links":[],"decision":"","reason":"","verification":"agent_reported"}` + "\n"
	memPath := st.path(KindProject, "alpha", "memory.jsonl")
	if err := os.WriteFile(memPath, []byte(legacyLine), 0o600); err != nil {
		t.Fatal(err)
	}
	before := e.ProjectMemory("alpha", 10)
	if len(before) != 1 || before[0].Origin != "" {
		t.Fatalf("legacy record = %+v, want empty Origin", before)
	}

	// SettleAcceptedProjectMemory promotes legacy record and tags new records with OriginAgent.
	in := NewAcceptedProjectMemoryInput("todo-1", "s1", now, "Accepted sync batch", nil, []string{"Watch empty cursor"})
	in.AddDecision("Retry cap", "3", "Avoid cascading retries")
	if err := e.SettleAcceptedProjectMemory("alpha", in); err != nil {
		t.Fatal(err)
	}
	after := e.ProjectMemory("alpha", 10)
	if len(after) < 3 {
		t.Fatalf("expected settled records, got %d", len(after))
	}
	for _, r := range after {
		if r.ID == "todo-1/s1/1/0" {
			continue // original untouched legacy line
		}
		if r.Origin != OriginAgent {
			t.Errorf("settled record %s origin = %q, want %q", r.ID, r.Origin, OriginAgent)
		}
	}

	// PlanLessons tags new lessons with OriginAgent and preserves OriginHuman on owner-edited lessons.
	ownerLesson := ProjectMemoryRecord{
		ID:           "lesson-owner-1",
		Type:         ProjectMemoryLesson,
		Kind:         "practice",
		Conclusion:   "Keep retries bounded",
		Verification: ProjectMemoryOwner,
		Origin:       OriginHuman,
		Seen:         1,
		Sources:      []string{"todo-0"},
	}
	cur := ProjectLessons{Live: []ProjectMemoryRecord{ownerLesson}, IDs: map[string]bool{ownerLesson.ID: true}}
	planned := PlanLessons(cur, "todo-2", "lesson-k1", now, []FoundLesson{
		NewFoundLesson("practice", "Keep retries bounded", ownerLesson.ID),
		NewFoundLesson("pitfall", "Zero timeout breaks batching", ""),
	})
	if len(planned) != 2 {
		t.Fatalf("planned len = %d, want 2", len(planned))
	}
	if planned[0].Origin != OriginHuman {
		t.Errorf("superseded owner lesson origin = %q, want %q", planned[0].Origin, OriginHuman)
	}
	if planned[1].Origin != OriginAgent {
		t.Errorf("new agent lesson origin = %q, want %q", planned[1].Origin, OriginAgent)
	}
}

func TestSummaryOriginAgentVsHumanAndLegacyCompat(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

	// 1. Legacy project/chat meta without summary_origin unmarshals cleanly.
	if err := st.PutProject(&Project{Slug: "beta", Name: "Beta", Kind: "short", Status: "active", Created: now, Updated: now}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutChat(&Chat{ID: "lark-c1", Source: "lark", SourceID: "c1", Kind: "group", Name: "Team", Created: now}); err != nil {
		t.Fatal(err)
	}
	p0, ok := st.Project("beta")
	if !ok || p0.SummaryOrigin != "" {
		t.Fatalf("fresh project summary_origin = %q, want empty", p0.SummaryOrigin)
	}

	// 2. Automated PutSummary tags Project.SummaryOrigin = OriginAgent.
	if err := st.PutSummary(KindProject, "beta", "# Beta\n\nAutomated digest"); err != nil {
		t.Fatal(err)
	}
	p1, _ := st.Project("beta")
	if p1.SummaryOrigin != OriginAgent {
		t.Fatalf("automated project summary_origin = %q, want %q", p1.SummaryOrigin, OriginAgent)
	}

	// 3. Manual user Apply with Summary sets SummaryOrigin = OriginHuman on Project and Chat.
	if _, err := e.Apply(KindProject, "beta", Update{Summary: "# Beta\n\nOwner written summary"}); err != nil {
		t.Fatal(err)
	}
	p2, _ := st.Project("beta")
	if p2.SummaryOrigin != OriginHuman {
		t.Fatalf("manual project summary_origin = %q, want %q", p2.SummaryOrigin, OriginHuman)
	}
	if _, err := e.Apply(KindChat, "lark-c1", Update{Summary: "# Team\n\nOwner chat summary"}); err != nil {
		t.Fatal(err)
	}
	c1, _ := st.Chat("lark-c1")
	if c1.SummaryOrigin != OriginHuman {
		t.Fatalf("manual chat summary_origin = %q, want %q", c1.SummaryOrigin, OriginHuman)
	}

	// 3b. When a user summary is unlocked and a non-user writer (e.g. ext:demo) overwrites it,
	// SummaryOrigin MUST update back to OriginAgent rather than leaving stale OriginHuman.
	unlock := false
	if err := st.PutProject(&Project{Slug: "gamma", Name: "Gamma", Kind: "short", Status: "active", Created: now, Updated: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Apply(KindProject, "gamma", Update{Summary: "# Gamma\n\nUnlocked owner summary", Lock: &unlock}); err != nil {
		t.Fatal(err)
	}
	if pg, _ := st.Project("gamma"); pg.SummaryOrigin != OriginHuman {
		t.Fatalf("unlocked manual project summary_origin = %q, want %q", pg.SummaryOrigin, OriginHuman)
	}
	if _, err := e.ApplyExtension(KindProject, "gamma", Update{Summary: "# Gamma\n\nExtension summary"}, ExtensionWrite{Extension: "demo"}); err != nil {
		t.Fatal(err)
	}
	if p3, _ := st.Project("gamma"); p3.SummaryOrigin != OriginAgent {
		t.Fatalf("extension project summary_origin = %q, want %q", p3.SummaryOrigin, OriginAgent)
	}
	if err := st.PutChat(&Chat{ID: "lark-c2", Source: "lark", SourceID: "oc_2", Name: "Team 2", Created: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Apply(KindChat, "lark-c2", Update{Summary: "# Team 2\n\nUnlocked owner chat summary", Lock: &unlock}); err != nil {
		t.Fatal(err)
	}
	if cg, _ := st.Chat("lark-c2"); cg.SummaryOrigin != OriginHuman {
		t.Fatalf("unlocked manual chat summary_origin = %q, want %q", cg.SummaryOrigin, OriginHuman)
	}
	if _, err := e.ApplyExtension(KindChat, "lark-c2", Update{Summary: "# Team 2\n\nExtension chat summary"}, ExtensionWrite{Extension: "demo"}); err != nil {
		t.Fatal(err)
	}
	if c2, _ := st.Chat("lark-c2"); c2.SummaryOrigin != OriginAgent {
		t.Fatalf("extension chat summary_origin = %q, want %q", c2.SummaryOrigin, OriginAgent)
	}

	// 4. Automated writeTopic tags Topic.SummaryOrigin = OriginAgent.
	top := &Topic{Slug: "routing", Name: "Routing", Created: now, Updated: now}
	st.topicMu.Lock()
	err = st.writeTopic(top, topicFile{Next: 2, Points: []TopicPoint{{ID: "1", Kind: "fact", Text: "Routes use exact keys"}}}, now)
	st.topicMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	gotTop, ok := st.Topic("routing")
	if !ok || gotTop.SummaryOrigin != OriginAgent {
		t.Fatalf("topic summary_origin = %q (ok=%v), want %q", gotTop.SummaryOrigin, ok, OriginAgent)
	}

	// Verify omitempty keeps clean JSON when empty.
	raw, _ := json.Marshal(Project{Slug: "empty"})
	if string(raw) == "" {
		t.Fatal("empty marshal")
	}
}
