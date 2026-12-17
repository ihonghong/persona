//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func mergedRunArgs(key, text string) json.RawMessage {
	b, _ := json.Marshal(map[string]string{"run_key": key, "text": text})
	return b
}

func extractRunKey(t *testing.T, prompt string) string {
	t.Helper()
	_, suffix, ok := strings.Cut(prompt, "call schedule_state_set with run_key ")
	if !ok {
		t.Fatalf("prompt missing run_key: %q", prompt)
	}
	key, _, _ := strings.Cut(suffix, " ")
	return key
}

func runQuietTool(s *Service, machine, session, summary string) error {
	_, err := runToolOn(s, machine, session, schedule.ScheduleRunQuietTool, map[string]any{"summary": summary})
	return err
}

// Test 1: Pure scheduled run (fresh_each_run and source conversation), including initial Starting state
// and user prompt landing before StatusWorking: state_note advances and schedule_run_quiet succeeds.
func TestScheduledMergedTurnPureRun(t *testing.T) {
	for _, tc := range []struct {
		name      string
		fresh     bool
		sourceSID string
	}{
		{name: "fresh_each_run", fresh: true},
		{name: "source_conversation", sourceSID: "src-chat"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				node := newFakeHub().withMachine()
				s := New(Options{Hub: node, Logf: testLogf(t)})
				s.schedule().SetTurnPoll(time.Second)
				s.runRetry = time.Minute
				setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main-1", "server" })
				if tc.sourceSID != "" {
					node.known[tc.sourceSID] = true
					node.setSessions("server", proto.Session{
						SessionID: tc.sourceSID, MachineID: "server", Assistant: true,
						Status: proto.StatusDone, State: proto.StateIdle, Cwd: "/tmp/work",
					})
					node.setItems(proto.Item{ID: "prev", Role: "assistant", Kind: proto.KindText, Text: "earlier"})
				}
				task := schedule.Task{
					ID: "batch", Title: "Batch check", Prompt: "Check batch; report only on failures.",
					Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true,
					FreshEachRun: tc.fresh, MachineID: "server", SessionID: tc.sourceSID,
				}
				setTasks(s, task)
				sess, err := runNow(t, s, task.ID)
				if err != nil {
					t.Fatal(err)
				}
				if tc.sourceSID != "" && sess.SessionID != tc.sourceSID {
					t.Fatalf("source run fell back to %q, want %q", sess.SessionID, tc.sourceSID)
				}
				prompt := node.lastSend(t)["text"].(string)
				key := extractRunKey(t, prompt)
				promptItem := proto.Item{
					ID: "u-run", Role: "user", Kind: proto.KindText, Text: prompt,
					TS: time.Now(),
				}
				// Starting=true and newly landed user prompt before StatusWorking must not prematurely end the watch.
				node.setItems(promptItem)
				node.setSessions("server", proto.Session{
					SessionID: sess.SessionID, MachineID: "server", Assistant: true,
					Status: proto.StatusDone, Starting: true, Rev: 1, UpdatedAt: time.Now(),
				})
				synctest.Wait()
				<-time.After(3 * s.schedule().TurnPoll())
				synctest.Wait()

				node.setSessions("server", proto.Session{
					SessionID: sess.SessionID, MachineID: "server", Assistant: true,
					Status: proto.StatusWorking, State: proto.StateWorking, Rev: 2, UpdatedAt: time.Now(),
				})
				<-time.After(2 * s.schedule().TurnPoll())
				synctest.Wait()

				if _, err := s.runTool(t.Context(), "server", sess.SessionID, "schedule_state_set", mergedRunArgs(key, "batch #2")); err != nil {
					t.Fatalf("schedule_state_set failed on pure run: %v", err)
				}
				if err := runQuietTool(s, "server", sess.SessionID, "batch #2 clean"); err != nil {
					t.Fatalf("schedule_run_quiet failed on pure run: %v", err)
				}
				doneSess := proto.Session{
					SessionID: sess.SessionID, MachineID: "server", Assistant: true,
					Status: proto.StatusDone, State: proto.StateIdle, LastText: "All clean.",
					Rev: 3, UpdatedAt: time.Now().Add(time.Second),
				}
				node.setItems(promptItem, quietUse("q1", schedule.ScheduleRunQuietTool), quietResult("q1", false), quietReply("All clean."), turnDurationItem())
				node.setSessions("server", doneSess)
				<-time.After(4 * s.schedule().TurnPoll())
				synctest.Wait()

				got, _ := taskByID(s, task.ID)
				if got.StateNote == nil || got.StateNote.Text != "batch #2" || got.StateNote.Revision != 1 {
					t.Fatalf("state note not committed: %+v", got.StateNote)
				}
				_, runs := scheduleState(s)
				if len(runs) == 0 || !runs[len(runs)-1].Quiet || runs[len(runs)-1].Summary != "batch #2 clean" {
					t.Fatalf("run not recorded quiet: %+v", runs)
				}
				if _, quiet := s.schedule().QuietRunTurn(context.Background(), "server", doneSess); !quiet {
					t.Fatal("pure quiet run should suppress push")
				}
				rows := unreadRow(doneSess)
				s.schedule().ApplyQuietRunUnread(rows)
				if rows[0].State != proto.StateIdle {
					t.Fatalf("pure quiet run stayed %s, want idle", rows[0].State)
				}
			})
		})
	}
}

// Test 2: Scheduled run turn merged with automated non-user messages (conversation_send, supervision,
// or scheduled prompt queued into an automated turn) still stages/commits state and ends quietly,
// while human user input still blocks quiet and roundTurn stays strict for StartGrant.
func TestScheduledMergedTurnWithAutomatedMessages(t *testing.T) {
	relayed := func(id, text string, queued bool, ts time.Time) proto.Item {
		return proto.Item{
			ID: id, Role: "user", Kind: proto.KindText, Queued: queued, TS: ts,
			Text: prompts.MessageSourceText(text, &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "peer-1", Title: "Peer"}),
		}
	}
	supervised := func(id, text string, queued bool, ts time.Time) proto.Item {
		return proto.Item{
			ID: id, Role: "user", Kind: proto.KindText, Queued: queued, TS: ts,
			Text: prompts.MessageSourceText(text, &proto.MessageSource{Kind: proto.SourceSupervision}),
		}
	}
	for _, tc := range []struct {
		name  string
		build func(prompt proto.Item, now time.Time) []proto.Item
		quiet bool
	}{
		{"queued conversation_send mid-turn", func(p proto.Item, now time.Time) []proto.Item {
			return []proto.Item{p, relayed("r1", "status update", true, now.Add(time.Second))}
		}, true},
		{"unqueued conversation_send merged after prompt", func(p proto.Item, now time.Time) []proto.Item {
			return []proto.Item{p, relayed("r2", "status update", false, now.Add(time.Second))}
		}, true},
		{"queued supervision mid-turn", func(p proto.Item, now time.Time) []proto.Item {
			return []proto.Item{p, supervised("s1", "supervision digest", true, now.Add(time.Second))}
		}, true},
		{"unqueued supervision merged after prompt", func(p proto.Item, now time.Time) []proto.Item {
			return []proto.Item{p, supervised("s2", "supervision digest", false, now.Add(time.Second))}
		}, true},
		{"scheduled prompt queued into conversation_send turn", func(p proto.Item, now time.Time) []proto.Item {
			p.Queued = true
			return []proto.Item{relayed("r0", "heads up", false, now), p}
		}, true},
		{"human user message mid-turn blocks quiet", func(p proto.Item, now time.Time) []proto.Item {
			return []proto.Item{p, {ID: "h1", Role: "user", Kind: proto.KindText, Text: "what about PR 2?", Queued: true, TS: now.Add(time.Second)}}
		}, false},
		{"scheduled prompt queued into human turn blocks quiet", func(p proto.Item, now time.Time) []proto.Item {
			p.Queued = true
			return []proto.Item{{ID: "h0", Role: "user", Kind: proto.KindText, Text: "check this first", TS: now}, p}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				node := newFakeHub().withMachine()
				s := New(Options{Hub: node, Logf: testLogf(t)})
				s.schedule().SetTurnPoll(time.Second)
				s.runRetry = time.Minute
				setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main-1", "server" })
				task := schedule.Task{
					ID: "patrol", Title: "Daily review", Prompt: "Review items; report only changes.",
					Repeat: schedule.RepeatDaily, Time: "09:00", Enabled: true, FreshEachRun: true,
				}
				setTasks(s, task)
				sess, err := runNow(t, s, task.ID)
				if err != nil {
					t.Fatal(err)
				}
				prompt := node.lastSend(t)["text"].(string)
				key := extractRunKey(t, prompt)
				now := time.Now()
				pItem := proto.Item{
					ID: "u-run", Role: "user", Kind: proto.KindText, Text: prompt,
					TS: now,
				}
				items := tc.build(pItem, now)
				// Strict roundTurn (StartGrant) must still refuse every merged-message turn.
				if schedule.RoundTurn(items, now, task.Label()) {
					t.Fatal("roundTurn (StartGrant) must reject turns with merged messages")
				}
				node.setItems(items...)
				node.setSessions("server", proto.Session{
					SessionID: sess.SessionID, MachineID: "server", Assistant: true,
					Status: proto.StatusWorking, State: proto.StateWorking, Rev: 2, UpdatedAt: now,
				})
				synctest.Wait()
				<-time.After(2 * s.schedule().TurnPoll())
				synctest.Wait()

				if _, err := s.runTool(t.Context(), "server", sess.SessionID, "schedule_state_set", mergedRunArgs(key, "day-2")); err != nil {
					t.Fatalf("schedule_state_set refused on merged turn: %v", err)
				}
				qErr := runQuietTool(s, "server", sess.SessionID, "no new findings")
				if tc.quiet && qErr != nil {
					t.Fatalf("schedule_run_quiet refused on automated merged turn: %v", qErr)
				}
				if !tc.quiet && qErr == nil {
					t.Fatal("schedule_run_quiet must be refused when human input is in the turn")
				}
				endItems := append(items, quietUse("q1", schedule.ScheduleRunQuietTool), quietResult("q1", !tc.quiet), quietReply("Done."), turnDurationItem())
				doneSess := proto.Session{
					SessionID: sess.SessionID, MachineID: "server", Assistant: true,
					Status: proto.StatusDone, State: proto.StateIdle, LastText: "Done.",
					Rev: 3, UpdatedAt: now.Add(time.Minute),
				}
				node.setItems(endItems...)
				node.setSessions("server", doneSess)
				<-time.After(4 * s.schedule().TurnPoll())
				synctest.Wait()

				got, _ := taskByID(s, task.ID)
				if got.StateNote == nil || got.StateNote.Text != "day-2" {
					t.Fatalf("state note not committed: %+v", got.StateNote)
				}
				_, runs := scheduleState(s)
				if gotQuiet := runs[len(runs)-1].Quiet; gotQuiet != tc.quiet {
					t.Fatalf("run quiet = %v, want %v", gotQuiet, tc.quiet)
				}
				if _, pushQuiet := s.schedule().QuietRunTurn(context.Background(), "server", doneSess); pushQuiet != tc.quiet {
					t.Fatalf("quietRunTurn = %v, want %v", pushQuiet, tc.quiet)
				}
			})
		})
	}
}

// Test 3: Non-run turns cannot spoof another run's run_key (from another conversation, pasted in a
// relay/user turn, or from an earlier run), and a separate later unqueued conversation_send turn after
// a quiet run ended cannot inherit quiet status or call schedule_run_quiet.
func TestScheduledMergedTurnNonRunSpoofingRefused(t *testing.T) {
	ctx := t.Context()
	node := newFakeHub().withMachine()
	s := newStorelessService(t, node)
	setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main-1", "server" })

	task := schedule.Task{ID: "patrol", Title: "Patrol", Prompt: "Check status", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true}
	setTasks(s, task)
	activeKey := s.schedule().OpenTaskStateDraft()
	earlierKey := s.schedule().OpenTaskStateDraft()
	now := time.Now()
	taskWithKey := task
	taskWithKey.StateRunKey = activeKey
	activePrompt := prompts.MessageSourceText(schedule.TaskPrompt(taskWithKey, now, now, time.UTC, false, false, true), schedule.TaskMessageSource(taskWithKey))
	earlierTask := task
	earlierTask.StateRunKey = earlierKey
	earlierPrompt := prompts.MessageSourceText(schedule.TaskPrompt(earlierTask, now, now, time.UTC, false, false, true), schedule.TaskMessageSource(earlierTask))

	// 1. Another conversation carrying only a conversation_send relay that quotes activeKey's prompt cannot spoof activeKey.
	relayedSpoof := prompts.MessageSourceText(activePrompt, &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "other", Title: "Other"})
	node.setItems(proto.Item{ID: "spoof-1", Role: "user", Kind: proto.KindText, Text: relayedSpoof, TS: now})
	if _, err := s.schedule().ToolScheduleStateSet(ctx, "server", "other-chat", mergedRunArgs(activeKey, "hijack")); err == nil || !strings.Contains(err.Error(), "current scheduled turn") {
		t.Fatalf("non-run conversation_send spoofed active run_key: %v", err)
	}
	if err := runQuietTool(s, "server", "other-chat", "hijack quiet"); err == nil || !strings.Contains(err.Error(), "not one") {
		t.Fatalf("non-run conversation accepted schedule_run_quiet: %v", err)
	}

	// 2. An ordinary user turn pasting the run_key line cannot spoof activeKey.
	node.setItems(proto.Item{ID: "spoof-2", Role: "user", Kind: proto.KindText, Text: prompts.ProtectUserMessage(activePrompt), TS: now})
	if _, err := s.schedule().ToolScheduleStateSet(ctx, "server", "user-chat", mergedRunArgs(activeKey, "hijack")); err == nil || !strings.Contains(err.Error(), "current scheduled turn") {
		t.Fatalf("user turn spoofed active run_key: %v", err)
	}

	// 3. In a reused chat, an earlier run's key is refused once a newer scheduled prompt is present.
	node.setItems(
		proto.Item{ID: "u1", Role: "user", Kind: proto.KindText, Text: earlierPrompt, TS: now.Add(-time.Minute)},
		proto.Item{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "done"},
		proto.Item{ID: "u2", Role: "user", Kind: proto.KindText, Text: activePrompt, TS: now},
	)
	if _, err := s.schedule().ToolScheduleStateSet(ctx, "server", "reused", mergedRunArgs(earlierKey, "stale")); err == nil || !strings.Contains(err.Error(), "current scheduled turn") {
		t.Fatalf("earlier run key accepted after newer run prompt: %v", err)
	}

	// 4. After a quiet run finishes, a separate later unqueued conversation_send turn does NOT inherit quiet status.
	x := newQuietFixture(t, s, node, nil)
	if err := x.callQuiet(t, "all green"); err != nil {
		t.Fatal(err)
	}
	s.schedule().EndRound("server", x.task.RunSessionID, x.task.ID)
	laterRelay := proto.Item{
		ID: "later-relay", Role: "user", Kind: proto.KindText, TS: now.Add(5 * time.Minute),
		Text: prompts.MessageSourceText("separate later message", &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "peer-2", Title: "Peer"}),
	}
	laterDone := x.done
	laterDone.Rev++
	laterDone.UpdatedAt = now.Add(6 * time.Minute)
	x.end(laterDone, quietUse("q1", schedule.ScheduleRunQuietTool), quietResult("q1", false), quietReply("All green."), laterRelay, quietReply("Handled later relay."))
	if _, quiet := s.schedule().QuietRunTurn(ctx, "server", laterDone); quiet {
		t.Fatal("separate later unqueued conversation_send turn must not inherit previous run's quiet call")
	}
	if err := runQuietTool(s, "server", x.task.RunSessionID, "late quiet"); err == nil || !strings.Contains(err.Error(), "not one") {
		t.Fatalf("ended round still accepted schedule_run_quiet: %v", err)
	}
}

// Test 4: Finished runs and expired runs (past the watch cap / roundTTL) cannot stage state or end quietly;
// while a run waiting on background work keeps both its draft and live round until settled.
func TestScheduledMergedTurnFinishedAndExpiredRefused(t *testing.T) {
	t.Run("finished run rejects late state and quiet", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			node := newFakeHub().withMachine()
			s := New(Options{Hub: node, Logf: testLogf(t)})
			s.schedule().SetTurnPoll(time.Second)
			s.runRetry = time.Minute
			setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main-1", "server" })
			task := schedule.Task{ID: "patrol", Title: "Patrol", Prompt: "Check", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true, FreshEachRun: true}
			setTasks(s, task)
			sess, err := runNow(t, s, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			prompt := node.lastSend(t)["text"].(string)
			key := extractRunKey(t, prompt)
			now := time.Now()
			pItem := proto.Item{ID: "u1", Role: "user", Kind: proto.KindText, Text: prompt, TS: now}
			node.setItems(pItem)
			node.setSessions("server", proto.Session{SessionID: sess.SessionID, MachineID: "server", Assistant: true, Status: proto.StatusWorking, State: proto.StateWorking, Rev: 1, UpdatedAt: now})
			synctest.Wait()
			<-time.After(2 * s.schedule().TurnPoll())
			node.setItems(pItem, quietReply("Done."), turnDurationItem())
			node.setSessions("server", proto.Session{SessionID: sess.SessionID, MachineID: "server", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle, LastText: "Done.", Rev: 2, UpdatedAt: now.Add(time.Second)})
			<-time.After(4 * s.schedule().TurnPoll())
			synctest.Wait()

			if _, err := s.runTool(t.Context(), "server", sess.SessionID, "schedule_state_set", mergedRunArgs(key, "late")); err == nil || !strings.Contains(err.Error(), "no longer accepting state") {
				t.Fatalf("finished run accepted state: %v", err)
			}
			if err := runQuietTool(s, "server", sess.SessionID, "late quiet"); err == nil || !strings.Contains(err.Error(), "not one") {
				t.Fatalf("finished run accepted quiet: %v", err)
			}
		})
	})

	t.Run("timed out run cannot write state or end quietly", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			node := newFakeHub().withMachine()
			s := New(Options{Hub: node, Logf: testLogf(t)})
			s.schedule().SetTurnPoll(time.Second)
			s.runRetry = time.Minute
			setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main-1", "server" })
			task := schedule.Task{ID: "patrol", Title: "Patrol", Prompt: "Check", Repeat: schedule.RepeatInterval, EveryMinutes: 60, Enabled: true, FreshEachRun: true}
			setTasks(s, task)
			sess, err := runNow(t, s, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			prompt := node.lastSend(t)["text"].(string)
			key := extractRunKey(t, prompt)
			now := time.Now()
			pItem := proto.Item{ID: "u1", Role: "user", Kind: proto.KindText, Text: prompt, TS: now}
			node.setItems(pItem)
			node.setSessions("server", proto.Session{SessionID: sess.SessionID, MachineID: "server", Assistant: true, Status: proto.StatusWorking, State: proto.StateWorking, Rev: 1, UpdatedAt: now})
			synctest.Wait()
			<-time.After(schedule.RunWatchTimeout + time.Minute)
			synctest.Wait()

			if _, err := s.runTool(t.Context(), "server", sess.SessionID, "schedule_state_set", mergedRunArgs(key, "expired")); err == nil || !strings.Contains(err.Error(), "no longer accepting state") {
				t.Fatalf("timed-out run accepted state: %v", err)
			}
			if err := runQuietTool(s, "server", sess.SessionID, "expired quiet"); err == nil || !strings.Contains(err.Error(), "not one") {
				t.Fatalf("timed-out run accepted quiet: %v", err)
			}
			if got, _ := taskByID(s, task.ID); got.StateNote != nil {
				t.Fatalf("timed-out run mutated state note: %+v", got.StateNote)
			}
		})
	})

	t.Run("expired draft and expired live round refused directly", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			node := newFakeHub().withMachine()
			s := New(Options{Hub: node, Logf: testLogf(t)})
			setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main-1", "server" })
			task := schedule.Task{ID: "patrol", Title: "Patrol", Prompt: "Check", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true}
			setTasks(s, task)
			key := s.schedule().OpenTaskStateDraft()
			task.StateRunKey = key
			now := time.Now()
			s.schedule().NoteRound("server", "s1", task.ID, "", now)
			prompt := prompts.MessageSourceText(schedule.TaskPrompt(task, now, now, time.UTC, false, false, true), schedule.TaskMessageSource(task))
			node.setItems(proto.Item{ID: "u1", Role: "user", Kind: proto.KindText, Text: prompt, TS: now})

			// The first watch window can expire while the draft still accepts state (#33234).
			<-time.After(schedule.RunWatchTimeout + time.Second)
			if _, err := s.schedule().ToolScheduleStateSet(t.Context(), "server", "s1", mergedRunArgs(key, "before cap")); err != nil {
				t.Fatalf("draft expired at the first window: %v", err)
			}
			<-time.After(schedule.RoundTTL - schedule.RunWatchTimeout)
			if _, err := s.schedule().ToolScheduleStateSet(t.Context(), "server", "s1", mergedRunArgs(key, "expired")); err == nil || !strings.Contains(err.Error(), "no longer accepting state") {
				t.Fatalf("expired draft accepted state: %v", err)
			}
			if err := runQuietTool(s, "server", "s1", "expired round"); err == nil || !strings.Contains(err.Error(), "not one") {
				t.Fatalf("expired round accepted quiet: %v", err)
			}
		})
	})
}

// Test 5: When a scheduled run pauses for background work and a supervision/relay message arrives before
// it wraps up, both stateDraft and liveRound stay open until settlement so schedule_state_set and
// schedule_run_quiet both succeed and record on the settled session.
func TestScheduledMergedTurnBackgroundAndSettleKeepsQuietAndState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		node := newFakeHub().withMachine()
		s := New(Options{Hub: node, Logf: testLogf(t)})
		s.schedule().SetTurnPoll(time.Second)
		s.runRetry = time.Minute
		setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main-1", "server" })
		task := schedule.Task{
			ID: "patrol", Title: "Patrol", Prompt: "Check status; report only on failures.",
			Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true, FreshEachRun: true,
		}
		setTasks(s, task)
		sess, err := runNow(t, s, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		prompt := node.lastSend(t)["text"].(string)
		key := extractRunKey(t, prompt)
		now := time.Now()
		pItem := proto.Item{ID: "u1", Role: "user", Kind: proto.KindText, Text: prompt, TS: now}
		bgLaunch := proto.Item{
			ID: "bg1", Role: "user", Kind: proto.KindToolResult, ToolUseID: "toolu_bg1",
			Text: "Async agent launched successfully.\nagentId: a1",
		}
		items := []proto.Item{pItem, {ID: "tu1", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Agent", ToolUseID: "toolu_bg1"}, bgLaunch}
		node.setItems(items...)
		node.setSessions("server", proto.Session{SessionID: sess.SessionID, MachineID: "server", Assistant: true, Status: proto.StatusWorking, State: proto.StateWorking, Rev: 1, UpdatedAt: now})
		synctest.Wait()
		<-time.After(2 * s.schedule().TurnPoll())

		// First turn pauses while background agent runs.
		items = append(items,
			proto.Item{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "Waiting on subagent."},
			proto.Item{ID: "end-pause", Kind: schedule.TurnDurationKind},
		)
		node.setItems(items...)
		node.setSessions("server", proto.Session{SessionID: sess.SessionID, MachineID: "server", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle, Rev: 2, UpdatedAt: now.Add(time.Second)})
		<-time.After(5 * s.schedule().TurnPoll())
		synctest.Wait()
		<-time.After(schedule.RunWatchTimeout)
		synctest.Wait()

		// The background notice wakes the conversation to finish.
		items = append(items,
			proto.Item{ID: "note1", Role: "system", Kind: proto.KindNotice, Wake: true, Text: "subagent done",
				Task: &proto.TaskNote{Kind: "agent", Status: "completed", TaskID: "a1", ToolUseID: "toolu_bg1"}},
		)
		node.setItems(items...)
		node.setSessions("server", proto.Session{SessionID: sess.SessionID, MachineID: "server", Assistant: true, Status: proto.StatusWorking, State: proto.StateWorking, Rev: 3, UpdatedAt: now.Add(3 * time.Second)})
		synctest.Wait()
		// Pass another extension deadline with the resumed foreground work still running.
		<-time.After(16 * time.Minute)
		synctest.Wait()
		// A relay joins after the last extension, while settlement can still accept the original draft.
		items = append(items, proto.Item{ID: "rel1", Role: "user", Kind: proto.KindText, TS: time.Now(),
			Text: prompts.MessageSourceText("fyi from sibling", &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "sib", Title: "Sibling"})})
		node.setItems(items...)

		if _, err := s.runTool(t.Context(), "server", sess.SessionID, "schedule_state_set", mergedRunArgs(key, "cursor-bg")); err != nil {
			t.Fatalf("schedule_state_set failed after background wake + relay: %v", err)
		}
		if err := runQuietTool(s, "server", sess.SessionID, "background check clean"); err != nil {
			t.Fatalf("schedule_run_quiet failed after background wake + relay: %v", err)
		}
		finalSess := proto.Session{
			SessionID: sess.SessionID, MachineID: "server", Assistant: true,
			Status: proto.StatusDone, State: proto.StateIdle, LastText: "All clean.",
			Rev: 4, UpdatedAt: now.Add(4 * time.Second),
		}
		items = append(items, quietUse("q1", schedule.ScheduleRunQuietTool), quietResult("q1", false), quietReply("All clean."), turnDurationItem())
		node.setItems(items...)
		node.setSessions("server", finalSess)
		<-time.After(5 * s.schedule().TurnPoll())
		synctest.Wait()

		got, _ := taskByID(s, task.ID)
		if got.StateNote == nil || got.StateNote.Text != "cursor-bg" {
			t.Fatalf("state note not saved after settlement: %+v", got.StateNote)
		}
		_, runs := scheduleState(s)
		if r := runs[len(runs)-1]; r.Status != schedule.RunOK || !r.Quiet || r.QuietRev != 4 || r.Summary != "background check clean" {
			t.Fatalf("quiet run not recorded on settled session: %+v", r)
		}
	})
}

// A scheduled round whose turn fails is retried in the same conversation, after the retry delay for an ordinary
// failure and after the usage limit's wait for a limit; the retry keeps the round live and a clean retry is quiet.
func TestScheduledMergedTurnRetryKeepsLiveRound(t *testing.T) {
	for _, tc := range []struct {
		name  string
		limit bool
	}{{"failure", false}, {"usage limit", true}} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				node := newFakeHub().withMachine()
				s := New(Options{Hub: node, Logf: testLogf(t)})
				s.schedule().SetTurnPoll(time.Second)
				s.runRetry = 5 * time.Second
				wait := 10 * s.runRetry
				if tc.limit {
					s.runRetry, wait = time.Hour, 20*time.Second
					s.schedule().SchedState().LimitWait = func(time.Time, time.Time) time.Duration { return 5 * time.Second }
				}
				setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main-1", "server" })
				task := schedule.Task{ID: "retry", Title: "Retry check", Prompt: "Check; report only failures.",
					Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true}
				setTasks(s, task)
				sess, err := runNow(t, s, task.ID)
				if err != nil {
					t.Fatal(err)
				}
				now := time.Now()
				prompt := proto.Item{ID: "u-first", Role: "user", Kind: proto.KindText,
					Text: node.lastSend(t)["text"].(string), TS: now}
				working := proto.Session{SessionID: sess.SessionID, MachineID: "server", Assistant: true,
					Status: proto.StatusWorking, State: proto.StateWorking, Rev: 1, UpdatedAt: now}
				node.setItems(prompt)
				node.setSessions("server", working)
				synctest.Wait()
				<-time.After(2 * s.schedule().TurnPoll())
				synctest.Wait()

				failed := working
				failed.Status, failed.State = proto.StatusDone, proto.StateIdle
				failed.TurnError, failed.TurnErrorKind = "the model service answered nothing", proto.TurnErrorNoOutput
				if tc.limit {
					reset := now.Add(time.Hour)
					failed.TurnError, failed.TurnErrorKind, failed.TurnErrorResetsAt = limitText, proto.TurnErrorUsageLimit, &reset
				}
				failed.Rev, failed.UpdatedAt = 2, now.Add(time.Second)
				node.setSessions("server", failed)
				retrySent := make(chan proto.Item, 1)
				node.mu.Lock()
				node.onAssistantSend = func(f *fakeHub, p map[string]any) {
					retryPrompt := proto.Item{ID: "u-retry", Role: "user", Kind: proto.KindText,
						Text: p["text"].(string), TS: time.Now()}
					f.items = []proto.Item{retryPrompt}
					f.sessions["server"] = []proto.Session{{SessionID: sess.SessionID, MachineID: "server", Assistant: true,
						Status: proto.StatusWorking, State: proto.StateWorking, Rev: 3, UpdatedAt: time.Now()}}
					retrySent <- retryPrompt
				}
				node.mu.Unlock()

				var retryPrompt proto.Item
				select {
				case retryPrompt = <-retrySent:
				case <-time.After(wait):
					t.Fatal("same-conversation retry was not sent")
				}
				synctest.Wait() // the failed watcher has returned after dispatching its retry
				if got := node.sent(); got != 2 {
					t.Fatalf("scheduled sends = %d, want the initial run and its retry", got)
				}
				round, ok := s.schedule().LiveRound("server", sess.SessionID, time.Now())
				if !ok || round.Task != task.ID {
					t.Fatalf("retry live round = %+v, %v; want task %s", round, ok, task.ID)
				}
				node.setItems(retryPrompt, quietUse("retry-quiet", schedule.ScheduleRunQuietTool))
				if err := runQuietTool(s, "server", sess.SessionID, "retry clean"); err != nil {
					t.Fatalf("clean retry could not call schedule_run_quiet: %v", err)
				}
				done := proto.Session{SessionID: sess.SessionID, MachineID: "server", Assistant: true,
					Status: proto.StatusDone, State: proto.StateIdle, LastText: "All clean.", Rev: 4, UpdatedAt: time.Now().Add(time.Second)}
				node.setItems(retryPrompt, quietUse("retry-quiet", schedule.ScheduleRunQuietTool), quietResult("retry-quiet", false), quietReply("All clean."), turnDurationItem())
				node.setSessions("server", done)
				<-time.After(4 * s.schedule().TurnPoll())
				synctest.Wait()

				if _, quiet := s.schedule().QuietRunTurn(context.Background(), "server", done); !quiet {
					t.Fatal("clean retry turn was not quiet")
				}
				_, runs := scheduleState(s)
				if got := runs[len(runs)-1]; !got.Retried || !got.Quiet || got.Summary != "retry clean" {
					t.Fatalf("retry run was not recorded quiet: %+v", got)
				}
			})
		})
	}
}
