//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// setHubAsWorker replaces the cached assistant.admission setting with the gate on and hub_as_worker as given (nil:
// the field is absent, as in every setting written before it existed).
func (e *placementTestEnv) setHubAsWorker(hubAsWorker *bool, machines map[string]assistantwire.MachineAdmission) {
	on := true
	e.s.admission.mu.Lock()
	e.s.admission.cached = &AdmissionSettings{Enabled: &on, HubAsWorker: hubAsWorker, Machines: machines}
	e.s.admission.at = time.Now()
	e.s.admission.mu.Unlock()
}

// planAutoTask plans one task without a machine, so it enters automatic placement, and returns its plan id.
func (e *placementTestEnv) planAutoTask(t *testing.T, constraints string) string {
	t.Helper()
	extra := ""
	if constraints != "" {
		extra = `,"placement_constraints":` + constraints
	}
	res, err := e.s.toolTaskPlan(context.Background(), "conv_pub", json.RawMessage(`{
		"tasks":[{
			"title":"Automatic placement",
			"prompt":"Run the check",
			"cwd":"~/repo",
			"role":"worker",
			"readonly":true,
			"goal":"Finish the check",
			"user_requested":true,
			"why":"Placement test"`+extra+`
		}]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	return extractPlanID(t, res)
}

// startsOn sweeps the placement queue once and returns the computers a task started on.
func (e *placementTestEnv) startsOn(t *testing.T) []string {
	t.Helper()
	e.s.sweepPendingPlacement(context.Background())
	waitFor(t, "task starts settle", func() bool { return e.s.taskStarting.Load() == 0 })
	return taskStartMachines(e.f.Hub.(*fakeHub))
}

func (e *placementTestEnv) queuedReason(t *testing.T, planID string) string {
	t.Helper()
	p, err := e.s.loadPlan(context.Background(), planID)
	if err != nil {
		t.Fatal(err)
	}
	if p.Tasks[0].Queue == nil {
		t.Fatalf("task is not queued: %+v", p.Tasks[0])
	}
	return p.Tasks[0].Queue.Reason
}

// idleHubAndWorker leaves only hub-1 and the darwin worker mac-1 online, both idle; the hub has more free memory, so
// it ranks first whenever it is a candidate at all.
func idleHubAndWorker(e *placementTestEnv) {
	e.setDevicesOnline(map[string]bool{"hub-1": true, "mac-1": true})
	e.d.samples["hub-1"] = admissionSample(0.2, 64<<30, 8<<30, 0)
	e.d.samples["mac-1"] = admissionSample(0.2, 32<<30, 8<<30, 0)
}

func TestPlacementHubAsWorkerOffKeepsCurrentBehavior(t *testing.T) {
	off := false
	for name, setting := range map[string]*bool{"absent": nil, "false": &off} {
		t.Run(name+"/idle-worker-wins-over-idle-hub", func(t *testing.T) {
			e := newPlacementTestEnv(t)
			e.setHubAsWorker(setting, nil)
			idleHubAndWorker(e)
			planID := e.planAutoTask(t, "")
			if starts := e.startsOn(t); len(starts) != 1 || starts[0] != "mac-1" {
				t.Fatalf("started on %v, want [mac-1]: the hub stays excluded while a worker qualifies", starts)
			}
			p, _ := e.s.loadPlan(context.Background(), planID)
			if hits := placementHitKeys(p.Tasks[0].Placement, "hub-1"); !strings.Contains(hits, "hub_excluded") {
				t.Fatalf("hub-1 audit = %q, want hub_excluded", hits)
			}
		})

		// The reported shape: a worker that meets every hard constraint but is over its swap line keeps the idle hub
		// excluded, so the task waits in the queue.
		t.Run(name+"/worker-over-swap-keeps-task-queued", func(t *testing.T) {
			e := newPlacementTestEnv(t)
			e.f.Hub.(*fakeHub).hello.Locale = "en"
			e.setHubAsWorker(setting, nil)
			e.setDevicesOnline(map[string]bool{"hub-1": true, "linux-idle": true})
			swapping := admissionSample(0.5, 32<<30, 26<<30, 0)
			swapping.SwapUsed, swapping.SwapTotal = 15<<30, 16<<30
			e.d.samples["linux-idle"] = swapping
			planID := e.planAutoTask(t, "")
			if starts := e.startsOn(t); len(starts) != 0 {
				t.Fatalf("started on %v, want none while hub_as_worker is off", starts)
			}
			if reason := e.queuedReason(t, planID); !strings.Contains(reason, "require_hub=false") {
				t.Fatalf("queue reason = %q, want the hub exclusion named", reason)
			}
		})
	}

	t.Run("extension-assign-still-refuses-hub-with-worker-online", func(t *testing.T) {
		e := newPlacementTestEnv(t)
		e.setHubAsWorker(&off, nil)
		idleHubAndWorker(e)
		_ = e.doReq(http.MethodGet, "/api/v1/assistant/placement/pending", roleExtension, "sched-ext", "")
		planID := e.planAutoTask(t, "")
		p, _ := e.s.loadPlan(context.Background(), planID)
		rec := e.doReq(http.MethodPost, "/api/v1/assistant/placement/"+p.Tasks[0].TodoID+"/assign", roleExtension, "sched-ext", `{"machine":"hub-1","reason":"try hub","version":1}`)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "hub_excluded") {
			t.Fatalf("hub assign = %d %s, want 422 hub_excluded", rec.Code, rec.Body.String())
		}
	})
}

func TestPlacementHubAsWorkerOnRanksHubWithOtherComputers(t *testing.T) {
	on := true

	t.Run("idle-hub-ranks-first-as-an-ordinary-choice", func(t *testing.T) {
		e := newPlacementTestEnv(t)
		e.f.Hub.(*fakeHub).hello.Locale = "en"
		e.setHubAsWorker(&on, nil)
		idleHubAndWorker(e)
		planID := e.planAutoTask(t, "")
		if starts := e.startsOn(t); len(starts) != 1 || starts[0] != "hub-1" {
			t.Fatalf("started on %v, want [hub-1]", starts)
		}
		p, _ := e.s.loadPlan(context.Background(), planID)
		pl := p.Tasks[0].Placement
		if p.Tasks[0].Queue != nil || p.Tasks[0].Machine != "hub-1" || pl == nil || pl.Choice != "hub-1" {
			t.Fatalf("plan task = %+v, placement = %+v", p.Tasks[0], pl)
		}
		if strings.Contains(pl.Reason, "no other eligible computer online") {
			t.Fatalf("placement reason = %q: an ordinary pick must not read as the hub fallback", pl.Reason)
		}
		if hits := placementHitKeys(pl, "hub-1"); strings.Contains(hits, "hub_excluded") {
			t.Fatalf("hub-1 audit = %q, want no hub_excluded", hits)
		}
	})

	t.Run("busier-hub-loses-to-a-better-worker", func(t *testing.T) {
		e := newPlacementTestEnv(t)
		e.setHubAsWorker(&on, nil)
		idleHubAndWorker(e)
		e.d.samples["hub-1"] = admissionSample(0.2, 32<<30, 26<<30, 6)
		_ = e.planAutoTask(t, "")
		if starts := e.startsOn(t); len(starts) != 1 || starts[0] != "mac-1" {
			t.Fatalf("started on %v, want [mac-1]: the hub is ranked, not preferred", starts)
		}
	})

	t.Run("worker-over-swap-starts-on-the-hub", func(t *testing.T) {
		e := newPlacementTestEnv(t)
		e.setHubAsWorker(&on, nil)
		e.setDevicesOnline(map[string]bool{"hub-1": true, "linux-idle": true})
		swapping := admissionSample(0.5, 32<<30, 26<<30, 0)
		swapping.SwapUsed, swapping.SwapTotal = 15<<30, 16<<30
		e.d.samples["linux-idle"] = swapping
		_ = e.planAutoTask(t, "")
		if starts := e.startsOn(t); len(starts) != 1 || starts[0] != "hub-1" {
			t.Fatalf("started on %v, want [hub-1]", starts)
		}
	})

	t.Run("hub-over-its-own-lines-is-skipped", func(t *testing.T) {
		e := newPlacementTestEnv(t)
		e.setHubAsWorker(&on, nil)
		idleHubAndWorker(e)
		e.d.samples["hub-1"] = admissionSample(0.2, 64<<30, 8<<30, admissionHubMaxClaudeProcs)
		_ = e.planAutoTask(t, "")
		if starts := e.startsOn(t); len(starts) != 1 || starts[0] != "mac-1" {
			t.Fatalf("started on %v, want [mac-1] while the hub is at hub_max_claude_procs", starts)
		}
	})

	t.Run("hub-over-its-own-lines-alone-stays-queued-with-its-gate", func(t *testing.T) {
		e := newPlacementTestEnv(t)
		e.f.Hub.(*fakeHub).hello.Locale = "en"
		e.setHubAsWorker(&on, nil)
		e.setDevicesOnline(map[string]bool{"hub-1": true})
		e.d.samples["hub-1"] = admissionSample(0.2, 64<<30, 8<<30, admissionHubMaxClaudeProcs)
		planID := e.planAutoTask(t, "")
		if starts := e.startsOn(t); len(starts) != 0 {
			t.Fatalf("started on %v, want none", starts)
		}
		reason := e.queuedReason(t, planID)
		if strings.Contains(reason, "require_hub=false") || !strings.Contains(reason, "20") {
			t.Fatalf("queue reason = %q, want the hub's process line, not the hub exclusion", reason)
		}
	})

	t.Run("extension-assign-accepts-hub-with-worker-online", func(t *testing.T) {
		e := newPlacementTestEnv(t)
		e.setHubAsWorker(&on, nil)
		idleHubAndWorker(e)
		_ = e.doReq(http.MethodGet, "/api/v1/assistant/placement/pending", roleExtension, "sched-ext", "")
		planID := e.planAutoTask(t, "")
		p, _ := e.s.loadPlan(context.Background(), planID)
		rec := e.doReq(http.MethodPost, "/api/v1/assistant/placement/"+p.Tasks[0].TodoID+"/assign", roleExtension, "sched-ext", `{"machine":"hub-1","reason":"main workstation","version":1}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("hub assign = %d %s, want 200", rec.Code, rec.Body.String())
		}
		waitFor(t, "assigned hub task starts", func() bool {
			return len(taskStartMachines(e.f.Hub.(*fakeHub))) == 1 && e.s.taskStarting.Load() == 0
		})
		if starts := taskStartMachines(e.f.Hub.(*fakeHub)); starts[0] != "hub-1" {
			t.Fatalf("started on %v, want [hub-1]", starts)
		}
	})
}

// The switch only lifts the default exclusion: the task's own hard constraints still decide.
func TestPlacementHubAsWorkerKeepsHardConstraints(t *testing.T) {
	on := true
	for _, c := range []struct {
		name, constraints string
		machines          map[string]assistantwire.MachineAdmission
		online            map[string]bool
		wantHit           string
	}{
		{"candidate_machines-without-the-hub", `{"candidate_machines":["linux-idle"]}`, nil,
			map[string]bool{"hub-1": true}, "not_candidate"},
		{"os-the-hub-does-not-run", `{"os":"darwin"}`, nil,
			map[string]bool{"hub-1": true}, "os_mismatch"},
		{"dedicated-hub", "", map[string]assistantwire.MachineAdmission{"hub-1": {DedicatedCapabilities: []string{"gpu"}}},
			map[string]bool{"hub-1": true}, "dedicated_machine"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newPlacementTestEnv(t)
			e.setHubAsWorker(&on, c.machines)
			e.setDevicesOnline(c.online)
			planID := e.planAutoTask(t, c.constraints)
			if starts := e.startsOn(t); len(starts) != 0 {
				t.Fatalf("started on %v, want none", starts)
			}
			p, _ := e.s.loadPlan(context.Background(), planID)
			if hits := placementHitKeys(p.Tasks[0].Placement, "hub-1"); !strings.Contains(hits, c.wantHit) || strings.Contains(hits, "hub_excluded") {
				t.Fatalf("hub-1 audit = %q, want %s and no hub_excluded", hits, c.wantHit)
			}
		})
	}

	t.Run("require_hub-still-pins-the-hub", func(t *testing.T) {
		e := newPlacementTestEnv(t)
		e.setHubAsWorker(&on, nil)
		idleHubAndWorker(e)
		e.d.samples["mac-1"] = admissionSample(0.1, 128<<30, 8<<30, 0)
		_ = e.planAutoTask(t, `{"require_hub":true}`)
		if starts := e.startsOn(t); len(starts) != 1 || starts[0] != "hub-1" {
			t.Fatalf("started on %v, want [hub-1]", starts)
		}
	})
}

// placementHitKeys joins the hit keys the placement audit recorded for one computer.
func placementHitKeys(pl *placement, machine string) string {
	if pl == nil {
		return ""
	}
	var keys []string
	for _, c := range pl.Candidates {
		if c.Machine == machine {
			for _, h := range c.Hits {
				keys = append(keys, h.Key)
			}
		}
	}
	return strings.Join(keys, ",")
}
