package transcript

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A turn is closed where the runtime says so, and is named by that end; whatever starts or continues a turn after it
// leaves no closed turn to go by.
func TestLastTurnEnd(t *testing.T) {
	ask := proto.Item{ID: "u1#0", Kind: proto.KindText, Role: "user", Text: "修登录崩溃"}
	reply := proto.Item{ID: "a1#0", Kind: proto.KindText, Role: "assistant", Text: "修好了"}
	codexEnd := proto.Item{ID: "line9#0", Kind: "turn_duration", Role: "system", TurnDuration: &proto.TurnDuration{DurationMS: 5, Source: "codex_task_complete", TurnID: "turn-7"}}
	claudeEnd := proto.Item{ID: "d1#0", Kind: "turn_duration", Role: "system", TurnDuration: &proto.TurnDuration{DurationMS: 5, Source: "claude", ParentUUID: "a1"}}
	agyEnd := proto.Item{ID: "2@abc123#turn_duration", Kind: "turn_duration", Role: "system", TurnDuration: &proto.TurnDuration{DurationMS: 0, Source: "agy_turn_end", ParentUUID: "2@abc123", UserItemID: "u1#0"}}
	stopped := proto.Item{ID: "n1#0", Kind: proto.KindNotice, Role: "system", Text: InterruptedNotice}
	for _, c := range []struct {
		name  string
		items []proto.Item
		key   string
	}{
		{"nothing read", nil, ""},
		{"open: the reply is last", []proto.Item{ask, reply}, ""},
		{"open: a tool runs", []proto.Item{ask, reply, {ID: "t1#0", Kind: proto.KindToolUse, Role: "assistant", ToolUseID: "c"}}, ""},
		{"Codex task_complete: its turn id", []proto.Item{ask, reply, codexEnd}, "turn-7"},
		{"Claude Code turn_duration: its item", []proto.Item{ask, reply, claudeEnd}, "d1#0"},
		{"Antigravity turn_duration: its item", []proto.Item{ask, reply, agyEnd}, "2@abc123#turn_duration"},
		{"Antigravity turn_duration followed by checkpoint notice", []proto.Item{ask, reply, agyEnd, {ID: "3@abc123#0", Kind: proto.KindNotice, Role: "system", Text: "上下文已压缩"}}, "2@abc123#turn_duration"},
		{"stopped by the user", []proto.Item{ask, stopped}, "n1#0"},
		{"an end with nothing to name it", []proto.Item{ask, reply, {Kind: "turn_duration", Role: "system"}}, ""},
		{"a compaction notice after the end", []proto.Item{ask, reply, codexEnd, {ID: "n2#0", Kind: proto.KindNotice, Role: "system", Text: "compacted", Compact: &proto.Compact{}}}, "turn-7"},
		{"a queued message started the next turn", []proto.Item{ask, reply, codexEnd, {ID: "u2#0", Kind: proto.KindText, Role: "user", Text: "再看看深色", Queued: true}}, ""},
		{"a wake started the next turn", []proto.Item{ask, reply, claudeEnd, {ID: "w1#0", Kind: proto.KindNotice, Role: "system", Wake: true}}, ""},
		{"a background task's notice started the next turn", []proto.Item{ask, reply, claudeEnd, {ID: "k1#0", Kind: proto.KindNotice, Role: "system", Task: &proto.TaskNote{Kind: "shell"}}}, ""},
		{"the next turn ended too", []proto.Item{ask, reply, codexEnd, {ID: "u2#0", Kind: proto.KindText, Role: "user", Text: "再看看深色", Queued: true},
			{ID: "line20#0", Kind: "turn_duration", Role: "system", TurnDuration: &proto.TurnDuration{DurationMS: 5, Source: "codex_task_complete", TurnID: "turn-8"}}}, "turn-8"},
	} {
		key, _ := LastTurnEnd(c.items)
		if key != c.key {
			t.Errorf("%s: key %q, want %q", c.name, key, c.key)
		}
	}
}

func TestLastTurnEndForSession(t *testing.T) {
	at := time.Now().UTC()
	ask := proto.Item{ID: "1@abc#0", Kind: proto.KindText, Role: "user", Text: "Fix bug", TS: at}
	reply := proto.Item{ID: "2@abc#0", Kind: proto.KindText, Role: "assistant", Text: "Fixed and verified.", TS: at}
	agyEnd := proto.Item{ID: "2@abc#turn_duration", Kind: "turn_duration", Role: "system", TS: at,
		TurnDuration: &proto.TurnDuration{DurationMS: 0, Source: "agy_turn_end", ParentUUID: "2@abc", UserItemID: "1@abc#0"}}
	checkpoint := proto.Item{ID: "3@abc#0", Kind: proto.KindNotice, Role: "system", Text: "上下文已压缩", TS: at}

	agyDone := proto.Session{Agent: "antigravity", Launcher: "antigravity", Status: proto.StatusDone}
	agyUnknown := proto.Session{Agent: "antigravity", Launcher: "antigravity", Status: proto.StatusUnknown}
	agyIdle := proto.Session{Agent: "antigravity", Launcher: "antigravity", Status: proto.StatusIdle}
	claudeDone := proto.Session{Agent: "claude", Launcher: "claude", Status: proto.StatusDone}
	codexDone := proto.Session{Agent: "codex", Launcher: "codex", Status: proto.StatusDone}

	for _, tc := range []struct {
		name  string
		row   proto.Session
		items []proto.Item
		key   string
	}{
		{"antigravity turn_duration closes even when status unknown", agyUnknown, []proto.Item{ask, reply, agyEnd}, "2@abc#turn_duration"},
		{"antigravity turn_duration closes when status done", agyDone, []proto.Item{ask, reply, agyEnd}, "2@abc#turn_duration"},
		{"older antigravity done transcript without turn_duration falls back to final reply", agyDone, []proto.Item{ask, reply}, "reply:2@abc#0"},
		{"older antigravity done transcript allows trailing checkpoint notice", agyDone, []proto.Item{ask, reply, checkpoint}, "reply:2@abc#0"},
		{"older antigravity unknown without turn_duration stays open", agyUnknown, []proto.Item{ask, reply}, ""},
		{"older antigravity idle without turn_duration stays open", agyIdle, []proto.Item{ask, reply}, ""},
		{"claude done without turn_duration stays strict", claudeDone, []proto.Item{ask, reply}, ""},
		{"codex done without turn_duration stays strict", codexDone, []proto.Item{ask, reply}, ""},
		{"antigravity done ending in narration stays open", agyDone, []proto.Item{ask, {ID: "2@abc#0", Kind: proto.KindText, Role: "assistant", Text: "Working on it", Narration: true, TS: at}}, ""},
		{"antigravity done ending in tool call stays open", agyDone, []proto.Item{ask, {ID: "2@abc#0", Kind: proto.KindToolUse, Role: "assistant", ToolUseID: "c1", TS: at}}, ""},
		{"antigravity done with empty reply stays open", agyDone, []proto.Item{ask, {ID: "2@abc#0", Kind: proto.KindText, Role: "assistant", Text: "   ", TS: at}}, ""},
		{"antigravity done with zero timestamp stays open", agyDone, []proto.Item{ask, {ID: "2@abc#0", Kind: proto.KindText, Role: "assistant", Text: "Done"}}, ""},
	} {
		key, _ := LastTurnEndForSession(tc.row, tc.items)
		if key != tc.key {
			t.Errorf("%s: key=%q, want key=%q", tc.name, key, tc.key)
		}
	}
}

func TestLastTurnEndForSessionSkipsOnlyStandaloneCompaction(t *testing.T) {
	start := time.Now().UTC()
	finish := start.Add(time.Second)
	row := proto.Session{Agent: "agy", Status: proto.StatusDone, Compaction: &proto.Compaction{
		State: proto.CompactionDone, StartedAt: start, FinishedAt: &finish,
	}}
	for _, tc := range []struct {
		at     time.Time
		closed bool
	}{
		{start.Add(-time.Second), true},
		{finish, false},
		{finish.Add(time.Second), true},
	} {
		items := []proto.Item{{ID: "end", Kind: "turn_duration", TS: tc.at}}
		if key, at := LastTurnEndForSession(row, items); (key != "") != tc.closed || tc.closed && !at.Equal(tc.at) {
			t.Errorf("end at %v: got %q at %v, want closed=%t", tc.at.Sub(start), key, at, tc.closed)
		}
	}
}

func TestLastTurnEndForSessionRejectsErrorCutoffRefusalAndPlaceholderReplies(t *testing.T) {
	at := time.Date(2026, 12, 17, 6, 0, 0, 0, time.UTC)
	ask := proto.Item{ID: "1@abc#0", Kind: proto.KindText, Role: "user", Text: "Run check", TS: at}
	reply := proto.Item{ID: "2@abc#0", Kind: proto.KindText, Role: "assistant", Text: "Partial progress", TS: at.Add(time.Second)}
	agyDone := proto.Session{Agent: "antigravity", Launcher: "antigravity", Status: proto.StatusDone}

	for _, tc := range []struct {
		name  string
		items []proto.Item
	}{
		{
			name:  "assistant IsError item",
			items: []proto.Item{ask, {ID: "2@abc#0", Kind: proto.KindText, Role: "assistant", IsError: true, Text: "Upstream connection reset", TS: at.Add(time.Second)}},
		},
		{
			name:  "clipped assistant IsError item",
			items: []proto.Item{ask, {ID: "2@abc#0", Kind: proto.KindText, Role: "assistant", IsError: true, Text: "Error body...", FullSize: 40960, TS: at.Add(time.Second)}},
		},
		{
			name:  "API error cutoff assistant text",
			items: []proto.Item{ask, {ID: "2@abc#0", Kind: proto.KindText, Role: "assistant", Text: "API Error: 529 overloaded", TS: at.Add(time.Second)}},
		},
		{
			name:  "clipped API error cutoff text",
			items: []proto.Item{ask, {ID: "2@abc#0", Kind: proto.KindText, Role: "assistant", Text: "API Error: 500 internal...", FullSize: 32768, TS: at.Add(time.Second)}},
		},
		{
			name:  "model refusal assistant text",
			items: []proto.Item{ask, {ID: "2@abc#0", Kind: proto.KindText, Role: "assistant", Text: "Refused", ModelRefusal: &proto.ModelRefusal{Subtype: "model_refusal_fallback"}, TS: at.Add(time.Second)}},
		},
		{
			name:  "codex quiet heartbeat item",
			items: []proto.Item{ask, {ID: "2@abc#0", Kind: proto.KindText, Role: "assistant", Text: "No alert to report.", CodexHeartbeatQuiet: true, TS: at.Add(time.Second)}},
		},
		{
			name:  "trailing IsError notice after partial reply",
			items: []proto.Item{ask, reply, {ID: "3@abc#0", Kind: proto.KindNotice, Role: "system", IsError: true, Text: "Turn failed", TS: at.Add(2 * time.Second)}},
		},
		{
			name:  "trailing API Error notice after partial reply",
			items: []proto.Item{ask, reply, {ID: "3@abc#0", Kind: proto.KindNotice, Role: "system", Text: "API Error: 503 Service Unavailable", TS: at.Add(2 * time.Second)}},
		},
		{
			name:  "trailing APIErrorPrefix notice after partial reply",
			items: []proto.Item{ask, reply, {ID: "3@abc#0", Kind: proto.KindNotice, Role: "system", Text: APIErrorPrefix + "503", TS: at.Add(2 * time.Second)}},
		},
		{
			name:  "trailing ModelRefusal notice after partial reply",
			items: []proto.Item{ask, reply, {ID: "3@abc#0", Kind: proto.KindNotice, Role: "system", Text: "Upstream refused", ModelRefusal: &proto.ModelRefusal{Subtype: "model_refusal_fallback"}, TS: at.Add(2 * time.Second)}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if key, endAt := LastTurnEndForSession(agyDone, tc.items); key != "" || !endAt.IsZero() {
				t.Fatalf("%s: got key=%q at=%v, want empty", tc.name, key, endAt)
			}
		})
	}

	t.Run("placeholder-only reply still closes turn for bounded recovery", func(t *testing.T) {
		items := []proto.Item{ask, {ID: "2@abc#0", Kind: proto.KindText, Role: "assistant", Text: "No response requested.", TS: at.Add(time.Second)}}
		if key, endAt := LastTurnEndForSession(agyDone, items); key != "reply:2@abc#0" || !endAt.Equal(at.Add(time.Second)) {
			t.Fatalf("placeholder-only reply = (%q, %v), want (reply:2@abc#0, %v)", key, endAt, at.Add(time.Second))
		}
	})

	t.Run("ordinary prose quoting API Error still closes turn", func(t *testing.T) {
		items := []proto.Item{ask, {ID: "2@abc#0", Kind: proto.KindText, Role: "assistant", Text: "Fixed the API Error: 529 retry loop.", TS: at.Add(time.Second)}}
		if key, _ := LastTurnEndForSession(agyDone, items); key != "reply:2@abc#0" {
			t.Fatalf("ordinary prose key = %q, want reply:2@abc#0", key)
		}
	})
}
