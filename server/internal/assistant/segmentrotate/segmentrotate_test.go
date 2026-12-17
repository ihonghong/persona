package segmentrotate

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestConfigDefaultsOverridesAndValidation(t *testing.T) {
	// Zero config is disabled.
	var zero Config
	if err := zero.Validate(); err != nil {
		t.Fatalf("zero config validate: %v", err)
	}
	if p := zero.Resolve(); p.Enabled() {
		t.Fatalf("zero config should be disabled: %+v", p)
	}

	// Enabled with defaults.
	var cfg Config
	if err := json.Unmarshal([]byte(`{"enabled":true}`), &cfg); err != nil {
		t.Fatalf("unmarshal defaults: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate defaults: %v", err)
	}
	p := cfg.Resolve()
	if !p.Enabled() || p.IdleMinutes() != DefaultIdleMinutes || p.MinCompactions() != DefaultMinCompactions ||
		p.MaxItems() != DefaultMaxItems || p.CooldownMinutes() != DefaultCooldownMinutes ||
		p.FailureCooldown() != time.Duration(DefaultFailureCooldownMinutes)*time.Minute ||
		!p.IncludeMain() || !p.IncludeLeaders() {
		t.Fatalf("unexpected defaults: %+v", p)
	}

	// Explicit overrides including disabling one trigger.
	var custom Config
	raw := `{"enabled":true,"idle_minutes":15,"min_compactions":0,"max_items":250,"cooldown_minutes":45,"failure_cooldown_minutes":10,"include_main":false,"include_leaders":true}`
	if err := json.Unmarshal([]byte(raw), &custom); err != nil {
		t.Fatalf("unmarshal custom: %v", err)
	}
	if err := custom.Validate(); err != nil {
		t.Fatalf("validate custom: %v", err)
	}
	cp := custom.Resolve()
	if !cp.Enabled() || cp.IdleMinutes() != 15 || cp.MinCompactions() != 0 || cp.MaxItems() != 250 ||
		cp.CooldownMinutes() != 45 || cp.FailureCooldown() != 10*time.Minute || cp.IncludeMain() || !cp.IncludeLeaders() {
		t.Fatalf("unexpected custom policy: %+v", cp)
	}

	// Invalid configs fail closed.
	invalid := []string{
		`{"enabled":true,"idle_minutes":0}`,
		`{"enabled":true,"idle_minutes":20000}`,
		`{"enabled":true,"min_compactions":-1}`,
		`{"enabled":true,"max_items":-5}`,
		`{"enabled":true,"cooldown_minutes":0}`,
		`{"enabled":true,"failure_cooldown_minutes":0}`,
		`{"enabled":true,"min_compactions":0,"max_items":0}`,
		`{"enabled":true,"include_main":false,"include_leaders":false}`,
	}
	for _, s := range invalid {
		var bad Config
		if err := json.Unmarshal([]byte(s), &bad); err != nil {
			t.Fatalf("unmarshal %s: %v", s, err)
		}
		if err := bad.Validate(); err == nil {
			t.Fatalf("expected validation error for %s", s)
		}
	}
}

func TestWithSettingsEnabledOverride(t *testing.T) {
	for _, tt := range []struct {
		name    string
		file    bool
		setting assistantwire.AutoFreshSegmentEnabled
		want    bool
	}{
		{"inherit off", false, assistantwire.AutoFreshSegmentEnabledUnset, false},
		{"inherit on", true, assistantwire.AutoFreshSegmentEnabledUnset, true},
		{"turn off", true, assistantwire.AutoFreshSegmentEnabledOff, false},
		{"turn on", false, assistantwire.AutoFreshSegmentEnabledOn, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			file := Config{enabled: tt.file, maxItems: new(700)}
			got := file.WithSettings(assistantwire.AutoFreshSegmentPatch{Enabled: tt.setting}).Resolve()
			if got.Enabled() != tt.want || got.MaxItems() != 700 || file.Resolve().Enabled() != tt.file {
				t.Fatalf("unexpected effective or file policy: got %+v, file %+v", got, file.Resolve())
			}
		})
	}
}

func TestDefaultHistoryThresholdAndLegacyOverrides(t *testing.T) {
	for _, tt := range []struct {
		name, config string
		items        int
		tokens       int64
	}{
		{"missing thresholds", `{"enabled":true}`, 1000, 0},
		{"explicit old default", `{"enabled":true,"max_items":400,"max_tokens":0}`, 400, 0},
		{"token only", `{"enabled":true,"min_compactions":0,"max_items":0,"max_tokens":250000}`, 0, 250000},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var cfg Config
			if err := json.Unmarshal([]byte(tt.config), &cfg); err != nil {
				t.Fatal(err)
			}
			if err := cfg.Validate(); err != nil {
				t.Fatal(err)
			}
			p := cfg.Resolve()
			if p.MaxItems() != tt.items || p.MaxTokens() != tt.tokens {
				t.Fatalf("thresholds = %d items and %d tokens, want %d and %d", p.MaxItems(), p.MaxTokens(), tt.items, tt.tokens)
			}
			if tt.items > 0 {
				if reason := p.TriggerReason(0, tt.items-1); reason != "" {
					t.Fatalf("rotation below the threshold: %q", reason)
				}
				if reason := p.TriggerReason(0, tt.items); reason == "" {
					t.Fatal("no rotation at the threshold")
				}
			}
		})
	}
}

type fakeHost struct {
	ready      bool
	policy     Policy
	targets    []Ref
	eligible   map[Ref]ActiveSegment
	metrics    map[Ref][2]int
	probeErr   map[Ref]bool
	probeCalls map[Ref]int
	started    []string
}

func (h *fakeHost) Ready(context.Context) bool { return h.ready }

func (h *fakeHost) Policy() Policy { return h.policy }

func (h *fakeHost) Targets(context.Context, Policy) []Ref {
	return append([]Ref(nil), h.targets...)
}

func (h *fakeHost) Eligible(_ context.Context, logical Ref, _ time.Time, _ Policy) (ActiveSegment, bool) {
	seg, ok := h.eligible[logical]
	return seg, ok
}

func (h *fakeHost) ProbeMetrics(_ context.Context, seg ActiveSegment, _ Policy) (int, int, bool) {
	if h.probeCalls == nil {
		h.probeCalls = map[Ref]int{}
	}
	h.probeCalls[seg.Physical()]++
	if h.probeErr[seg.Physical()] {
		return 0, 0, false
	}
	m := h.metrics[seg.Physical()]
	return m[0], m[1], true
}

func (h *fakeHost) StartRotation(_ context.Context, logical Ref, _ time.Time, policy Policy, trigger Trigger) bool {
	reason := trigger.Reason(policy)
	h.started = append(h.started, logical.Session()+":"+reason)
	return true
}

func TestBookSweepThresholdsCacheCooldownBackoff(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	cRef := NewRef("server", "lead-compact")
	iRef := NewRef("server", "lead-items")
	bRef := NewRef("server", "lead-below")
	busyRef := NewRef("server", "lead-busy")
	emptyRef := NewRef("server", "lead-empty")
	errRef := NewRef("server", "lead-probe-err")

	host := &fakeHost{
		ready:   true,
		policy:  NewPolicy(true, 30, 3, 400, 60, 30, true, true),
		targets: []Ref{cRef, iRef, bRef, busyRef, emptyRef, errRef},
		eligible: map[Ref]ActiveSegment{
			cRef:     NewActiveSegment(cRef, 10, now.Add(-40*time.Minute)),
			iRef:     NewActiveSegment(iRef, 20, now.Add(-40*time.Minute)),
			bRef:     NewActiveSegment(bRef, 30, now.Add(-40*time.Minute)),
			emptyRef: NewActiveSegment(emptyRef, 40, now.Add(-40*time.Minute)),
			errRef:   NewActiveSegment(errRef, 50, now.Add(-40*time.Minute)),
		},
		metrics: map[Ref][2]int{
			cRef:     {3, 80},
			iRef:     {0, 450},
			bRef:     {1, 50},
			emptyRef: {0, 0},
		},
		probeErr: map[Ref]bool{errRef: true},
	}

	var book Book
	if got := book.Sweep(context.Background(), host, now); got != 2 {
		t.Fatalf("expected 2 rotations started, got %d (%v)", got, host.started)
	}
	if len(host.started) != 2 || host.started[0] != "lead-compact:compactions=3/3" || host.started[1] != "lead-items:items=450/400" {
		t.Fatalf("unexpected started rotations: %v", host.started)
	}

	// Probe cache prevents redundant probes for unchanged idle conversations and backs off probe errors.
	book.NoteSuccess(cRef, now, host.policy.Cooldown())
	book.NoteSuccess(iRef, now, host.policy.Cooldown())
	if got := book.Sweep(context.Background(), host, now.Add(time.Minute)); got != 0 {
		t.Fatalf("expected 0 rotations during cooldown, got %d", got)
	}
	if host.probeCalls[bRef] != 1 || host.probeCalls[errRef] != 1 {
		t.Fatalf("expected cached/backed-off probes=1, got below=%d err=%d", host.probeCalls[bRef], host.probeCalls[errRef])
	}

	// Success cooldown expires at +61m; iRef moved to a fresh empty segment, while cRef accumulated new compactions.
	newPhys := NewRef("server", "prepared-seg-2")
	host.eligible[cRef] = NewActiveSegment(newPhys, 21, now.Add(20*time.Minute))
	host.metrics[newPhys] = [2]int{4, 120}
	freshItemsPhys := NewRef("server", "prepared-seg-3")
	host.eligible[iRef] = NewActiveSegment(freshItemsPhys, 22, now.Add(20*time.Minute))
	host.metrics[freshItemsPhys] = [2]int{0, 0}
	if got := book.Sweep(context.Background(), host, now.Add(61*time.Minute)); got != 1 {
		t.Fatalf("expected 1 rotation after cooldown expiry, got %d", got)
	}

	// Exponential failure backoff: 30m -> 60m -> 120m -> ... capped at 6h.
	for i, at := range []int{0, 31, 92, 220, 500} {
		want := []time.Duration{30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour, MaxFailureBackoff}[i]
		if got := book.NoteFailure(cRef, now.Add(time.Duration(at)*time.Minute), 30*time.Minute); got != want {
			t.Fatalf("failure %d: backoff %v, want %v", i+1, got, want)
		}
	}
	if !book.CoolingDown(cRef, now.Add(500*time.Minute+5*time.Hour)) {
		t.Fatal("expected failure backoff to hold before expiry")
	}
	// Success resets consecutive failures back to 30m base on a later failure.
	book.NoteSuccess(cRef, now.Add(1000*time.Minute), 60*time.Minute)
	if dReset := book.NoteFailure(cRef, now.Add(1100*time.Minute), 30*time.Minute); dReset != 30*time.Minute {
		t.Fatalf("expected reset failure backoff 30m, got %v", dReset)
	}

	// Disabled policy does zero work.
	host.policy = Policy{}
	beforeCalls := host.probeCalls[bRef]
	if got := book.Sweep(context.Background(), host, now.Add(2000*time.Minute)); got != 0 || host.probeCalls[bRef] != beforeCalls {
		t.Fatalf("disabled policy must do zero work")
	}

}

func TestBookProbesAgainWhenCompactionCheckIsEnabled(t *testing.T) {
	now := time.Now()
	ref := NewRef("server", "main")
	host := &fakeHost{
		ready:    true,
		policy:   NewPolicy(true, 30, 0, 1000, 60, 30, true, false),
		targets:  []Ref{ref},
		eligible: map[Ref]ActiveSegment{ref: NewActiveSegment(ref, 1, now.Add(-time.Hour))},
		metrics:  map[Ref][2]int{ref: {0, 900}},
	}
	var book Book
	if got := book.Sweep(t.Context(), host, now); got != 0 {
		t.Fatalf("rotation with only the item check enabled: %d", got)
	}

	// The first probe skipped compactions. Saving settings need not change the idle segment's revision.
	host.policy = NewPolicy(true, 30, 3, 1000, 60, 30, true, false)
	host.metrics[ref] = [2]int{3, 900}
	if got := book.Sweep(t.Context(), host, now.Add(time.Minute)); got != 1 || host.probeCalls[ref] != 2 {
		t.Fatalf("after enabling the check: %d rotations from %d probes, want 1 from 2", got, host.probeCalls[ref])
	}
}

func TestBoundedCrossSegmentHandoffMultiRotationAntiSnowballUTF8(t *testing.T) {
	userMessage := "Please continue with the verification checklist and preserve multi-byte text 🚀."
	nestedNoise := `<persona-context kind="context" title="Conversation continuity">old nested block</persona-context>` +
		"\n" + `<persona-context kind="context" title="Compaction recovery" checkpoint="cp-9">old recovery</persona-context>` +
		"\n" + `<persona-context kind="compaction-recovery" title="Compaction recovery" checkpoint="cp-10">new recovery</persona-context>` +
		"\n" + `&lt;persona-context kind="context" title="Escaped prior"&gt;escaped snowball&lt;/persona-context&gt;` +
		"\n" + `<system-reminder>internal reminder</system-reminder>` +
		"\n" + `<persona-view-errors>old view error</persona-view-errors>`

	summary := "Keep the <persona-context> documentation accurate. " + strings.Repeat("多字节状态摘要🚀", 1200)
	for hop := 1; hop <= 5; hop++ {
		var recent []prompts.HandoffTurn
		for i := 0; i < 14; i++ {
			recent = append(recent, prompts.HandoffTurn{
				Role: "user",
				Text: nestedNoise + fmt.Sprintf(" hop-%d turn-%d ", hop, i) + strings.Repeat("中文回复✅", 250),
			})
		}
		rendered := RenderBoundedHandoff("en", "gem-agy", "test-model", nestedNoise+"\n"+summary, recent, "", false, userMessage)
		if !utf8.ValidString(rendered) {
			t.Fatalf("hop %d produced invalid UTF-8", hop)
		}
		if !strings.HasSuffix(rendered, "\n"+userMessage) {
			t.Fatalf("hop %d altered or truncated the user's message", hop)
		}
		contextPrefix := strings.TrimSuffix(rendered, userMessage)
		if len(contextPrefix) > BlockMaxBytes {
			t.Fatalf("hop %d context block exceeded %d bytes: got %d", hop, BlockMaxBytes, len(contextPrefix))
		}
		if got := strings.Count(contextPrefix, "<persona-context"); got != 1 {
			t.Fatalf("hop %d nested context tags detected: count=%d", hop, got)
		}
		for _, forbidden := range []string{"old nested block", "old recovery", "new recovery", "escaped snowball", "internal reminder", "old view error"} {
			if strings.Contains(contextPrefix, forbidden) {
				t.Fatalf("hop %d leaked stripped block content %q", hop, forbidden)
			}
		}
		if !strings.Contains(contextPrefix, "documentation accurate") {
			t.Fatalf("hop %d lost legitimate inline prose", hop)
		}
		// Feed the entire rendered output back as the next segment's summary alongside new inline prose
		// to verify zero snowball growth while preserving new legitimate prose mentioning <persona-context>.
		summary = rendered + "\nKeep the <persona-context> documentation accurate. " + fmt.Sprintf("hop-%d conclusion: ", hop) + strings.Repeat("连续轮转结论🎯", 600)
	}
}

func TestIsCompactionItem(t *testing.T) {
	if !IsCompactionItem(proto.Item{Compact: &proto.Compact{Trigger: "auto"}}) {
		t.Fatal("expected Compact item to count as compaction")
	}
	if !IsCompactionItem(proto.Item{Kind: proto.KindNotice, Text: transcript.CompactedNotice}) {
		t.Fatal("expected CompactedNotice item to count as compaction")
	}
	if IsCompactionItem(proto.Item{Kind: proto.KindText, Text: "ordinary message"}) {
		t.Fatal("ordinary text must not count as compaction")
	}
}

func TestConfigSessionAllowlistDenylistValidationAndPrecedence(t *testing.T) {
	// 1. Allowlist-only config is valid even when include_main and include_leaders are both false.
	var cfg Config
	if err := json.Unmarshal([]byte(`{
		"enabled": true,
		"include_main": false,
		"include_leaders": false,
		"session_ids": [" lead-a ", "lead-b", "lead-a"],
		"exclude_session_ids": ["lead-b"]
	}`), &cfg); err != nil {
		t.Fatalf("unmarshal allowlist config: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("allowlist-only config should validate: %v", err)
	}
	p := cfg.Resolve()
	if len(p.SessionIDs()) != 2 || p.SessionIDs()[0] != "lead-a" || p.SessionIDs()[1] != "lead-b" {
		t.Fatalf("unexpected normalized session_ids: %v", p.SessionIDs())
	}
	if !p.AllowsSession("lead-a", false, true) {
		t.Fatal("lead-a must be allowed by session_ids")
	}
	if p.AllowsSession("lead-b", false, true) {
		t.Fatal("exclude_session_ids must override session_ids for lead-b")
	}
	if p.AllowsSession("main", true, false) || p.AllowsSession("lead-c", false, true) {
		t.Fatal("sessions outside non-empty session_ids must not be allowed")
	}

	// 2. Non-empty session_ids restricts targets even when include_main/include_leaders default to true.
	var canary Config
	if err := json.Unmarshal([]byte(`{"enabled":true,"session_ids":["lead-canary","ended-dir","custom-room"]}`), &canary); err != nil {
		t.Fatal(err)
	}
	if err := canary.Validate(); err != nil {
		t.Fatal(err)
	}
	got := SelectTargetSessions(canary.Resolve(), "main", []string{"lead-canary", "lead-other"}, func(sid string) bool {
		return sid == "ended-dir"
	})
	if len(got) != 2 || got[0] != "lead-canary" || got[1] != "custom-room" {
		t.Fatalf("unexpected canary targets: %v", got)
	}

	// 3. Empty session_ids preserves backward-compatible include_main/include_leaders with exclude_session_ids filtering.
	var compatCfg Config
	if err := json.Unmarshal([]byte(`{"enabled":true,"exclude_session_ids":["main","lead-2"]}`), &compatCfg); err != nil {
		t.Fatal(err)
	}
	if err := compatCfg.Validate(); err != nil {
		t.Fatal(err)
	}
	gotCompat := SelectTargetSessions(compatCfg.Resolve(), "main", []string{"lead-1", "lead-2"}, nil)
	if len(gotCompat) != 1 || gotCompat[0] != "lead-1" {
		t.Fatalf("unexpected backward-compat targets with exclude: %v", gotCompat)
	}

	// 4. Invalid configs fail closed.
	invalid := []string{
		`{"enabled":true,"include_main":false,"include_leaders":false}`,
		`{"enabled":true,"session_ids":[""]}`,
		`{"enabled":true,"session_ids":["   "]}`,
		`{"enabled":true,"exclude_session_ids":[""]}`,
		`{"enabled":true,"session_ids":["` + strings.Repeat("x", MaxSessionIDLen+1) + `"]}`,
	}
	for _, raw := range invalid {
		var bad Config
		if err := json.Unmarshal([]byte(raw), &bad); err != nil {
			t.Fatalf("unexpected unmarshal err for %s: %v", raw, err)
		}
		if err := bad.Validate(); err == nil {
			t.Fatalf("expected validation error for %s", raw)
		}
	}
}

func TestPersistedCooldownAcrossRestart(t *testing.T) {
	now := time.Date(2026, 12, 7, 2, 0, 0, 0, time.UTC)
	cooldown := 60 * time.Minute
	failBase := 30 * time.Minute

	if PersistedCooldownActive(nil, now, cooldown, failBase) {
		t.Fatal("empty records must not be cooling down")
	}
	// Recent success holds cooldown until +60m.
	if !PersistedCooldownActive([]SettledRecord{NewSettledRecord(now.Add(-20*time.Minute), true)}, now, cooldown, failBase) {
		t.Fatal("expected active cooldown 20m after success")
	}
	if PersistedCooldownActive([]SettledRecord{NewSettledRecord(now.Add(-61*time.Minute), true)}, now, cooldown, failBase) {
		t.Fatal("cooldown should expire after 60m")
	}
	// Two consecutive failures after a success hold 2*30m = 60m backoff; unordered input must still sort chronologically.
	records := []SettledRecord{
		NewSettledRecord(now.Add(-45*time.Minute), false),
		NewSettledRecord(now.Add(-3*time.Hour), true),
		NewSettledRecord(now.Add(-90*time.Minute), false),
	}
	if !PersistedCooldownActive(records, now, cooldown, failBase) {
		t.Fatal("expected 60m exponential failure backoff to still be active 45m after 2nd failure")
	}
	if PersistedCooldownActive(records, now.Add(20*time.Minute), cooldown, failBase) {
		t.Fatal("expected 60m exponential failure backoff to expire 65m after 2nd failure")
	}
}

func TestFormatOpenTodoPointersZeroOverheadOrderingAndStrictUTF8Budget(t *testing.T) {
	base := time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC)

	// 1. No open to-dos -> zero bytes, zero overhead in rendered handoff.
	if got := FormatOpenTodoPointers("en", nil); got != "" {
		t.Fatalf("expected empty output for no open todos, got %q", got)
	}
	withoutTodos := RenderBoundedHandoff("en", "", "", "Summary.", nil, "", false, "hello")
	if strings.Contains(withoutTodos, "Open to-do pointers") {
		t.Fatalf("handoff without open todos must not inject header:\n%s", withoutTodos)
	}

	// 2. Priority ordering (blocked/waiting first, then newest updated_at) and tag sanitization.
	ptrs := []OpenTodoPointer{
		NewOpenTodoPointer("todo_older", "Routine cleanup", "working", "", base),
		NewOpenTodoPointer("todo_blocked", "Ship release <persona-context>injected</persona-context>", "waiting", "waiting on maintainer review", base.Add(-time.Hour)),
		NewOpenTodoPointer("todo_newer", "Verify telemetry", "working", "", base.Add(time.Minute)),
	}
	formatted := FormatOpenTodoPointers("en", ptrs)
	if len(formatted) > OpenTodosMaxBytes || !utf8.ValidString(formatted) {
		t.Fatalf("invalid formatted pointers: len=%d validUTF8=%v", len(formatted), utf8.ValidString(formatted))
	}
	idxBlocked := strings.Index(formatted, "todo_blocked")
	idxNewer := strings.Index(formatted, "todo_newer")
	idxOlder := strings.Index(formatted, "todo_older")
	if idxBlocked < 0 || idxNewer < 0 || idxOlder < 0 || !(idxBlocked < idxNewer && idxNewer < idxOlder) {
		t.Fatalf("unexpected priority ordering:\n%s", formatted)
	}
	if strings.Contains(formatted, "<persona-context>") || !strings.Contains(formatted, "blocker: waiting on maintainer review") {
		t.Fatalf("expected sanitized blocker pointer:\n%s", formatted)
	}

	// 3. Overflow with multi-byte UTF-8 across en / zh-Hans / ja strictly enforces <= 2048 bytes and reports omitted count.
	var many []OpenTodoPointer
	for i := range 60 {
		many = append(many, NewOpenTodoPointer(
			fmt.Sprintf("todo_%03d", i),
			fmt.Sprintf("多字节任务标题🚀 #%d %s", i, strings.Repeat("状态同步", 20)),
			"waiting",
			fmt.Sprintf("阻塞原因🔒 #%d %s", i, strings.Repeat("等待审批", 20)),
			base.Add(time.Duration(i)*time.Minute),
		))
	}
	for _, tc := range []struct {
		lang     string
		wantHint string
	}{
		{"en", "more open to-dos omitted"},
		{"zh-Hans", "另省略"},
		{"ja", "件の未完了タスクを省略"},
	} {
		out := FormatOpenTodoPointers(tc.lang, many)
		if len(out) == 0 || len(out) > OpenTodosMaxBytes {
			t.Fatalf("lang=%s len=%d exceeds hard cap %d", tc.lang, len(out), OpenTodosMaxBytes)
		}
		if !utf8.ValidString(out) {
			t.Fatalf("lang=%s produced invalid UTF-8", tc.lang)
		}
		if !strings.Contains(out, tc.wantHint) {
			t.Fatalf("lang=%s missing omission indicator %q:\n%s", tc.lang, tc.wantHint, out)
		}
		rendered := RenderBoundedHandoff(tc.lang, "claude", "model-x", strings.Repeat("摘要", 8000), nil, out, false, "user msg")
		prefix := strings.TrimSuffix(rendered, "user msg")
		if len(prefix) > BlockMaxBytes || !utf8.ValidString(rendered) || !strings.HasSuffix(rendered, "\nuser msg") {
			t.Fatalf("lang=%s RenderBoundedHandoff violated bounds: prefix=%d", tc.lang, len(prefix))
		}
		if !strings.Contains(prefix, tc.wantHint) {
			t.Fatalf("lang=%s rendered handoff dropped open todo pointers", tc.lang)
		}
	}
}

func TestBoundHandoffPreservesCheckpointSummaryOverLargeUserRequests(t *testing.T) {
	reqs := "# Resuming from a compaction\n\n# User Requests\n1. " + strings.Repeat("raw request payload ", 1100) + "\n\n"
	core := "<summary>\n## Decisions\n" + strings.Repeat("Keep bounded handoff summary.\n", 110) + "\n## Next Steps\nVerify deployment.\n</summary>"
	summary := reqs + core + "\n\n# Conversation Logs\n- log.jsonl"
	if len(summary) <= SummaryMaxBytes {
		t.Fatalf("test fixture must exceed SummaryMaxBytes, got %d", len(summary))
	}

	_, _, outSummary, _, partial := BoundHandoff("agy", "model-x", summary, nil, false)
	if !partial {
		t.Fatalf("expected partial=true when summary exceeds SummaryMaxBytes")
	}
	if len(outSummary) > SummaryMaxBytes || !utf8.ValidString(outSummary) {
		t.Fatalf("invalid outSummary: bytes=%d valid=%v", len(outSummary), utf8.ValidString(outSummary))
	}
	if !strings.HasPrefix(outSummary, core) {
		t.Fatalf("expected core <summary> intact at start of bounded handoff summary, got prefix %q", outSummary[:min(120, len(outSummary))])
	}
}

func TestRenderBoundedHandoffClipsUserRequestsBeforeCoreSummary(t *testing.T) {
	// The request section exceeds SummaryMaxBytes while the core summary stays small, so the
	// priority-aware clip keeps the core and spends the remaining budget on recent requests.
	reqs := "# Resuming from a compaction\n\n# User Requests\n1. " + strings.Repeat("verbose request ", 1800) + "\n\n"
	core := "<summary>\n## Decisions\nPreserve this core decision.\n\n## Next Steps\nKeep tail intact.\n</summary>"
	longSummary := reqs + core
	if len(longSummary) <= SummaryMaxBytes {
		t.Fatalf("fixture should exceed SummaryMaxBytes (%d): %d", SummaryMaxBytes, len(longSummary))
	}
	openTodos := strings.Repeat("- todo_item [open] pending verification step\n", 45)
	rendered := RenderBoundedHandoff("en", "agy", "model-x", longSummary, nil, openTodos, false, "continue")
	prefix := strings.TrimSuffix(rendered, "continue")
	if len(prefix) > BlockMaxBytes || !utf8.ValidString(rendered) {
		t.Fatalf("RenderBoundedHandoff violated bounds: prefix=%d valid=%v", len(prefix), utf8.ValidString(rendered))
	}
	if !strings.Contains(prefix, "Preserve this core decision.") || !strings.Contains(prefix, "Keep tail intact.") {
		t.Fatalf("RenderBoundedHandoff lost core <summary> content")
	}
}

func largeSegmentCoreSummary() string {
	return "<summary>\n## Decisions\n" + strings.Repeat("€", 5000) +
		"\n## Active Tasks\n- Keep every active task.\n" + strings.Repeat("λ", 1000) +
		"\n## Next Steps\n- UNIQUE_SEGMENT_CORE_TAIL\n</summary>"
}

func TestBoundAndRenderBoundedHandoffPreserveLargeMultibyteCore(t *testing.T) {
	core := largeSegmentCoreSummary()
	if len(core) < 16<<10 || len(core) > 20<<10 {
		t.Fatalf("core fixture must be 16-20 KiB, got %d bytes", len(core))
	}
	var reqs strings.Builder
	reqs.WriteString("# Resuming from a compaction\n\n# User Requests\n")
	for i := 1; i <= 8; i++ {
		fmt.Fprintf(&reqs, "%d. Request %d %s\n", i, i, strings.Repeat("request context ", 75))
	}
	summary := reqs.String() + "\n" + core + "\n\n# Conversation Logs\n- log.jsonl\n"
	if len(summary) <= SummaryMaxBytes {
		t.Fatalf("summary must exceed %d bytes, got %d", SummaryMaxBytes, len(summary))
	}
	recent := []prompts.HandoffTurn{
		{Role: "user", Text: "RECENT_TURN_MARKER " + strings.Repeat("recent user context ", 50)},
		{Role: "assistant", Text: strings.Repeat("recent assistant context ", 50)},
	}
	openTodos := strings.Repeat("- todo_item [open] pending verification step\n", 45)

	launcher, model, outSummary, _, partial := BoundHandoff("agy", "model-x", summary, recent, false)
	if !partial {
		t.Fatal("oversized summary should mark the handoff partial")
	}
	if len(outSummary) > SummaryMaxBytes || !utf8.ValidString(outSummary) || !strings.HasPrefix(outSummary, core) {
		t.Fatalf("BoundHandoff did not preserve the complete core: bytes=%d prefix=%v", len(outSummary), strings.HasPrefix(outSummary, core))
	}
	if !strings.Contains(outSummary, "UNIQUE_SEGMENT_CORE_TAIL") {
		t.Fatal("BoundHandoff clipped the multibyte core tail")
	}

	rendered := RenderBoundedHandoff("en", launcher, model, summary, recent, openTodos, false, "continue")
	prefix := strings.TrimSuffix(rendered, "continue")
	if len(prefix) > BlockMaxBytes || !utf8.ValidString(rendered) {
		t.Fatalf("rendered block exceeded its envelope: prefix=%d max=%d valid=%v", len(prefix), BlockMaxBytes, utf8.ValidString(rendered))
	}
	if !strings.Contains(prefix, core) || !strings.Contains(prefix, "UNIQUE_SEGMENT_CORE_TAIL") {
		t.Fatal("RenderBoundedHandoff did not preserve the complete multibyte core")
	}
	if !strings.Contains(prefix, "RECENT_TURN_MARKER") {
		t.Fatal("rendered handoff dropped bounded recent turns that fit the raised envelope")
	}
	if !strings.HasSuffix(rendered, "\ncontinue") {
		t.Fatal("rendered handoff altered the user's message")
	}
}

func TestHandoffComponentBudgetsFitStoredDatabaseEnvelope(t *testing.T) {
	// Mirrors conversation_switches.handoff's CHECK (octet_length(handoff) <= 262144)
	// and PutConversationHandoff's serialized-JSON limit.
	const storedHandoffMaxBytes = 262144

	launcher := strings.Repeat("<", MetaMaxBytes)
	model := strings.Repeat("<", MetaMaxBytes)
	summary := strings.Repeat("<", SummaryMaxBytes)
	recent := make([]prompts.HandoffTurn, 0, RecentMaxTurns)
	for range RecentMaxTurns {
		recent = append(recent, prompts.HandoffTurn{Role: "user", Text: strings.Repeat("<", RecentTurnMaxBytes)})
	}
	openTodos := strings.Repeat("<", OpenTodosMaxBytes)
	launcher, model, summary, recent, _ = BoundHandoff(launcher, model, summary, recent, false)
	openTodos = BoundOpenTodos(openTodos)

	// encoding/json escapes every '<' as six bytes by default, making this a conservative
	// worst case for the summary and recent/todo text.
	stored := struct {
		From            string `json:"from,omitempty"`
		MachineID       string `json:"machine_id,omitempty"`
		FromLauncher    string `json:"from_launcher,omitempty"`
		FromModel       string `json:"from_model,omitempty"`
		Summary         string `json:"summary,omitempty"`
		SummaryFallback string `json:"summary_fallback,omitempty"`
		OpenTodos       string `json:"open_todos,omitempty"`
		Partial         bool   `json:"partial,omitempty"`
		Recent          []struct {
			Role string `json:"role"`
			Text string `json:"text"`
		} `json:"recent,omitempty"`
		Pick string `json:"pick,omitempty"`
	}{
		From: "source", MachineID: "session", FromLauncher: launcher, FromModel: model,
		Summary: summary, SummaryFallback: strings.Repeat("f", 4096), OpenTodos: openTodos, Partial: true,
		Pick: strings.Repeat("p", 4096),
	}
	for _, turn := range recent {
		stored.Recent = append(stored.Recent, struct {
			Role string `json:"role"`
			Text string `json:"text"`
		}{Role: turn.Role, Text: turn.Text})
	}
	raw, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > storedHandoffMaxBytes {
		t.Fatalf("worst-case serialized handoff is %d bytes, database limit is %d", len(raw), storedHandoffMaxBytes)
	}
	t.Logf("worst-case serialized handoff: %d bytes (database limit %d); block ceiling %d bytes", len(raw), storedHandoffMaxBytes, BlockMaxBytes)

	rendered := RenderBoundedHandoff("en", launcher, model, summary, recent, openTodos, true, "continue")
	if prefix := strings.TrimSuffix(rendered, "continue"); len(prefix) > BlockMaxBytes {
		t.Fatalf("maximum component fixture rendered %d bytes, block limit is %d", len(prefix), BlockMaxBytes)
	}
}

func TestTaskBoundaryAndTokenThresholdRotation(t *testing.T) {
	var cfg Config
	if err := json.Unmarshal([]byte(`{"enabled":true,"idle_minutes":30,"task_boundary_idle_minutes":5,"min_compactions":3,"max_tokens":500000}`), &cfg); err != nil {
		t.Fatalf("unmarshal task-boundary config: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate task-boundary config: %v", err)
	}
	p := cfg.Resolve()
	if p.TaskBoundaryIdleMinutes() != 5 || p.TaskBoundaryIdleDuration() != 5*time.Minute || p.MaxTokens() != 500000 {
		t.Fatalf("unexpected resolved task-boundary policy: %+v", p)
	}
	var tokOnly Config
	if err := json.Unmarshal([]byte(`{"enabled":true,"min_compactions":0,"max_items":0,"max_tokens":250000}`), &tokOnly); err != nil {
		t.Fatal(err)
	}
	if err := tokOnly.Validate(); err != nil {
		t.Fatalf("max_tokens-only config should validate: %v", err)
	}

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	compRef := NewRef("server", "main-compactions")
	tokRef := NewRef("server", "main-tokens")
	itemsOnlyRef := NewRef("server", "main-items-only")

	host := &fakeHost{
		ready:   true,
		policy:  NewPolicy(true, 30, 3, 400, 60, 30, true, false).WithTaskBoundary(5, 500_000),
		targets: []Ref{compRef, tokRef, itemsOnlyRef},
		eligible: map[Ref]ActiveSegment{
			compRef:      NewActiveSegment(compRef, 10, now.Add(-6*time.Minute)).WithTaskBoundaryOnly(true).WithTokens(120_000),
			tokRef:       NewActiveSegment(tokRef, 11, now.Add(-6*time.Minute)).WithTaskBoundaryOnly(true).WithTokens(600_000),
			itemsOnlyRef: NewActiveSegment(itemsOnlyRef, 12, now.Add(-6*time.Minute)).WithTaskBoundaryOnly(true).WithTokens(50_000),
		},
		metrics: map[Ref][2]int{
			compRef:      {3, 90},
			tokRef:       {1, 90},
			itemsOnlyRef: {1, 500},
		},
	}

	var book Book
	if got := book.Sweep(context.Background(), host, now); got != 2 {
		t.Fatalf("expected 2 task-boundary rotations, got %d (%v)", got, host.started)
	}
	want := []string{"main-compactions:task_boundary:compactions=3/3", "main-tokens:task_boundary:tokens=600000/500000"}
	if len(host.started) != 2 || host.started[0] != want[0] || host.started[1] != want[1] {
		t.Fatalf("started = %v, want %v", host.started, want)
	}
}

func TestWorkflowProtocolsHandoffBoundedAndAntiSnowball(t *testing.T) {
	if got := FormatWorkflowProtocols(nil); got != "" {
		t.Fatalf("empty protocols must incur zero overhead, got %q", got)
	}
	protoLine := DefaultWorkGuideProtocolSummary("en")
	formatted := FormatWorkflowProtocols([]string{protoLine, protoLine, `<persona-context kind="context">nested</persona-context> extra`})
	if len(formatted) == 0 || len(formatted) > WorkflowProtocolMaxBytes || !utf8.ValidString(formatted) {
		t.Fatalf("invalid formatted protocols: len=%d", len(formatted))
	}
	if strings.Contains(formatted, "<persona-context") || strings.Count(formatted, "persona-work loaded") != 1 {
		t.Fatalf("protocols not sanitized/deduplicated: %q", formatted)
	}
	rendered := RenderBoundedHandoffWithProtocols("en", "gem-agy", "test-model", "Summary.", nil, "", formatted, false, "continue")
	prefix := strings.TrimSuffix(rendered, "continue")
	if len(prefix) > BlockMaxBytes || strings.Count(prefix, "<persona-context") != 1 || !strings.Contains(prefix, "persona-work loaded") {
		t.Fatalf("rendered handoff with protocols violated invariants:\n%s", rendered)
	}
}

func TestTrailingCompletedToolTurnsAndMediaBudgetHandoffFiltering(t *testing.T) {
	const mediaErr = "resolving message[261] media: mediaresolve: request inline media budget exceeded: request media exceeds limit 25165824"
	if !NeedsTrailingToolHandoff(proto.Session{TurnErrorCode: proto.TurnErrorMediaBudgetExceeded}) ||
		!NeedsTrailingToolHandoff(proto.Session{TurnErrorAfterWork: true}) ||
		!NeedsTrailingToolHandoff(proto.Session{TurnError: mediaErr}) ||
		NeedsTrailingToolHandoff(proto.Session{}) {
		t.Fatal("NeedsTrailingToolHandoff mismatch")
	}

	items := []proto.Item{
		{ID: "i1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Inspect clips"},
		{ID: "i2", Seq: 2, Role: "user", Kind: proto.KindImage, Image: &proto.Image{Mime: "image/jpeg", Data: "BASE64_OVERSIZED_IMAGE_MUST_NOT_APPEAR"}},
		{ID: "i3", Seq: 3, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"ffprobe clip1.mov"}`)},
		{ID: "i4", Seq: 4, Role: "assistant", Kind: proto.KindToolResult, ToolName: "Bash", Text: "duration=14.2s h264 1920x1080"},
		{ID: "i5", Seq: 5, Role: "assistant", Kind: proto.KindText, Text: "API Error: " + mediaErr},
	}
	tail, _ := TrailingCompletedToolTurns(items)
	if len(tail) != 2 || tail[0].Role != "tool_use" || !strings.Contains(tail[0].Text, "ffprobe clip1.mov") ||
		tail[1].Role != "tool_result" || !strings.Contains(tail[1].Text, "duration=14.2s") {
		t.Fatalf("TrailingCompletedToolTurns = %+v", tail)
	}

	summaryTurns, _ := SummaryTurns(items, 120000)
	if len(summaryTurns) != 3 {
		t.Fatalf("SummaryTurns should keep user + tool_use + tool_result while dropping image & mediaresolve error, got %+v", summaryTurns)
	}

	recent := append([]prompts.HandoffTurn{
		{Role: "user", Text: "Inspect clips"},
		{Role: "assistant", Text: "API Error: " + mediaErr},
	}, tail...)
	rendered := RenderBoundedHandoff("en", "gem-agy", "test-model", "Earlier summary.", recent, "", false, "What did ffprobe show?")
	for _, want := range []string{"Earlier summary.", "ffprobe clip1.mov", "duration=14.2s h264 1920x1080", "What did ffprobe show?"} {
		if !strings.Contains(rendered, want) {
			t.Errorf("rendered handoff missing %q:\n%s", want, rendered)
		}
	}
	for _, forbid := range []string{"BASE64_OVERSIZED_IMAGE_MUST_NOT_APPEAR", "mediaresolve: request inline media budget exceeded"} {
		if strings.Contains(rendered, forbid) {
			t.Errorf("rendered handoff leaked %q:\n%s", forbid, rendered)
		}
	}
}

func TestStalledContextHandoffKeepsWorkWithoutTimeoutNoise(t *testing.T) {
	const timeout = "API Error: API error (attempt 1): request failed: stream idle timeout (10m0s): context deadline exceeded"
	items := []proto.Item{
		{Role: "user", Kind: proto.KindText, Text: "Check the report"},
		{Role: "assistant", Kind: proto.KindToolResult, Text: "Report saved"},
		{Role: "assistant", Kind: proto.KindText, Text: timeout},
	}
	tail, _ := TrailingCompletedToolTurns(items)
	summary, _ := SummaryTurns(items, 4096)
	if !NeedsTrailingToolHandoff(proto.Session{TurnErrorCode: proto.TurnErrorContextStalled}) ||
		len(tail) != 1 || tail[0].Text != "Report saved" || len(summary) != 2 {
		t.Fatalf("tail = %+v, summary = %+v", tail, summary)
	}
}
