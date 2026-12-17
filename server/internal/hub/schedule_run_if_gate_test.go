package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/routinecheck"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
)

// End-to-end Hub -> Bus -> Assistant HTTP regression for the REST run_if write gate:
//   - Registered full device tokens (App/Web) may create and edit run_if over POST/PUT/PATCH /api/v1/assistant/tasks.
//   - Non-device credentials (hub master token on loopback, unredeemed pairing code, extension token even with openAll,
//     answer-only device) are refused with 403 routine_check_needs_device when adding or substantively modifying run_if,
//     even if they attempt to forge X-Persona-Person: 1.
//   - Non-device callers keep full access to ordinary task edits (including echoing an unchanged run_if) and clearing
//     run_if via null.
func TestScheduleRunIfRESTWriteGateOverHub(t *testing.T) {
	h := newTestHub(t)
	tokStore := newPairStore()
	h.store = tokStore
	h.cfg.Token = "synthetic-master"
	ctx := t.Context()
	if err := tokStore.CreateDeviceToken(ctx, db.DeviceToken{ID: "dev_phone", Name: "Phone", Role: roleFull}, hashToken("synthetic-phone")); err != nil {
		t.Fatal(err)
	}
	if err := tokStore.CreateDeviceToken(ctx, db.DeviceToken{ID: "dev_watch", Name: "Watch", Role: roleAnswer}, hashToken("synthetic-watch")); err != nil {
		t.Fatal(err)
	}
	if err := tokStore.CreatePairToken(ctx, hashToken("jp_synthetic-pair"), time.Now().Add(time.Hour), ""); err != nil {
		t.Fatal(err)
	}
	f := extTokensOf(t, h)
	extTok := f.issue("example-automation", "Example automation", extension.HubScopes)
	f.mu.Lock()
	f.openAll = true
	f.mu.Unlock()

	mgrStore := &settingsStore{vals: map[string][]byte{}}
	connectAssistant(t, h, mgrStore)
	handler := h.routes()

	do := func(method, path, token, body string, forgePerson bool) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:1"
		req.Header = http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
		if forgePerson {
			req.Header.Set(assistantwire.PersonHeader, "1")
			req.Header.Set(assistantwire.RoleHeader, roleFull)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	assertRefused := func(what string, w *httptest.ResponseRecorder) {
		t.Helper()
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if w.Code != http.StatusForbidden || out["code"] != routinecheck.CodeNeedsDevice {
			t.Fatalf("%s: got %d %s, want 403 %q", what, w.Code, w.Body.String(), routinecheck.CodeNeedsDevice)
		}
	}

	// 1. POST with run_if: refused for master token, pairing code, extension token (even with forged PersonHeader)
	//    and answer-only device; allowed for registered full device.
	postWithCheck := `{"title":"Morning","prompt":"Check status","repeat":"daily","time":"09:00","enabled":true,"run_if":{"command":"test -f /tmp/ok"}}`
	assertRefused("master POST with run_if", do(http.MethodPost, "/api/v1/assistant/tasks", "synthetic-master", postWithCheck, true))
	assertRefused("pair code POST with run_if", do(http.MethodPost, "/api/v1/assistant/tasks", "jp_synthetic-pair", postWithCheck, true))
	assertRefused("extension POST with run_if", do(http.MethodPost, "/api/v1/assistant/tasks", extTok, postWithCheck, true))
	if w := do(http.MethodPost, "/api/v1/assistant/tasks", "synthetic-watch", postWithCheck, true); w.Code != http.StatusForbidden {
		t.Fatalf("watch POST with run_if: got %d %s, want 403", w.Code, w.Body.String())
	}

	// Non-device POST without run_if succeeds.
	w := do(http.MethodPost, "/api/v1/assistant/tasks", "synthetic-master",
		`{"title":"Plain","prompt":"No check","repeat":"daily","time":"09:00","enabled":true}`, false)
	if w.Code != http.StatusOK {
		t.Fatalf("master POST without run_if: %d %s", w.Code, w.Body.String())
	}
	var created struct {
		Task struct {
			ID string `json:"id"`
		} `json:"task"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.Task.ID == "" {
		t.Fatalf("decode created task: %v (%s)", err, w.Body.String())
	}
	plainPath := "/api/v1/assistant/tasks/" + created.Task.ID

	// Adding run_if to an existing task via PUT or PATCH is refused for non-device callers.
	addBody := `{"title":"Plain","prompt":"No check","repeat":"daily","time":"09:00","enabled":true,"run_if":{"command":"echo added"}}`
	assertRefused("master PUT add run_if", do(http.MethodPut, plainPath, "synthetic-master", addBody, true))
	assertRefused("pair code PUT add run_if", do(http.MethodPut, plainPath, "jp_synthetic-pair", addBody, true))
	assertRefused("extension PATCH add run_if", do(http.MethodPatch, plainPath, extTok, addBody, true))

	// 2. Registered full device creates a task with run_if.
	w = do(http.MethodPost, "/api/v1/assistant/tasks", "synthetic-phone", postWithCheck, false)
	if w.Code != http.StatusOK {
		t.Fatalf("phone POST with run_if: %d %s", w.Code, w.Body.String())
	}
	var checked struct {
		Task struct {
			ID    string `json:"id"`
			RunIf struct {
				Command string `json:"command"`
				Timeout int    `json:"timeout_s"`
				OnError string `json:"on_error"`
			} `json:"run_if"`
		} `json:"task"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &checked); err != nil || checked.Task.ID == "" || checked.Task.RunIf.Command != "test -f /tmp/ok" {
		t.Fatalf("decode checked task: %v (%s)", err, w.Body.String())
	}
	taskPath := "/api/v1/assistant/tasks/" + checked.Task.ID

	// 3. Substantive run_if edits (command, timeout_s, on_error) via PUT/PATCH are refused for non-device callers.
	for _, mutated := range []string{
		`{"title":"Morning","prompt":"Check status","repeat":"daily","time":"09:00","enabled":true,"run_if":{"command":"echo changed"}}`,
		`{"title":"Morning","prompt":"Check status","repeat":"daily","time":"09:00","enabled":true,"run_if":{"command":"test -f /tmp/ok","timeout_s":15}}`,
		`{"title":"Morning","prompt":"Check status","repeat":"daily","time":"09:00","enabled":true,"run_if":{"command":"test -f /tmp/ok","on_error":"skip"}}`,
	} {
		assertRefused("master PUT modify run_if", do(http.MethodPut, taskPath, "synthetic-master", mutated, true))
		assertRefused("pair code PATCH modify run_if", do(http.MethodPatch, taskPath, "jp_synthetic-pair", mutated, true))
		assertRefused("extension PUT modify run_if", do(http.MethodPut, taskPath, extTok, mutated, true))
	}

	// 4. Ordinary field updates (omitting run_if OR echoing identical/default-normalized run_if) succeed for master token.
	w = do(http.MethodPut, taskPath, "synthetic-master",
		`{"title":"Morning v2","prompt":"Updated prompt","repeat":"cron","cron":"0 9 * * 1-5","enabled":false}`, false)
	if w.Code != http.StatusOK {
		t.Fatalf("master PUT ordinary fields without run_if: %d %s", w.Code, w.Body.String())
	}
	w = do(http.MethodPut, taskPath, "synthetic-master",
		`{"title":"Morning v3","prompt":"Updated prompt","repeat":"cron","cron":"0 10 * * 1-5","enabled":true,"run_if":{"command":"test -f /tmp/ok","timeout_s":30,"on_error":""}}`, false)
	if w.Code != http.StatusOK {
		t.Fatalf("master PUT echoing unchanged run_if: %d %s", w.Code, w.Body.String())
	}

	// 5. Registered full device can modify run_if directly.
	w = do(http.MethodPatch, taskPath, "synthetic-phone",
		`{"title":"Morning v3","prompt":"Updated prompt","repeat":"cron","cron":"0 10 * * 1-5","enabled":true,"run_if":{"command":"test -f /tmp/v2","timeout_s":20,"on_error":"skip"}}`, false)
	if w.Code != http.StatusOK {
		t.Fatalf("phone PATCH modify run_if: %d %s", w.Code, w.Body.String())
	}

	// 6. Clearing run_if (null) is allowed for non-device callers.
	w = do(http.MethodPut, taskPath, "synthetic-master",
		`{"title":"Morning v3","prompt":"Updated prompt","repeat":"cron","cron":"0 10 * * 1-5","enabled":true,"run_if":null}`, false)
	if w.Code != http.StatusOK {
		t.Fatalf("master PUT clear run_if: %d %s", w.Code, w.Body.String())
	}
	var cleared struct {
		Task struct {
			RunIf any `json:"run_if"`
		} `json:"task"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &cleared); err != nil || cleared.Task.RunIf != nil {
		t.Fatalf("cleared run_if still present: %v (%s)", err, w.Body.String())
	}
}
