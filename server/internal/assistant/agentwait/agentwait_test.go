package agentwait

import (
	"context"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func inlineItems(id string, at time.Time) []proto.Item {
	return []proto.Item{
		{ID: "old", Role: "assistant", Kind: proto.KindText, Text: "old answer", TS: at.Add(-time.Second)},
		{ID: "input", Role: "user", Kind: proto.KindText, ClientMsgID: id, Text: "read sample", TS: at},
		{ID: "reply", Role: "assistant", Kind: proto.KindText, Text: "sample checked", TS: at.Add(time.Millisecond)},
	}
}

func TestObserveExactInputAndFreshCompletion(t *testing.T) {
	now := time.Now()
	items := inlineItems("mine", now)
	for _, tc := range []struct {
		name, id, status string
		updated          time.Time
		items            []proto.Item
		done             bool
		wantState        string
	}{
		{"done", "mine", proto.StatusDone, now.Add(time.Second), items, true, "completed"},
		{"idle", "mine", proto.StatusIdle, now.Add(time.Second), items, true, "completed"},
		{"wrong input", "other", proto.StatusIdle, now.Add(time.Second), items, false, ""},
		{"cached idle", "mine", proto.StatusIdle, now, items, false, ""},
		{"idle at reply time", "mine", proto.StatusIdle, items[2].TS, items, true, "completed"},
		{"done at reply time", "mine", proto.StatusDone, items[2].TS, items, true, "completed"},
		{"offline at reply time", "mine", proto.StatusOffline, items[2].TS, items, true, "interrupted"},
		{"interrupted at stop notice", "mine", proto.StatusInterrupted, items[2].TS, append(items, proto.Item{Kind: proto.KindNotice, Text: transcript.InterruptedNotice}), true, "interrupted"},
		{"ordinary notice", "mine", proto.StatusDone, items[2].TS, append(items, proto.Item{Kind: proto.KindNotice}), true, "completed"},
		{"working", "mine", proto.StatusWorking, now.Add(time.Second), items, false, ""},
		{"no reply", "mine", proto.StatusIdle, now.Add(time.Second), items[:2], false, ""},
		{"later input", "mine", proto.StatusIdle, now.Add(time.Second), append(append([]proto.Item{}, items...), proto.Item{ID: "later", Role: "user", Kind: proto.KindText}), false, ""},
		{"interrupted", "mine", proto.StatusInterrupted, now.Add(time.Second), items, true, "interrupted"},
		{"narration only", "mine", proto.StatusIdle, now.Add(time.Second), []proto.Item{
			{ID: "input", Role: "user", Kind: proto.KindText, ClientMsgID: "mine", TS: now},
			{ID: "narr", Role: "assistant", Kind: proto.KindText, Narration: true, Text: "thinking", TS: now.Add(time.Millisecond)},
		}, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, reply, _, ok := Observe(tc.items, tc.id, proto.Session{Status: tc.status, UpdatedAt: tc.updated})
			if ok != tc.done {
				t.Fatalf("ok = %v, want %v (state %q)", ok, tc.done, state)
			}
			if !ok {
				return
			}
			if state != tc.wantState {
				t.Fatalf("state = %q, want %q", state, tc.wantState)
			}
			if tc.wantState == "completed" && reply != "sample checked" {
				t.Fatalf("reply = %q", reply)
			}
		})
	}
}

func TestFindInputCorrelator(t *testing.T) {
	now := time.Now()
	items := inlineItems("mine", now)
	if it, ok := FindInput(items, "mine"); !ok || it.ID != "input" {
		t.Fatalf("FindInput exact = %+v %v", it, ok)
	}
	if _, ok := FindInput(items, "missing"); ok {
		t.Fatal("missing correlator must not resolve")
	}
	// A later plain user text without the correlator makes attribution ambiguous.
	ambiguous := append(append([]proto.Item{}, items...), proto.Item{ID: "later", Role: "user", Kind: proto.KindText, Text: "what about this"})
	if _, ok := FindInput(ambiguous, "mine"); ok {
		t.Fatal("a later uncorrelated user text must make the input ambiguous")
	}
}

func TestFinalReadBudgetIsPositive(t *testing.T) {
	if FinalReadBudget <= 0 || PollInterval <= 0 {
		t.Fatalf("timing constants must be positive: poll=%s final=%s", PollInterval, FinalReadBudget)
	}
}

func TestWaitDurationCaps(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want time.Duration
		bad  bool
	}{
		{`{}`, 0, false}, {`{"wait_seconds":0}`, 0, false}, {`{"wait_seconds":3}`, 3 * time.Second, false},
		{`{"wait_seconds":922337236854775807}`, MaxWait, false},
		{`{"wait_seconds":-1}`, 0, true}, {`{"wait_seconds":0.5}`, 0, true}, {`{"wait_seconds":"1"}`, 0, true},
	} {
		got, err := WaitDuration(json.RawMessage(tc.raw))
		if got != tc.want || (err != nil) != tc.bad {
			t.Fatalf("%s: %v %v", tc.raw, got, err)
		}
	}
}

func TestPollGateSkipsRedundantReadsAndWakesOnTransitions(t *testing.T) {
	var gate PollGate
	t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	const fallback = 8 * time.Second

	working1 := proto.Session{Status: proto.StatusWorking, Rev: 10, UpdatedAt: t0, LastText: "step 1"}
	if !gate.ShouldRead("box", "s1", t0, fallback, working1) {
		t.Fatal("first poll must always read")
	}
	gate.Record("box", "s1", t0, working1, true)

	// While still StatusWorking, Rev/UpdatedAt/LastText ticks skip redundant session.items RPCs.
	working2 := proto.Session{Status: proto.StatusWorking, Rev: 11, UpdatedAt: t0.Add(time.Second), LastText: "step 2"}
	if gate.ShouldRead("box", "s1", t0.Add(time.Second), fallback, working2) {
		t.Fatal("active working Rev/UpdatedAt tick must skip redundant read inside fallback window")
	}
	// PendingInteractions increase wakes immediately.
	workingPending := working2
	workingPending.PendingInteractions = 1
	if !gate.ShouldRead("box", "s1", t0.Add(time.Second), fallback, workingPending) {
		t.Fatal("PendingInteractions change must wake immediately")
	}
	// Transition out of StatusWorking (Done/Idle/Blocked/Interrupted) wakes immediately.
	done := proto.Session{Status: proto.StatusDone, Rev: 12, UpdatedAt: t0.Add(2 * time.Second)}
	if !gate.ShouldRead("box", "s1", t0.Add(2*time.Second), fallback, done) {
		t.Fatal("Working->Done transition must wake immediately")
	}
	// Periodic fallback still runs after fallback duration elapses.
	if !gate.ShouldRead("box", "s1", t0.Add(fallback), fallback, working2) {
		t.Fatal("fallback interval must trigger periodic read")
	}

	// Non-working state allows 1 immediate retry (covering Working->Done single-tick flush race),
	// then throttles unchanged snapshots to the fallback interval.
	gate.Record("box", "s1", t0.Add(2*time.Second), done, true)
	if !gate.ShouldRead("box", "s1", t0.Add(3*time.Second), fallback, done) {
		t.Fatal("first unchanged Done poll must allow 1 immediate flush retry")
	}
	gate.Record("box", "s1", t0.Add(3*time.Second), done, true)
	if gate.ShouldRead("box", "s1", t0.Add(4*time.Second), fallback, done) {
		t.Fatal("second unchanged Done poll must throttle inside fallback window")
	}
	if !gate.ShouldRead("box", "s1", t0.Add(3*time.Second+fallback), fallback, done) {
		t.Fatal("fallback interval must still allow periodic Done recheck")
	}
	// After fallback read with same unchanged Done snapshot, immediate next tick remains throttled.
	gate.Record("box", "s1", t0.Add(3*time.Second+fallback), done, true)
	if gate.ShouldRead("box", "s1", t0.Add(4*time.Second+fallback), fallback, done) {
		t.Fatal("long-idle unchanged snapshot must not get extra immediate retries after fallback")
	}
	// Metadata change on Done resets immediate retry budget and wakes immediately.
	doneRev := done
	doneRev.Rev = 13
	if !gate.ShouldRead("box", "s1", t0.Add(4*time.Second+fallback), fallback, doneRev) {
		t.Fatal("Done Rev change must wake immediately")
	}
	gate.Record("box", "s1", t0.Add(4*time.Second+fallback), doneRev, true)
	if !gate.ShouldRead("box", "s1", t0.Add(5*time.Second+fallback), fallback, doneRev) {
		t.Fatal("fresh non-working snapshot must receive 1 immediate retry again")
	}
	// Target change wakes immediately.
	if !gate.ShouldRead("box", "s2", t0.Add(5*time.Second+fallback), fallback, doneRev) {
		t.Fatal("session target change must wake immediately")
	}
}

func TestRunLoopSkipsWorkingTicksAndCatchesSingleTickDoneFlushRace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var gate PollGate
		const poll = time.Second
		const fallback = FallbackPollMultiplier * poll
		t0 := time.Now()
		snap := proto.Session{Status: proto.StatusWorking, Rev: 1, UpdatedAt: t0}
		ticks := 0
		reads := 0
		doneFlushed := false

		endState := RunLoop(context.Background(), 20*time.Second, poll, func(_ context.Context, force bool) (bool, bool) {
			ticks++
			switch ticks {
			case 2, 3, 4:
				snap.Rev = int64(ticks)
				snap.UpdatedAt = time.Now()
			case 5:
				// Working -> Done before transcript reply has flushed (single-tick race).
				snap.Status = proto.StatusDone
				snap.Rev = 10
				snap.UpdatedAt = time.Now().Add(time.Second)
			case 6:
				// Reply flushes on the next tick with unchanged Done snapshot.
				doneFlushed = true
			}
			if !force && gate.HasRead() && !gate.ShouldRead("box", "s1", time.Now(), fallback, snap) {
				return false, false
			}
			reads++
			items := inlineItems("mine", t0)[:2]
			if doneFlushed {
				items = inlineItems("mine", t0)
			}
			if state, _, _, ok := Observe(items, "mine", snap); ok && state == "completed" {
				return true, true
			}
			gate.Record("box", "s1", time.Now(), snap, true)
			return false, false
		})
		if endState != "" {
			t.Fatalf("endState = %q, want decided", endState)
		}
		if ticks != 6 {
			t.Fatalf("ticks = %d, want 6 (must catch Done flush race on next tick without 8s delay)", ticks)
		}
		if reads != 3 {
			t.Fatalf("reads = %d, want 3 (initial + Working->Done transition + 1 immediate flush retry)", reads)
		}
	})
}

func TestMatchQuestionBounds(t *testing.T) {
	t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	cards := []proto.Interaction{
		{ID: "old", MachineID: "box", SessionID: "s1", Kind: proto.IxQuestion, CreatedAt: t0.Add(-time.Second)},
		{ID: "priv", MachineID: "box", SessionID: "s1", Kind: proto.IxQuestion, Private: true, CreatedAt: t0},
		{ID: "other", MachineID: "box", SessionID: "s2", Kind: proto.IxQuestion, CreatedAt: t0},
		{ID: "match", MachineID: "box", SessionID: "s1", Kind: proto.IxElicitation, CreatedAt: t0.Add(time.Millisecond)},
	}
	if _, ok := MatchQuestion(cards, "box", "s1", time.Time{}); ok {
		t.Fatal("zero inputTS must never match")
	}
	ix, ok := MatchQuestion(cards, "box", "s1", t0)
	if !ok || ix.ID != "match" {
		t.Fatalf("MatchQuestion = %+v %v, want match", ix, ok)
	}
}

func TestObserveDoneAtReplyTimestamp(t *testing.T) {
	items := inlineItems("mine", time.Now())
	at := items[2].TS
	items = append(items, proto.Item{ID: "end", Role: "system", Kind: "turn_duration", TS: at})
	for _, status := range []string{proto.StatusIdle, proto.StatusDone} {
		for _, updated := range []time.Time{at, at.Add(-time.Second)} {
			if state, reply, _, ok := Observe(items, "mine", proto.Session{Status: status, UpdatedAt: updated}); !ok || state != "completed" || reply != items[2].Text {
				t.Fatalf("%s at %v: %s %q", status, updated, state, reply)
			}
		}
	}
}

func TestObserveRejectsStaleSnapshotBeforeReply(t *testing.T) {
	items := inlineItems("mine", time.Now())
	c := proto.Session{Status: proto.StatusDone, Agent: "agy", UpdatedAt: items[2].TS.Add(-time.Second)}
	if _, _, _, ok := Observe(items, "mine", c); ok {
		t.Fatal("stale snapshot completed without turn end")
	}
}

func TestObserveDoesNotCompleteMidTurnWithPendingTool(t *testing.T) {
	items := inlineItems("mine", time.Now())
	for _, tail := range []proto.Item{{Kind: proto.KindToolUse}, {Kind: proto.KindThinking}, {Kind: proto.KindNotice, Wake: true}, {Kind: proto.KindText, Role: "assistant", Narration: true}} {
		if _, _, _, ok := Observe(append(items, tail), "mine", proto.Session{Status: proto.StatusIdle, UpdatedAt: items[2].TS}); ok {
			t.Fatalf("completed with active tail %+v", tail)
		}
	}
}

func TestObservePresentationTailAndRepeatedInput(t *testing.T) {
	at := time.Date(2026, 1, 10, 12, 0, 0, 0, time.FixedZone("east", 8*3600))
	items := inlineItems("mine", at)
	items[2].Text = "first line\nsecond line"
	session := proto.Session{Status: proto.StatusDone, UpdatedAt: items[2].TS.UTC()}
	for _, tail := range []proto.Item{{Kind: proto.KindVisualization, Role: "assistant"}, {Kind: proto.KindRecap}, {Kind: "model_change", Role: "system"}} {
		page := append(items, tail)
		if state, reply, _, ok := Observe(page, "mine", session); !ok || state != "completed" || reply != items[2].Text {
			t.Fatalf("metadata %s: %q %q", tail.Kind, state, reply)
		}
		if _, _, _, ok := Observe(append(page, proto.Item{Kind: proto.KindToolUse}, tail), "mine", session); ok {
			t.Fatal("presentation hid a tool")
		}
	}
	repeated := append(items, proto.Item{Kind: proto.KindToolUse}, proto.Item{Kind: "turn_duration"}, items[1])
	if _, _, _, ok := Observe(repeated, "mine", session); ok {
		t.Fatal("prior reply crossed a repeated input")
	}
	if _, reply, _, ok := Observe(append(repeated, items[2]), "mine", session); !ok || reply != items[2].Text {
		t.Fatal("repeat did not reset active state")
	}
}

func TestObserveRuntimeTurnEnds(t *testing.T) {
	items := inlineItems("mine", time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC))
	codex := transcript.ParseLine(4, []byte(`{"timestamp":"2026-01-10T12:00:01Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"turn","duration_ms":1000}}`), &transcript.Meta{})
	if len(codex) != 1 || codex[0].TurnDuration == nil {
		t.Fatalf("missing Codex turn: %+v", codex)
	}
	for agent, end := range map[string]proto.Item{"codex": codex[0], "agy": {ID: "end", Role: "system", Kind: "turn_duration", TS: items[2].TS, TurnDuration: &proto.TurnDuration{Source: "agy_turn_end", ParentUUID: "reply", UserItemID: "input"}}} {
		page := append(items, proto.Item{Role: "assistant", Kind: proto.KindVisualization}, end)
		if state, reply, _, ok := Observe(page, "mine", proto.Session{Agent: agent, Status: proto.StatusDone, UpdatedAt: items[1].TS}); !ok || state != "completed" || reply != items[2].Text {
			t.Fatalf("%s: %q %q", agent, state, reply)
		}
	}
}

func TestObserveRejectsErrorCutoffRefusalPlaceholderAndErrorNotices(t *testing.T) {
	t0 := time.Date(2026, 12, 17, 6, 0, 0, 0, time.UTC)
	ask := proto.Item{ID: "in", Role: "user", Kind: proto.KindText, ClientMsgID: "m1", TS: t0}
	partial := proto.Item{ID: "r1", Role: "assistant", Kind: proto.KindText, Text: "Working on it", TS: t0.Add(time.Second)}
	done := proto.Session{Status: proto.StatusDone, UpdatedAt: t0.Add(3 * time.Second)}

	for _, tc := range []struct {
		name  string
		items []proto.Item
	}{
		{
			name:  "assistant IsError",
			items: []proto.Item{ask, {ID: "e1", Role: "assistant", Kind: proto.KindText, IsError: true, Text: "Connection reset", TS: t0.Add(time.Second)}},
		},
		{
			name:  "clipped assistant IsError",
			items: []proto.Item{ask, {ID: "e1", Role: "assistant", Kind: proto.KindText, IsError: true, Text: "Long error...", FullSize: 50000, TS: t0.Add(time.Second)}},
		},
		{
			name:  "API error cutoff text",
			items: []proto.Item{ask, {ID: "e1", Role: "assistant", Kind: proto.KindText, Text: "API Error: 529 overloaded", TS: t0.Add(time.Second)}},
		},
		{
			name:  "login refusal cutoff text",
			items: []proto.Item{ask, {ID: "e1", Role: "assistant", Kind: proto.KindText, Text: "Please run /login · API Error: 403", TS: t0.Add(time.Second)}},
		},
		{
			name:  "model refusal assistant text",
			items: []proto.Item{ask, {ID: "e1", Role: "assistant", Kind: proto.KindText, Text: "Refused", ModelRefusal: &proto.ModelRefusal{Subtype: "model_refusal_fallback"}, TS: t0.Add(time.Second)}},
		},
		{
			name:  "codex quiet heartbeat",
			items: []proto.Item{ask, {ID: "e1", Role: "assistant", Kind: proto.KindText, Text: "No alert to report.", CodexHeartbeatQuiet: true, TS: t0.Add(time.Second)}},
		},
		{
			name:  "unclipped placeholder reply",
			items: []proto.Item{ask, {ID: "e1", Role: "assistant", Kind: proto.KindText, Text: "No response requested.", TS: t0.Add(time.Second)}},
		},
		{
			name:  "partial reply followed by API Error assistant text",
			items: []proto.Item{ask, partial, {ID: "e1", Role: "assistant", Kind: proto.KindText, Text: "API Error: 529 overloaded", TS: t0.Add(2 * time.Second)}},
		},
		{
			name:  "partial reply followed by IsError notice",
			items: []proto.Item{ask, partial, {ID: "n1", Role: "system", Kind: proto.KindNotice, IsError: true, Text: "Request failed", TS: t0.Add(2 * time.Second)}},
		},
		{
			name:  "partial reply followed by API Error notice",
			items: []proto.Item{ask, partial, {ID: "n1", Role: "system", Kind: proto.KindNotice, Text: "API Error: 503 Service Unavailable", TS: t0.Add(2 * time.Second)}},
		},
		{
			name:  "partial reply followed by APIErrorPrefix notice",
			items: []proto.Item{ask, partial, {ID: "n1", Role: "system", Kind: proto.KindNotice, Text: transcript.APIErrorPrefix + "503", TS: t0.Add(2 * time.Second)}},
		},
		{
			name:  "partial reply followed by ModelRefusal notice",
			items: []proto.Item{ask, partial, {ID: "n1", Role: "system", Kind: proto.KindNotice, Text: "Upstream refused", ModelRefusal: &proto.ModelRefusal{Subtype: "model_refusal_fallback"}, TS: t0.Add(2 * time.Second)}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if state, reply, _, ok := Observe(tc.items, "m1", done); ok {
				t.Fatalf("%s: unexpectedly confirmed state=%q reply=%q", tc.name, state, reply)
			}
		})
	}

	t.Run("later genuine answer after error notice confirms recovery reply", func(t *testing.T) {
		items := []proto.Item{
			ask,
			{ID: "n1", Role: "system", Kind: proto.KindNotice, IsError: true, Text: "API Error: 503 retrying", TS: t0.Add(time.Second)},
			{ID: "r2", Role: "assistant", Kind: proto.KindText, Text: "Recovered after API Error: 503.", TS: t0.Add(2 * time.Second)},
		}
		state, reply, _, ok := Observe(items, "m1", done)
		if !ok || state != "completed" || reply != "Recovered after API Error: 503." {
			t.Fatalf("recovery reply: ok=%v state=%q reply=%q", ok, state, reply)
		}
	})

	t.Run("error-only and placeholder-only turns settle interrupted when session stops", func(t *testing.T) {
		for _, status := range []string{proto.StatusInterrupted, proto.StatusOffline} {
			for _, tc := range []struct {
				name    string
				items   []proto.Item
				freshAt time.Time
				staleAt time.Time
			}{
				{
					name:    "assistant API Error",
					items:   []proto.Item{ask, {ID: "e1", Role: "assistant", Kind: proto.KindText, IsError: true, Text: "API Error: 529 overloaded", TS: t0.Add(time.Second)}},
					freshAt: t0.Add(time.Second),
					staleAt: t0,
				},
				{
					name:    "system API Error notice only",
					items:   []proto.Item{ask, {ID: "n1", Role: "system", Kind: proto.KindNotice, IsError: true, Text: "API Error: 503 Service Unavailable", TS: t0.Add(2 * time.Second)}},
					freshAt: t0,
					staleAt: t0.Add(-time.Second),
				},
				{
					name: "partial reply followed by later system API Error notice",
					items: []proto.Item{
						ask,
						partial,
						{ID: "n1", Role: "system", Kind: proto.KindNotice, IsError: true, Text: "API Error: 503 Service Unavailable", TS: t0.Add(2 * time.Second)},
					},
					freshAt: partial.TS,
					staleAt: t0,
				},
				{
					name:    "placeholder reply",
					items:   []proto.Item{ask, {ID: "p1", Role: "assistant", Kind: proto.KindText, Text: "No response requested.", TS: t0.Add(time.Second)}},
					freshAt: t0.Add(time.Second),
					staleAt: t0,
				},
				{
					name:    "immediate InterruptedNotice right after input",
					items:   []proto.Item{ask, {ID: "stop1", Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice, TS: t0.Add(2 * time.Second)}},
					freshAt: t0,
					staleAt: t0.Add(-time.Second),
				},
				{
					name:    "narration only before stop",
					items:   []proto.Item{ask, {ID: "nar1", Role: "assistant", Kind: proto.KindText, Narration: true, Text: "Checking...", TS: t0.Add(time.Second)}},
					freshAt: t0.Add(time.Second),
					staleAt: t0,
				},
				{
					name:    "tool_use only before stop",
					items:   []proto.Item{ask, {ID: "tu1", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", TS: t0.Add(time.Second)}},
					freshAt: t0.Add(time.Second),
					staleAt: t0,
				},
				{
					name:    "thinking only before stop",
					items:   []proto.Item{ask, {ID: "th1", Role: "assistant", Kind: proto.KindThinking, Text: "planning", TS: t0.Add(time.Second)}},
					freshAt: t0.Add(time.Second),
					staleAt: t0,
				},
				{
					name: "tool_use and tool_result followed by system error notice anchor on tool_result",
					items: []proto.Item{
						ask,
						{ID: "tu1", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", TS: t0.Add(time.Second)},
						{ID: "tr1", Role: "user", Kind: proto.KindToolResult, ToolUseID: "tu1", Text: "ok", TS: t0.Add(2 * time.Second)},
						{ID: "n1", Role: "system", Kind: proto.KindNotice, IsError: true, Text: "API Error: 503", TS: t0.Add(3 * time.Second)},
					},
					freshAt: t0.Add(2 * time.Second),
					staleAt: t0.Add(time.Second),
				},
			} {
				state, reply, _, ok := Observe(tc.items, "m1", proto.Session{Status: status, UpdatedAt: tc.freshAt})
				if !ok || state != "interrupted" || reply != "" {
					t.Fatalf("%s/%s: got ok=%v state=%q reply=%q, want true/interrupted/empty", status, tc.name, ok, state, reply)
				}
				// Stale UpdatedAt prior to the turn's non-system activity must not settle early.
				if _, _, _, staleOK := Observe(tc.items, "m1", proto.Session{Status: status, UpdatedAt: tc.staleAt}); staleOK {
					t.Fatalf("%s/%s: settled on stale snapshot at %v", status, tc.name, tc.staleAt)
				}
				// Pre-reply/error turns must still never confirm completed on StatusDone/StatusIdle.
				if s, r, _, doneOK := Observe(tc.items, "m1", proto.Session{Status: proto.StatusDone, UpdatedAt: t0.Add(4 * time.Second)}); doneOK {
					t.Fatalf("done/%s: unexpectedly confirmed state=%q reply=%q", tc.name, s, r)
				}
			}
		}
	})
}
