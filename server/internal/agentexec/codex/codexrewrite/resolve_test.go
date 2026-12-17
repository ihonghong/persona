package codexrewrite

import (
	"slices"
	"testing"
)

func TestRolloutID(t *testing.T) {
	for _, tc := range []struct {
		path string
		want string
	}{
		{"/h/.codex/sessions/2026/01/02/rollout-2026-01-02T03-04-05-0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b.jsonl", "0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"},
		{"/h/.codex/archived_sessions/rollout-2026-01-02T03-04-05-0199A1B2-C3D4-7E5F-8A9B-0C1D2E3F4A5B.jsonl", "0199A1B2-C3D4-7E5F-8A9B-0C1D2E3F4A5B"},
		{"/h/.codex/archived_sessions/rollout-2026-01-02T03-04-05-0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b.jsonl.zst", "0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"},
		{`C:\Users\u\.codex\sessions\2026\01\02\rollout-2026-01-02T03-04-05-0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b.jsonl`, "0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"},
		{"0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b.jsonl", "0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"},
		{"x0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b.jsonl", "0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"},
		{"rollout-time-0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b_11111111-2222-3333-4444-555555555555.jsonl", "0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"},
		{"rollout-time-0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b_11111111-2222-3333-4444-555555555555_aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee.jsonl", "0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"},
		{"/h/rollout-2026-01-02T03-04-05-0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b.jsonl.tmp", ""},
		{"/h/rollout-2026-01-02T03-04-05-0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5.jsonl", ""},
		{"/h/rollout-2026-01-02T03-04-05-0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5g.jsonl", ""},
		{"/h/rollout-2026-01-02T03-04-05-0199a1b2_c3d4-7e5f-8a9b-0c1d2e3f4a5b.jsonl", ""},
		{"/h/rollout-2026-01-02T03-04-05-0199a1b2-c3d4-7e5f-8a9b0-c1d2e3f4a5b.jsonl", ""},
		{"/h/rollout-2026-01-02T03-04-05-plain.jsonl", ""},
		{".jsonl", ""},
		{"", ""},
	} {
		if got := RolloutID(tc.path); got != tc.want {
			t.Errorf("RolloutID(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
}

func TestResolve(t *testing.T) {
	const (
		threadA  = "11111111-1111-4111-8111-111111111111"
		threadB  = "22222222-2222-4222-8222-222222222222"
		threadB2 = "22222222-2222-4222-8222-222222222223"
		threadC  = "33333333-3333-4333-8333-333333333333"
	)
	paths := map[string]string{
		threadA:  "/h/rollout-" + threadA + ".jsonl",
		threadB:  "/h/rollout-" + threadB + ".jsonl",
		threadB2: "/h/rollout-" + threadB2 + ".jsonl",
		threadC:  "/h/rollout-" + threadC + ".jsonl",
	}
	pathOf := func(id string) string { return paths[id] }
	noneTaken := func(string) bool { return false }

	t.Run("fast path with no candidates skips process probe", func(t *testing.T) {
		probes := 0
		id, p, anc := Resolve(threadA, paths[threadA], "", "",
			func(string) []string { return nil },
			func(string) string { return "" },
			pathOf, noneTaken,
			func(string, string) (bool, bool) { probes++; return false, true },
		)
		if id != threadA || p != paths[threadA] || len(anc) != 0 || probes != 0 {
			t.Fatalf("got (%q, %q, %v) probes=%d", id, p, anc, probes)
		}
	})

	t.Run("single rewrite confirmed by live process even with stale hook on parent", func(t *testing.T) {
		children := map[string][]string{threadA: {threadB}}
		id, p, anc := Resolve(threadA, paths[threadA], threadA, "",
			func(parent string) []string { return children[parent] },
			func(id string) string {
				if id == threadB {
					return threadA
				}
				return ""
			},
			pathOf, noneTaken,
			func(id, _ string) (bool, bool) { return id == threadA || id == threadB, true },
		)
		if id != threadB || p != paths[threadB] || !slices.Equal(anc, []string{threadA}) {
			t.Fatalf("got (%q, %q, %v)", id, p, anc)
		}
	})

	t.Run("fresh hook confirms rewrite before rollout snapshot refreshes", func(t *testing.T) {
		probes := 0
		id, p, anc := Resolve(threadA, paths[threadA], threadB, "",
			func(string) []string { return nil },
			func(id string) string {
				if id == threadB {
					return threadA
				}
				return ""
			},
			pathOf, noneTaken,
			func(string, string) (bool, bool) { probes++; return false, false },
		)
		if id != threadB || p != paths[threadB] || !slices.Equal(anc, []string{threadA}) || probes != 0 {
			t.Fatalf("got (%q, %q, %v) probes=%d", id, p, anc, probes)
		}
	})

	t.Run("multi-hop rewrite picks deepest held even when intermediate descriptor closed", func(t *testing.T) {
		children := map[string][]string{threadA: {threadB}, threadB: {threadC}}
		id, p, anc := Resolve(threadA, paths[threadA], "", "",
			func(parent string) []string { return children[parent] },
			func(string) string { return "" },
			pathOf, noneTaken,
			func(id, _ string) (bool, bool) { return id == threadC, true },
		)
		if id != threadC || p != paths[threadC] || !slices.Equal(anc, []string{threadA, threadB}) {
			t.Fatalf("got (%q, %q, %v)", id, p, anc)
		}
	})

	t.Run("hook on B still advances to deeper process-held C", func(t *testing.T) {
		children := map[string][]string{threadA: {threadB}, threadB: {threadC}}
		parents := map[string]string{threadB: threadA, threadC: threadB}
		id, p, anc := Resolve(threadA, paths[threadA], threadB, "",
			func(parent string) []string { return children[parent] },
			func(id string) string { return parents[id] },
			pathOf, noneTaken,
			func(id, _ string) (bool, bool) { return id == threadB || id == threadC, true },
		)
		if id != threadC || p != paths[threadC] || !slices.Equal(anc, []string{threadA, threadB}) {
			t.Fatalf("got (%q, %q, %v)", id, p, anc)
		}
	})

	t.Run("branching siblings held by process picks newest first", func(t *testing.T) {
		children := map[string][]string{threadA: {threadB2, threadB}}
		id, p, anc := Resolve(threadA, paths[threadA], "", "",
			func(parent string) []string { return children[parent] },
			func(string) string { return "" },
			pathOf, noneTaken,
			func(id, _ string) (bool, bool) { return id == threadB || id == threadB2, true },
		)
		if id != threadB2 || p != paths[threadB2] || !slices.Equal(anc, []string{threadA}) {
			t.Fatalf("got (%q, %q, %v)", id, p, anc)
		}
	})

	t.Run("never steals a fork taken by another pane or not held by process", func(t *testing.T) {
		children := map[string][]string{threadA: {threadB}}
		id, p, anc := Resolve(threadA, paths[threadA], "", "",
			func(parent string) []string { return children[parent] },
			func(string) string { return "" },
			pathOf,
			func(id string) bool { return id == threadB },
			func(string, string) (bool, bool) { return true, true },
		)
		if id != threadA || p != paths[threadA] || len(anc) != 0 {
			t.Fatalf("taken child stolen: (%q, %q, %v)", id, p, anc)
		}
		id, p, anc = Resolve(threadA, paths[threadA], "", "",
			func(parent string) []string { return children[parent] },
			func(string) string { return "" },
			pathOf, noneTaken,
			func(string, string) (bool, bool) { return false, true },
		)
		if id != threadA || p != paths[threadA] || len(anc) != 0 {
			t.Fatalf("unheld child selected: (%q, %q, %v)", id, p, anc)
		}
	})

	t.Run("preserves bound descendant when process FDs are unreadable unless hook contradicts", func(t *testing.T) {
		children := map[string][]string{threadA: {threadB}}
		parents := map[string]string{threadB: threadA}
		id, p, anc := Resolve(threadA, paths[threadA], "", threadB,
			func(parent string) []string { return children[parent] },
			func(id string) string { return parents[id] },
			pathOf, noneTaken,
			func(string, string) (bool, bool) { return false, false },
		)
		if id != threadB || p != paths[threadB] || !slices.Equal(anc, []string{threadA}) {
			t.Fatalf("bound fallback failed: (%q, %q, %v)", id, p, anc)
		}
		// If a fresh hook explicitly points back to threadA, do not stick to bound threadB.
		id, p, anc = Resolve(threadA, paths[threadA], threadA, threadB,
			func(parent string) []string { return children[parent] },
			func(id string) string { return parents[id] },
			pathOf, noneTaken,
			func(string, string) (bool, bool) { return false, false },
		)
		if id != threadA || p != paths[threadA] || len(anc) != 0 {
			t.Fatalf("contradicting hook ignored: (%q, %q, %v)", id, p, anc)
		}
	})

	t.Run("cyclic metadata terminates safely", func(t *testing.T) {
		children := map[string][]string{threadA: {threadB}, threadB: {threadA}}
		parents := map[string]string{threadA: threadB, threadB: threadA}
		id, _, _ := Resolve(threadA, paths[threadA], "", threadB,
			func(parent string) []string { return children[parent] },
			func(id string) string { return parents[id] },
			pathOf, noneTaken,
			func(string, string) (bool, bool) { return false, true },
		)
		if id != threadA {
			t.Fatalf("cycle resolved to %q, want %q", id, threadA)
		}
	})
}

func TestMatchesAncestorTitle(t *testing.T) {
	match := func(name string) bool { return name == "Alpha task" }
	titles := map[string]string{"a": "Alpha task", "b": "Beta task"}
	former := map[string][]string{"c": {"Alpha task"}}
	titleOf := func(id string) string { return titles[id] }
	formerly := func(id string, m func(string) bool) bool {
		for _, old := range former[id] {
			if m(old) {
				return true
			}
		}
		return false
	}
	if !MatchesAncestorTitle([]string{"a"}, match, titleOf, formerly) {
		t.Fatal("current ancestor title did not match")
	}
	if !MatchesAncestorTitle([]string{"c"}, match, titleOf, formerly) {
		t.Fatal("former ancestor title did not match")
	}
	if MatchesAncestorTitle([]string{"b"}, match, titleOf, formerly) {
		t.Fatal("unrelated title matched ancestor")
	}
}

func TestPathWithinAnyForOSWindowsCaseInsensitive(t *testing.T) {
	homes := []string{`C:\Users\Dev\.codex`}
	cases := []struct {
		path string
		want bool
	}{
		{`c:\users\dev\.codex\sessions\2026\rollout.jsonl`, true},
		{`\\?\c:\Users\DEV\.codex\sessions\rollout.jsonl`, true},
		{`C:/Users/Dev/.codex/sessions/rollout.jsonl`, true},
		{`C:\Users\Dev\.codex-other\sessions\rollout.jsonl`, false},
	}
	for _, tc := range cases {
		if got := pathWithinAnyForOS(tc.path, homes, "windows"); got != tc.want {
			t.Fatalf("pathWithinAnyForOS(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}
