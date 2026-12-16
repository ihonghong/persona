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

func dispatchRecommendation(t *testing.T, recs []assistantwire.MachinePlacementRecommendation, id string) assistantwire.MachinePlacementRecommendation {
	t.Helper()
	for _, rec := range recs {
		if string(rec.MachineID) == id {
			return rec
		}
	}
	t.Fatalf("machine %q missing from %+v", id, recs)
	return assistantwire.MachinePlacementRecommendation{}
}

func dispatchExclusion(t *testing.T, rec assistantwire.MachinePlacementRecommendation, key string) {
	t.Helper()
	for _, exclusion := range rec.Exclusions {
		if exclusion.Key == key {
			return
		}
	}
	t.Fatalf("exclusion %q missing from %+v", key, rec)
}

func assertRecommendationReadOnly(t *testing.T, hub *intTestHub, st *intMemStore) {
	t.Helper()
	if len(hub.starts) != 0 {
		t.Fatalf("recommendation started agents: %d", len(hub.starts))
	}
	st.mu.Lock()
	plans, placements := len(st.plans), len(st.placements)
	st.mu.Unlock()
	if plans != 0 || placements != 0 {
		t.Fatalf("recommendation wrote plans=%d placements=%d", plans, placements)
	}
}

func TestDispatchRecommendationRoutesAlignHubAndTaskConstraints(t *testing.T) {
	svc, hub, _, st := newIntegrationService(t, map[string]any{"enabled": true})

	plain := httptest.NewRecorder()
	svc.ServeHTTP(plain, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/machine-resources", nil))
	if plain.Code != http.StatusOK || strings.Contains(plain.Body.String(), `"auto_machine_id"`) || strings.Contains(plain.Body.String(), `"hub_fallback"`) {
		t.Fatalf("default response changed: status=%d body=%s", plain.Code, plain.Body)
	}

	dispatch := httptest.NewRecorder()
	svc.ServeHTTP(dispatch, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/machine-resources?for_dispatch=1", nil))
	if dispatch.Code != http.StatusOK {
		t.Fatalf("dispatch status=%d body=%s", dispatch.Code, dispatch.Body)
	}
	var dispatchResponse assistantwire.DispatchMachineResourcesResponse
	if err := json.Unmarshal(dispatch.Body.Bytes(), &dispatchResponse); err != nil {
		t.Fatal(err)
	}
	if dispatchResponse.AutoMachineID != "healthy-disk" || dispatchResponse.HubFallback {
		t.Fatalf("dispatch automatic choice = %+v", dispatchResponse)
	}
	dispatchExclusion(t, dispatchRecommendation(t, dispatchResponse.Recommendations, "hub-box"), "hub_excluded")

	body := `{"plan_id":"draft-1","task_index":0,"os":"linux","capabilities":["amd64"],"candidate_machines":["healthy-disk","hub-box"],"launcher":"claude","cwd":"/tmp/repo","check_cwd":true}`
	post := func() assistantwire.PlacementRecommendResponse {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/placement/recommend", strings.NewReader(body))
		req.Header.Set(assistant.RoleHeader, "extension")
		svc.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("recommend status=%d body=%s", rec.Code, rec.Body)
		}
		var response assistantwire.PlacementRecommendResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		return response
	}
	response := post()
	if response.AutoMachineID != "healthy-disk" || response.AutoMachineName != "Healthy Disk" || response.HubFallback || response.PinnedLocal || response.AutoReason == "" {
		t.Fatalf("task-aware response = %+v", response)
	}
	dispatchExclusion(t, dispatchRecommendation(t, response.Recommendations, "hub-box"), "hub_excluded")
	dispatchExclusion(t, dispatchRecommendation(t, response.Recommendations, "offline-box"), "offline")

	hub.mu.Lock()
	calls := hub.statCalls
	hub.mu.Unlock()
	if calls != 1 {
		t.Fatalf("first checked recommendation made %d fs.stat calls, want 1", calls)
	}
	response = post()
	hub.mu.Lock()
	calls = hub.statCalls
	hub.mu.Unlock()
	if calls != 1 || response.AutoMachineID != "healthy-disk" {
		t.Fatalf("second recommendation did not reuse dirStatus cache: calls=%d response=%+v", calls, response)
	}
	assertRecommendationReadOnly(t, hub, st)
}

func TestDispatchRecommendationFallsBackToHubWhenWorkersOffline(t *testing.T) {
	svc, hub, devs, st := newIntegrationService(t, map[string]any{"enabled": true})
	hub.mu.Lock()
	for i := range hub.devices {
		if hub.devices[i].ID != "hub-box" {
			hub.devices[i].Online, hub.devices[i].Reachable = false, false
		}
	}
	hub.mu.Unlock()
	devs.mu.Lock()
	for id, machine := range devs.machines {
		if id != "hub-box" {
			machine.Online = false
		}
	}
	devs.mu.Unlock()

	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/machine-resources?for_dispatch=1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("fallback status=%d body=%s", rec.Code, rec.Body)
	}
	var response assistantwire.DispatchMachineResourcesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.AutoMachineID != "hub-box" || !response.HubFallback {
		t.Fatalf("offline-worker fallback = %+v", response)
	}
	assertRecommendationReadOnly(t, hub, st)
}

// assistant.admission.hub_as_worker, read from the stored setting, lets an idle hub that ranks best be the automatic
// choice of both dispatch routes, as an ordinary pick; the default leaves it excluded with the same workers online.
func TestDispatchRecommendationHubAsWorkerRanksHub(t *testing.T) {
	for _, c := range []struct {
		name    string
		setting map[string]any
		want    string
	}{
		{"default", map[string]any{"enabled": true}, "healthy-disk"},
		{"switch on", map[string]any{"enabled": true, "hub_as_worker": true}, "hub-box"},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc, hub, devs, st := newIntegrationService(t, c.setting)
			devs.mu.Lock()
			devs.samples["hub-box"] = makeSample(0.1, 32, 4, 0, proto.DiskSpace{Mount: "/", Free: 400 * testGiB, Total: 500 * testGiB})
			devs.mu.Unlock()

			rec := httptest.NewRecorder()
			svc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/machine-resources?for_dispatch=1", nil))
			var dispatch assistantwire.DispatchMachineResourcesResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &dispatch); rec.Code != http.StatusOK || err != nil {
				t.Fatalf("dispatch status=%d err=%v body=%s", rec.Code, err, rec.Body)
			}
			if string(dispatch.AutoMachineID) != c.want || dispatch.HubFallback {
				t.Fatalf("dispatch automatic choice = %+v, want %s without hub fallback", dispatch, c.want)
			}

			post := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/placement/recommend", strings.NewReader(`{"plan_id":"draft-1","task_index":0,"os":"linux"}`))
			req.Header.Set(assistant.RoleHeader, "extension")
			svc.ServeHTTP(post, req)
			var response assistantwire.PlacementRecommendResponse
			if err := json.Unmarshal(post.Body.Bytes(), &response); post.Code != http.StatusOK || err != nil {
				t.Fatalf("recommend status=%d err=%v body=%s", post.Code, err, post.Body)
			}
			if string(response.AutoMachineID) != c.want || response.HubFallback {
				t.Fatalf("task-aware automatic choice = %+v, want %s without hub fallback", response, c.want)
			}
			hubRec := dispatchRecommendation(t, response.Recommendations, "hub-box")
			if c.want == "healthy-disk" {
				dispatchExclusion(t, hubRec, "hub_excluded")
			} else if !hubRec.Eligible {
				t.Fatalf("hub-box recommendation = %+v", hubRec)
			}
			assertRecommendationReadOnly(t, hub, st)
		})
	}
}

func TestDispatchRecommendationCwdTimeoutDegradesWithoutWrites(t *testing.T) {
	svc, hub, _, st := newIntegrationService(t, map[string]any{"enabled": true})
	hub.mu.Lock()
	hub.statHook = func(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	hub.mu.Unlock()

	body := `{"candidate_machines":["healthy-disk"],"cwd":"/tmp/slow","check_cwd":true}`
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/placement/recommend", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("timeout recommendation status=%d body=%s", rec.Code, rec.Body)
	}
	var response assistantwire.PlacementRecommendResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.AutoMachineID != "" || response.HubFallback {
		t.Fatalf("timed-out candidate must not select a non-candidate hub: %+v", response)
	}
	dispatchExclusion(t, dispatchRecommendation(t, response.Recommendations, "healthy-disk"), "node_rpc_timeout")
	hub.mu.Lock()
	duration, calls := hub.statDuration, hub.statCalls
	hub.mu.Unlock()
	if calls != 1 || duration < time.Second || duration >= 4*time.Second {
		t.Fatalf("cwd timeout duration=%s calls=%d, want one bounded two-second probe", duration, calls)
	}
	assertRecommendationReadOnly(t, hub, st)
}

func TestDispatchRecommendationRoutesRespectDedicatedCapabilities(t *testing.T) {
	svc, hub, _, st := newIntegrationService(t, map[string]any{
		"enabled": true,
		"machines": map[string]any{
			"healthy-disk": map[string]any{
				"dedicated_capabilities": []string{"GPU", "release-signing"},
			},
		},
	})

	// 1. General machine-resources marks dedicated host ineligible.
	plain := httptest.NewRecorder()
	svc.ServeHTTP(plain, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/machine-resources", nil))
	if plain.Code != http.StatusOK {
		t.Fatalf("plain status=%d body=%s", plain.Code, plain.Body)
	}
	var plainRes assistantwire.MachineResourcesResponse
	if err := json.Unmarshal(plain.Body.Bytes(), &plainRes); err != nil {
		t.Fatal(err)
	}
	dedicatedRec := dispatchRecommendation(t, plainRes.Recommendations, "healthy-disk")
	if dedicatedRec.Eligible {
		t.Fatalf("dedicated host must be ineligible in general machine-resources: %+v", dedicatedRec)
	}
	dispatchExclusion(t, dedicatedRec, "dedicated_machine")

	// 2. for_dispatch=1 excludes dedicated host from auto_machine_id.
	dispatch := httptest.NewRecorder()
	svc.ServeHTTP(dispatch, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/machine-resources?for_dispatch=1", nil))
	if dispatch.Code != http.StatusOK {
		t.Fatalf("dispatch status=%d body=%s", dispatch.Code, dispatch.Body)
	}
	var dispatchRes assistantwire.DispatchMachineResourcesResponse
	if err := json.Unmarshal(dispatch.Body.Bytes(), &dispatchRes); err != nil {
		t.Fatal(err)
	}
	if dispatchRes.AutoMachineID == "healthy-disk" {
		t.Fatalf("for_dispatch must not auto-select dedicated host: %+v", dispatchRes)
	}
	dispatchExclusion(t, dispatchRecommendation(t, dispatchRes.Recommendations, "healthy-disk"), "dedicated_machine")

	// 3. POST /placement/recommend with matching capability unlocks dedicated host.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/placement/recommend", strings.NewReader(`{"capabilities":["gpu"]}`))
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("recommend status=%d body=%s", rec.Code, rec.Body)
	}
	var matchedRes assistantwire.PlacementRecommendResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &matchedRes); err != nil {
		t.Fatal(err)
	}
	if matchedRes.AutoMachineID != "healthy-disk" {
		t.Fatalf("matching capability should recommend healthy-disk, got %+v", matchedRes)
	}

	// 4. POST /placement/recommend with explicit candidate_machines unlocks dedicated host without capabilities.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/assistant/placement/recommend", strings.NewReader(`{"candidate_machines":["healthy-disk"]}`))
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("candidate recommend status=%d body=%s", rec.Code, rec.Body)
	}
	var candRes assistantwire.PlacementRecommendResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &candRes); err != nil {
		t.Fatal(err)
	}
	if candRes.AutoMachineID != "healthy-disk" {
		t.Fatalf("explicit candidate_machines should recommend healthy-disk, got %+v", candRes)
	}
	assertRecommendationReadOnly(t, hub, st)
}
