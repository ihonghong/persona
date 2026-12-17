package todolist_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todolist"
)

func TestCheapVersionReason(t *testing.T) {
	base := todolist.NewVersion(7, 2, 4, "store-a")
	for _, tc := range []struct {
		name    string
		present bool
		cached  todolist.Version
		latest  todolist.Version
		want    string
	}{
		{"no entry", false, todolist.Version{}, base, todolist.LookupCold},
		{"same", true, base, todolist.NewVersion(7, 2, 4, "store-b"), ""},
		{"rows changed", true, base, todolist.NewVersion(8, 2, 4, "store-a"), todolist.LookupRevisionRows},
		{"categories changed", true, base, todolist.NewVersion(7, 3, 4, "store-a"), todolist.LookupRevisionCategories},
		{"view changed", true, base, todolist.NewVersion(7, 2, 5, "store-a"), todolist.LookupView},
		{"revision first", true, base, todolist.NewVersion(8, 3, 5, "store-a"), todolist.LookupRevisionBoth},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := todolist.CheapVersionReason(tc.present, tc.cached, tc.latest); got != tc.want {
				t.Fatalf("reason = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCurrentLookupReason(t *testing.T) {
	cached := todolist.NewVersion(7, 2, 4, "store-a")
	current := cached
	latest := cached
	for _, tc := range []struct {
		name            string
		storeErr        bool
		cached, current todolist.Version
		latest          todolist.Version
		contextCurrent  bool
		deadlineCurrent bool
		want            string
	}{
		{"current", false, cached, current, latest, true, true, ""},
		{"store read failed", true, cached, current, latest, true, true, todolist.LookupStoreError},
		{"cached rows differ", false, cached, todolist.NewVersion(8, 2, 4, "store-a"), latest, true, true, todolist.LookupRevisionRows},
		{"cached categories differ", false, cached, todolist.NewVersion(7, 3, 4, "store-a"), latest, true, true, todolist.LookupRevisionCategories},
		{"cached view differs", false, cached, todolist.NewVersion(7, 2, 5, "store-a"), latest, true, true, todolist.LookupView},
		{"store fingerprint differs", false, cached, todolist.NewVersion(7, 2, 4, "store-b"), latest, true, true, todolist.LookupStore},
		{"context canceled", false, cached, current, latest, false, true, todolist.LookupCanceled},
		{"deadline passed", false, cached, current, latest, true, false, todolist.LookupDeadline},
		{"rows changed during read", false, cached, current, todolist.NewVersion(8, 2, 4, "store-a"), true, true, todolist.LookupRevisionRows},
		{"categories changed during read", false, cached, current, todolist.NewVersion(7, 3, 4, "store-a"), true, true, todolist.LookupRevisionCategories},
		{"view changed during read", false, cached, current, todolist.NewVersion(7, 2, 5, "store-a"), true, true, todolist.LookupView},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := todolist.CurrentLookupReason(tc.storeErr, tc.cached, tc.current, tc.latest, tc.contextCurrent, tc.deadlineCurrent); got != tc.want {
				t.Fatalf("reason = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestInputsDeadlineAndInvalidation(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	inputs := todolist.NewInputs(false)
	inputs.MarkRead(now)
	if !inputs.CurrentAt(now) || !inputs.CurrentAt(now.Add(30*time.Minute)) {
		t.Fatal("a read without a deadline should stay current from its read time")
	}
	inputs.Deadline(now.Add(time.Hour))
	inputs.Deadline(now.Add(2 * time.Hour))
	inputs.Deadline(now.Add(-time.Minute))
	if !inputs.CurrentAt(now.Add(time.Hour - time.Nanosecond)) {
		t.Fatal("the earliest future deadline did not bound the projection")
	}
	if inputs.CurrentAt(now.Add(time.Hour)) {
		t.Fatal("the deadline itself must expire the cached projection")
	}

	ctx := todolist.WithInputs(context.Background(), inputs)
	todolist.ObserveInput(ctx, "same", func(context.Context) string { return "same" })
	if reason := inputs.InvalidReason(context.Background()); reason != "" {
		t.Fatalf("unchanged input invalidated the cache: %q", reason)
	}
	todolist.ObserveInput(ctx, "before", func(context.Context) string { return "after" })
	if reason := inputs.InvalidReason(context.Background()); reason != todolist.LookupInput {
		t.Fatalf("changed input reason = %q, want %q", reason, todolist.LookupInput)
	}

	incomplete := todolist.NewInputs(false)
	incompleteCtx := todolist.WithInputs(context.Background(), incomplete)
	todolist.ObserveInput(incompleteCtx, "same", func(checkCtx context.Context) string {
		todolist.RejectInput(checkCtx)
		return "same"
	})
	if reason := incomplete.InvalidReason(context.Background()); reason != todolist.LookupIncomplete {
		t.Fatalf("incomplete validation reason = %q, want %q", reason, todolist.LookupIncomplete)
	}
	todolist.RejectInput(incompleteCtx)
	if !incomplete.Incomplete() {
		t.Fatal("RejectInput did not mark the build incomplete")
	}
}

func TestReplyAndBuildStoreReasons(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		status, body, max    int
		incomplete, canceled bool
		want                 string
	}{
		{"ok", http.StatusOK, 10, 100, false, false, ""},
		{"implicit status", 0, 10, 100, false, false, ""},
		{"error status", http.StatusInternalServerError, 10, 100, false, false, todolist.StoreStatus},
		{"empty", http.StatusOK, 0, 100, false, false, todolist.StoreEmpty},
		{"too large", http.StatusOK, 101, 100, false, false, todolist.StoreSize},
		{"incomplete", http.StatusOK, 10, 100, true, false, todolist.StoreIncomplete},
		{"canceled", http.StatusOK, 10, 100, false, true, todolist.StoreCanceled},
		{"status first", http.StatusBadGateway, 0, 100, true, true, todolist.StoreStatus},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := todolist.ReplyStoreReason(tc.status, tc.body, tc.max, tc.incomplete, tc.canceled); got != tc.want {
				t.Fatalf("reply reason = %q, want %q", got, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		name      string
		err       bool
		unchanged bool
		deadline  bool
		want      string
	}{
		{"kept", false, true, true, todolist.StoreKept},
		{"version read failed", true, false, true, todolist.StoreError},
		{"changed during build", false, false, true, todolist.StoreChanged},
		{"deadline during build", false, true, false, todolist.StoreDeadline},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := todolist.BuildStoreReason(tc.err, tc.unchanged, tc.deadline); got != tc.want {
				t.Fatalf("build reason = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCacheStatsMinuteSummaryResets(t *testing.T) {
	var stats todolist.CacheStats
	start := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	if line := stats.Record(start, todolist.LookupHit, todolist.StoreReused); line != "" {
		t.Fatalf("first request logged before a minute: %q", line)
	}
	stats.Evict()
	stats.Record(start.Add(30*time.Second), todolist.LookupRevision, todolist.StoreKept)
	if line := stats.Record(start.Add(59*time.Second), todolist.LookupHit, todolist.StoreReused); line != "" {
		t.Fatalf("request before the interval boundary logged: %q", line)
	}
	want := "todo list cache lookup_cold=1 lookup_hit=2 lookup_revision=1 store_incomplete=1 store_kept=1 store_reused=2 evictions=1"
	if got := stats.Record(start.Add(time.Minute), todolist.LookupCold, todolist.StoreIncomplete); got != want {
		t.Fatalf("summary:\n got %q\nwant %q", got, want)
	}
	if line := stats.Record(start.Add(61*time.Second), todolist.LookupHit, todolist.StoreReused); line != "" {
		t.Fatalf("reset counters logged immediately: %q", line)
	}
	next := stats.Record(start.Add(2*time.Minute), todolist.LookupHit, todolist.StoreReused)
	if want := "todo list cache lookup_hit=2 store_reused=2"; next != want {
		t.Fatalf("next window = %q, want %q", next, want)
	}
}

func TestCacheStatsCollapsesUnknownLabels(t *testing.T) {
	var stats todolist.CacheStats
	start := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	stats.Record(start, "todo title or query must never be a label", "error text must never be a label")
	got := stats.Record(start.Add(time.Minute), "", "")
	if want := "todo list cache lookup_unknown=1 store_unknown=1"; got != want {
		t.Fatalf("summary = %q, want %q", got, want)
	}
}

func TestCacheSkipReason(t *testing.T) {
	for _, tc := range []struct {
		name            string
		role            string
		extensionScoped bool
		versioned       bool
		want            string
	}{
		{"missing role is full", "", false, true, ""},
		{"full", "full", false, true, ""},
		{"extension grant", "full", true, true, todolist.SkipExtension},
		{"extension role", "extension", false, true, todolist.SkipExtension},
		{"read-only", "readonly", false, true, todolist.SkipReadOnly},
		{"answer", "answer", false, true, todolist.SkipOtherRole},
		{"link", "link", false, true, todolist.SkipOtherRole},
		{"unknown role stays fixed", "a raw role must not become a label", false, true, todolist.SkipOtherRole},
		{"unversioned full store", "full", false, false, todolist.SkipUnversioned},
		{"extension precedence over unversioned", "extension", false, false, todolist.SkipExtension},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := todolist.CacheSkipReason(tc.role, tc.extensionScoped, tc.versioned); got != tc.want {
				t.Fatalf("skip reason = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCacheStatsSkipsShareMinuteWindow(t *testing.T) {
	var stats todolist.CacheStats
	start := time.Date(2026, 12, 16, 6, 0, 0, 0, time.UTC)
	if line := stats.Record(start, todolist.LookupHit, todolist.StoreReused); line != "" {
		t.Fatalf("first request logged before a minute: %q", line)
	}
	if line := stats.RecordSkip(start.Add(30*time.Second), todolist.SkipExtension); line != "" {
		t.Fatalf("skip before the interval boundary logged: %q", line)
	}
	got := stats.RecordSkip(start.Add(time.Minute), todolist.SkipReadOnly)
	want := "todo list cache lookup_hit=1 store_reused=1 skip_extension=1 skip_readonly=1"
	if got != want {
		t.Fatalf("summary:\n got %q\nwant %q", got, want)
	}
	if line := stats.RecordSkip(start.Add(61*time.Second), "raw query or role must not be a label"); line != "" {
		t.Fatalf("reset counters logged immediately: %q", line)
	}
	next := stats.RecordSkip(start.Add(2*time.Minute), todolist.SkipUnversioned)
	if want := "todo list cache skip_unknown=1 skip_unversioned=1"; next != want {
		t.Fatalf("next window = %q, want %q", next, want)
	}
}

func TestCacheStatsRevisionDetailKeepsAggregate(t *testing.T) {
	var stats todolist.CacheStats
	start := time.Date(2026, 12, 16, 6, 0, 0, 0, time.UTC)
	stats.Record(start, todolist.LookupRevisionRows, "")
	stats.Record(start, todolist.LookupRevisionCategories, "")
	got := stats.Record(start.Add(time.Minute), todolist.LookupRevisionBoth, "")
	want := "todo list cache lookup_revision=3 lookup_revision_both=1 lookup_revision_categories=1 lookup_revision_rows=1"
	if got != want {
		t.Fatalf("summary:\n got %q\nwant %q", got, want)
	}
}

func TestObservationRefreshDue(t *testing.T) {
	prior := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) string { return prior.Add(d).Format(time.RFC3339Nano) }
	for _, tc := range []struct {
		name     string
		previous string
		next     string
		interval time.Duration
		want     bool
	}{
		{"missing previous fails open", "", at(time.Second), 10 * time.Minute, true},
		{"malformed previous fails open", "not-a-time", at(time.Second), 10 * time.Minute, true},
		{"malformed next fails open", at(0), "not-a-time", 10 * time.Minute, true},
		{"same timestamp is not due", at(0), at(0), 10 * time.Minute, false},
		{"inside interval is not due", at(0), at(2 * time.Second), 10 * time.Minute, false},
		{"exact interval boundary is due", at(0), at(10 * time.Minute), 10 * time.Minute, true},
		{"after interval is due", at(0), at(11 * time.Minute), 10 * time.Minute, true},
		{"older event is not due", at(time.Minute), at(30 * time.Second), 10 * time.Minute, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := todolist.ObservationRefreshDue(tc.previous, tc.next, tc.interval); got != tc.want {
				t.Fatalf("ObservationRefreshDue(%q, %q, %s) = %v, want %v", tc.previous, tc.next, tc.interval, got, tc.want)
			}
		})
	}
}

type projectionVersion string

func (v *projectionVersion) TodoListSourceVersion(context.Context) (string, error) {
	return string(*v), nil
}

func TestWorkspaceProjectionInvalidation(t *testing.T) {
	var cache todolist.Projection[int]
	now := time.Unix(1000, 0)
	version := projectionVersion("first")
	var writes, view uint64
	source := todolist.NewSource(&version, false, func() time.Time { return now }, func() todolist.Version {
		return todolist.NewVersion(writes, 0, view, "")
	})
	builds := 0
	label := "First"
	query := "board"
	degraded := false
	read := func(want int) {
		t.Helper()
		got, err := cache.Read(t.Context(), source, query, func(ctx context.Context) (int, error) {
			builds++
			inputs, _ := todolist.InputsFromContext(ctx)
			inputs.MarkRead(now)
			inputs.Deadline(now.Add(time.Minute))
			todolist.ObserveInput(ctx, label, func(context.Context) string { return label })
			if degraded {
				todolist.RejectInput(ctx)
			}
			return builds, nil
		})
		if err != nil || got != want {
			t.Fatalf("projection = %d, %v, want build %d", got, err, want)
		}
	}
	read(1)
	read(1)
	view++
	read(2)
	writes++
	read(3)
	version = "second"
	read(4)
	label = "Updated"
	read(5)
	query = "filtered"
	read(6)
	now = now.Add(time.Minute)
	degraded = true
	read(7)
	degraded = false
	read(8)
	read(8)
}
