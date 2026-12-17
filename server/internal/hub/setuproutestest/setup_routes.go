// Package setuproutestest checks optional setup routes through a real Hub fixture owned by the Hub integration tests.
//
//persona:layer testkit
package setuproutestest

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/onboarding"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/prefscope"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Fixture is one real Hub HTTP server and its connected assistant's store and credentials.
type Fixture struct {
	Client    *http.Client
	URL       string
	Store     *platformtest.MemStore
	FullOne   string
	FullTwo   string
	Answer    string
	Master    string
	Extension string
}

type setupHTTPResponse struct {
	status int
	header http.Header
	body   []byte
}

func setupRequest(t *testing.T, client *http.Client, url, method, path, token, body string) setupHTTPResponse {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	// These functional route tests exercise current clients; the dedicated
	// admission tests build their own old-protocol requests.
	req.Header.Set("X-Persona-Client-Protocol", "2")
	req.Header.Set("X-Persona-Min-Hub-Protocol", "1")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return setupHTTPResponse{status: res.StatusCode, header: res.Header.Clone(), body: data}
}

// CheckRoutes exercises the default-off, enabled, resume and authorization contracts through the fixture's real bus.
func CheckRoutes(t *testing.T, fixture Fixture) {
	store := fixture.Store
	call := func(method, path, token, body string) setupHTTPResponse {
		t.Helper()
		return setupRequest(t, fixture.Client, fixture.URL, method, path, token, body)
	}
	full := fixture.FullOne
	presetBody := `{"preset":"daily"}`
	prefBody := `{"preferences":[{"key":"device.theme","policy":"follow-account","account_value":"dark","device_value":"light","default_value":"system"}]}`
	startBody := `{"device_id":"device-full-one","receipt_id":"start-one"}`
	completeBody := `{"device_id":"device-full-one","receipt_id":"complete-computer","step_id":"computer"}`

	t.Run("default off", func(t *testing.T) {
		before := store.Puts()
		for _, route := range []struct{ method, path, body string }{
			{http.MethodGet, "/api/v1/assistant/onboard-presets", ""},
			{http.MethodPost, "/api/v1/assistant/onboard-presets/preview", presetBody},
			{http.MethodPost, "/api/v1/assistant/onboard-presets/apply", presetBody},
		} {
			if got := call(route.method, route.path, full, route.body); got.status != http.StatusServiceUnavailable {
				t.Errorf("%s %s = %d %s, want 503", route.method, route.path, got.status, got.body)
			}
		}
		for _, path := range []string{"/api/v1/assistant/settings/pref-scope/resolve", "/api/v1/assistant/settings/pref-scope/drift"} {
			if got := call(http.MethodPost, path, full, prefBody); got.status != http.StatusNotFound {
				t.Errorf("disabled %s = %d %s, want 404", path, got.status, got.body)
			}
		}
		if got := call(http.MethodGet, "/api/v1/assistant/capability-matrix", full, ""); got.status != http.StatusNotFound {
			t.Fatalf("disabled capability matrix = %d %s", got.status, got.body)
		}
		for _, route := range []struct{ method, path, body string }{
			{http.MethodGet, "/api/v1/assistant/onboarding", ""},
			{http.MethodPost, "/api/v1/assistant/onboarding/start", startBody},
			{http.MethodPost, "/api/v1/assistant/onboarding/complete", completeBody},
			{http.MethodPost, "/api/v1/assistant/onboarding/skip", completeBody},
		} {
			got := call(route.method, route.path, full, route.body)
			var reply assistantwire.OnboardingReply
			if got.status != http.StatusOK || json.Unmarshal(got.body, &reply) != nil || reply.State.Enabled {
				t.Errorf("disabled %s = %d %s", route.path, got.status, got.body)
			}
		}
		if got := store.Puts(); got != before {
			t.Fatalf("disabled routes wrote settings: before=%d after=%d", before, got)
		}
	})

	for _, key := range []string{assistantwire.OnboardPresetsFeatureKey, prefscope.Key, assistantwire.CapabilityMatrixSettingKey, onboarding.FeatureSetting} {
		if err := store.PutSetting(t.Context(), key, true); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("presets", func(t *testing.T) {
		got := call(http.MethodGet, "/api/v1/assistant/onboard-presets", full, "")
		var catalog assistantwire.OnboardPresetCatalog
		if got.status != http.StatusOK || json.Unmarshal(got.body, &catalog) != nil || len(catalog.Presets) != 4 {
			t.Fatalf("catalog = %d %s", got.status, got.body)
		}
		preview := call(http.MethodPost, "/api/v1/assistant/onboard-presets/preview", full, presetBody)
		var before assistantwire.OnboardPresetPreview
		if preview.status != http.StatusOK || json.Unmarshal(preview.body, &before) != nil || len(before.Changes) == 0 {
			t.Fatalf("preview = %d %s", preview.status, preview.body)
		}
		applied := call(http.MethodPost, "/api/v1/assistant/onboard-presets/apply", full, presetBody)
		var apply assistantwire.OnboardPresetApplyResponse
		if applied.status != http.StatusOK || json.Unmarshal(applied.body, &apply) != nil || !apply.Applied {
			t.Fatalf("apply = %d %s", applied.status, applied.body)
		}
		var profile map[string]json.RawMessage
		if found, err := store.Setting(t.Context(), settings.ProfileKey, &profile); err != nil || !found {
			t.Fatalf("profile found=%v err=%v", found, err)
		}
		if string(profile["task_workspace_preference"]) != `"prefer-existing"` || string(profile["auto_supervision_mode"]) != `"outcomes"` {
			t.Fatalf("preset did not update the live profile: %v", profile)
		}
	})

	t.Run("preference scope", func(t *testing.T) {
		resolved := call(http.MethodPost, "/api/v1/assistant/settings/pref-scope/resolve", full, prefBody)
		var resolution assistantwire.PrefScopeResolveResponse
		if resolved.status != http.StatusOK || json.Unmarshal(resolved.body, &resolution) != nil || len(resolution.Items) != 1 ||
			resolution.Items[0].EffectiveValue != "dark" || resolution.Items[0].Source != assistantwire.PrefScopeSourceAccount {
			t.Fatalf("resolve = %d %s", resolved.status, resolved.body)
		}
		drifted := call(http.MethodPost, "/api/v1/assistant/settings/pref-scope/drift", full, prefBody)
		var drift assistantwire.PrefScopeDriftResponse
		if drifted.status != http.StatusOK || json.Unmarshal(drifted.body, &drift) != nil || len(drift.Items) != 1 {
			t.Fatalf("drift = %d %s", drifted.status, drifted.body)
		}
	})

	t.Run("capability matrix", func(t *testing.T) {
		readMatrix := func() assistantwire.CapabilityMatrix {
			t.Helper()
			got := call(http.MethodGet, "/api/v1/assistant/capability-matrix", full, "")
			var matrix assistantwire.CapabilityMatrix
			if got.status != http.StatusOK || json.Unmarshal(got.body, &matrix) != nil || matrix.Version != assistantwire.CapabilityMatrixVersion ||
				len(matrix.Capabilities) != 5 || got.header.Get("Cache-Control") != "no-store" {
				t.Fatalf("matrix = %d %s, headers=%v", got.status, got.body, got.header)
			}
			return matrix
		}
		rowOf := func(matrix assistantwire.CapabilityMatrix, id assistantwire.CapabilityMatrixID) assistantwire.CapabilityMatrixEntry {
			t.Helper()
			for _, entry := range matrix.Capabilities {
				if entry.ID == id {
					return entry
				}
			}
			t.Fatalf("missing capability row %q in %+v", id, matrix.Capabilities)
			return assistantwire.CapabilityMatrixEntry{}
		}

		initial := readMatrix()
		if push := rowOf(initial, assistantwire.CapabilityMatrixPush); push.State != assistantwire.CapabilityMatrixDegraded ||
			push.Code != assistantwire.CapabilityMatrixPushDisabled || push.Next != assistantwire.CapabilityMatrixEnablePush {
			t.Fatalf("fresh hub push row = %+v, want degraded push_disabled/enable_push", push)
		}
		if model := rowOf(initial, assistantwire.CapabilityMatrixModel); model.State != assistantwire.CapabilityMatrixBlocked ||
			model.Code != assistantwire.CapabilityMatrixNoModel {
			t.Fatalf("unconfigured model row = %+v, want blocked no_model", model)
		}

		parentKey := models.ModelRecordKey(models.ModelCategoryID(models.PurposeMain))
		if err := store.PutSetting(t.Context(), parentKey, models.ModelRecord{
			Binding: assistantwire.ModelBinding{Provider: "launcher.codex"},
		}); err != nil {
			t.Fatal(err)
		}
		if model := rowOf(readMatrix(), assistantwire.CapabilityMatrixModel); model.State != assistantwire.CapabilityMatrixOK {
			t.Fatalf("inherited parent assistant model row = %+v, want ok", model)
		}

		type registration struct {
			DeviceID   string `json:"device_id"`
			Name       string `json:"name"`
			Kind       string `json:"kind"`
			APNSToken  string `json:"apns_token,omitempty"`
			Topic      string `json:"topic,omitempty"`
			PushKey    string `json:"push_key,omitempty"`
			RelayURL   string `json:"relay_url,omitempty"`
			RelayGrant string `json:"relay_grant,omitempty"`
			RelayError string `json:"relay_error,omitempty"`
		}
		registrationBody := func(reg registration) string {
			t.Helper()
			raw, err := json.Marshal(reg)
			if err != nil {
				t.Fatal(err)
			}
			return string(raw)
		}
		phone := registration{DeviceID: "phone-setup", Name: "Phone", Kind: "iphone", Topic: "app.example"}
		noRelay := phone
		noRelay.APNSToken = "aa"
		relayFailed := noRelay
		relayFailed.RelayError = "403 topic not served"
		for _, reg := range []struct {
			name string
			body registration
		}{
			{"no_token", phone},
			{"no_relay", noRelay},
			{"relay_failed", relayFailed},
		} {
			if res := call(http.MethodPost, "/api/v1/devices", full, registrationBody(reg.body)); res.status != http.StatusOK {
				t.Fatalf("register %s = %d %s", reg.name, res.status, res.body)
			}
			if push := rowOf(readMatrix(), assistantwire.CapabilityMatrixPush); push.State != assistantwire.CapabilityMatrixDegraded ||
				push.Code != assistantwire.CapabilityMatrixPushDisabled || push.Next != assistantwire.CapabilityMatrixEnablePush {
				t.Fatalf("push row after %s = %+v, want degraded push_disabled/enable_push", reg.name, push)
			}
		}

		relayed := noRelay
		relayed.PushKey, relayed.RelayURL, relayed.RelayGrant = "pk", "https://relay.example/relay", "grant"
		if res := call(http.MethodPost, "/api/v1/devices", full, registrationBody(relayed)); res.status != http.StatusOK {
			t.Fatalf("register relayed = %d %s", res.status, res.body)
		}
		if push := rowOf(readMatrix(), assistantwire.CapabilityMatrixPush); push.State != assistantwire.CapabilityMatrixOK {
			t.Fatalf("push row after valid relay = %+v, want ok", push)
		}
	})

	t.Run("onboarding resumes on another device", func(t *testing.T) {
		started := call(http.MethodPost, "/api/v1/assistant/onboarding/start", full, startBody)
		var start assistantwire.OnboardingReply
		if started.status != http.StatusOK || json.Unmarshal(started.body, &start) != nil || !start.State.Enabled || start.Receipt == nil {
			t.Fatalf("start = %d %s", started.status, started.body)
		}
		completed := call(http.MethodPost, "/api/v1/assistant/onboarding/complete", full, completeBody)
		var complete assistantwire.OnboardingReply
		if completed.status != http.StatusOK || json.Unmarshal(completed.body, &complete) != nil || complete.State.NextStepID != assistantwire.OnboardingStepClaude {
			t.Fatalf("complete = %d %s", completed.status, completed.body)
		}
		repeated := call(http.MethodPost, "/api/v1/assistant/onboarding/complete", full, completeBody)
		var duplicate assistantwire.OnboardingReply
		if repeated.status != http.StatusOK || json.Unmarshal(repeated.body, &duplicate) != nil || !duplicate.Duplicate {
			t.Fatalf("duplicate = %d %s", repeated.status, repeated.body)
		}
		resumed := call(http.MethodGet, "/api/v1/assistant/onboarding", fixture.FullTwo, "")
		var otherDevice assistantwire.OnboardingReply
		if resumed.status != http.StatusOK || json.Unmarshal(resumed.body, &otherDevice) != nil ||
			otherDevice.State.NextStepID != assistantwire.OnboardingStepClaude || otherDevice.State.OwnerID != assistantwire.AssistantID {
			t.Fatalf("second-device resume = %d %s", resumed.status, resumed.body)
		}
		if err := store.PutSetting(t.Context(), onboarding.FeatureSetting, false); err != nil {
			t.Fatal(err)
		}
		disabled := call(http.MethodGet, "/api/v1/assistant/onboarding", full, "")
		if disabled.status != http.StatusOK || !bytes.Contains(disabled.body, []byte(`"enabled":false`)) {
			t.Fatalf("disabled saved progress = %d %s", disabled.status, disabled.body)
		}
		if err := store.PutSetting(t.Context(), onboarding.FeatureSetting, true); err != nil {
			t.Fatal(err)
		}
		restored := call(http.MethodGet, "/api/v1/assistant/onboarding", full, "")
		var kept assistantwire.OnboardingReply
		if restored.status != http.StatusOK || json.Unmarshal(restored.body, &kept) != nil || kept.State.NextStepID != assistantwire.OnboardingStepClaude {
			t.Fatalf("re-enabled resume = %d %s", restored.status, restored.body)
		}
	})

	t.Run("authorization", func(t *testing.T) {
		for _, route := range []struct{ method, path, body string }{
			{http.MethodGet, "/api/v1/assistant/onboard-presets", ""},
			{http.MethodPost, "/api/v1/assistant/onboard-presets/preview", presetBody},
			{http.MethodPost, "/api/v1/assistant/onboard-presets/apply", presetBody},
			{http.MethodPost, "/api/v1/assistant/settings/pref-scope/resolve", prefBody},
			{http.MethodPost, "/api/v1/assistant/settings/pref-scope/drift", prefBody},
			{http.MethodGet, "/api/v1/assistant/capability-matrix", ""},
			{http.MethodGet, "/api/v1/assistant/onboarding", ""},
			{http.MethodPost, "/api/v1/assistant/onboarding/start", startBody},
			{http.MethodPost, "/api/v1/assistant/onboarding/complete", completeBody},
			{http.MethodPost, "/api/v1/assistant/onboarding/skip", completeBody},
		} {
			if got := call(route.method, route.path, fixture.Extension, route.body); got.status != http.StatusForbidden {
				t.Errorf("extension %s %s = %d %s, want 403", route.method, route.path, got.status, got.body)
			}
		}
		for _, path := range []string{"/api/v1/assistant/onboard-presets", "/api/v1/assistant/capability-matrix", "/api/v1/assistant/onboarding"} {
			if got := call(http.MethodGet, path, fixture.Answer, ""); got.status != http.StatusForbidden {
				t.Errorf("answer-only %s = %d %s, want 403", path, got.status, got.body)
			}
		}
		if got := call(http.MethodPost, "/api/v1/assistant/onboard-presets/apply", fixture.Master, presetBody); got.status != http.StatusForbidden {
			t.Errorf("hub token preset apply = %d %s, want a paired device refusal", got.status, got.body)
		}
		if got := call(http.MethodGet, "/api/v1/assistant/onboarding", "", ""); got.status != http.StatusUnauthorized {
			t.Errorf("anonymous onboarding = %d %s, want 401", got.status, got.body)
		}
	})
}
