package kb

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// A retired pitfall disappears from dispatch while the next pitfall fills the quota, and the tombstone keeps the
// original text and reason for audit.
func TestRetireProjectMemoryHidesRecordFromDispatchAndQuotaRefills(t *testing.T) {
	e := projectMemoryEngine(t, t.TempDir())
	putMemoryProject(t, e, "persona")
	records := []ProjectMemoryRecord{
		{ID: "pit-old", Type: ProjectMemoryPitfall, Conclusion: "Old stale cache note", RecordedAt: "2026-12-10T01:00:00Z"},
		{ID: "pit-new", Type: ProjectMemoryPitfall, Conclusion: "Current cache note", RecordedAt: "2026-12-11T01:00:00Z"},
	}
	if err := e.AppendProjectMemoryBatch("persona", records); err != nil {
		t.Fatal(err)
	}
	before, ok := e.ProjectMemoryForDispatch("persona", 5, 5, 1)
	if !ok || len(before.Pitfalls) != 1 || before.Pitfalls[0].ID != "pit-new" {
		t.Fatalf("before retire pitfalls = %+v ok=%v", before.Pitfalls, ok)
	}
	// Raise the quota so both are visible before retiring the old one.
	beforeTwo, _ := e.ProjectMemoryForDispatch("persona", 5, 5, 3)
	if len(beforeTwo.Pitfalls) != 2 {
		t.Fatalf("want 2 pitfalls before retire, got %+v", beforeTwo.Pitfalls)
	}

	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	tomb, err := e.RetireProjectMemory("persona", "pit-old", "superseded by the new cache behavior", ProjectMemoryOwner, now)
	if err != nil {
		t.Fatal(err)
	}
	if tomb.Type != ProjectMemoryRetired || tomb.SupersedesID != "pit-old" || tomb.Verification != ProjectMemoryOwner ||
		tomb.Reason != "superseded by the new cache behavior" || tomb.Conclusion != "Old stale cache note" ||
		!strings.HasPrefix(tomb.ID, "memory-retired-") || tomb.RecordedAt != now.Format(time.RFC3339Nano) {
		t.Fatalf("unexpected tombstone: %+v", tomb)
	}

	after, ok := e.ProjectMemoryForDispatch("persona", 5, 5, 3)
	if !ok {
		t.Fatal("dispatch not ok after retire")
	}
	if len(after.Pitfalls) != 1 || after.Pitfalls[0].ID != "pit-new" {
		t.Fatalf("retired pitfall still injected or quota not refilled: %+v", after.Pitfalls)
	}
	// The leader snapshot formatter must not render the tombstone itself.
	entries := FormatLeaderKBMemory("persona", after, nil, 4096)
	for _, en := range entries {
		if strings.Contains(en.Text(), "Old stale cache note") {
			t.Fatalf("tombstoned text reached leader snapshot: %q", en.Text())
		}
	}
}

// Retiring a missing id fails without writing the file.
func TestRetireProjectMemoryMissingIDWritesNothing(t *testing.T) {
	e := projectMemoryEngine(t, t.TempDir())
	putMemoryProject(t, e, "persona")
	if err := e.AppendProjectMemory("persona", ProjectMemoryRecord{
		ID: "pit-1", Type: ProjectMemoryPitfall, Conclusion: "keep me",
	}); err != nil {
		t.Fatal(err)
	}
	path := e.Store.Path(KindProject, "persona", "memory.jsonl")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.RetireProjectMemory("persona", "does-not-exist", "x", ProjectMemoryOwner, time.Now()); !errors.Is(err, ErrMemoryRecordGone) {
		t.Fatalf("missing id error = %v, want ErrMemoryRecordGone", err)
	}
	if _, err := e.RetireProjectMemory("persona", "   ", "", ProjectMemoryOwner, time.Now()); !errors.Is(err, ErrMemoryRecordGone) {
		t.Fatalf("empty id error = %v, want ErrMemoryRecordGone", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("failed retire changed memory.jsonl:\nbefore %s\nafter %s", before, after)
	}
}

// Repeating the same retire is idempotent: one tombstone line and the same tombstone id.
func TestRetireProjectMemoryIdempotent(t *testing.T) {
	e := projectMemoryEngine(t, t.TempDir())
	putMemoryProject(t, e, "persona")
	if err := e.AppendProjectMemory("persona", ProjectMemoryRecord{
		ID: "dec-1", Type: ProjectMemoryDecision, Question: "DB", Decision: "Postgres",
	}); err != nil {
		t.Fatal(err)
	}
	first, err := e.RetireProjectMemory("persona", "dec-1", "wrong choice", ProjectMemoryLeader, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	second, err := e.RetireProjectMemory("persona", "dec-1", "a different reason must not append", ProjectMemoryOwner, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != second.ID {
		t.Fatalf("repeat retire created a second tombstone: %q vs %q", first.ID, second.ID)
	}
	lines := readProjectMemoryFile(t, e, "persona")
	if len(lines) != 2 {
		t.Fatalf("memory.jsonl lines = %d, want seed + one tombstone: %+v", len(lines), lines)
	}
	if lines[1].Type != ProjectMemoryRetired || lines[1].Reason != "wrong choice" || lines[1].Verification != ProjectMemoryLeader {
		t.Fatalf("tombstone changed on repeat or wrong fields: %+v", lines[1])
	}
}

// After retiring a record, a newly written record on the same topic is injected normally; the tombstone only hides
// the exact id it names.
func TestRetireProjectMemoryThenNewSameTopicRecordWorks(t *testing.T) {
	e := projectMemoryEngine(t, t.TempDir())
	putMemoryProject(t, e, "persona")
	if err := e.AppendProjectMemory("persona", ProjectMemoryRecord{
		ID: "pit-v1", Type: ProjectMemoryPitfall, Conclusion: "old retry rule",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.RetireProjectMemory("persona", "pit-v1", "rule changed", ProjectMemoryOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := e.AppendProjectMemory("persona", ProjectMemoryRecord{
		ID: "pit-v2", Type: ProjectMemoryPitfall, Conclusion: "new retry rule with jitter",
	}); err != nil {
		t.Fatal(err)
	}
	got, ok := e.ProjectMemoryForDispatch("persona", 5, 5, 5)
	if !ok || len(got.Pitfalls) != 1 || got.Pitfalls[0].ID != "pit-v2" {
		t.Fatalf("same-topic replacement not injected: %+v ok=%v", got.Pitfalls, ok)
	}
}

// Retiring the synthesized legacy decision id hides the inline decision but keeps its outcome row.
func TestRetireProjectMemoryLegacyDecision(t *testing.T) {
	e := projectMemoryEngine(t, t.TempDir())
	putMemoryProject(t, e, "persona")
	if err := e.AppendProjectMemory("persona", ProjectMemoryRecord{
		ID: "m1", Conclusion: "shipped", Decision: "keep the cap", Reason: "bounded input",
	}); err != nil {
		t.Fatal(err)
	}
	legacyID := "m1:legacy-decision"
	if _, err := e.RetireProjectMemory("persona", legacyID, "decision reversed", ProjectMemoryOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	got, ok := e.ProjectMemoryForDispatch("persona", 5, 5, 5)
	if !ok {
		t.Fatal("dispatch not ok")
	}
	if len(got.Outcomes) != 1 || got.Outcomes[0].ID != "m1" {
		t.Fatalf("outcome must survive legacy decision retire: %+v", got.Outcomes)
	}
	if len(got.Decisions) != 0 {
		t.Fatalf("legacy decision still injected: %+v", got.Decisions)
	}
	eff := e.ProjectMemoryEffective("persona")
	for _, en := range eff {
		if en.ID == legacyID {
			t.Fatalf("retired legacy decision still listed in effective memory: %+v", eff)
		}
	}
	if _, err := e.RetireProjectMemory("persona", legacyID, "", ProjectMemoryOwner, time.Now()); err != nil {
		t.Fatalf("legacy retire must be idempotent: %v", err)
	}
}

// Lesson ids must be refused: lessons have the owner lessons route with its own chain semantics.
func TestRetireProjectMemoryRejectsLesson(t *testing.T) {
	e := projectMemoryEngine(t, t.TempDir())
	putMemoryProject(t, e, "persona")
	if err := e.AppendProjectMemory("persona", ProjectMemoryRecord{
		ID: "lesson-1", Type: ProjectMemoryLesson, Kind: LessonImprovement, Conclusion: "run the race detector",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.RetireProjectMemory("persona", "lesson-1", "", ProjectMemoryOwner, time.Now()); !errors.Is(err, ErrMemoryRetireLesson) {
		t.Fatalf("lesson retire error = %v, want ErrMemoryRetireLesson", err)
	}
	lines := readProjectMemoryFile(t, e, "persona")
	if len(lines) != 1 {
		t.Fatalf("refused lesson retire wrote a line: %+v", lines)
	}
}

// Read-only stores and reference-only projects refuse the tombstone write.
func TestRetireProjectMemoryWriteBoundaries(t *testing.T) {
	dir := t.TempDir()
	e := projectMemoryEngine(t, dir)
	putMemoryProject(t, e, "persona")
	if err := e.AppendProjectMemory("persona", ProjectMemoryRecord{
		ID: "pit-1", Type: ProjectMemoryPitfall, Conclusion: "x",
	}); err != nil {
		t.Fatal(err)
	}

	ro, err := OpenReadOnly(dir)
	if err != nil {
		t.Fatal(err)
	}
	roEngine := &Engine{Store: ro}
	if _, err := roEngine.RetireProjectMemory("persona", "pit-1", "", ProjectMemoryOwner, time.Now()); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("read-only retire error = %v, want ErrReadOnly", err)
	}

	ref := referenceOnly
	if _, err := e.ApplyUser(KindProject, "persona", UserUpdate{ProjectMode: &ref}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.RetireProjectMemory("persona", "pit-1", "", ProjectMemoryOwner, time.Now()); !errors.Is(err, ErrReferenceOnly) {
		t.Fatalf("reference-only retire error = %v, want ErrReferenceOnly", err)
	}
}

// ProjectMemoryEffective lists live records with their exact ids, newest first, and omits superseded and retired
// rows; the M1 inline decision keeps its synthesized id.
func TestProjectMemoryEffectiveListsIDs(t *testing.T) {
	e := projectMemoryEngine(t, t.TempDir())
	putMemoryProject(t, e, "persona")
	records := []ProjectMemoryRecord{
		{ID: "out-1", Type: ProjectMemoryOutcome, Conclusion: "outcome one", RecordedAt: "2026-12-10T01:00:00Z"},
		{ID: "m1", Conclusion: "legacy outcome", Decision: "legacy choice", RecordedAt: "2026-12-10T02:00:00Z"},
		{ID: "dec-1", Type: ProjectMemoryDecision, Question: "q", Decision: "c", RecordedAt: "2026-12-11T01:00:00Z"},
		{ID: "pit-old", Type: ProjectMemoryPitfall, Conclusion: "pit old", RecordedAt: "2026-12-12T01:00:00Z"},
		{ID: "pit-new", Type: ProjectMemoryPitfall, Conclusion: "pit new", SupersedesID: "pit-old", RecordedAt: "2026-12-13T01:00:00Z"},
	}
	if err := e.AppendProjectMemoryBatch("persona", records); err != nil {
		t.Fatal(err)
	}
	ids := func() []string {
		var out []string
		for _, en := range e.ProjectMemoryEffective("persona") {
			out = append(out, en.ID)
		}
		return out
	}
	// pit-old is hidden by pit-new's supersede; the other four rows (with the synthesized legacy decision) show.
	want := []string{"pit-new", "dec-1", "m1", "m1:legacy-decision", "out-1"}
	if got := ids(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("effective ids before retire = %v, want %v", got, want)
	}
	if _, err := e.RetireProjectMemory("persona", "pit-new", "stale", ProjectMemoryOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.RetireProjectMemory("persona", "dec-1", "stale", ProjectMemoryLeader, time.Now()); err != nil {
		t.Fatal(err)
	}
	wantAfter := []string{"m1", "m1:legacy-decision", "out-1"}
	if got := ids(); strings.Join(got, ",") != strings.Join(wantAfter, ",") {
		t.Fatalf("effective ids after retire = %v, want %v", got, wantAfter)
	}
	for _, en := range e.ProjectMemoryEffective("persona") {
		if en.Text == "" || en.Kind == "" || en.RecordedAt == "" {
			t.Fatalf("entry missing fields: %+v", en)
		}
	}
}
