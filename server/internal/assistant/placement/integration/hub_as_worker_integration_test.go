package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// assistant.admission.hub_as_worker through the real service: the placement queue and the settings API, with the
// setting read from the store as the hub reads it. The scheduler assign check is in admissionline/integration.

// hubAndMacWorker returns a service where only the hub and one macOS worker are online, both idle; the hub has more
// free memory, so it ranks first whenever it is a candidate at all.
func hubAndMacWorker(t *testing.T, adm map[string]any) (*assistant.Service, *intTestHub, *intTestDevices, *intMemStore) {
	t.Helper()
	svc, hub, devs, st := newIntegrationService(t, adm)
	online := map[string]bool{"hub-box": true, "healthy-disk": true}
	hub.mu.Lock()
	for i := range hub.devices {
		on := online[hub.devices[i].ID]
		hub.devices[i].Online, hub.devices[i].Reachable = on, on
	}
	hub.mu.Unlock()
	devs.mu.Lock()
	for id, m := range devs.machines {
		m.Online = online[id]
	}
	mac := devs.machines["healthy-disk"]
	mac.OS, mac.Arch = "darwin", "arm64"
	mac.System = &proto.System{OS: "darwin", Arch: "arm64", Cores: 12, Memory: 48 * testGiB}
	devs.samples["hub-box"] = makeSample(0.1, 64, 4, 0, proto.DiskSpace{Mount: "/", Free: 400 * testGiB, Total: 500 * testGiB})
	devs.samples["healthy-disk"] = makeSample(0.1, 48, 8, 0, proto.DiskSpace{Mount: "/", Free: 240 * testGiB, Total: 500 * testGiB})
	devs.mu.Unlock()
	return svc, hub, devs, st
}

// macOverSwap puts the macOS worker over its swap line with the readings of the reported incident: 25.1 GiB of swap in
// use against a line of 15.4 GiB (40% of 48 GiB at the default 80), and 11.5 GiB of memory available.
func macOverSwap(devs *intTestDevices) {
	devs.mu.Lock()
	defer devs.mu.Unlock()
	s := makeSample(0.1, 48, 0, 0, proto.DiskSpace{Mount: "/", Free: 240 * testGiB, Total: 500 * testGiB})
	s.MemUsed = 48*testGiB - 23*testGiB/2
	s.SwapUsed, s.SwapTotal = 251*testGiB/10, 26*testGiB
	devs.samples["healthy-disk"] = s
}

func hubAtProcessLine(devs *intTestDevices) {
	devs.mu.Lock()
	defer devs.mu.Unlock()
	devs.samples["hub-box"] = makeSample(0.1, 64, 4, 20, proto.DiskSpace{Mount: "/", Free: 400 * testGiB, Total: 500 * testGiB})
}

func planAutomaticTask(t *testing.T, svc *assistant.Service, constraints string) {
	t.Helper()
	extra := ""
	if constraints != "" {
		extra = `,"placement_constraints":` + constraints
	}
	res := svc.Tool(context.Background(), assistant.ToolCall{
		MachineID: "hub-box",
		SessionID: "main-sess",
		Name:      "task_plan",
		Arguments: json.RawMessage(`{"tasks":[{"title":"Automatic placement","prompt":"Run the check","cwd":"/home/dev/repo",` +
			`"role":"worker","readonly":true,"goal":"Finish the check","user_requested":true,"why":"Placement test"` + extra + `}]}`),
	})
	if res.IsError {
		t.Fatalf("task_plan failed: %+v", res)
	}
}

func waitStart(t *testing.T, hub *intTestHub) string {
	t.Helper()
	select {
	case machine := <-hub.starts:
		return machine
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for the task to start")
		return ""
	}
}

// queuedTask is the planned task once a placement attempt has queued it: its reason and the hit keys its audit
// recorded for each computer.
type queuedTask struct {
	reason string
	hits   map[string]string
}

func waitQueued(t *testing.T, hub *intTestHub, st *intMemStore) queuedTask {
	t.Helper()
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	for {
		st.mu.Lock()
		var rows []json.RawMessage
		for _, p := range st.plans {
			rows = append(rows, p.Tasks)
		}
		st.mu.Unlock()
		for _, raw := range rows {
			var tasks []struct {
				Queue *struct {
					Reason  string `json:"reason"`
					Attempt int    `json:"attempt"`
				} `json:"queue"`
				Placement *struct {
					Candidates []struct {
						Machine string `json:"machine"`
						Hits    []struct {
							Key string `json:"key"`
						} `json:"filters"`
					} `json:"candidates"`
				} `json:"placement"`
			}
			if json.Unmarshal(raw, &tasks) != nil || len(tasks) == 0 || tasks[0].Queue == nil || tasks[0].Queue.Attempt < 1 || tasks[0].Placement == nil {
				continue
			}
			q := queuedTask{reason: tasks[0].Queue.Reason, hits: map[string]string{}}
			for _, c := range tasks[0].Placement.Candidates {
				var keys []string
				for _, h := range c.Hits {
					keys = append(keys, h.Key)
				}
				q.hits[c.Machine] = strings.Join(keys, ",")
			}
			select {
			case machine := <-hub.starts:
				t.Fatalf("a queued task also started on %s", machine)
			default:
			}
			return q
		}
		select {
		case <-st.planUpdated:
		case machine := <-hub.starts:
			t.Fatalf("started on %s, want the task queued", machine)
		case <-deadline.C:
			t.Fatal("timed out waiting for the task to be queued")
		}
	}
}

// automaticDecision is the persisted automatic placement decision: the computer it started on and its reason.
func automaticDecision(t *testing.T, st *intMemStore) (target, reason string) {
	t.Helper()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	for {
		st.mu.Lock()
		rows := make([]json.RawMessage, 0, len(st.placements))
		for _, row := range st.placements {
			rows = append(rows, row.Decision)
		}
		st.mu.Unlock()
		for _, raw := range rows {
			var dec struct {
				Target    string `json:"target"`
				ReasonKey string `json:"reason_key"`
				Reason    string `json:"reason"`
			}
			if json.Unmarshal(raw, &dec) == nil && dec.ReasonKey == "fallback_recommend" && dec.Target != "" {
				return dec.Target, dec.Reason
			}
		}
		select {
		case <-st.placementAdded:
		case <-deadline.C:
			t.Fatal("no persisted automatic placement decision")
			return "", ""
		}
	}
}

func TestHubAsWorkerOffKeepsTheHubForTheFallback(t *testing.T) {
	for name, adm := range map[string]map[string]any{
		"absent": {"enabled": true},
		"false":  {"enabled": true, "hub_as_worker": false},
	} {
		t.Run(name+"/an idle worker wins over an idle hub", func(t *testing.T) {
			svc, hub, _, _ := hubAndMacWorker(t, adm)
			planAutomaticTask(t, svc, "")
			if got := waitStart(t, hub); got != "healthy-disk" {
				t.Fatalf("started on %s, want the macOS worker", got)
			}
		})

		// The reported incident: the only worker meets every hard constraint but is over its swap line, so the idle
		// hub stays excluded and the task waits in the queue.
		t.Run(name+"/a worker over its swap line keeps the task queued", func(t *testing.T) {
			svc, hub, devs, st := hubAndMacWorker(t, adm)
			macOverSwap(devs)
			planAutomaticTask(t, svc, "")
			q := waitQueued(t, hub, st)
			if !strings.Contains(q.hits["hub-box"], "hub_excluded") || !strings.Contains(q.reason, "require_hub=false") {
				t.Fatalf("queued task = %+v, want the hub exclusion", q)
			}
			if !strings.Contains(q.reason, "25.1 GiB") || !strings.Contains(q.reason, "15.4 GiB") {
				t.Fatalf("queue reason = %q, want the worker's swap readings", q.reason)
			}
		})
	}
}

func TestHubAsWorkerWhenWorkersCannotStart(t *testing.T) {
	for _, reason := range []string{"admission_memory", "admission_load", "admission_disk", "offline"} {
		for _, enabled := range []bool{false, true} {
			mode := "off"
			if enabled {
				mode = "on"
			}
			t.Run(reason+"/"+mode, func(t *testing.T) {
				svc, hub, devs, store := hubAndMacWorker(t, map[string]any{
					"enabled": true, "hub_as_worker": enabled, "min_free_disk_bytes": 50 * testGiB,
				})
				const worker = "healthy-disk"
				devs.mu.Lock()
				sample := devs.samples[worker]
				switch reason {
				case "admission_memory":
					sample.MemUsed = sample.MemTotal - testGiB
				case "admission_load":
					machine := devs.machines[worker]
					machine.OS, machine.System.OS = "linux", "linux"
					*sample.Load = 100
				case "admission_disk":
					sample.Disks[0].Free = 10 * testGiB
				case "offline":
					devs.machines[worker].Online = false
				}
				devs.mu.Unlock()
				if reason == "offline" {
					hub.mu.Lock()
					for index := range hub.devices {
						if hub.devices[index].ID == worker {
							hub.devices[index].Online, hub.devices[index].Reachable = false, false
						}
					}
					hub.mu.Unlock()
				}
				planAutomaticTask(t, svc, `{"require_hub":false}`)
				if !enabled && reason != "offline" {
					queued := waitQueued(t, hub, store)
					if !strings.Contains(queued.hits[worker], reason) || !strings.Contains(queued.hits["hub-box"], "hub_excluded") {
						t.Fatalf("expected worker refusal %s and protected hub, got %+v", reason, queued)
					}
					return
				}
				if got := waitStart(t, hub); got != "hub-box" {
					t.Fatalf("started on %s, want hub-box", got)
				}
			})
		}
	}
}

func TestHubAsWorkerOnRanksTheHubWithTheOtherComputers(t *testing.T) {
	on := map[string]any{"enabled": true, "hub_as_worker": true}

	t.Run("an idle hub that ranks best is an ordinary choice", func(t *testing.T) {
		svc, hub, _, st := hubAndMacWorker(t, on)
		planAutomaticTask(t, svc, "")
		if got := waitStart(t, hub); got != "hub-box" {
			t.Fatalf("started on %s, want the hub", got)
		}
		choice, reason := automaticDecision(t, st)
		if choice != "hub-box" || strings.Contains(reason, "no other eligible computer online") {
			t.Fatalf("decision = %s %q, want an ordinary pick of the hub", choice, reason)
		}
	})

	t.Run("a worker over its swap line leaves the task to the hub", func(t *testing.T) {
		svc, hub, devs, _ := hubAndMacWorker(t, on)
		macOverSwap(devs)
		planAutomaticTask(t, svc, "")
		if got := waitStart(t, hub); got != "hub-box" {
			t.Fatalf("started on %s, want the hub", got)
		}
	})

	t.Run("a hub at its process line is skipped for the worker", func(t *testing.T) {
		svc, hub, devs, _ := hubAndMacWorker(t, on)
		hubAtProcessLine(devs)
		planAutomaticTask(t, svc, "")
		if got := waitStart(t, hub); got != "healthy-disk" {
			t.Fatalf("started on %s, want the macOS worker", got)
		}
	})

	t.Run("a hub over its lines with the worker over its own keeps the task queued", func(t *testing.T) {
		svc, hub, devs, st := hubAndMacWorker(t, on)
		hubAtProcessLine(devs)
		macOverSwap(devs)
		planAutomaticTask(t, svc, "")
		q := waitQueued(t, hub, st)
		if strings.Contains(q.hits["hub-box"], "hub_excluded") || !strings.Contains(q.hits["hub-box"], "admission_procs") {
			t.Fatalf("hub audit = %q, want its own process line and no hub exclusion", q.hits["hub-box"])
		}
	})
}

// The switch lifts only the default exclusion: the task's own hard constraints still decide.
func TestHubAsWorkerKeepsHardConstraints(t *testing.T) {
	for _, c := range []struct {
		name, constraints string
		machines          map[string]any
		wantHit           string
	}{
		{"candidate_machines without the hub", `{"candidate_machines":["healthy-disk"]}`, nil, "not_candidate"},
		{"an os the hub does not run", `{"os":"windows"}`, nil, "os_mismatch"},
		{"an architecture the hub lacks", `{"capabilities":["arm64"]}`, nil, "capability_mismatch"},
		{"a dedicated hub", "", map[string]any{"hub-box": map[string]any{"dedicated_capabilities": []string{"gpu"}}}, "dedicated_machine"},
	} {
		t.Run(c.name, func(t *testing.T) {
			adm := map[string]any{"enabled": true, "hub_as_worker": true}
			if c.machines != nil {
				adm["machines"] = c.machines
			}
			svc, hub, devs, st := hubAndMacWorker(t, adm)
			macOverSwap(devs)
			planAutomaticTask(t, svc, c.constraints)
			q := waitQueued(t, hub, st)
			if !strings.Contains(q.hits["hub-box"], c.wantHit) || strings.Contains(q.hits["hub-box"], "hub_excluded") {
				t.Fatalf("hub audit = %q, want %s and no hub exclusion", q.hits["hub-box"], c.wantHit)
			}
		})
	}

	t.Run("require_hub still pins the hub", func(t *testing.T) {
		svc, hub, devs, _ := hubAndMacWorker(t, map[string]any{"enabled": true, "hub_as_worker": true})
		devs.mu.Lock()
		devs.samples["healthy-disk"] = makeSample(0.1, 128, 4, 0, proto.DiskSpace{Mount: "/", Free: 480 * testGiB, Total: 500 * testGiB})
		devs.mu.Unlock()
		planAutomaticTask(t, svc, `{"require_hub":true}`)
		if got := waitStart(t, hub); got != "hub-box" {
			t.Fatalf("started on %s, want the hub", got)
		}
	})
}

func TestHubAsWorkerSettingsAPI(t *testing.T) {
	svc, _, _, _ := newIntegrationService(t, map[string]any{"enabled": true})
	const path = "/api/v1/assistant/admission"
	serve := func(method, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		var req *http.Request
		if body == "" {
			req = httptest.NewRequest(method, path, nil)
		} else {
			req = httptest.NewRequest(method, path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
		}
		svc.ServeHTTP(rec, req)
		return rec
	}
	read := func() assistantwire.AdmissionView {
		t.Helper()
		rec := serve(http.MethodGet, "")
		var view assistantwire.AdmissionView
		if err := json.Unmarshal(rec.Body.Bytes(), &view); rec.Code != http.StatusOK || err != nil {
			t.Fatalf("GET = %d %v: %s", rec.Code, err, rec.Body)
		}
		return view
	}
	view := read()
	if view.Settings.HubAsWorker != proto.BoolUnset {
		t.Fatalf("hub_as_worker must be absent by default: %+v", view.Settings)
	}
	put := `{"expected_revision":` + jsonInt(view.Revision) + `,"settings":{"enabled":true,"hub_as_worker":true}}`
	if rec := serve(http.MethodPut, put); rec.Code != http.StatusOK {
		t.Fatalf("PUT hub_as_worker = %d: %s", rec.Code, rec.Body)
	}
	view = read()
	if view.Settings.HubAsWorker != proto.BoolTrue {
		t.Fatalf("hub_as_worker did not round-trip: %+v", view.Settings)
	}
	bad := `{"expected_revision":` + jsonInt(view.Revision) + `,"settings":{"hub_as_worker":"yes"}}`
	if rec := serve(http.MethodPut, bad); rec.Code != http.StatusBadRequest {
		t.Fatalf("non-boolean hub_as_worker = %d: %s", rec.Code, rec.Body)
	}
	if after := read(); after.Settings.HubAsWorker != proto.BoolTrue || after.Revision != view.Revision {
		t.Fatalf("the refused write changed the setting: %+v", after)
	}
	for _, choice := range []struct {
		value string
		want  proto.OptionalBool
	}{
		{"false", proto.BoolFalse},
		{"null", proto.BoolUnset},
	} {
		put := `{"expected_revision":` + jsonInt(view.Revision) + `,"settings":{"hub_as_worker":` + choice.value + `}}`
		if rec := serve(http.MethodPut, put); rec.Code != http.StatusOK {
			t.Fatalf("PUT %s = %d: %s", choice.value, rec.Code, rec.Body)
		}
		view = read()
		if view.Settings.HubAsWorker != choice.want {
			t.Fatalf("GET after %s = %+v", choice.value, view.Settings)
		}
	}
}

func jsonInt(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
