package schedule

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type lifecycleHost struct {
	*transientTestHost
	history http.HandlerFunc
}

func (h *lifecycleHost) Handle(pattern string, handler http.HandlerFunc) {
	if pattern == "GET /api/v1/assistant/runs" {
		h.history = handler
	}
}
func (h *lifecycleHost) RequestLang(*http.Request) i18n.Lang { return i18n.En }

func (h *lifecycleHost) readPhase(t *testing.T, want string) string {
	t.Helper()
	rr := httptest.NewRecorder()
	h.history(rr, httptest.NewRequest("GET", "/api/v1/assistant/runs?ref=job", nil))
	var result struct {
		Runs   []ScheduleRun `json:"runs"`
		States []ScheduleRun `json:"run_states"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	rows := result.Runs
	if want == "accepted" || want == "running" || want == "unconfirmed" {
		if len(result.Runs) > 0 {
			t.Fatalf("exposed %s to legacy readers", want)
		}
		rows = result.States
	}
	if len(rows) != 1 || string(rows[0].Phase) != want {
		t.Fatalf("want %s: %s", want, rr.Body.String())
	}
	if rows[0].SessionID != "chat-1" && rows[0].OriginSessionID != "chat-1" {
		t.Fatal("no conversation")
	}
	return rows[0].ID
}

func TestRunHistoryPhases(t *testing.T) {
	for _, tc := range []string{"success", "failure", "lost", "late", "late-error", "manual-restart", "interrupted", "waiting", "stale-error", "disconnect", "no-end", "lagging-input"} {
		t.Run(tc, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				sess := proto.Session{MachineID: "mac", SessionID: "chat-1", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle}
				_, host, base := newTransientHarness(t, "job", ctx, sess)
				h := &lifecycleHost{transientTestHost: host}
				c := NewWithFeatures(h, nil, nil, h.PushRoutine)
				c.ScheduleRoutes()
				at := time.Now().UTC()
				task := Task{ID: "job", Title: "Example", Prompt: "Check", Repeat: RepeatOnce, Enabled: true, At: at, MachineID: "mac", SessionID: "chat-1"}
				if err := base.MemStore().PutSetting(ctx, TasksKey, []Task{task}); err != nil {
					t.Fatal(err)
				}
				var source *proto.MessageSource
				host.onSend = func(_ int, args map[string]any) error {
					source, _ = args["message_source"].(*proto.MessageSource)
					if tc == "lost" {
						return context.DeadlineExceeded
					}
					return nil
				}
				if tc == "manual-restart" {
					if _, err := c.RunTaskNow(ctx, task.ID, at); err != nil {
						t.Fatal(err)
					}
				} else {
					c.RunDue(ctx, at)
				}
				synctest.Wait()
				defer func() {
					if times, ids := host.sendRecords(); len(times) != 1 || len(ids) != 1 {
						t.Errorf("sends=%d, keys=%d", len(times), len(ids))
					}
				}()
				if tc == "lost" {
					<-time.After(2 * RunRetryDelay)
					synctest.Wait()
					h.readPhase(t, "unconfirmed")
					host.setItems(proto.Item{ID: "ask", Role: "user", Kind: proto.KindText, Text: "Check", Source: source},
						proto.Item{ID: "reply", Kind: proto.KindText, Role: "assistant", Text: "Result"},
						proto.Item{ID: "end", Kind: "turn_duration", Role: "assistant"})
					c.ReconcileRun(t.Context(), "mac", "chat-1")
					h.readPhase(t, "succeeded")
					return
				}
				id := h.readPhase(t, "accepted")
				if !time.Now().Equal(at) || len(base.Events()) < 2 {
					t.Fatal("receipt was not immediately visible")
				}
				if source == nil || source.ScheduleRunID != id {
					t.Fatal("missing run identity")
				}
				ask := proto.Item{ID: "ask", Role: "user", Kind: proto.KindText, Text: "Check", Source: source}
				sess.Status, sess.State = proto.StatusWorking, proto.StateWorking
				if tc == "lagging-input" {
					base.SetSessions("mac", sess)
					<-time.After(3 * time.Second)
					synctest.Wait()
					h.readPhase(t, "accepted")
					sess.Rev++
				}
				host.setItems(ask)
				base.SetSessions("mac", sess)
				<-time.After(3 * time.Second)
				synctest.Wait()
				h.readPhase(t, "running")
				if tc == "manual-restart" {
					cancel()
					synctest.Wait()
					host.runCtx = t.Context()
					c = NewWithFeatures(h, nil, nil, h.PushRoutine)
					c.ScheduleRoutes()
					if !c.RestoreDelayedWaits(t.Context()) {
						t.Fatal("restore failed")
					}
					synctest.Wait()
					<-time.After(3 * time.Second)
					synctest.Wait()
				}
				if tc == "disconnect" {
					base.SetSessions("mac")
					<-time.After(time.Minute)
					synctest.Wait()
					h.readPhase(t, "running")
				}
				late := tc == "late" || tc == "late-error"
				if late {
					<-time.After(RunWatchTimeout)
					synctest.Wait()
					h.readPhase(t, "unconfirmed")
				}
				sess.Status, sess.State = proto.StatusDone, proto.StateIdle
				want := "succeeded"
				if tc == "failure" || tc == "late-error" || tc == "manual-restart" {
					sess.TurnError = "model_not_found"
					sess.TurnErrorCode = proto.TurnErrorModelRoute
					want = "failed"
				}
				if tc == "interrupted" {
					sess.Status = proto.StatusInterrupted
					want = "unconfirmed"
				}
				if tc == "waiting" {
					sess.State = proto.StateNeedsYou
					sess.AwaitsReply = true
					want = "unconfirmed"
				}
				base.SetSessions("mac", sess)
				answer := proto.Item{ID: "reply", Kind: proto.KindText, Role: "assistant", Text: "Result"}
				end := proto.Item{ID: "end", Kind: "turn_duration", Role: "assistant"}
				host.setItems(ask, answer, end)
				if tc == "stale-error" {
					other := ask
					other.Source = &proto.MessageSource{Kind: source.Kind, ScheduleRunID: "other"}
					sess.TurnError = "API Error: 503"
					base.SetSessions("mac", sess)
					host.setItems(other, answer, end)
					want = "unconfirmed"
				}
				if tc == "no-end" {
					host.setItems(ask, answer)
					want = "unconfirmed"
				}
				<-time.After(5 * time.Second)
				synctest.Wait()
				if late {
					other := ask
					other.Source = &proto.MessageSource{Kind: source.Kind, ScheduleRunID: "other"}
					host.setItems(other, answer, end)
					c.ReconcileRun(t.Context(), "mac", "chat-1")
					h.readPhase(t, "unconfirmed")
					host.setItems(ask, answer, end)
					if tc == "late" {
						newer := time.Now()
						c.sched.Mu.Lock()
						c.sched.Tasks[0].Started(newer)
						c.sched.Tasks[0].ended(RunSkipped, "later", newer)
						c.sched.Mu.Unlock()
					}
					c.ReconcileRun(t.Context(), "mac", "chat-1")
					if tc == "late" && c.sched.Tasks[0].LastStatus != RunSkipped {
						t.Fatal("older result replaced a newer summary")
					}
					before := len(base.Events())
					c.ReconcileRun(t.Context(), "mac", "chat-1")
					if len(host.pushList()) != 1 {
						t.Fatal("late result duplicated the timeout notice")
					}
					if len(base.Events()) != before {
						t.Fatal("duplicate result rebroadcast")
					}
				}
				if got := h.readPhase(t, want); got != id {
					t.Fatal("history identity changed")
				}
			})
		})
	}
}

var _ Host = (*lifecycleHost)(nil)

func TestRunHistoryMixedVersions(t *testing.T) {
	for _, tc := range []struct{ phase, want string }{
		{"accepted", "accepted"}, {"running", "running"}, {"unconfirmed", "unconfirmed"}, {"future", "future"},
	} {
		var rows []ScheduleRun
		if err := json.Unmarshal([]byte(`[{"id":"pending","phase":"`+tc.phase+`","status":"ok"},{"id":"legacy","status":"ok"}]`), &rows); err != nil {
			t.Fatal(err)
		}
		rows[0].WatchExtendedUntil, rows[1].WatchExtendedUntil = time.Now(), time.Now()
		reply := historyResponse(rows)
		legacy := reply["runs"].([]ScheduleRun)
		full := reply["run_states"].([]ScheduleRun)
		if len(legacy) != 1 || legacy[0].ID != "legacy" || len(full) != 2 || string(full[0].Phase) != tc.want {
			t.Fatal(reply)
		}
		if !legacy[0].WatchExtendedUntil.IsZero() || !full[0].WatchExtendedUntil.IsZero() {
			t.Fatal("schedule history exposed the internal watch cutoff")
		}
		if Counted(full[0]) {
			t.Fatalf("%s changed the failure streak", tc.phase)
		}
	}
}

func TestConfirmedRunWinsOverStaleProgress(t *testing.T) {
	at := time.Now().UTC()
	base := ScheduleRun{ID: "run", RefID: "job", Phase: "accepted", Status: RunOK, Of: at}
	working, done := base, base
	working.Phase = "running"
	done.Phase, done.Status = "failed", RunFailed
	merged := mergeRunsDelta([]ScheduleRun{base}, []ScheduleRun{working}, []ScheduleRun{done}, nil)
	if len(merged) != 1 || merged[0].Phase != "failed" {
		t.Fatal(merged)
	}
	task := Task{ID: "job", LastPhase: "accepted", LastStatus: RunOK, LastRun: at, StatusRun: at}
	active, final := task, task
	active.LastPhase = "running"
	final.LastPhase, final.LastStatus = "failed", RunFailed
	tasks := mergeTasksDelta([]Task{task}, []Task{active}, []Task{final})
	if len(tasks) != 1 || tasks[0].LastPhase != "failed" || tasks[0].LastStatus != RunFailed {
		t.Fatal(tasks)
	}
}

func TestRunOutputRejectsPlaceholdersAndErrors(t *testing.T) {
	ask := proto.Item{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Check"}
	for _, tc := range []struct {
		name  string
		items []proto.Item
		want  bool
	}{
		{"placeholder no response requested", []proto.Item{ask, {ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "No response requested."}}, false},
		{"placeholder no content", []proto.Item{ask, {ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "(no content)"}}, false},
		{"assistant error text", []proto.Item{ask, {ID: "a1", Role: "assistant", Kind: proto.KindText, IsError: true, Text: "Failed"}}, false},
		{"assistant model refusal", []proto.Item{ask, {ID: "a1", Role: "assistant", Kind: proto.KindText, ModelRefusal: &proto.ModelRefusal{Subtype: "refusal"}, Text: "Refused"}}, false},
		{"clipped text starting with placeholder", []proto.Item{ask, {ID: "a1", Role: "assistant", Kind: proto.KindText, FullSize: 200, Text: "No response requested."}}, true},
		{"quiet heartbeat text", []proto.Item{ask, {ID: "a1", Role: "assistant", Kind: proto.KindText, CodexHeartbeatQuiet: true, Text: "No alert to report."}}, true},
		{"tool use followed by placeholder", []proto.Item{ask, {ID: "t1", Role: "assistant", Kind: proto.KindToolUse, Text: "Bash"}, {ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "No response requested."}}, true},
		{"real assistant text", []proto.Item{ask, {ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "All checks green."}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := runOutput(tc.items); got != tc.want {
				t.Fatalf("runOutput(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

func TestCurrentRunSuccessOutputRejectsWeakTerminalText(t *testing.T) {
	task := Task{ID: "job", Prompt: "Check", Repeat: RepeatInterval}
	prompt := settlementPrompt(task, "state-key", time.Now())
	queued := proto.Item{ID: "queued", Role: "user", Kind: proto.KindText, Text: "also check this", Queued: true}
	for _, tc := range []struct {
		name   string
		answer proto.Item
		want   bool
	}{
		{name: "real answer", answer: proto.Item{ID: "answer", Role: "assistant", Kind: proto.KindText, Text: "Done"}, want: true},
		{name: "placeholder", answer: proto.Item{ID: "answer", Role: "assistant", Kind: proto.KindText, Text: "No response requested."}},
		{name: "refusal", answer: proto.Item{ID: "answer", Role: "assistant", Kind: proto.KindText, Text: "Refused", ModelRefusal: &proto.ModelRefusal{Subtype: "refusal"}}},
		{name: "narration", answer: proto.Item{ID: "answer", Role: "assistant", Kind: proto.KindText, Text: "Working", Narration: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := []proto.Item{prompt, queued, tc.answer, turnDurationItem()}
			if got := currentRunSuccessOutput(items, "state-key"); got != tc.want {
				t.Fatalf("currentRunSuccessOutput = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestReconcileRunDoesNotConfirmPlaceholderOnlyReply(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		at := time.Now().UTC()
		sess := proto.Session{MachineID: "mac", SessionID: "chat-1", Agent: "opencode", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: at}
		_, host, base := newTransientHarness(t, "job", ctx, sess)
		h := &lifecycleHost{transientTestHost: host}
		c := NewWithFeatures(h, nil, nil, h.PushRoutine)
		c.ScheduleRoutes()
		task := Task{ID: "job", Title: "Example", Prompt: "Check", Repeat: RepeatOnce, Enabled: true, At: at, MachineID: "mac", SessionID: "chat-1"}
		if err := base.MemStore().PutSetting(ctx, TasksKey, []Task{task}); err != nil {
			t.Fatal(err)
		}
		var source *proto.MessageSource
		host.onSend = func(_ int, args map[string]any) error {
			source, _ = args["message_source"].(*proto.MessageSource)
			return nil
		}
		c.RunDue(ctx, at)
		synctest.Wait()
		<-time.After(RunWatchTimeout)
		synctest.Wait()
		h.readPhase(t, "unconfirmed")

		// Legacy runtime without turn_duration emits only a placeholder reply in a Done session.
		ask := proto.Item{ID: "ask", Kind: proto.KindText, Role: "user", Text: "Check", Source: source, TS: at}
		placeholder := proto.Item{ID: "p1", Kind: proto.KindText, Role: "assistant", Text: "No response requested.", TS: at.Add(time.Second)}
		sess.UpdatedAt = at.Add(2 * time.Second)
		base.SetSessions("mac", sess)
		host.setItems(ask, placeholder)

		c.ReconcileRun(ctx, "mac", "chat-1")
		h.readPhase(t, "unconfirmed")
	})
}
