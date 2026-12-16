package kb

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Synthetic, fully generic English fixtures for the tier-quota search tests. Every name, word and line is
// invented; no real person, account or vendor term appears.

func tierTestEngine(t testing.TB) (*Engine, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	return &Engine{Store: st}, dir
}

func tierWrite(t testing.TB, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", rel, err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

func tierRepeatLine(prefix, word string, n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "%s line %04d containing %s\n", prefix, i, word)
	}
	return b.String()
}

func tierLayerCounts(hits []tieredHit) (original, derived int) {
	for _, h := range hits {
		if h.Layer == layerDerived {
			derived++
		} else {
			original++
		}
	}
	return original, derived
}

func TestSearchLayerOfClassification(t *testing.T) {
	cases := []struct {
		rel  string
		want int
	}{
		{"topics/topic-alpha/summary.md", layerDerived},
		{"projects/proj-beta/summary.md", layerDerived},
		{"projects/proj-beta/log.md", layerDerived},
		{"topics/topic-alpha/meta.json", layerOriginal},
		{"projects/proj-beta/meta.json", layerOriginal},
		{"topics/topic-alpha/points.json", layerOriginal}, // bookkeeping, not searched, but not a derived page
		{"chats/chat-gamma/messages/2026-01-15.md", layerOriginal},
		{"chats/chat-gamma/summary.md", layerOriginal},
		{"chats/chat-gamma/meta.json", layerOriginal},
		{"recordings/rec-delta/transcript.md", layerOriginal},
		{"recordings/rec-delta/minutes.md", layerOriginal},
		{"docs/doc-epsilon.json", layerOriginal},
		{"meetings/mtg-zeta.json", layerOriginal},
		{"/outside/data/notes/standup.md", layerOriginal}, // ExtraDirs notes are primary notes
	}
	for _, tc := range cases {
		if got := searchLayerOf(tc.rel); got != tc.want {
			t.Errorf("searchLayerOf(%q) = %d, want %d", tc.rel, got, tc.want)
		}
	}
	if searchLayerTag(layerOriginal) != "[original]" || searchLayerTag(layerDerived) != "[derived]" {
		t.Fatalf("layer tags changed: %q %q", searchLayerTag(layerOriginal), searchLayerTag(layerDerived))
	}
}

// inversionWords are ten distinct generic query terms, each with a derived topic page that floods matching lines
// (the old scan order let those pages fill the cap first) and a small set of original chat day lines.
var inversionWords = []string{
	"falcon", "harbor", "lantern", "meadow", "quartz",
	"raven", "saffron", "timber", "umber", "willow",
}

func buildInversionCorpus(t *testing.T) (*Engine, string) {
	t.Helper()
	e, dir := tierTestEngine(t)
	for _, w := range inversionWords {
		var topic strings.Builder
		fmt.Fprintf(&topic, "# Topic %s field notes\n\n", w)
		for i := 0; i < 24; i++ {
			fmt.Fprintf(&topic, "- [decision] derived %s digest line %02d: the curated summary repeats the %s finding.\n", w, i, w)
		}
		tierWrite(t, dir, filepath.Join(KindTopic, "topic-"+w, "summary.md"), topic.String())

		var chat strings.Builder
		fmt.Fprintf(&chat, "# Chat %s channel day\n\n", w)
		for i := 0; i < 8; i++ {
			fmt.Fprintf(&chat, "2026-01-15 09:%02d user: original chat line %d about %s and the field report.\n", i, i, w)
		}
		tierWrite(t, dir, filepath.Join(KindChat, "chat-"+w, "messages", "2026-01-15.md"), chat.String())
	}
	return e, dir
}

// A flood from either of two entities cannot displace the other or
// exceed the entity cap, even with unused slots.
func TestSearchTieredInversionRegression(t *testing.T) {
	e, _ := buildInversionCorpus(t)
	for _, w := range inversionWords {
		rep := e.searchTiered(w, true, 10, nil)
		if o, d := tierLayerCounts(rep.Hits); o != 3 || d != 3 {
			t.Fatalf("query %q: original=%d derived=%d, want 3 of each", w, o, d)
		}
		text := FormatSearchReport(rep)
		if !strings.Contains(text, "[original]") || !strings.Contains(text, "[derived]") || !strings.Contains(text, w) {
			t.Fatalf("missing layer or query term: %s", text)
		}
	}
}

// TestSearchTieredQuotaFloorKeepsDerivedAgainstOriginalFlood: a flood of original chat lines cannot eat the two
// guaranteed derived slots.
func TestSearchTieredQuotaFloorKeepsDerivedAgainstOriginalFlood(t *testing.T) {
	e, dir := tierTestEngine(t)
	const w = "zephyr"
	tierWrite(t, dir, filepath.Join(KindTopic, "topic-zephyr", "summary.md"),
		strings.Repeat("- derived zephyr curated note\n", 6))
	for c := 0; c < 12; c++ {
		date := time.Date(2026, 1, 1+c, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
		tierWrite(t, dir,
			filepath.Join(KindChat, fmt.Sprintf("chat-flood-%02d", c), "messages", date+".md"),
			tierRepeatLine("original zephyr flood chat", w, 60))
	}
	rep := e.searchTiered(w, true, 8, nil)
	o, d := tierLayerCounts(rep.Hits)
	if len(rep.Hits) != 8 {
		t.Fatalf("got %d hits, want 8", len(rep.Hits))
	}
	if d != 2 {
		t.Fatalf("derived slots = %d, want the floor of 2 despite the original flood", d)
	}
	if o != 6 {
		t.Fatalf("original slots = %d, want 6", o)
	}
}

// TestSearchTieredQuotaCapDerivedShare: a flood of derived summaries and logs cannot eat the original quota; the
// derived share stays at <= 25% (and the floor of two is satisfied at small limits).
func TestSearchTieredQuotaCapDerivedShare(t *testing.T) {
	e, dir := tierTestEngine(t)
	const w = "quill"
	for i := 0; i < 20; i++ {
		tierWrite(t, dir, filepath.Join(KindTopic, fmt.Sprintf("topic-quill-%02d", i), "summary.md"),
			tierRepeatLine("derived topic quill digest", w, 80))
		tierWrite(t, dir, filepath.Join(KindProject, fmt.Sprintf("proj-quill-%02d", i), "summary.md"),
			tierRepeatLine("derived project summary quill", w, 40))
		tierWrite(t, dir, filepath.Join(KindProject, fmt.Sprintf("proj-quill-%02d", i), "log.md"),
			tierRepeatLine("derived project log quill", w, 30))
	}
	for c := 0; c < 30; c++ {
		date := fmt.Sprintf("2026-02-%02d", c%28+1)
		tierWrite(t, dir, filepath.Join(KindChat, fmt.Sprintf("chat-quill-%02d", c), "messages", date+".md"),
			tierRepeatLine("original chat quill record", w, 40))
	}

	rep40 := e.searchTiered(w, true, 40, nil)
	o40, d40 := tierLayerCounts(rep40.Hits)
	if d40 > 40/4 {
		t.Fatalf("limit 40: derived=%d exceeds 25%% cap 10", d40)
	}
	if d40 != 10 || o40 != 30 || len(rep40.Hits) != 40 {
		t.Fatalf("limit 40 counts original=%d derived=%d total=%d, want 30/10/40", o40, d40, len(rep40.Hits))
	}

	rep100 := e.searchTiered(w, true, 100, nil)
	o100, d100 := tierLayerCounts(rep100.Hits)
	if d100 > 100/4 {
		t.Fatalf("limit 100: derived=%d exceeds 25%% cap 25", d100)
	}
	if d100 != 25 || o100 != 75 || len(rep100.Hits) != 100 {
		t.Fatalf("limit 100 counts original=%d derived=%d total=%d, want 75/25/100", o100, d100, len(rep100.Hits))
	}

	// Small limit: the floor of two binds and stays within the result.
	rep8 := e.searchTiered(w, true, 8, nil)
	_, d8 := tierLayerCounts(rep8.Hits)
	if d8 != 2 {
		t.Fatalf("limit 8: derived=%d, want floor 2", d8)
	}
}

// TestSearchTieredQuotaBackfill: when one layer has too few hits its unused quota backfills the other layer so the
// result stays as full as the corpus allows.
func TestSearchTieredQuotaBackfill(t *testing.T) {
	t.Run("derived only fills all slots", func(t *testing.T) {
		e, dir := tierTestEngine(t)
		tierWrite(t, dir, filepath.Join(KindTopic, "topic-drift", "summary.md"),
			"derived driftwood point one\nderived driftwood point two\nderived driftwood point three\n")
		rep := e.searchTiered("driftwood", true, 10, nil)
		o, d := tierLayerCounts(rep.Hits)
		if o != 0 || d != 3 || len(rep.Hits) != 3 {
			t.Fatalf("counts original=%d derived=%d total=%d, want 0/3/3", o, d, len(rep.Hits))
		}
	})
	t.Run("one chat stays capped", func(t *testing.T) {
		e, dir := tierTestEngine(t)
		tierWrite(t, dir, filepath.Join(KindChat, "chat-drift", "messages", "2026-01-10.md"),
			tierRepeatLine("original driftwood chat", "driftwood", 5))
		rep := e.searchTiered("driftwood", true, 10, nil)
		o, d := tierLayerCounts(rep.Hits)
		if o != 3 || d != 0 || len(rep.Hits) != 3 {
			t.Fatalf("counts original=%d derived=%d total=%d, want 3/0/3", o, d, len(rep.Hits))
		}
	})
	t.Run("limit one is original-first boundary", func(t *testing.T) {
		e, dir := tierTestEngine(t)
		tierWrite(t, dir, filepath.Join(KindTopic, "topic-one", "summary.md"), "derived single lantern\n")
		tierWrite(t, dir, filepath.Join(KindChat, "chat-one", "messages", "2026-01-10.md"), "original single lantern\n")
		rep := e.searchTiered("lantern", true, 1, nil)
		if len(rep.Hits) != 1 || rep.Hits[0].Layer != layerOriginal {
			t.Fatalf("limit 1 hit = %+v, want the original record", rep.Hits)
		}
	})
}

// TestSearchTieredSmallLimitKeepsAnOriginal pins the refined small-limit boundary: at limit 2-3 the derived cap
// is half the slots (derivedQuota = min(max(limit/4, 2), limit/2)), so a tiny result keeps an original when a topic also matches.
func TestSearchTieredSmallLimitKeepsAnOriginal(t *testing.T) {
	e, dir := tierTestEngine(t)
	tierWrite(t, dir, filepath.Join(KindTopic, "topic-small", "summary.md"),
		"derived smallterm line one\nderived smallterm line two\nderived smallterm line three\n")
	tierWrite(t, dir, filepath.Join(KindChat, "chat-small", "messages", "2026-01-10.md"),
		"original smallterm chat line one\noriginal smallterm chat line two\n")
	for _, limit := range []int{2, 3} {
		rep := e.searchTiered("smallterm", true, limit, nil)
		o, d := tierLayerCounts(rep.Hits)
		if len(rep.Hits) != limit {
			t.Fatalf("limit %d: got %d hits, want %d", limit, len(rep.Hits), limit)
		}
		if o < 1 || d > limit/2 {
			t.Fatalf("limit %d: counts original=%d derived=%d; want at least one original and derived <= %d", limit, o, d, limit/2)
		}
	}
}

// TestSearchTieredFallbackOrdering checks the relaxed OR order: matched-word count first, then recency, with the
// fallback marker visible in the rendered tool output.
func TestSearchTieredFallbackOrdering(t *testing.T) {
	t.Run("word-count tie falls back to recency", func(t *testing.T) {
		e, dir := tierTestEngine(t)
		tierWrite(t, dir, filepath.Join(KindChat, "chat-old", "messages", "2026-01-01.md"),
			"old review line amber only\namber appears in the old notes too\n")
		tierWrite(t, dir, filepath.Join(KindChat, "chat-new", "messages", "2026-02-01.md"),
			"new review line cobalt only\ncobalt appears in the new notes too\n")
		rep := e.searchTiered("amber cobalt", true, 10, nil)
		if !rep.Fallback {
			t.Fatal("multi-word AND with zero same-line matches must set Fallback")
		}
		if len(rep.Hits) < 2 {
			t.Fatalf("fallback returned %d hits", len(rep.Hits))
		}
		if rep.Hits[0].WordHits != 1 || !strings.Contains(rep.Hits[0].Path, "2026-02-01") {
			t.Fatalf("newer hit should lead on the word-count tie: %+v", rep.Hits[0])
		}
		if !strings.Contains(FormatSearchReport(rep), "[fallback]") {
			t.Fatal("rendered output must carry the [fallback] marker")
		}
	})

	t.Run("more matched words beats newer recency", func(t *testing.T) {
		e, dir := tierTestEngine(t)
		tierWrite(t, dir, filepath.Join(KindChat, "chat-wc-old", "messages", "2026-01-01.md"),
			"alpha bravo paired in an old note\nalpha alone in another old line\n")
		tierWrite(t, dir, filepath.Join(KindChat, "chat-wc-new", "messages", "2026-03-01.md"),
			"charlie alone in a brand new note\n")
		rep := e.searchTiered("alpha bravo charlie", true, 10, nil)
		if !rep.Fallback {
			t.Fatal("want relaxed fallback for the three-word query")
		}
		if rep.Hits[0].WordHits != 2 || !strings.Contains(rep.Hits[0].Path, "2026-01-01") {
			t.Fatalf("two-word old line must rank first: %+v", rep.Hits[0])
		}
		if rep.Hits[1].WordHits != 1 || !strings.Contains(rep.Hits[1].Path, "2026-03-01") {
			t.Fatalf("among one-word hits the newest must lead: %+v", rep.Hits[1])
		}
	})
}

// fallbackSampleQueries are synthetic multi-word queries whose words are distributed across lines so the
// all-words same-line AND match is empty but the relaxed OR match covers them.
var fallbackSampleQueries = [][]string{
	{"kestrel", "marlin"}, {"okapi", "quokka"}, {"tapir", "vicuna"}, {"wombat", "xenops"},
	{"alpaca", "bison"}, {"cobra", "dingo"}, {"ferret", "gecko"}, {"heron", "ibis"},
	{"jacana", "koala"}, {"lemur", "narwhal"}, {"ocelot", "panda"}, {"quail", "rabbit"},
	{"salmon", "toucan"}, {"urchin", "viper"}, {"walrus", "yak"}, {"zebra", "addax"},
	{"badger", "camel"}, {"donkey", "elk"}, {"falcon", "gazelle"}, {"hedgehog", "iguana"},
}

// TestSearchTieredFallbackSampleSet is the fallback sample set: every covered multi-word query degrades to OR
// with a marker, and the post-fallback zero-hit rate stays at or below 10% (one deliberately absent query in 22).
func TestSearchTieredFallbackSampleSet(t *testing.T) {
	e, dir := tierTestEngine(t)
	for qi, q := range fallbackSampleQueries {
		var sb strings.Builder
		for wi, w := range q {
			fmt.Fprintf(&sb, "sample %d word %d: synthetic %s record line for the corpus\n", qi, wi, w)
		}
		date := time.Date(2026, 1, 1+qi%28, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
		tierWrite(t, dir,
			filepath.Join(KindChat, fmt.Sprintf("chat-sample-%02d", qi), "messages", date+".md"), sb.String())
	}
	absent := []string{"zzz-absent-one", "zzz-absent-two"}

	total := len(fallbackSampleQueries) + 1
	zero := 0
	for _, q := range fallbackSampleQueries {
		rep := e.searchTiered(strings.Join(q, " "), true, 10, nil)
		if len(rep.Hits) == 0 {
			zero++
			t.Errorf("sample query %v returned no hits after fallback", q)
			continue
		}
		if !rep.Fallback {
			t.Errorf("sample query %v should be marked fallback", q)
		}
		if !strings.Contains(FormatSearchReport(rep), "[fallback]") {
			t.Errorf("sample query %v rendered output lacks fallback marker", q)
		}
	}
	repAbsent := e.searchTiered(strings.Join(absent, " "), true, 10, nil)
	if len(repAbsent.Hits) != 0 {
		t.Fatalf("all-absent query should have no hits, got %d", len(repAbsent.Hits))
	}
	zero++ // the deliberately all-absent query

	rate := float64(zero) / float64(total)
	t.Logf("fallback sample set: %d queries, %d zero after relaxation, zero-hit rate=%.1f%%", total, zero, rate*100)
	if rate > 0.10 {
		t.Fatalf("post-fallback zero-hit rate %.1f%% exceeds the 10%% bound", rate*100)
	}

	// Single-word queries never take the multi-word relaxation path.
	if repSingle := e.searchTiered("synthetic", true, 10, nil); repSingle.Fallback || len(repSingle.Hits) == 0 {
		t.Fatalf("single-word present query: fallback=%v hits=%d, want plain AND hits", repSingle.Fallback, len(repSingle.Hits))
	}
	repSingleMissing := e.searchTiered("zzz-no-such-single-word", true, 10, nil)
	if repSingleMissing.Fallback || len(repSingleMissing.Hits) != 0 {
		t.Fatalf("single-word missing query: fallback=%v hits=%d, want empty non-fallback", repSingleMissing.Fallback, len(repSingleMissing.Hits))
	}
}

// TestFormatSearchReportTags pins the exact tool-output contract the assistant root's kb_search case renders.
func TestFormatSearchReportTags(t *testing.T) {
	rep := searchReport{
		Query:    "alpha beta",
		Words:    []string{"alpha", "beta"},
		Fallback: true,
		Hits: []tieredHit{
			{Hit: Hit{Path: "chats/chat-x/messages/2026-01-01.md", Line: "alpha beta original line"}, Layer: layerOriginal, WordHits: 2},
			{Hit: Hit{Path: "topics/topic-x/summary.md", Line: "alpha beta derived line"}, Layer: layerDerived, WordHits: 2},
		},
	}
	text := FormatSearchReport(rep)
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("rendered %d lines, want fallback notice + 2 hits: %q", len(lines), text)
	}
	if !strings.HasPrefix(lines[0], "[fallback]") {
		t.Errorf("line 0 = %q, want [fallback] notice", lines[0])
	}
	if !strings.HasPrefix(lines[1], "[original] chats/chat-x/messages/2026-01-01.md: ") {
		t.Errorf("line 1 = %q, want [original] path: line", lines[1])
	}
	if !strings.HasPrefix(lines[2], "[derived] topics/topic-x/summary.md: ") {
		t.Errorf("line 2 = %q, want [derived] path: line", lines[2])
	}

	legacy := FormatSearchHits([]Hit{{Path: "docs/note.json", Line: "plain line"}})
	if legacy != "docs/note.json: plain line\n" {
		t.Fatalf("FormatSearchHits = %q, want the historical path: line format", legacy)
	}
}

func TestDerivedQuotaBoundaries(t *testing.T) {
	cases := []struct {
		limit, available, want int
	}{
		{0, 10, 0},
		{1, 10, 0},
		{2, 10, 1},
		{3, 10, 1},
		{4, 10, 2},
		{7, 10, 2},
		{8, 10, 2},
		{10, 10, 2},
		{11, 10, 2},
		{12, 10, 3},
		{40, 100, 10},
		{100, 100, 25},
		{40, 1, 10}, // the cap is the quota; the caller cuts it to the available count
	}
	for _, tc := range cases {
		if got := derivedQuota(tc.limit, tc.available); got != tc.want {
			t.Errorf("derivedQuota(limit=%d, available=%d) = %d, want %d", tc.limit, tc.available, got, tc.want)
		}
	}
}

// Count visible matches beyond the rendered page, but never build an unbounded tool header.
func TestSearchCoverageBounded(t *testing.T) {
	e := testEngine(t, nil)
	for i := range 60 {
		if err := e.Store.PutItem(&Item{Kind: KindDoc, ID: fmt.Sprintf("doc-%03d", i), Title: "stubtoken"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, kind := range []string{"", KindDoc} {
		_, n, ids, cut := e.SearchCoverageText("stubtoken", kind, false, 1, nil)
		if n != 60 || len(ids) != 50 || !cut {
			t.Fatalf("%q: count=%d ids=%d cut=%t", kind, n, len(ids), cut)
		}
	}
	if err := e.Store.PutItem(&Item{Kind: KindEvent, ID: "legacy", Title: "calendartoken"}); err != nil {
		t.Fatal(err)
	}
	if _, n, ids, _ := e.SearchCoverageText("calendartoken", KindEvent, false, 10, nil); n != 1 || len(ids) != 0 {
		t.Fatal(n, ids)
	}
}

func TestSearchCoverageTextP95Budget(t *testing.T) {
	e := buildTierPerfEngine(t)
	for _, kind := range []string{"", KindTopic} {
		samples := make([]time.Duration, 100)
		for i := range samples {
			start := time.Now()
			text, n, ids, cut := e.SearchCoverageText(tierPerfTerm, kind, true, 10, nil)
			samples[i] = time.Since(start)
			if kind == "" && (!strings.Contains(text, "[original]") || !strings.Contains(text, "[derived]")) {
				t.Fatal("a full layer starved the other layer")
			}
			if !cut || n != 500 || len(ids) > 50 || len(text) > 8192 || strings.Count(text, "\n") != 10 {
				t.Fatalf("kind=%q count=%d ids=%d bytes=%d cut=%t", kind, n, len(ids), len(text), cut)
			}
		}
		p95 := tierP95(samples)
		t.Logf("SearchCoverageText kind=%q samples=%d p95=%s", kind, len(samples), p95)
		if p95 > 100*time.Millisecond {
			t.Fatalf("coverage P95 exceeded 100ms: %s", p95)
		}
	}
}
