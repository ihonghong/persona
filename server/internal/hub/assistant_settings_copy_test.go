package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type settingsCopyStore struct {
	*settingsStore
	profileWrites atomic.Int64
}

func (s *settingsCopyStore) PutSetting(ctx context.Context, key string, v any) error {
	err := s.settingsStore.PutSetting(ctx, key, v)
	if err == nil && key == "assistant" {
		s.profileWrites.Add(1)
	}
	return err
}

func connectSettingsCopyManager(t *testing.T, h *Hub, srv *httptest.Server, id, saved string) *settingsCopyStore {
	t.Helper()
	store := &settingsCopyStore{settingsStore: &settingsStore{vals: map[string][]byte{"assistant": []byte(saved)}}}
	b := assistant.NewBusHub(assistant.BusOptions{ID: id, Hub: srv.URL, Token: busToken(t, h, id, id), Deploy: "test"})
	s := assistant.New(assistant.Options{ID: id, Hub: b, Store: func() assistant.Store { return store }})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = b.Serve(ctx, s)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	ready, stopWaiting := context.WithTimeout(ctx, 5*time.Second)
	defer stopWaiting()
	requireNoError(t, b.Wait(ready))
	return store
}

func TestSettingsCopyThroughHub(t *testing.T) {
	h := newTestHub(t)
	h.bus.idents = newMemManagerStore()
	srv := serveTestBusHub(t, h)
	const source, saved, changed, legacyOff = "m-source", "m-saved", "m-changed", "m-legacy-off"
	const offline, older, missing = "m-offline", "m-older", "m-missing"
	sourceStore := connectSettingsCopyManager(t, h, srv, source, `{"settings_v2":false,"main_tasks_quiet":false,"recent_task_chats":true,"notes":"source notes","default_permission_mode":"plan","machine_id":"source-computer","owner_aliases":["Source alias"]}`)
	savedStore := connectSettingsCopyManager(t, h, srv, saved, `{"settings_v2":true,"notes":"target notes","default_permission_mode":"default","machine_id":"target-computer","owner_aliases":["Target alias"]}`)
	changedStore := connectSettingsCopyManager(t, h, srv, changed, `{"settings_v2":true}`)
	legacyStore := connectSettingsCopyManager(t, h, srv, legacyOff, `{"settings_v2":false}`)
	busToken(t, h, offline, offline)
	connectGuardManager(t, h, srv.URL, older, func(string, json.RawMessage) (any, error) { return struct{}{}, nil })
	const copyPath = "/api/v1/assistant/settings/copy"
	const previewPath = copyPath + "/preview"
	request := func(method, path, manager string, body any, status int) []byte {
		t.Helper()
		raw, err := json.Marshal(body)
		requireNoError(t, err)
		r, err := http.NewRequestWithContext(t.Context(), method, srv.URL+path, bytes.NewReader(raw))
		requireNoError(t, err)
		r.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
		if manager != "" {
			r.Header.Set(assistantwire.ManagerHeader, manager)
		}
		resp, err := srv.Client().Do(r)
		requireNoError(t, err)
		defer resp.Body.Close()
		out, err := io.ReadAll(resp.Body)
		requireNoError(t, err)
		if resp.StatusCode != status {
			t.Fatalf("%s %s on %s returned %d %s, want %d", method, path, manager, resp.StatusCode, out, status)
		}
		return out
	}
	var in assistantwire.SettingsCopyRequest
	for _, target := range []assistantwire.ManagerID{offline, changed, legacyOff, older, saved, missing} {
		in.Targets = append(in.Targets, assistantwire.SettingsCopySelection{Manager: target})
	}
	request(http.MethodPost, previewPath, older, in, http.StatusNotFound)
	raw := request(http.MethodPatch, "/api/v1/assistant", source, json.RawMessage(`{"settings_v2":true}`), http.StatusOK)
	if bytes.Contains(raw, []byte(`"settings_v2"`)) || sourceStore.profileWrites.Load() > 1 {
		t.Fatalf("retired settings_v2 ack emitted or wrote %d times: %s", sourceStore.profileWrites.Load(), raw)
	}
	request(http.MethodPost, previewPath+"?manager="+saved, source, in, http.StatusBadRequest)

	var preview assistantwire.SettingsCopyResult
	requireNoError(t, json.Unmarshal(request(http.MethodPost, previewPath+"?manager="+source, "", in, http.StatusOK), &preview))
	wantValues := []assistantwire.SettingsCopyValue{
		{Key: assistantwire.CopyIdleAutoCompact, Value: true},
		{Key: assistantwire.CopyMainBackgroundFolded, Value: true},
		{Key: assistantwire.CopyMainTasksQuiet, Value: false},
		{Key: assistantwire.CopyRecentTaskChats, Value: true},
		{Key: assistantwire.CopySupervisedTasksQuietUnread, Value: false},
	}
	if preview.Source != source || preview.SourceRevision == "" || !slices.Equal(preview.SourceValues, wantValues) {
		t.Fatalf("preview source = %+v", preview)
	}
	wantChanged := []assistantwire.SettingsCopyKey{assistantwire.CopyMainTasksQuiet, assistantwire.CopyRecentTaskChats}
	checkTargets := func(out assistantwire.SettingsCopyResult, want []assistantwire.SettingsCopyStatus) {
		t.Helper()
		if len(out.Targets) != len(want) {
			t.Fatalf("target results = %+v", out.Targets)
		}
		for i, res := range out.Targets {
			if res.Manager != in.Targets[i].Manager || res.Status != want[i] {
				t.Fatalf("target %d = %+v, want %s %s", i, res, in.Targets[i].Manager, want[i])
			}
			if res.Status == assistantwire.SettingsCopyOK && (!slices.Equal(res.ChangedKeys, wantChanged) || res.Revision == "") {
				t.Fatalf("ok outcome = %+v, want revision and %v", res, wantChanged)
			}
		}
	}
	checkTargets(preview, []assistantwire.SettingsCopyStatus{
		assistantwire.SettingsCopyOffline, assistantwire.SettingsCopyOK, assistantwire.SettingsCopyOK,
		assistantwire.SettingsCopyUnknown, assistantwire.SettingsCopyOK, assistantwire.SettingsCopyUnknown,
	})
	if writesAfterPreview := savedStore.profileWrites.Load(); writesAfterPreview != 0 {
		t.Fatalf("preview wrote %d times", writesAfterPreview)
	}

	in.SourceRevision = preview.SourceRevision
	for _, item := range preview.SourceValues {
		in.Keys = append(in.Keys, item.Key)
	}
	for i, result := range preview.Targets {
		in.Targets[i].Revision = result.Revision
	}
	request(http.MethodPut, "/api/v1/assistant", changed, json.RawMessage(`{"main_tasks_quiet":true}`), http.StatusOK)
	legacyRaw := request(http.MethodPut, "/api/v1/assistant", legacyOff, json.RawMessage(`{"settings_v2":false}`), http.StatusOK)
	if bytes.Contains(legacyRaw, []byte(`"settings_v2"`)) || legacyStore.profileWrites.Load() > 1 {
		t.Fatalf("retired opt-out emitted or wrote %d: %s", legacyStore.profileWrites.Load(), legacyRaw)
	}
	legacyWritesBeforeCopy := legacyStore.profileWrites.Load()
	request(http.MethodPut, "/api/v1/assistant", source, json.RawMessage(`{"main_tasks_quiet":true}`), http.StatusOK)
	request(http.MethodPost, copyPath, source, in, http.StatusConflict)
	request(http.MethodPut, "/api/v1/assistant", source, json.RawMessage(`{"main_tasks_quiet":false}`), http.StatusOK)
	var copied assistantwire.SettingsCopyResult
	requireNoError(t, json.Unmarshal(request(http.MethodPost, copyPath, source, in, http.StatusOK), &copied))
	checkTargets(copied, []assistantwire.SettingsCopyStatus{
		assistantwire.SettingsCopyOffline, assistantwire.SettingsCopyConflict, assistantwire.SettingsCopyOK,
		assistantwire.SettingsCopyUnknown, assistantwire.SettingsCopyOK, assistantwire.SettingsCopyUnknown,
	})
	var persisted struct {
		SettingsV2            bool     `json:"settings_v2"`
		MainTasksQuiet        *bool    `json:"main_tasks_quiet"`
		IdleAutoCompact       *bool    `json:"idle_auto_compact"`
		RecentTaskChats       *bool    `json:"recent_task_chats"`
		Notes                 string   `json:"notes"`
		DefaultPermissionMode string   `json:"default_permission_mode"`
		MachineID             string   `json:"machine_id"`
		OwnerAliases          []string `json:"owner_aliases"`
	}
	_, err := savedStore.Setting(t.Context(), "assistant", &persisted)
	requireNoError(t, err)
	if !persisted.SettingsV2 || persisted.MainTasksQuiet == nil || *persisted.MainTasksQuiet || persisted.IdleAutoCompact != nil ||
		persisted.RecentTaskChats == nil || !*persisted.RecentTaskChats || persisted.Notes != "target notes" ||
		persisted.DefaultPermissionMode != "default" || persisted.MachineID != "target-computer" || !slices.Equal(persisted.OwnerAliases, []string{"Target alias"}) {
		t.Fatalf("saved target = %+v", persisted)
	}
	var legacy map[string]json.RawMessage
	_, err = legacyStore.Setting(t.Context(), "assistant", &legacy)
	requireNoError(t, err)
	if string(legacy["settings_v2"]) != "false" || string(legacy["recent_task_chats"]) != "true" {
		t.Fatalf("copy onto a legacy opt-out: %+v", legacy)
	}
	for _, tc := range []struct {
		name string
		got  int64
		want int64
	}{{"saved", savedStore.profileWrites.Load(), 1}, {"changed", changedStore.profileWrites.Load(), 1}, {"legacy", legacyStore.profileWrites.Load(), legacyWritesBeforeCopy + 1}} {
		if tc.got != tc.want {
			t.Fatalf("%s target got %d writes, want %d", tc.name, tc.got, tc.want)
		}
	}
}

func TestSettingsCopyRelayRequiresOwnerAdmission(t *testing.T) {
	h := newTestHub(t)
	for _, role := range []string{roleReadOnly, roleAnswer, roleExtension} {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/settings/copy", strings.NewReader(`{}`))
		r.Header.Set(assistantwire.SettingsCopyProofHeader, "unissued")
		r = r.WithContext(context.WithValue(r.Context(), principalKey{}, principal{Role: role}))
		w := httptest.NewRecorder()
		h.forwardSettingsCopy(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("role %q got %d %s", role, w.Code, w.Body)
		}
	}

	req := assistantwire.SettingsCopyRelay{Proof: "preview-proof", Target: "m-target",
		Edit: assistantwire.SettingsCopyEdit{Values: []assistantwire.SettingsCopyValue{{Key: assistantwire.CopyMainTasksQuiet}}}}
	key := settingsCopyAdmissionKey{req.Proof, req.Target}
	h.bus.settingsCopyAdmissions.Store(key, &settingsCopyAdmission{ctx: t.Context(), source: "m-source", keys: []assistantwire.SettingsCopyKey{assistantwire.CopyMainTasksQuiet}})
	assertStatus := func(from string, p assistantwire.SettingsCopyRelay, want assistantwire.SettingsCopyStatus) {
		t.Helper()
		if got := h.forwardSettingsCopyTarget(t.Context(), from, p); got.Status != want {
			t.Fatalf("relay outcome = %s, want %s", got.Status, want)
		}
	}
	assertStatus("m-other", req, assistantwire.SettingsCopyDenied)
	apply := req
	apply.Edit.Apply = true
	assertStatus("m-source", apply, assistantwire.SettingsCopyDenied)
	assertStatus("m-source", req, assistantwire.SettingsCopyUnknown) // Authorized, but the target has no identity.
	assertStatus("m-source", req, assistantwire.SettingsCopyDenied)  // A callback can consume the admission only once.
}
