package schedule

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/secretkey"
)

type transientModelsHost struct{ *modelsHostSM }

func (h *transientModelsHost) Settings(context.Context) models.SettingsView {
	return models.NewSettingsView("mac", "", "mac", "", "", nil, false)
}

func fullTransientModels(c *Component, h *transientTestHost, base *platformtest.FakeBase) {
	base.SetDevices(assistantwire.Device{ID: "mac", Name: "mac", Online: true}, assistantwire.Device{ID: "server", Name: "server", Online: true})
	base.HandleCalls(func(ctx context.Context, machine, method string, params any) (any, error) {
		var out any
		err := h.Call(ctx, machine, method, params, &out)
		return out, err
	})
	base.HandleAppCalls(func(_ context.Context, app, method string, _ any) (any, error) {
		if app == assistantwire.AppPlugins && (method == assistantwire.PluginsVoice || method == assistantwire.PluginsPresets) {
			return map[string]any{"plugins": nil, "presets": nil}, nil
		}
		return nil, errors.New("unexpected app call")
	})
	mh := &transientModelsHost{&modelsHostSM{&modelsHostST{tagsModelHost: &tagsModelHost{&modelsTestHost{base: base}}, FakeBase: base, schedule: c}}}
	h.models = models.New(mh)
	h.models.SetModelsSecret(secretkey.NewWithFallback(""))
	h.models.AllowAllDiscovered(true)
	setModel(h.t, c, "task.patrol", assistantwire.ModelBinding{Provider: "launcher.claude", Model: "test-model"})
}

func transientLatestPrompt(t *testing.T, h *transientTestHost) proto.Item {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := len(h.items) - 1; i >= 0; i-- {
		if runKeyIn(h.items[i]) != "" {
			return h.items[i]
		}
	}
	t.Fatal("no scheduled prompt in the recorded sends")
	return proto.Item{}
}

func transientRunKey(t *testing.T, prompt string) string {
	t.Helper()
	_, rest, ok := strings.Cut(prompt, "call schedule_state_set with run_key ")
	if !ok {
		t.Fatalf("the run's prompt has no state key: %q", prompt)
	}
	key, _, _ := strings.Cut(rest, " ")
	return key
}

func TestTaskStateFreshRunStartsNewConversationWithSavedNote(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c, h, base := newTransientHarness(t, "patrol", ctx)
	fullTransientModels(c, h, base)
	task := Task{ID: "patrol", Title: "Patrol", Prompt: "Check for changes", Repeat: RepeatInterval,
		EveryMinutes: 30, Enabled: true, FreshEachRun: true, MachineID: "mac", ExecutionMachineID: "mac", RunLauncher: "claude", StateNote: &TaskStateNote{Text: "last issue #12", Revision: 1}}
	setTasks(c, task)
	first, err := c.RunTask(task, time.Now(), time.Now(), false, false)
	if err != nil {
		t.Fatal(err)
	}
	task, _ = taskByID(c, task.ID)
	second, err := c.RunTask(task, time.Now(), time.Now(), false, false)
	if err != nil {
		t.Fatal(err)
	}
	prompt := transientLatestPrompt(t, h)
	if first.SessionID == second.SessionID {
		t.Fatalf("fresh run reused %q", first.SessionID)
	}
	if !strings.Contains(prompt.Text, "last issue #12") || !strings.Contains(prompt.Text, "schedule_state_set") {
		t.Fatalf("fresh run did not receive its note and write instructions: %q", prompt.Text)
	}
}

func TestTaskStateDiscardsDraftWhenPreviousRunIsBusy(t *testing.T) {
	c, h, base := newTransientHarness(t, "patrol", context.Background(), proto.Session{MachineID: "mac", SessionID: "busy", Status: proto.StatusWorking, State: proto.StateWorking})
	fullTransientModels(c, h, base)
	task := Task{ID: "patrol", Repeat: RepeatInterval, EveryMinutes: 30, Enabled: true, FreshEachRun: true,
		RunMachineID: "mac", RunSessionID: "busy", RunLauncher: "claude", MachineID: "mac", ExecutionMachineID: "mac",
		RunExecution: &TaskExecution{Launcher: "claude", Model: "test-model", MachineID: "mac"}}
	setTasks(c, task)
	now := time.Now()
	for _, manual := range []bool{false, true} {
		if _, err := c.RunTask(task, now, now, manual, false); !errors.Is(err, ErrTaskBusy) {
			t.Fatalf("manual=%v: run did not skip the busy chat: %v", manual, err)
		}
		if drafts := len(c.sched.StateDrafts); drafts != 0 {
			t.Fatalf("manual=%v: skipped run left %d state draft(s)", manual, drafts)
		}
	}
	if len(c.sched.Runs) != 2 || c.sched.Runs[0].SessionID != "busy" || c.sched.Runs[1].SessionID != "busy" {
		t.Fatalf("skipped runs should still link to the busy chat: %+v", c.sched.Runs)
	}
}

func TestTaskStateFiveFreshRunsCarryOnlyNewFindings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer func() { cancel(); synctest.Wait() }()
		c, h, base := newTransientHarness(t, "patrol", ctx)
		fullTransientModels(c, h, base)
		c.SetTurnPoll(time.Second)
		task := Task{ID: "patrol", Title: "Patrol", Prompt: "Report only new issues", Repeat: RepeatInterval,
			EveryMinutes: 30, Enabled: true, FreshEachRun: true, MachineID: "mac", ExecutionMachineID: "mac", RunLauncher: "claude"}
		setTasks(c, task)
		seenSessions := map[string]bool{}
		for issue := 101; issue <= 105; issue++ {
			task, _ = taskByID(c, task.ID)
			session, err := c.RunTask(task, time.Now(), time.Now(), false, false)
			if err != nil {
				t.Fatal(err)
			}
			if seenSessions[session.SessionID] {
				t.Fatalf("reused session %s", session.SessionID)
			}
			seenSessions[session.SessionID] = true
			prompt := transientLatestPrompt(t, h)
			if issue > 101 && !strings.Contains(prompt.Text, fmt.Sprintf("last reported #%d", issue-1)) {
				t.Fatalf("run %d did not receive the prior cursor: %s", issue, prompt.Text)
			}
			key := transientRunKey(t, prompt.Text)
			base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: session.SessionID, Assistant: true, Status: proto.StatusWorking, State: proto.StateWorking})
			<-time.After(2 * c.TurnPoll())
			note := fmt.Sprintf("last reported #%d", issue)
			if _, err := c.ToolScheduleStateSet(t.Context(), "mac", session.SessionID, stateSetArgs(key, note)); err != nil {
				t.Fatal(err)
			}
			if staged, _ := taskByID(c, task.ID); staged.StateNote.Rev() != uint64(issue-101) {
				t.Fatal("a working turn committed its draft")
			}
			h.setItems(prompt, proto.Item{ID: "report", Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("New issue #%d", issue)}, turnDurationItem())
			base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: session.SessionID, Assistant: true, Status: proto.StatusDone, State: proto.StateIdle})
			<-time.After(4 * c.TurnPoll())
			synctest.Wait()
			stored, _ := taskByID(c, task.ID)
			if stored.StateNote == nil || stored.StateNote.Text != note || stored.StateNote.Revision != uint64(issue-100) {
				t.Fatalf("run %d did not commit the cursor: %+v", issue, stored.StateNote)
			}
		}
	})
}
