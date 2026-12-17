//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestTaskExecutionSaveAndRun(t *testing.T) {
	f := newFakeHub().withMachine()
	f.sessions["remote"] = nil
	f.zshrc = map[string][]proto.Launcher{"remote": {{Name: "codex", Agent: "codex"}}}
	f.answerNode("assistant.directory", func(machine string, raw json.RawMessage) (any, error) {
		if machine != "remote" {
			t.Errorf("directory checked on %s", machine)
		}
		return map[string]any{"cwd": "/work/project"}, nil
	})
	s := newTestService(t, f)
	body := `{"title":"Check files","prompt":"Summarize files","repeat":"interval","every_minutes":30,"enabled":true,"launcher":"codex","model":"test-model","execution_machine_id":"remote","cwd":"/work/project"}`
	r := request(s, "POST", "/api/v1/assistant/tasks", body)
	if r.Code != http.StatusOK {
		t.Fatalf("create: %d %s", r.Code, r.Body.String())
	}
	var got struct{ Task map[string]any }
	if err := json.Unmarshal(r.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Task["launcher"] != "codex" || got.Task["model"] != "test-model" || got.Task["cwd"] != "/work/project" {
		t.Fatalf("saved configuration: %v", got.Task)
	}
	id := got.Task["id"].(string)
	if b, _ := s.models().ResolveModel(context.Background(), "assistant"); b.Provider != "launcher.claude" {
		t.Fatalf("main changed: %+v", b)
	}
	first, err := runNow(t, s, id)
	if err != nil {
		t.Fatal(err)
	}
	if first.MachineID != "remote" {
		t.Fatalf("started on %s", first.MachineID)
	}
	p := f.lastSend(t)
	if p["cwd"] != "/work/project" || p["launcher"] != "codex" || p["model"] != "test-model" {
		t.Fatalf("execution: %v", p)
	}
	runs := waitRuns(t, s, 1)
	raw, _ := json.Marshal(runs[0])
	var history map[string]any
	_ = json.Unmarshal(raw, &history)
	execution, _ := history["execution"].(map[string]any)
	if execution["cwd"] != "/work/project" || execution["model"] != "test-model" {
		t.Fatalf("history: %s", raw)
	}
	// Omitted fields from an old client keep the configuration.
	r = request(s, "PUT", "/api/v1/assistant/tasks/"+id, `{"title":"Changed title","prompt":"Summarize files","repeat":"interval","every_minutes":30,"enabled":true}`)
	if r.Code != http.StatusOK {
		t.Fatalf("old edit: %s", r.Body.String())
	}
	second, err := runNow(t, s, id)
	if err != nil || second.SessionID != first.SessionID {
		t.Fatalf("compatible resume: %+v %v", second, err)
	}
	// A directory change starts a new conversation and keeps the old run's evidence.
	f.answerNode("assistant.directory", func(string, json.RawMessage) (any, error) { return map[string]any{"cwd": "/work/other"}, nil })
	r = request(s, "PUT", "/api/v1/assistant/tasks/"+id, `{"title":"Changed title","prompt":"Summarize files","repeat":"interval","every_minutes":30,"enabled":true,"cwd":"/work/other"}`)
	if r.Code != http.StatusOK {
		t.Fatalf("directory edit: %s", r.Body.String())
	}
	r = request(s, "POST", "/api/v1/assistant/tasks/"+id+"/run", `{}`)
	if r.Code != http.StatusOK {
		t.Fatalf("manual run: %s", r.Body.String())
	}
	var third struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &third); err != nil {
		t.Fatal(err)
	}
	if third.SessionID == first.SessionID {
		t.Fatalf("manual run reused incompatible conversation: %+v", third)
	}
	historyRuns := waitRuns(t, s, 3)
	if !historyRuns[2].Manual || historyRuns[2].Execution.Cwd != "/work/other" {
		t.Fatalf("manual configuration absent: %+v", historyRuns[2])
	}
}

func TestTaskExecutionUnavailableDoesNotSend(t *testing.T) {
	for _, failure := range []string{"directory", "model", "offline"} {
		t.Run(failure, func(t *testing.T) {
			f := newFakeHub().withMachine()
			s := newTestService(t, f)
			setTasks(s, schedule.Task{ID: "job", Title: "Check", Prompt: "Check", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true})
			r := request(s, "PUT", "/api/v1/assistant/tasks/job", `{"title":"Check","prompt":"Check","repeat":"interval","every_minutes":30,"enabled":true,"cwd":"/work/project"}`)
			// The fake validates the directory without touching this machine's filesystem.
			if r.Code != http.StatusOK {
				t.Fatalf("save: %s", r.Body.String())
			}
			switch failure {
			case "directory":
				f.answerNode("assistant.directory", func(string, json.RawMessage) (any, error) { return nil, errors.New("directory missing") })
			case "model":
				setModel(t, s, "task.job", ModelBinding{Provider: "launcher.claude", Model: "missing-model"})
				f.answerNode("launchers.model.check", func(string, json.RawMessage) (any, error) { return nil, errors.New("model unavailable") })
			case "offline":
				f.devices = []Device{{ID: "server", Online: false}}
			}
			before := f.sent()
			if _, err := runNow(t, s, "job"); err == nil {
				t.Fatal("unavailable configuration ran")
			}
			if f.sent() != before {
				t.Fatal("sent with unavailable configuration")
			}
		})
	}
}

type taskDirectoryWaitHub struct {
	Hub     Hub
	entered chan struct{}
	release chan struct{}
}

type taskEditReadKey struct{}

func TestTaskExecutionLegacyEditMergesConcurrentRun(t *testing.T) {
	for _, tc := range []struct {
		name string
		want int
	}{
		{"runs while editing", http.StatusOK},
		{"deleted while editing", http.StatusNotFound},
		{"retimed while editing", http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := readyHub()
			entered, released := make(chan struct{}), make(chan struct{})
			var once sync.Once
			st := &memOver{memStore: &memStore{}}
			st.setting = func(ctx context.Context, key string, out any) (bool, error) {
				if ctx.Value(taskEditReadKey{}) == true && key == models.ModelRecordKey("task.job") {
					once.Do(func() { close(entered) })
					select {
					case <-released:
					case <-ctx.Done():
						return false, ctx.Err()
					}
				}
				return st.memStore.Setting(ctx, key, out)
			}
			release := sync.OnceFunc(func() { close(released) })
			defer release()
			s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
			now := time.Now().UTC()
			setTasks(s, schedule.Task{ID: "job", Title: "Before", Prompt: "Check files", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true, At: now})
			const path = "/api/v1/assistant/tasks/job"
			r := httptest.NewRequest(http.MethodPut, path, strings.NewReader(`{"title":"Updated","prompt":"New prompt","repeat":"interval","every_minutes":30,"enabled":true}`))
			r = r.WithContext(context.WithValue(r.Context(), taskEditReadKey{}, true))
			response := httptest.NewRecorder()
			done := make(chan struct{})
			go func() { s.ServeHTTP(response, r); close(done) }()
			select {
			case <-entered:
			case <-done:
				t.Fatalf("edit returned before its snapshot was held: %d %s", response.Code, response.Body)
			case <-time.After(3 * time.Second):
				t.Fatal("edit did not reach the model record")
			}

			switch tc.name {
			case "runs while editing":
				s.schedule().RunDue(t.Context(), now)
				s.schedule().SchedState().Inflight.Wait()
				if run := waitRuns(t, s, 1)[0]; run.Status != schedule.RunOK || run.Manual || run.SessionID == "" {
					t.Fatalf("concurrent due run: %+v", run)
				}
			case "deleted while editing":
				if deleted := request(s, "DELETE", path, ""); deleted.Code != http.StatusOK {
					t.Fatalf("delete: %d %s", deleted.Code, deleted.Body)
				}
			case "retimed while editing":
				body := fmt.Sprintf(`{"title":"Before","prompt":"Check files","repeat":"interval","every_minutes":30,"enabled":true,"at":%q}`, now.Add(5*time.Minute).Format(time.RFC3339))
				if retimed := request(s, "PUT", path, body); retimed.Code != http.StatusOK {
					t.Fatalf("retime: %d %s", retimed.Code, retimed.Body)
				}
			}
			beforeRelease, exists := taskByID(s, "job")
			release()
			<-done
			if response.Code != tc.want {
				t.Fatalf("edit: got %d, want %d: %s", response.Code, tc.want, response.Body)
			}
			after, stillExists := taskByID(s, "job")
			if exists != stillExists {
				t.Fatalf("edit changed task existence: %+v", after)
			}
			if tc.want == http.StatusOK {
				if after.Title != "Updated" || after.Prompt != "New prompt" || after.RunExecution == nil ||
					after.RunSessionID == "" || after.LastSessionID != after.RunSessionID || !after.LastRun.Equal(now) ||
					!after.At.Equal(now.Add(30*time.Minute)) || len(after.Tags) != 0 {
					t.Fatalf("edit lost the schedule or run: %+v", after)
				}
				beforeRelease.Title, beforeRelease.Prompt, beforeRelease.Tags = after.Title, after.Prompt, after.Tags // no tags: nil or []
			}
			if stillExists && !reflect.DeepEqual(beforeRelease, after) {
				t.Fatalf("edit lost concurrent task state: before=%+v after=%+v", beforeRelease, after)
			}
		})
	}
}

func (h taskDirectoryWaitHub) deviceCall(ctx context.Context, call DeviceCall) (json.RawMessage, error) {
	// Only the slow save's check of its own directory waits: a run of a task in the default directory resolves that
	// directory too (resolvedTaskCwd, #15004), and goes through.
	var p struct {
		Path string `json:"path"`
	}
	if call.Method == assistantwire.DeviceAssistantDirectory && json.Unmarshal(call.Params, &p) == nil && p.Path == "/work/project" {
		close(h.entered)
		select {
		case <-h.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return h.Hub.DeviceCall(ctx, call)
}

func TestTaskExecutionSaveAllowsConcurrentScheduleActivity(t *testing.T) {
	for _, tc := range []struct {
		name, method, path string
		want               int
	}{
		{"create", "POST", "/api/v1/assistant/tasks", http.StatusOK},
		{"same task runs", "PUT", "/api/v1/assistant/tasks/job", http.StatusOK},
		{"task changed", "PUT", "/api/v1/assistant/tasks/job", http.StatusConflict},
		{"model changed", "PUT", "/api/v1/assistant/tasks/job", http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHub().withMachine()
			h := taskDirectoryWaitHub{f, make(chan struct{}), make(chan struct{})}
			st := &memStore{}
			s := withSettings(t, f, New(Options{Hub: &hubOver{Hub: f, deviceCall: h.deviceCall}, Store: func() Store { return st }, Logf: testLogf(t)}))
			now := time.Now()
			jobRuns := tc.name == "same task runs"
			setTasks(s,
				schedule.Task{ID: "job", Title: "Before", Prompt: "Check", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: jobRuns, At: now},
				schedule.Task{ID: "manual", Title: "Manual", Prompt: "Check", Repeat: schedule.RepeatInterval, EveryMinutes: 30},
				schedule.Task{ID: "due", Title: "Due", Prompt: "Check", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true, At: now})
			body := fmt.Sprintf(`{"title":"Slow edit","prompt":"Check","repeat":"interval","every_minutes":30,"enabled":%t,"cwd":"/work/project","model":"slow-model","model_revision":0}`, jobRuns)
			slow := make(chan *httptest.ResponseRecorder, 1)
			go func() { slow <- request(s, tc.method, tc.path, body) }()
			release := sync.OnceFunc(func() { close(h.release) })
			defer release()
			select {
			case <-h.entered:
			case r := <-slow:
				t.Fatalf("save ended before node validation: %d %s", r.Code, r.Body)
			case <-time.After(3 * time.Second):
				t.Fatal("save did not reach the node")
			}
			progress := make(chan error, 1)
			go func() {
				if r := request(s, "GET", "/api/v1/assistant/tasks", ""); r.Code != http.StatusOK {
					progress <- fmt.Errorf("task list: %d %s", r.Code, r.Body)
					return
				}
				if _, err := runNow(t, s, "manual"); err != nil {
					progress <- err
					return
				}
				s.schedule().RunDue(context.Background(), now)
				s.schedule().SchedState().Inflight.Wait()
				wantSends := 2
				if jobRuns {
					wantSends++
				}
				if f.sent() != wantSends {
					progress <- fmt.Errorf("manual and due tasks did not both send: %d sends", f.sent())
					return
				}
				switch tc.name {
				case "task changed":
					r := request(s, "PUT", tc.path, `{"title":"Concurrent","prompt":"Check","repeat":"interval","every_minutes":30}`)
					if r.Code != http.StatusOK {
						progress <- fmt.Errorf("concurrent edit: %d %s", r.Code, r.Body)
						return
					}
				case "model changed":
					if err := s.models().SaveModel(context.Background(), "task.job", models.ModelRecord{Binding: ModelBinding{Provider: "launcher.claude", Model: "concurrent-model"}}); err != nil {
						progress <- err
						return
					}
				}
				progress <- nil
			}()
			select {
			case err := <-progress:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(3 * time.Second):
				release()
				<-progress
				<-slow
				t.Fatal("schedule activity waited for the task edit's node validation")
			}
			release()
			r := <-slow
			if r.Code != tc.want {
				t.Fatalf("slow save: %d %s", r.Code, r.Body)
			}
			task, _ := taskByID(s, "job")
			model := modelRecordOf(t, s, "task.job")
			if jobRuns {
				if task.Title != "Slow edit" || task.Cwd != "/work/project" || model.Binding.Model != "slow-model" ||
					model.Revision != 1 || task.RunExecution == nil || task.LastSessionID != task.RunSessionID ||
					!task.At.Equal(now.Add(30*time.Minute)) {
					t.Fatalf("validated edit lost scheduling state or settings: %+v %+v", task, model)
				}
				return
			}
			wantTitle, wantRevision := "Before", int64(0)
			if tc.name == "task changed" {
				wantTitle = "Concurrent"
			}
			if tc.name == "model changed" {
				wantRevision = 1
				if model.Binding.Model != "concurrent-model" {
					t.Fatalf("lost concurrent model: %+v", model)
				}
			}
			if task.Title != wantTitle || task.Cwd != "" || model.Revision != wantRevision {
				t.Fatalf("stale edit changed persisted state: %+v %+v", task, model)
			}
		})
	}
}

func TestTaskExecutionModelAndComputerChangesStartFresh(t *testing.T) {
	f := newFakeHub().withMachine()
	f.sessions["remote"] = nil
	s := newTestService(t, f)
	setTasks(s, schedule.Task{ID: "job", Title: "Check", Prompt: "Check files", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true})
	first, err := runNow(t, s, "job")
	if err != nil {
		t.Fatal(err)
	}
	setModel(t, s, "task.job", ModelBinding{Provider: "launcher.claude", Model: "test-model"})
	second, err := runNow(t, s, "job")
	if err != nil || first.SessionID == second.SessionID {
		t.Fatalf("model change resumed: %+v %v", second, err)
	}
	r := request(s, "PUT", "/api/v1/assistant/tasks/job", `{"title":"Check","prompt":"Check files","repeat":"interval","every_minutes":30,"enabled":true,"execution_machine_id":"remote"}`)
	if r.Code != http.StatusOK {
		t.Fatalf("computer edit: %s", r.Body.String())
	}
	third, err := runNow(t, s, "job")
	if err != nil || third.SessionID == second.SessionID || third.MachineID != "remote" {
		t.Fatalf("computer change: %+v %v", third, err)
	}
	runs := waitRuns(t, s, 3)
	if runs[1].ConversationReason != "execution_changed" || runs[2].ConversationReason != "execution_changed" {
		t.Fatalf("context transitions absent from history: %+v", runs)
	}
}

func TestTaskExecutionLegacySDKContextStartsFreshCLI(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	f.launcherList = []proto.Launcher{{Name: "claude", Agent: "claude"}}
	st := newSettingsFaultStore()
	s := newServiceOn(t, f, st)
	setTasks(s, schedule.Task{ID: "job", Title: "Check", Prompt: "Check files", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true})
	first, err := runNow(t, s, "job")
	if err != nil {
		t.Fatal(err)
	}
	waitRuns(t, s, 1)
	stored, _ := taskByID(s, "job")
	if stored.RunExecution == nil {
		t.Fatal("missing execution snapshot")
	}
	stored.RunExecution.Runtime = "agentsdk" // an older task's saved execution context
	if err := st.PutSetting(ctx, schedule.TasksKey, []schedule.Task{stored}); err != nil {
		t.Fatal(err)
	}
	restarted := newServiceOn(t, f, st)
	second, err := runNow(t, restarted, "job")
	if err != nil || second.SessionID == first.SessionID {
		t.Fatalf("legacy SDK task context resumed: %+v %v", second, err)
	}
	runs := waitRuns(t, restarted, 2)
	if runs[1].ConversationReason != "execution_changed" || runs[1].Execution == nil || runs[1].Execution.Runtime != "" {
		t.Fatalf("runtime transition missing from history: %+v", runs)
	}
	if _, sent := f.lastSend(t)["runtime"]; sent {
		t.Fatal("new task sent a removed Claude runtime choice")
	}
	r := request(restarted, "GET", "/api/v1/machines/server/launchers?purpose=task", "")
	var catalog struct {
		Default map[string]any `json:"default"`
	}
	if r.Code != http.StatusOK || json.Unmarshal(r.Body.Bytes(), &catalog) != nil || catalog.Default == nil {
		t.Fatalf("task defaults: %d %s", r.Code, r.Body)
	}
	if _, offered := catalog.Default["runtime"]; offered {
		t.Fatal("task defaults still offer a removed Claude runtime choice")
	}
}

func TestTaskExecutionLegacyDefaultsRemainInherited(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	st := newSettingsFaultStore()
	// Persist a pre-configuration record with none of the new execution fields.
	legacy := []map[string]any{{"id": "legacy", "title": "Old task", "prompt": "Check files", "repeat": "interval", "every_minutes": 30, "enabled": true}}
	if err := st.PutSetting(ctx, schedule.TasksKey, legacy); err != nil {
		t.Fatal(err)
	}
	s := newServiceOn(t, f, st)
	setModel(t, s, "assistant", ModelBinding{Provider: "launcher.claude", Model: "inherited-model", Effort: "low"})
	main, err := s.models().ResolveModel(ctx, "assistant")
	if err != nil {
		t.Fatal(err)
	}
	view, ok := s.schedule().TaskView(ctx, "legacy")
	if !ok || view.Execution == nil || view.Execution.Launcher != "claude" || view.Execution.Model != main.Model || view.Execution.Effort != main.Effort {
		t.Fatalf("legacy defaults: %+v", view)
	}
	r := request(s, "PUT", "/api/v1/assistant/tasks/legacy", `{"title":"Edited old task","prompt":"Check files","repeat":"interval","every_minutes":30,"enabled":true}`)
	if r.Code != http.StatusOK {
		t.Fatalf("legacy edit: %s", r.Body.String())
	}
	var override models.ModelRecord
	if exists, err := st.Setting(ctx, models.ModelRecordKey("task.legacy"), &override); err != nil || exists {
		t.Fatalf("legacy edit created an override: %v %v %+v", exists, err, override)
	}
	first, err := runNow(t, s, "legacy")
	if err != nil {
		t.Fatal(err)
	}
	waitRuns(t, s, 1)
	// An older stored conversation has no execution snapshot; defaults still resume it after a restart.
	stored, _ := taskByID(s, "legacy")
	stored.RunExecution = nil
	if err := st.PutSetting(ctx, schedule.TasksKey, []schedule.Task{stored}); err != nil {
		t.Fatal(err)
	}
	restarted := newServiceOn(t, f, st)
	second, err := runNow(t, restarted, "legacy")
	if err != nil || second.SessionID != first.SessionID {
		t.Fatalf("legacy reuse: %+v %v", second, err)
	}
	if got := f.lastSend(t); got["launcher"] != "claude" || got["model"] != "inherited-model" || got["effort"] != "low" || got["resume_only"] != true {
		t.Fatalf("legacy execution: %v", got)
	}
}

func TestTaskExecutionLegacyExplicitChoicesStartFresh(t *testing.T) {
	for _, tc := range []struct {
		name, machine, cwd string
		binding            ModelBinding
	}{
		{name: "backend", binding: ModelBinding{Provider: "launcher.claude"}},
		{name: "model", binding: ModelBinding{Model: "explicit-model"}},
		{name: "effort", binding: ModelBinding{Effort: "low"}},
		{name: "computer", machine: "server"},
		{name: "directory", cwd: "/work/project"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHub().withMachine()
			f.known["legacy-chat"] = true
			s := newTestService(t, f)
			setTasks(s, schedule.Task{ID: "legacy", Title: "Old task", Prompt: "Check", Repeat: schedule.RepeatInterval, EveryMinutes: 30,
				RunSessionID: "legacy-chat", RunMachineID: "server", RunLauncher: "claude", ExecutionMachineID: tc.machine, Cwd: tc.cwd})
			if tc.binding != (ModelBinding{}) {
				setModel(t, s, "task.legacy", tc.binding)
			}
			session, err := runNow(t, s, "legacy")
			if err != nil || session.SessionID == "legacy-chat" || session.SessionID == "" {
				t.Fatalf("explicit choice reused legacy conversation: %+v %v", session, err)
			}
			if run := waitRuns(t, s, 1)[0]; run.ConversationReason != "legacy_context" || run.Conversation != "new" {
				t.Fatalf("legacy decision missing from history: %+v", run)
			}
		})
	}
}

// A task without a directory of its own runs in the prepared default directory as the node resolves it, the form its
// selections were made in (#15004). When the node does not resolve it (refuses, answers nothing), the run keeps the
// prepared path as before: resolving adds no way for a run to fail.
func TestTaskRunResolvesItsDefaultDirectory(t *testing.T) {
	const prepared = "/home/me/.persona/assistant" // what the fake node's assistant.prepare answers
	for _, tc := range []struct {
		name   string
		answer nodeAnswer
		want   string
	}{
		{"resolved", func(_ string, raw json.RawMessage) (any, error) {
			var p struct{ Path string }
			if err := json.Unmarshal(raw, &p); err != nil || p.Path != prepared {
				return nil, fmt.Errorf("asked to resolve %s (%v)", raw, err)
			}
			return map[string]any{"cwd": "/data/me/.persona/assistant"}, nil
		}, "/data/me/.persona/assistant"},
		{"refused", func(string, json.RawMessage) (any, error) {
			return nil, errors.New("unknown method assistant.directory")
		}, prepared},
		{"empty answer", func(string, json.RawMessage) (any, error) { return map[string]any{}, nil }, prepared},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHub().withMachine()
			f.answerNode(assistantwire.DeviceAssistantDirectory, tc.answer)
			s := newTestService(t, f)
			r := request(s, "POST", "/api/v1/assistant/tasks", `{"title":"Check files","prompt":"Summarize files","repeat":"interval","every_minutes":30,"enabled":true}`)
			if r.Code != http.StatusOK {
				t.Fatalf("create: %d %s", r.Code, r.Body.String())
			}
			var got struct{ Task schedule.Task }
			if err := json.Unmarshal(r.Body.Bytes(), &got); err != nil || got.Task.ID == "" || got.Task.Cwd != "" {
				t.Fatalf("saved: %+v (%v)", got.Task, err)
			}
			if _, err := runNow(t, s, got.Task.ID); err != nil {
				t.Fatal(err)
			}
			if p := f.lastSend(t); p["cwd"] != tc.want {
				t.Fatalf("run started in %v, want %s", p["cwd"], tc.want)
			}
		})
	}
}

// olderTaskNodeHub is f on a node older than scheduled task execution.
func olderTaskNodeHub(f Hub) *hubOver {
	return &hubOver{Hub: f, deviceCall: func(ctx context.Context, call DeviceCall) (json.RawMessage, error) {
		if call.Method == DeviceAssistantSend || call.Method == assistantwire.DeviceAssistantDirectory {
			var params map[string]json.RawMessage
			if err := json.Unmarshal(call.Params, &params); err != nil {
				return nil, err
			}
			if call.Method == assistantwire.DeviceAssistantDirectory || string(params["task_execution"]) == "true" && string(params[devicewire.LegacyTaskExecution]) != "true" {
				return nil, &rpc.Error{Code: proto.CodeNodeOutdated, Message: "node lacks scheduled task execution"}
			}
			if string(params["task_execution"]) == "true" && string(params[devicewire.LegacyTaskExecution]) == "true" {
				devicewire.MarkLegacyTaskExecution(ctx)
			}
			delete(params, "task_execution")
			delete(params, devicewire.LegacyTaskExecution)
			if len(params["session_id"]) != 0 {
				delete(params, "cwd")
			}
			call.Params, _ = json.Marshal(params)
		}
		return f.DeviceCall(ctx, call)
	}}
}

func TestTaskExecutionStrictContextsRefuseAnOlderNode(t *testing.T) {
	for _, name := range []string{"directory", "computer", "launcher", "model", "effort", "health", "strict snapshot"} {
		t.Run(name, func(t *testing.T) {
			f := readyHub()
			f.hello.Assistant.TaskExecutionWaitSeconds = ptr(1)
			st := &memStore{}
			s := withSettings(t, f, New(Options{Hub: olderTaskNodeHub(f), Store: func() Store { return st }, Logf: testLogf(t)}))
			task := schedule.Task{ID: "job", Title: "Check", Prompt: "Check files", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true}
			switch name {
			case "directory":
				task.Cwd = "/work/project"
			case "computer":
				task.ExecutionMachineID = "server"
			case "launcher":
				setModel(t, s, "task.job", ModelBinding{Provider: "launcher.claude"})
			case "model":
				setModel(t, s, "task.job", ModelBinding{Provider: "launcher.claude", Model: "chosen-model"})
			case "effort":
				setModel(t, s, "task.job", ModelBinding{Provider: "launcher.claude", Effort: "low"})
			case "health":
				task.Space = SpaceHealth
			case "strict snapshot":
				f.known["own"] = true
				task.RunSessionID, task.RunMachineID, task.RunLauncher = "own", "server", "claude"
				// A previous run's snapshot has no opt-in to the old-node protocol.
				ex, err := s.schedule().TaskExecution(t.Context(), task, true, ModelBinding{Provider: "launcher.claude"})
				if err != nil {
					t.Fatal(err)
				}
				ex.Cwd, err = s.prepareSpace(t.Context(), "server", "")
				if err != nil {
					t.Fatal(err)
				}
				task.RunExecution = &ex
			}
			setTasks(s, task)
			synctest.Test(t, func(t *testing.T) {
				type response struct {
					code int
					body string
				}
				done := make(chan response, 1)
				go func() {
					r := request(s, "POST", "/api/v1/assistant/tasks/job/run", `{}`)
					done <- response{code: r.Code, body: r.Body.String()}
				}()
				<-time.After(2 * time.Second)
				synctest.Wait()
				r := <-done
				if r.code == http.StatusOK || !strings.Contains(r.body, "task_execution_wait_timeout") || f.sent() != 0 {
					t.Fatalf("strict task used old-node dispatch: %d %s, sent %d", r.code, r.body, f.sent())
				}
			})
		})
	}
}

func TestTaskExecutionDefaultRunsOnAnOlderNode(t *testing.T) {
	for _, oldNode := range []bool{true, false} {
		t.Run(fmt.Sprintf("older node %t", oldNode), func(t *testing.T) {
			f := readyHub()
			var h Hub = f
			if oldNode {
				h = olderTaskNodeHub(f)
			}
			s := withSettings(t, f, New(Options{Hub: h, Store: func() Store { return nil }, Logf: testLogf(t)}))
			setTasks(s, schedule.Task{ID: "job", Title: "Default task", Prompt: "Check files", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true, At: time.Now()})
			var session string
			for i := 1; i <= 3; i++ {
				task, _ := taskByID(s, "job")
				if i == 3 {
					// Tasks saved before execution snapshots still own their recorded conversation.
					task.RunExecution = nil
					setTasks(s, task)
				}
				s.schedule().RunDue(t.Context(), task.At)
				s.schedule().SchedState().Inflight.Wait()
				got := waitRuns(t, s, i)[i-1]
				if got.Status != schedule.RunOK || got.SessionID == "" || i > 1 && (got.SessionID != session || got.Conversation != "resumed") {
					t.Fatalf("default scheduled run %d: %+v", i, got)
				}
				sent := f.lastSend(t)
				if (sent["task_execution"] == true) == oldNode || i > 1 && sent["resume_only"] != true {
					t.Fatalf("default task used the wrong protocol: %v", sent)
				}
				session = got.SessionID
			}
		})
	}
}

func TestTaskExecutionUndiscoveredCatalogSaveAndDispatch(t *testing.T) {
	for _, catalog := range []string{"omitted", "null", "failed"} {
		for _, existing := range []bool{false, true} {
			name := "save"
			if existing {
				name = "stored"
			}
			t.Run(catalog+"/"+name, func(t *testing.T) {
				f := newFakeHub().withMachine()
				f.answerNode(DeviceLaunchersList, func(string, json.RawMessage) (any, error) {
					switch catalog {
					case "null":
						return map[string]any{"launchers": nil}, nil
					case "failed":
						return nil, errors.New("synthetic catalog unavailable")
					default:
						return map[string]any{}, nil
					}
				})
				s := newTestService(t, f)
				id := "job"
				if existing {
					setTasks(s, schedule.Task{ID: id, Title: "Check", Prompt: "Check files", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true})
					setModel(t, s, "task."+id, ModelBinding{Provider: "launcher.unseen-custom", Model: "test-model", Effort: "low"})
				} else {
					r := request(s, "POST", "/api/v1/assistant/tasks", `{"title":"Check","prompt":"Check files","repeat":"interval","every_minutes":30,"enabled":true,"launcher":"unseen-custom","model":"test-model","effort":"low","model_revision":0}`)
					if r.Code != http.StatusOK {
						t.Fatalf("save undiscovered launcher: %d %s", r.Code, r.Body.String())
					}
					var saved struct{ Task schedule.Task }
					if err := json.Unmarshal(r.Body.Bytes(), &saved); err != nil {
						t.Fatal(err)
					}
					id = saved.Task.ID
					// Only the saved task, as the stored case has: runDue below looks half an hour ahead, and the
					// built-in morning routine (weekdays 09:00, machine time) would run too when this starts at 08:30
					// (#13630).
					saved.Task, _ = taskByID(s, id)
					setTasks(s, saved.Task)
				}
				if r := request(s, "POST", "/api/v1/assistant/tasks/"+id+"/run", `{}`); r.Code != http.StatusOK {
					t.Fatalf("manual undiscovered launcher: %d %s", r.Code, r.Body.String())
				}
				waitRuns(t, s, 1)
				task, _ := taskByID(s, id)
				s.schedule().RunDue(context.Background(), task.At)
				s.schedule().SchedState().Inflight.Wait()
				for i, run := range waitRuns(t, s, 2) {
					if run.Execution == nil || run.Execution.Launcher != "unseen-custom" || run.Execution.Model != "test-model" || run.Execution.Effort != "low" || run.Manual != (i == 0) {
						t.Errorf("dispatch history substituted the configured binding: %+v", run)
					}
				}
				if p := f.lastSend(t); p["launcher"] != "unseen-custom" || p["model"] != "test-model" || p["effort"] != "low" || p["task_execution"] != true {
					t.Fatalf("outbound binding: %v", p)
				}
			})
		}
	}
}

func TestTaskExecutionLegacySourceEcho(t *testing.T) {
	for _, binding := range []ModelBinding{{Provider: "launcher.claude"}, {Effort: "high"}, {Provider: "launcher.claude", Effort: "high"}, {}} {
		name := binding.Provider + "/" + binding.Effort
		t.Run(name, func(t *testing.T) {
			f := newFakeHub().withMachine()
			f.launcherList = []proto.Launcher{{Name: "claude", Agent: "claude"}, {Name: "codex", Agent: "codex"}}
			f.setSessions("server", proto.Session{SessionID: "origin", Launcher: "codex", Model: "source-model"})
			f.known["origin"] = true
			s := newTestService(t, f)
			setModel(t, s, "assistant", ModelBinding{Provider: "launcher.claude", Effort: "high"})
			setTasks(s, schedule.Task{ID: "job", Title: "Before", Prompt: "Check files", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true, MachineID: "server", SessionID: "origin"})
			if binding != (ModelBinding{}) {
				setModel(t, s, "task.job", binding)
			}
			old, err := s.models().ModelRecord(context.Background(), "task.job")
			if err != nil {
				t.Fatal(err)
			}
			body := `{"title":"After","prompt":"Check files","repeat":"interval","every_minutes":30,"enabled":true,"session_id":"origin","launcher":"claude","effort":"high"}`
			if r := request(s, "PUT", "/api/v1/assistant/tasks/job", body); r.Code != http.StatusOK {
				t.Fatalf("legacy title edit: %d %s", r.Code, r.Body.String())
			}
			task, _ := taskByID(s, "job")
			after, err := s.models().ModelRecord(context.Background(), "task.job")
			if err != nil || after != old || task.Title != "After" || task.SessionID != "origin" || task.ExecutionMachineID != "" {
				t.Fatalf("title edit changed execution: task=%+v record=%+v old=%+v error=%v", task, after, old, err)
			}
			for _, field := range []string{`"launcher":"codex"`, `"effort":"low"`, `"model":"chosen-model"`, `"cwd":"/work/project"`, `"execution_machine_id":"server"`} {
				body := fmt.Sprintf(`{"title":"Refused","prompt":"Check files","repeat":"interval","every_minutes":30,"enabled":true,"session_id":"origin","model_revision":%d,%s}`, old.Revision, field)
				if r := request(s, "PUT", "/api/v1/assistant/tasks/job", body); r.Code != http.StatusBadRequest || !strings.Contains(r.Body.String(), "原来的对话") {
					t.Fatalf("explicit source override accepted: %s: %d %s", field, r.Code, r.Body.String())
				}
			}
			if current, err := s.models().ModelRecord(context.Background(), "task.job"); err != nil || current != old || f.sent() != 0 {
				t.Fatalf("refused edit changed or sent execution: %+v %v sends=%d", current, err, f.sent())
			}
			if _, err := runNow(t, s, "job"); err != nil {
				t.Fatalf("legacy source run: %v", err)
			}
			if p := f.lastSend(t); p["session_id"] != "origin" || p["resume_only"] != true || p["launcher"] != "codex" || p["model"] != "source-model" {
				t.Fatalf("legacy echo changed source execution: %v", p)
			}
		})
	}
}

func TestTaskExecutionUnknownCatalogRetainsValidation(t *testing.T) {
	for _, check := range []string{"model-id", "model-check", "effort", "model-effort", "scope"} {
		t.Run(check, func(t *testing.T) {
			f := newFakeHub().withMachine() // Launcher discovery fails, with no global last-seen entry.
			s := newTestService(t, f)
			b := ModelBinding{Provider: "launcher.unseen-custom", Model: "test-model", Effort: "low"}
			switch check {
			case "model-id":
				b.Model = "invalid\nmodel"
			case "model-check":
				f.answerNode(assistantwire.DeviceLaunchersModelCheck, func(string, json.RawMessage) (any, error) { return nil, errors.New("synthetic model refused") })
			case "effort":
				b.Effort = "unsupported"
			case "model-effort":
				f.agentModels = map[string][]proto.AgentModel{"unseen-custom": {{ID: "test-model", Efforts: []string{"high"}}}}
			case "scope":
				putLaunchers(t, s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "unseen-custom", Agent: "claude", BaseURL: "https://provider.example"}, Share: models.ShareSelected, ScopeMachines: []string{"remote"}})
			}
			body, _ := json.Marshal(map[string]any{"title": "Check", "prompt": "Check files", "repeat": "interval", "every_minutes": 30, "launcher": "unseen-custom", "model": b.Model, "effort": b.Effort, "model_revision": 0})
			if r := request(s, "POST", "/api/v1/assistant/tasks", string(body)); r.Code != http.StatusBadRequest {
				t.Fatalf("invalid override saved: %d %s", r.Code, r.Body.String())
			}
			setTasks(s, schedule.Task{ID: "job", Prompt: "Check files", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true})
			setModel(t, s, "task.job", b)
			if _, err := runNow(t, s, "job"); err == nil || f.sent() != 0 {
				t.Fatalf("invalid stored override sent: error=%v sends=%d", err, f.sent())
			}
		})
	}
}

func TestTaskExecutionLegacyCreationKeepsComputerInherited(t *testing.T) {
	for _, fields := range []string{`"launcher":"claude"`, `"effort":"high"`, `"launcher":"claude","effort":"high"`} {
		t.Run(fields, func(t *testing.T) {
			ctx := context.Background()
			f := newFakeHub().withMachine()
			f.sessions["remote"] = nil
			f.hello.Assistant.Machines = []string{"server", "remote"}
			f.launcherList = []proto.Launcher{{Name: "claude", Agent: "claude"}}
			s := newTestService(t, f)
			setModel(t, s, "assistant", ModelBinding{Provider: "launcher.claude", Effort: "high"})
			r := request(s, "POST", "/api/v1/assistant/tasks", `{"title":"Check","prompt":"Check files","repeat":"interval","every_minutes":30,"enabled":true,`+fields+`}`)
			if r.Code != http.StatusOK {
				t.Fatalf("legacy create: %d %s", r.Code, r.Body.String())
			}
			var saved struct{ Task schedule.Task }
			if err := json.Unmarshal(r.Body.Bytes(), &saved); err != nil {
				t.Fatal(err)
			}
			if saved.Task.ExecutionMachineID != "" {
				t.Errorf("legacy creation pinned the default computer: %+v", saved.Task)
			}
			if record, err := s.models().ModelRecord(ctx, "task."+saved.Task.ID); err != nil || record.Binding != (ModelBinding{}) || record.Revision != 0 {
				t.Fatalf("inherited legacy echo created a model override: %+v %v", record, err)
			}
			setSettings(t, s, func(v *Settings) { v.MachineID = "remote" })
			if got, err := runNow(t, s, saved.Task.ID); err != nil || got.MachineID != "remote" {
				t.Fatalf("task did not follow the new computer: %+v %v", got, err)
			}
			stored, _ := taskByID(s, saved.Task.ID)
			if stored.ExecutionMachineID != "" || s.schedule().TaskMachine(ctx, stored) != "remote" {
				t.Fatalf("run persisted an inherited computer: %+v", stored)
			}
		})
	}
}

// Use a node-shaped prepare response: each space is prepared under the selected computer's own home.
func healthExecutionService(t *testing.T) (*Service, *fakeHub, *[]map[string]string) {
	t.Helper()
	f := healthHub()
	f.devices[0].Online = true
	f.devices = append(f.devices, Device{ID: "remote", Name: "Other computer", Home: "/home/other", Online: true})
	f.sessions["remote"] = nil
	f.answerApp(AppPlugins, PluginsAssistant, func(json.RawMessage) (any, error) {
		return map[string]any{"instructions": "# Main-space plugin marker", "skills": nil}, nil
	})
	f.launcherList = []proto.Launcher{{Name: "claude", Agent: "claude"}, {Name: "codex", Agent: "codex"}}
	f.zshrc = map[string][]proto.Launcher{"remote": {{Name: "claude", Agent: "claude"}, {Name: "codex", Agent: "codex"}}}
	prepared := []map[string]string{}
	f.answerNode(DeviceAssistantPrepare, func(machine string, raw json.RawMessage) (any, error) {
		var p struct {
			Dir string `json:"dir"`
			MD  string `json:"claude_md"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		home := "/home/me"
		if machine == "remote" {
			home = "/home/other"
		}
		cwd := path.Join(home, p.Dir)
		prepared = append(prepared, map[string]string{"machine": machine, "dir": p.Dir, "md": p.MD, "cwd": cwd})
		return map[string]any{"cwd": cwd}, nil
	})
	s := newTestService(t, f)
	setSettings(t, s, func(v *Settings) { v.MachineID, v.Main = "server", "main-0000-0000" })
	return s, f, &prepared
}

func TestHealthStartCannotSkipCanonicalPreparation(t *testing.T) {
	s, f, prepared := healthExecutionService(t)
	sess, err := s.Start(context.Background(), StartParams{Text: "Check the health summary", Space: SpaceHealth, Cwd: "/work/project", TaskExecution: true, TaskModel: &ModelBinding{Provider: "launcher.claude"}})
	if err != nil {
		t.Fatal(err)
	}
	want := "/home/me/" + compat.StateDir + "/health"
	if p := f.lastSend(t); p["cwd"] != want || sess.Space != SpaceHealth || sess.Cwd != want || len(*prepared) == 0 {
		t.Fatalf("health start bypassed its directory/instructions: send=%v session=%+v prepared=%v", p, sess, *prepared)
	}
	if p := (*prepared)[len(*prepared)-1]; p["dir"] != s.healthRel() || p["md"] != s.healthPrompt(context.Background(), "server").Render() {
		t.Fatalf("not the health preparation: %+v", p)
	}
}

func TestTaskExecutionHealthRejectsDirectoryOnSave(t *testing.T) {
	s, f, _ := healthExecutionService(t)
	setTasks(s, schedule.Task{ID: "health", Title: "Health check", Prompt: "Check the summary", Space: SpaceHealth, Repeat: schedule.RepeatDaily, Time: "09:00", Enabled: true})
	r := request(s, "PUT", "/api/v1/assistant/tasks/health", `{"title":"Changed","prompt":"Check the summary","repeat":"daily","time":"09:00","enabled":true,"cwd":"/work/project","model":"test-model","model_revision":0}`)
	t.Logf("save result: %d %s", r.Code, r.Body)
	if r.Code != http.StatusBadRequest {
		t.Fatalf("health directory edit accepted: %d %s", r.Code, r.Body)
	}
	task, _ := taskByID(s, "health")
	record, err := s.models().ModelRecord(context.Background(), "task.health")
	if err != nil || task.Title != "Health check" || task.Cwd != "" || record.Revision != 0 || f.sent() != 0 {
		t.Fatalf("rejection changed configuration: %+v %+v %v", task, record, err)
	}
}

func TestTaskExecutionHealthRejectsStoredDirectoryBeforeDispatch(t *testing.T) {
	for _, manual := range []bool{true, false} {
		name := "scheduled"
		if manual {
			name = "manual"
		}
		t.Run(name, func(t *testing.T) {
			s, f, prepared := healthExecutionService(t)
			task := schedule.Task{ID: "health", Title: "Health check", Prompt: "Check the summary", Space: SpaceHealth, Cwd: "/work/project", Repeat: schedule.RepeatOnce, At: time.Now(), Enabled: true}
			setTasks(s, task)
			_, err := s.schedule().RunTask(task, time.Now(), time.Now(), manual, false)
			t.Logf("run result: %v", err)
			if err == nil || f.sent() != 0 || len(*prepared) != 0 {
				t.Fatalf("stored health override reached execution: err=%v sends=%d prepared=%v", err, f.sent(), *prepared)
			}
		})
	}
}

func TestTaskExecutionHealthCanClearDirectoryAndKeepExecutionChoices(t *testing.T) {
	s, f, prepared := healthExecutionService(t)
	setTasks(s, schedule.Task{ID: "health", Title: "Health check", Prompt: "Check the summary", Space: SpaceHealth, Cwd: "/old/project", Repeat: schedule.RepeatDaily, Time: "09:00", Enabled: true})
	r := request(s, "PUT", "/api/v1/assistant/tasks/health", `{"title":"Health check","prompt":"Check the summary","repeat":"daily","time":"09:00","enabled":true,"cwd":"","execution_machine_id":"remote","launcher":"codex","model":"test-model","effort":"low","model_revision":0}`)
	if r.Code != http.StatusOK {
		t.Fatalf("clear and configure: %d %s", r.Code, r.Body)
	}
	task, _ := taskByID(s, "health")
	sess, err := s.schedule().RunTask(task, time.Now(), time.Now(), true, false)
	if err != nil {
		t.Fatal(err)
	}
	want := "/home/other/" + compat.StateDir + "/health"
	p := f.lastSend(t)
	if p["cwd"] != want || p["launcher"] != "codex" || p["model"] != "test-model" || p["effort"] != "low" || p["task_execution"] != true || sess.MachineID != "remote" || sess.Space != SpaceHealth {
		t.Fatalf("health lost its context or explicit execution choices: %v %+v", p, sess)
	}
	if len(*prepared) == 0 {
		t.Fatal("health directory was not prepared")
	}
	for _, prep := range *prepared {
		if prep["machine"] != "remote" || prep["cwd"] != want || !strings.Contains(prep["md"], "health") || strings.Contains(prep["md"], "Main-space plugin marker") {
			t.Fatalf("wrong health preparation: %+v", prep)
		}
	}
	runs := waitRuns(t, s, 1)
	if runs[0].Execution == nil || runs[0].Execution.Cwd != want || runs[0].Execution.MachineID != "remote" {
		t.Fatalf("wrong run evidence: %+v", runs)
	}
}

// Cwd is not a schedule-tool option. A forged extra field cannot move a health task out of its space, and model
// choices already supported by those tools continue to work through the real task and start paths.
func TestTaskExecutionHealthToolCreationKeepsSpaceDirectory(t *testing.T) {
	s, f, prepared := healthExecutionService(t)
	attestScheduleOwner(t, s, "server", "sleep-000-0000")
	for _, tool := range []struct{ name, args string }{
		{"schedule_followup", `{"at":"1h","prompt":"Check the summary","new_conversation":true,"launcher":"codex","model":"test-model","effort":"low","cwd":"/work/project"}`},
		{"schedule_routine", `{"title":"Health check","prompt":"Check the summary","time":"09:00","launcher":"codex","model":"test-model","effort":"low","cwd":"/work/project","user_requested":true}`},
	} {
		if out, failed := spaceTool(t, s, "sleep-000-0000", tool.name, tool.args); failed {
			t.Fatalf("%s: %s", tool.name, out)
		}
	}
	sc := s.schedule().LoadSchedule(context.Background())
	sc.Mu.Lock()
	tasks := append([]schedule.Task(nil), sc.Tasks...)
	sc.Mu.Unlock()
	count := 0
	for _, task := range tasks {
		if task.Space != SpaceHealth {
			continue
		}
		count++
		if task.Cwd != "" || task.SessionID != "" {
			t.Fatalf("tool retained an arbitrary execution directory: %+v", task)
		}
		manual := task.Repeat != schedule.RepeatOnce
		if _, err := s.schedule().RunTask(task, time.Now(), time.Now(), manual, false); err != nil {
			t.Fatal(err)
		}
		p := f.lastSend(t)
		if p["cwd"] != path.Join("/home/me", s.healthRel()) || p["launcher"] != "codex" || p["model"] != "test-model" || p["effort"] != "low" {
			t.Fatalf("tool-created health task: %v", p)
		}
	}
	if count != 2 {
		t.Fatalf("health tasks created: %d", count)
	}
	for _, p := range *prepared {
		if p["md"] != s.healthPrompt(context.Background(), p["machine"]).Render() || strings.Contains(p["md"], "Main-space plugin marker") {
			t.Fatalf("health inherited ordinary instructions: %+v", p)
		}
	}
}

func TestTaskExecutionLegacyHealthPreparesBeforeResume(t *testing.T) {
	s, f, prepared := healthExecutionService(t)
	task := schedule.Task{ID: "health", Title: "Health check", Prompt: "Check the summary", Space: SpaceHealth, Repeat: schedule.RepeatDaily, Time: "09:00", Enabled: true}
	setTasks(s, task)
	first, err := s.schedule().RunTask(task, time.Now(), time.Now(), true, false)
	if err != nil {
		t.Fatal(err)
	}
	before := len(*prepared)
	second, err := s.schedule().RunTask(task, time.Now(), time.Now(), true, false)
	if err != nil || second.SessionID != first.SessionID || len(*prepared) <= before {
		t.Fatalf("legacy health resume: %+v %v preparations=%d", second, err, len(*prepared))
	}
	if p := f.lastSend(t); p["cwd"] != path.Join("/home/me", s.healthRel()) || p["resume_only"] != true || p["task_execution"] != true {
		t.Fatalf("health resume lost isolation: %v", p)
	}
}

// A health follow-up may resume only a Health assistant with the canonical physical directory.
func TestTaskExecutionHealthChecksSourceDirectory(t *testing.T) {
	for _, tc := range []struct {
		name, space                          string
		assistant, sameDirectory, wantResume bool
	}{
		{name: "wrong directory", space: SpaceHealth, assistant: true},
		{name: "ordinary assistant in health directory", assistant: true, sameDirectory: true},
		{name: "non-assistant Health session", space: SpaceHealth, sameDirectory: true},
		{name: "canonical Health assistant", space: SpaceHealth, assistant: true, sameDirectory: true, wantResume: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, prepared := healthExecutionService(t)
			cwd := "/work/project"
			if tc.sameDirectory {
				cwd = path.Join("/home/me", s.healthRel())
			}
			f.sessions["server"] = append(f.sessions["server"], proto.Session{SessionID: "legacy-source", Cwd: cwd, Space: tc.space, Assistant: tc.assistant, Agent: "claude"})
			f.known["legacy-source"] = true
			task := schedule.Task{ID: "health", Title: "Health check", Prompt: "Check the summary", Space: SpaceHealth, MachineID: "server", SessionID: "legacy-source", Repeat: schedule.RepeatOnce, At: time.Now(), Enabled: true}
			setTasks(s, task)
			_, err := s.schedule().RunTask(task, time.Now(), time.Now(), true, false)
			if err != nil {
				t.Fatal(err)
			}
			p := f.lastSend(t)
			if tc.wantResume {
				if p["session_id"] != "legacy-source" || len(*prepared) == 0 || p["cwd"] != cwd || p["task_execution"] != true {
					t.Fatalf("safe source was not prepared and continued: session=%v preparations=%d", p["session_id"], len(*prepared))
				}
			} else {
				if p["session_id"] == "legacy-source" || p["cwd"] != path.Join("/home/me", s.healthRel()) || p["task_execution"] != true {
					t.Fatalf("health continued an incompatible source: session=%v cwd=%v strict=%v", p["session_id"], p["cwd"], p["task_execution"])
				}
				runs := waitRuns(t, s, 1)
				if runs[0].ConversationReason != "source_unavailable" {
					t.Fatalf("missing source replacement reason: %+v", runs[0])
				}
			}
		})
	}
}

func TestTaskExecutionSpaceTargetCanonical(t *testing.T) {
	const spaceDir = "/home/me/.persona/tracks/notes"
	const target = spaceDir + "/work/research"
	for _, tc := range []struct {
		name, canonical string
		rejected        bool
	}{
		{name: "canonical target", canonical: target},
		{name: "link to space root", canonical: spaceDir, rejected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, _ := healthExecutionService(t)
			e := trackEntry{Slug: "notes", Kind: trackKindSpace, Template: trackTemplateSpace, DirName: "tracks/notes", Revision: 1}
			e.Config.Template = trackTemplateSpace
			s.trackReg.mu.Lock()
			s.trackReg.list = append(s.trackReg.list, e)
			s.trackReg.at = time.Now()
			s.trackReg.mu.Unlock()
			f.answerNode(assistantwire.DeviceAssistantDirectory, func(string, json.RawMessage) (any, error) {
				return proto.Workspace{Cwd: tc.canonical, Available: true}, nil
			})
			setModel(t, s, "task.notes", ModelBinding{Provider: "launcher.codex", Model: "test-model"})
			task := schedule.Task{ID: "notes", Space: "notes", Cwd: spaceDir + "/work/link", ExecutionMachineID: "server"}
			ex, err := s.schedule().TaskExecution(t.Context(), task, true, ModelBinding{Provider: "launcher.codex", Model: "test-model"})
			if tc.rejected {
				var msg *i18n.Message
				if !errors.As(err, &msg) || msg.Key != "assistant-tasks_workspace.space_workdir_required" {
					t.Fatalf("symlink to Space root: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if ex.SpaceTargetWorkdir != target || ex.Cwd != "" || s.spaceCwd(t.Context(), f.devices[0], "notes") != spaceDir {
				t.Fatalf("target=%q cwd=%q space=%q", ex.SpaceTargetWorkdir, ex.Cwd, s.spaceCwd(t.Context(), f.devices[0], "notes"))
			}
		})
	}
}

func TestTaskExecutionSensitiveSpaceDirectoryRejectedOnSaveAndSnapshot(t *testing.T) {
	s, f, _ := healthExecutionService(t)
	setTasks(s, schedule.Task{ID: "money", Title: "Money", Prompt: "Check", Space: "money", Repeat: schedule.RepeatDaily, Time: "09:00", Enabled: true})
	body := `{"title":"Money","prompt":"Check","repeat":"daily","time":"09:00","enabled":true,"cwd":"/work/project","model":"test-model","model_revision":0}`
	if r := request(s, "PUT", "/api/v1/assistant/tasks/money", body); r.Code != http.StatusBadRequest {
		t.Fatalf("sensitive Space cwd save: %d %s", r.Code, r.Body.String())
	}
	stored := schedule.Task{ID: "money", Title: "Money", Prompt: "Check", Space: "money", Cwd: "/work/project", Repeat: schedule.RepeatOnce, At: time.Now(), Enabled: true}
	setTasks(s, stored)
	if _, err := s.schedule().RunTask(stored, time.Now(), time.Now(), true, false); err == nil || f.sent() != 0 {
		t.Fatalf("sensitive stored snapshot reached dispatch: err=%v sends=%d", err, f.sent())
	}
}
