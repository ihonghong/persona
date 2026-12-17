package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The root's Service as the schedule tests that moved here from the root's schedule_test.go,
// schedule_execution_test.go, schedule_until_test.go, schedule_grant_test.go, schedule_state_api_test.go and
// writer_lease_cas_drain_test.go (#7891) reach it, beyond what hostST (host_st_test.go) answers: the schedule Host
// methods their runs and saves ask that hostST leaves to the nil Host, the schedule's tasks the models read, the
// grant's route, and the launcher presets of the hub's apps. Each answer is the root's, for what these tests set up;
// a case the root would answer from more than that panics.

// newServiceOnSK is the root's newServiceOn on hub f for these tests: hostST's Service (newServiceOnST), with the
// Host methods hostST leaves to the nil Host answered (hostSK), its models component on modelsHostSK, the grant's
// route served, and the hub's apps answering the launcher presets too. Its DefaultPermissionMode stays
// tagsTestHost's "default" where the root's, with no settings saved, is "": none of these tests reads the permission
// mode a run of a task without one would get.
func newServiceOnSK(t testing.TB, f *hubST, st platform.Store) *Component {
	t.Helper()
	c := newServiceOnST(t, f, st)
	h := c.host.(*hostST)
	h.serviceHostStub = serviceHostStub{&hostSK{}}
	mh := &modelsHostST{tagsModelHost: &tagsModelHost{&modelsTestHost{base: h.FakeBase}}, FakeBase: h.FakeBase, schedule: c}
	h.models = models.New(&modelsHostSK{mh})
	// As newServiceOnST (the root's withSettings): the fake hub's launchers are each taken as opted in.
	h.models.AllowAllDiscovered(true)
	h.HandleAppCalls(func(ctx context.Context, app, method string, params any) (any, error) {
		if app == assistantwire.AppPlugins && method == assistantwire.PluginsPresets {
			// The root fake's presets (fake_test.go), which no test here sets.
			return map[string]any{"presets": nil}, nil
		}
		return f.appCall(ctx, app, method, params)
	})
	c.ScheduleGrantRoutes() // the root's New serves the grant's route beside the tasks' (ScheduleRoutes)
	return c
}

// newStorelessSK is the root's newStorelessService on hub f: no database.
func newStorelessSK(t testing.TB, f *hubST) *Component { return newServiceOnSK(t, f, nil) }

// newTestServiceSK is the root's newTestService on hub f: a memory database of its own.
func newTestServiceSK(t testing.TB, f *hubST) *Component {
	return newServiceOnSK(t, f, &platformtest.MemStore{})
}

// hostSK is the Host behind hostST's nil one (hostL4's serviceHostStub) for these tests: the schedule Host methods
// their runs and saves reach that no other test host answers, as the root's Service answers them with nothing these
// tests do not set saved or set: no device layer (s.devs nil), no knowledge base, no former main conversation, no
// workout, no task asking for facts. Any other method is its own nil Host's, and panics.
type hostSK struct{ serviceHostStub }

// SpaceCwd is the root's spaceCwd (health.go) for the assistant's own space: the assistant's directory on d
// (assistantCwd), none on a machine that has not reported its home, as none of the hub's here has. Another space, or
// a machine with a home, panics.
func (hostSK) SpaceCwd(_ context.Context, d assistantwire.Device, space string) string {
	if space != "" || d.Home != "" {
		panic("hostSK: no answer for the directory of space " + space + " on " + d.ID + " (the root's spaceCwd)")
	}
	return ""
}

// KbReady is the root's kbReady, its knowledge component's On: no knowledge base is turned on here.
func (hostSK) TaskKnowledge(context.Context) (string, bool) { return "", false }

// MissingAssistantMachine is the root's missingAssistantMachine (start.go): with no device layer no computer awaits
// confirmation (pendingAssistantMachine), so it is the root's errNoAssistantMachine.
func (hostSK) MissingAssistantMachine(context.Context) error {
	return &rpc.Error{Code: proto.CodeNoMachine, Message: "assistant machine is not configured",
		Data: json.RawMessage(`{"delivered":"none"}`)}
}

// RetargetFormerMainTask is the root's retargetFormerMainTask (main_handover.go) for a task with no conversation of
// its own: it is left as it is. A task with one panics (the root reads the settings' former main conversations).
func (hostSK) RetargetFormerMainTask(_ context.Context, t *Task, _ *ScheduleRun) {
	if t.SessionID != "" && t.WorkoutID == "" {
		panic("hostSK: no answer for the conversation of task " + t.ID + " (the root's retargetFormerMainTask)")
	}
}

// PrepareWorkoutRun leaves ordinary tasks alone. This host has no workout reports or training chats.
func (hostSK) PrepareWorkoutRun(_ context.Context, t Task) (Task, WorkoutRouting, error) {
	if t.WorkoutID != "" {
		panic("hostSK: no answer for the workout of task " + t.ID)
	}
	return t, WorkoutRouting{}, nil
}

// modelsHostSK is modelsHostST with the schedule's tasks, as the root's modelsHost (models_wire.go) answers
// TaskViews: tagsModelHost's none would leave each task's model purpose unreadable.
type modelsHostSK struct{ *modelsHostST }

// PhysicalDeviceLayer is absent in this lightweight fixture, as DeviceLayer is on modelsHostST.
func (h *modelsHostSK) PhysicalDeviceLayer() models.DeviceLayer { return nil }

// TaskViews is the schedule's own.
func (h *modelsHostSK) TaskViews(ctx context.Context) []assistantwire.TaskView {
	return h.schedule.TaskViews(ctx)
}

// agentModelsSK is the root fake's agentModels (fake_test.go): from now on the nodes' launchers.models answers a
// launcher's models from byLauncher (none for a launcher it does not name), with no lock (the root fake's
// modelsLocked, which no test here sets).
func agentModelsSK(f *hubST, byLauncher map[string][]proto.AgentModel) {
	f.answerNode(assistantwire.DeviceLaunchersModels, func(_ string, raw json.RawMessage) (any, error) {
		var a map[string]any
		_ = json.Unmarshal(raw, &a)
		name, _ := a["name"].(string)
		list := byLauncher[name]
		if list == nil {
			list = []proto.AgentModel{}
		}
		return proto.LauncherModels{Agent: launcherAgent(name), Models: list}, nil
	})
}

// The root's helpers (testkit_schedule_test.go, testkit_models_test.go, fake_test.go, schedule_until_test.go,
// schedule_storage_test.go) the moved tests use. The root keeps its own for the tests that stay.

// scheduleRequest is the root's: method on the assistant's API path, served as the root's Service serves it.
func scheduleRequest(c *Component, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	serveST(c).ServeHTTP(w, httptest.NewRequest(method, "/api/v1/assistant/"+path, strings.NewReader(body)))
	return w
}

// waitRuns is the root's: the runs, once n are recorded. The root polled them with a sleep until a deadline; a run
// RunDue starts is one of the schedule's in-flight dispatches, so this waits for those to end instead, with no deadline
// of its own: a dispatch that never ends is stopped by the package's per-test limit (main_test.go).
func waitRuns(t *testing.T, c *Component, n int) []ScheduleRun {
	t.Helper()
	c.SchedState().Inflight.Wait()
	_, runs := scheduleState(c)
	if len(runs) < n {
		t.Fatalf("want %d runs once the in-flight dispatches ended, have %+v", n, runs)
	}
	return runs
}

// modelRecordOf is the root's: what c's model configuration has purpose set to.
func modelRecordOf(t *testing.T, c *Component, purpose string) models.ModelRecord {
	t.Helper()
	r, err := c.host.Models().ModelRecord(context.Background(), purpose)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// putLaunchers is the root's: the managed launchers saved as list.
func putLaunchers(t *testing.T, c *Component, list ...models.StoredLauncher) {
	t.Helper()
	if err := c.host.Models().PutSetting(context.Background(), models.LaunchersManagedKey, list); err != nil {
		t.Fatal(err)
	}
}

// batchFaultStore is the part of the root's settingsFaultStore the test of an atomic save uses: a memory store whose
// batch writes fail while they write failBatch.
type batchFaultStore struct {
	platformtest.MemStore
	mu        sync.Mutex
	failBatch string
}

func newBatchFaultStore() *batchFaultStore { return &batchFaultStore{} }

func (st *batchFaultStore) PutSettings(ctx context.Context, values map[string]any) error {
	st.mu.Lock()
	failBatch := st.failBatch
	st.mu.Unlock()
	if _, ok := values[failBatch]; ok && failBatch != "" {
		return errors.New("database unavailable")
	}
	return st.MemStore.PutSettings(ctx, values)
}

func (st *batchFaultStore) setFailBatch(key string) {
	st.mu.Lock()
	st.failBatch = key
	st.mu.Unlock()
}

// untilServiceSK is the root's untilService on this host.
func untilServiceSK(t *testing.T) (*Component, *time.Location) {
	t.Helper()
	f := newFakeHubST()
	f.settings = &settingsL4{Timezone: "Asia/Shanghai"}
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	return newStorelessSK(t, f), loc
}

// scheduleStorageFixtureSK is the root's scheduleStorageFixture (scheduleStorageOn on a memory store) on this host,
// the store seeded as scheduleStorageFixture seeds its own. The root's hub was readyHub with the session "kept"
// known; none of the tests here starts a run, asks the doctor or looks a session up.
func scheduleStorageFixtureSK(t *testing.T) (*Component, *hubST, *scheduleWriteStore) {
	t.Helper()
	st := &scheduleWriteStore{Store: &platformtest.MemStore{}}
	at := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	tasks := []Task{
		{ID: "once", Title: "Once", Prompt: "Example", Repeat: RepeatOnce, At: at, Enabled: true,
			RunMachineID: "server", RunSessionID: "kept", RunLauncher: "claude"},
		{ID: "daily", Title: "Daily", Prompt: "Example", Repeat: RepeatDaily, Time: "09:00", Enabled: true,
			Weekdays: []int{1, 3}, Launcher: "claude", PermissionMode: "default", LastStatus: RunOK, LastSessionID: "previous"},
		{ID: "interval", Title: "Interval", Prompt: "Example", Repeat: RepeatInterval, At: at, EveryMinutes: 30, Enabled: true},
	}
	if err := st.PutSetting(t.Context(), TasksKey, tasks); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(t.Context(), RunsKey, []ScheduleRun{{ID: "existing", RefID: "daily", SessionID: "previous", Status: RunOK}}); err != nil {
		t.Fatal(err)
	}
	f := readyHubST()
	s := newServiceOnSK(t, f, st)
	s.LoadSchedule(t.Context())
	return s, f, st
}
