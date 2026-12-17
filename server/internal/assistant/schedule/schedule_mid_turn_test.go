package schedule

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestScheduledWatchStaysOpenDuringMidTurnItems(t *testing.T) {
	t.Run("mid-turn tool_use thinking and system items with stale done status", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			runCtx, cancel := context.WithCancel(context.Background())
			defer func() { cancel(); synctest.Wait() }()
			task := Task{ID: "evening", Title: "Evening review", Prompt: "Collect updates.", Repeat: RepeatDaily, Time: "20:00", Enabled: true}
			f := newStateWatcherFixture(t, runCtx, task)
			done := proto.Session{MachineID: "mac", SessionID: f.sid, Assistant: true, Status: proto.StatusDone, State: proto.StateIdle, Cwd: "/tmp/work"}
			f.host.setItems(proto.Item{ID: "prev", Role: "assistant", Kind: proto.KindText, Text: "prior run"}, f.prompt,
				proto.Item{ID: "sys-1", Role: "system", Kind: "system", Text: "session ready"})
			f.base.SetSessions("mac", done)
			synctest.Wait()
			<-time.After(3 * f.component.TurnPoll())
			f.host.setItems(f.prompt, proto.Item{ID: "th-1", Role: "assistant", Kind: proto.KindThinking, Text: "checking"})
			<-time.After(3 * f.component.TurnPoll())
			f.host.setItems(f.prompt, proto.Item{ID: "tu-1", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "c1"})
			<-time.After(4 * f.component.TurnPoll())
			synctest.Wait()
			if _, err := f.stage(t.Context(), f.key, "cursor-v2"); err != nil {
				t.Fatalf("schedule_state_set rejected while turn was running tools: %v", err)
			}
			f.host.setItems(f.prompt,
				proto.Item{ID: "tu-1", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "c1"},
				proto.Item{ID: "tr-1", Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "ok"},
				proto.Item{ID: "a-final", Role: "assistant", Kind: proto.KindText, Text: "Summary ready."}, turnDurationItem())
			<-time.After(4 * f.component.TurnPoll())
			synctest.Wait()
			if note := f.note(); note == nil || note.Text != "cursor-v2" || note.Revision != 1 {
				t.Fatalf("state note not committed after stale-status turn finished: %+v", note)
			}
		})
	})

	t.Run("mid-turn narration text before tool_use does not end watch on first poll", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			runCtx, cancel := context.WithCancel(context.Background())
			defer func() { cancel(); synctest.Wait() }()
			task := Task{ID: "digest", Title: "Digest", Prompt: "Build digest.", Repeat: RepeatInterval, EveryMinutes: 60, Enabled: true}
			f := newStateWatcherFixture(t, runCtx, task)
			f.base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: f.sid, Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/tmp/work"})
			f.host.setItems(f.prompt, proto.Item{ID: "narr-1", Role: "assistant", Kind: proto.KindText, Text: "Checking now."})
			synctest.Wait()
			<-time.After(f.component.TurnPoll())
			f.host.setItems(f.prompt,
				proto.Item{ID: "narr-1", Role: "assistant", Kind: proto.KindText, Text: "Checking now."},
				proto.Item{ID: "tu-2", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "c2"})
			<-time.After(3 * f.component.TurnPoll())
			synctest.Wait()
			if _, err := f.stage(t.Context(), f.key, "digest-2"); err != nil {
				t.Fatalf("schedule_state_set rejected after narration+tool_use: %v", err)
			}
			f.host.setItems(f.prompt,
				proto.Item{ID: "narr-1", Role: "assistant", Kind: proto.KindText, Text: "Checking now."},
				proto.Item{ID: "tu-2", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "c2"},
				proto.Item{ID: "tr-2", Role: "user", Kind: proto.KindToolResult, ToolUseID: "c2", Text: "done"},
				proto.Item{ID: "final", Role: "assistant", Kind: proto.KindText, Text: "Digest sent."}, turnDurationItem())
			<-time.After(4 * f.component.TurnPoll())
			synctest.Wait()
			if note := f.note(); note == nil || note.Text != "digest-2" {
				t.Fatalf("state note not committed: %+v", note)
			}
		})
	})

	t.Run("working status flap back to done while tool_use is unanswered keeps draft open", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			runCtx, cancel := context.WithCancel(context.Background())
			defer func() { cancel(); synctest.Wait() }()
			task := Task{ID: "flap", Title: "Flap check", Prompt: "Run tool.", Repeat: RepeatInterval, EveryMinutes: 60, Enabled: true}
			f := newStateWatcherFixture(t, runCtx, task)
			pendingTool := proto.Item{ID: "tu-3", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "c3"}
			f.host.setItems(f.prompt, pendingTool)
			f.base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: f.sid, Assistant: true, Status: proto.StatusWorking, State: proto.StateWorking})
			synctest.Wait()
			<-time.After(2 * f.component.TurnPoll())
			f.base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: f.sid, Assistant: true, Status: proto.StatusDone, State: proto.StateIdle})
			<-time.After(5 * f.component.TurnPoll())
			synctest.Wait()
			if _, err := f.stage(t.Context(), f.key, "after-flap"); err != nil {
				t.Fatalf("schedule_state_set rejected during mid-tool status flap: %v", err)
			}
			f.host.setItems(f.prompt, pendingTool, proto.Item{ID: "tr-3", Role: "user", Kind: proto.KindToolResult, ToolUseID: "c3", Text: "ok"},
				proto.Item{ID: "a-done", Role: "assistant", Kind: proto.KindText, Text: "All done."}, turnDurationItem())
			<-time.After(4 * f.component.TurnPoll())
			synctest.Wait()
			if note := f.note(); note == nil || note.Text != "after-flap" {
				t.Fatalf("state note not committed after flap recovery: %+v", note)
			}
		})
	})

	t.Run("parallel tool batch trailing tool_result auto-compaction and stillEnded turn_duration race", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			runCtx, cancel := context.WithCancel(context.Background())
			defer func() { cancel(); synctest.Wait() }()
			task := Task{ID: "patrol", Title: "Patrol", Prompt: "Check status.", Repeat: RepeatInterval, EveryMinutes: 60, Enabled: true}
			f := newStateWatcherFixture(t, runCtx, task)
			working := proto.Session{MachineID: "mac", SessionID: f.sid, Assistant: true, Status: proto.StatusWorking, State: proto.StateWorking}
			done := proto.Session{MachineID: "mac", SessionID: f.sid, Assistant: true, Status: proto.StatusDone, State: proto.StateIdle}
			batch := []proto.Item{
				f.prompt,
				{ID: "tu-a", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "a"},
				{ID: "tu-b", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Read", ToolUseID: "b"},
				{ID: "tr-a", Role: "user", Kind: proto.KindToolResult, ToolUseID: "a", Text: "ok"},
				{ID: "tr-b", Role: "user", Kind: proto.KindToolResult, ToolUseID: "b", Text: "ok"},
			}
			f.host.setPage(batch, false)
			f.base.SetSessions("mac", working)
			synctest.Wait()
			<-time.After(2 * f.component.TurnPoll())
			f.base.SetSessions("mac", done)
			<-time.After(5 * f.component.TurnPoll())

			compacting := done
			compacting.Compaction = &proto.Compaction{State: proto.CompactionRunning}
			f.base.SetSessions("mac", compacting)
			<-time.After(4 * f.component.TurnPoll())
			compacted := append(slices.Clone(batch),
				proto.Item{ID: "cb-1", Role: "system", Kind: proto.KindNotice, Text: transcript.CompactedNotice, Compact: &proto.Compact{Trigger: "auto"}},
				proto.Item{ID: "cs-1", Role: "system", Kind: proto.KindNotice, Text: transcript.CompactSummaryNotice})
			f.host.setPage(compacted, false)
			f.base.SetSessions("mac", done)
			<-time.After(5 * f.component.TurnPoll())
			synctest.Wait()
			if _, err := f.stage(t.Context(), f.key, "cursor-post-compact"); err != nil {
				t.Fatalf("schedule_state_set rejected after tool_result/compaction: %v", err)
			}
			if _, err := f.component.ToolScheduleRunQuiet(t.Context(), "mac", f.sid, json.RawMessage(`{"summary":"nothing new"}`)); err != nil {
				t.Fatalf("schedule_run_quiet rejected after auto-compaction: %v", err)
			}

			withQuiet := append(slices.Clone(compacted),
				proto.Item{ID: "tu-q", Role: "assistant", Kind: proto.KindToolUse, ToolName: "mcp__persona__schedule_run_quiet", ToolUseID: "q"},
				proto.Item{ID: "tr-q", Role: "user", Kind: proto.KindToolResult, ToolUseID: "q", Text: `{"quiet":true}`},
				proto.Item{ID: "a-final", Role: "assistant", Kind: proto.KindText, Text: "Nothing new."})
			f.host.setPage(withQuiet, true)
			<-time.After(8 * f.component.TurnPoll())
			synctest.Wait()
			if note := f.note(); note == nil || note.Text != "cursor-post-compact" {
				t.Fatalf("staged state not committed across turn_duration race: %+v", note)
			}
			f.component.sched.Mu.Lock()
			quiet := len(f.component.sched.Runs) > 0 && f.component.sched.Runs[len(f.component.sched.Runs)-1].Quiet
			f.component.sched.Mu.Unlock()
			if !quiet {
				t.Fatal("quiet run not recorded after auto-compaction")
			}
		})
	})
}
