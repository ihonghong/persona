package models

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// sortingEditRig is newOverrideRig with Sorting on launcher.triage-prim and two more connections, triage-spare and
// keyless-api (no key), and patch, a PATCH of a purpose's record as the app sends it.
func sortingEditRig(t *testing.T) (r *overrideRig, launchers []StoredLauncher, patch func(id, body string) *httptest.ResponseRecorder) {
	t.Helper()
	freshDatabases(t)
	r = newOverrideRig(t)
	sealed := func(k string) string {
		s, err := r.c.SealKey(k)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	launchers = []StoredLauncher{
		{KeySealed: sealed("k-prim"), ManagedLauncher: proto.ManagedLauncher{Name: "triage-prim", Kind: "api", API: "messages",
			BaseURL: "https://models.example.invalid", Model: "m-prim"}},
		{KeySealed: sealed("k-spare"), ManagedLauncher: proto.ManagedLauncher{Name: "triage-spare", Kind: "api", API: "messages",
			BaseURL: "https://models.example.invalid", Model: "m-spare"}},
		{ManagedLauncher: proto.ManagedLauncher{Name: "keyless-api", Kind: "api", API: "messages",
			BaseURL: "https://models.example.invalid", Model: "m-keyless"}},
	}
	r.put(LaunchersManagedKey, launchers)
	r.binding("inbox.triage", assistantwire.ModelBinding{Provider: "launcher.triage-prim", Model: "m-prim"})
	return r, launchers, func(id, body string) *httptest.ResponseRecorder {
		return r.request(http.MethodPatch, "/api/v1/model-config/purposes/"+id, r.h.manager, "full", "en", json.RawMessage(body))
	}
}

// The owner gave an operation a connection of its own and removed that connection later: switching the operation off
// or on only saves the switch, so the stale connection does not stand in the way.
func TestTriageOperationSwitchWithRemovedConnectionPostgres(t *testing.T) {
	r, launchers, patch := sortingEditRig(t)
	ctx := t.Context()
	op := assistantwire.PurposeInboxTriagePromise
	requireOverrideStatus(t, patch(op, `{"revision":0,"provider":"launcher.triage-spare"}`), http.StatusOK, "")
	r.put(LaunchersManagedKey, []StoredLauncher{launchers[0], launchers[2]})
	defer r.put(LaunchersManagedKey, launchers)
	requireOverrideStatus(t, patch(op, `{"revision":1,"disabled":true}`), http.StatusOK, "")
	if row := r.row(op); !r.c.PurposeDisabled(ctx, op) || row.record.Revision != 2 || row.record.Binding.Provider != "launcher.triage-spare" {
		t.Fatalf("switched off: %v, record %+v", r.c.PurposeDisabled(ctx, op), row.record)
	}
	requireOverrideStatus(t, patch(op, `{"revision":2,"disabled":false}`), http.StatusOK, "")
	if r.c.PurposeDisabled(ctx, op) {
		t.Fatal("not switched back on")
	}
	if w := patch(op, `{"revision":3,"model":"m-other"}`); w.Code == http.StatusOK {
		t.Fatalf("an edit of the binding on a removed connection was saved unchecked: %s", w.Body)
	}
}

// The record and the switch are one write: when the switch cannot be saved, the record keeps its revision.
func TestTriageOperationSwitchWriteIsOneWritePostgres(t *testing.T) {
	r, _, patch := sortingEditRig(t)
	ctx := t.Context()
	op := assistantwire.PurposeInboxTriageTitle
	r.binding(op, assistantwire.ModelBinding{})
	before := r.row(op)
	conn, err := pgx.Connect(ctx, r.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, `
		CREATE FUNCTION switch_test_fail() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.key = 'assistant.purposes_disabled' THEN
				RAISE EXCEPTION 'fixture failure on the switch';
			END IF;
			RETURN NEW;
		END
		$$;
		CREATE TRIGGER switch_test_fail BEFORE INSERT OR UPDATE ON settings
		FOR EACH ROW EXECUTE FUNCTION switch_test_fail();
	`); err != nil {
		t.Fatal(err)
	}
	requireOverrideStatus(t, patch(op, `{"revision":3,"disabled":true}`), http.StatusInternalServerError, "")
	r.unchanged(op, before)
	if r.c.PurposeDisabled(ctx, op) {
		t.Fatal("switched off by a failed write")
	}
	if _, err := conn.Exec(ctx, `DROP TRIGGER switch_test_fail ON settings`); err != nil {
		t.Fatal(err)
	}
	requireOverrideStatus(t, patch(op, `{"revision":3,"disabled":true}`), http.StatusOK, "")
	if !r.c.PurposeDisabled(ctx, op) {
		t.Fatal("not switched off once the database took the write")
	}
}

// The operations that can't be switched off are what plugins that need screening run on: as for Sorting, a model of
// their own that can't work is refused, by an edit and by a reset alike. One that can be switched off has a way
// without a model and is not held back.
func TestScreeningOperationsGuardedPostgres(t *testing.T) {
	r, _, patch := sortingEditRig(t)
	r.h.triagePlugins = []string{"Mail"}
	defer func() { r.h.triagePlugins = nil }()
	for id, revision := range map[string]string{"inbox.triage": "3", assistantwire.PurposeInboxTriageItem: "0", assistantwire.PurposeInboxTriageRoute: "0"} {
		w := patch(id, `{"revision":`+revision+`,"provider":"launcher.keyless-api"}`)
		requireOverrideStatus(t, w, http.StatusUnprocessableEntity, "triage_model_in_use")
	}
	requireOverrideStatus(t, patch(assistantwire.PurposeInboxTriageGroup, `{"revision":0,"provider":"launcher.keyless-api"}`), http.StatusOK, "")

	r.h.triagePlugins = nil
	r.binding("inbox.triage", assistantwire.ModelBinding{Provider: "launcher.keyless-api"})
	r.binding(assistantwire.PurposeInboxTriageItem, assistantwire.ModelBinding{Provider: "launcher.triage-prim"})
	before := r.row(assistantwire.PurposeInboxTriageItem)
	r.h.triagePlugins = []string{"Mail"}
	requireOverrideStatus(t, r.reset(r.catalog().OverridesRevision, assistantwire.ModelOverrideScopeKindPurpose,
		assistantwire.PurposeInboxTriageItem, false), http.StatusUnprocessableEntity, "triage_model_in_use")
	r.unchanged(assistantwire.PurposeInboxTriageItem, before)
}

// Undoing a reset is guarded the same way: restoring single-item sorting or routing onto a connection that can't be
// called while plugins need screening answers 422 triage_model_in_use with the plugins, and nothing changes.
func TestScreeningOperationsRestoreGuardedPostgres(t *testing.T) {
	for _, op := range []string{assistantwire.PurposeInboxTriageItem, assistantwire.PurposeInboxTriageRoute} {
		r, launchers, _ := sortingEditRig(t)
		r.binding(op, assistantwire.ModelBinding{Provider: "launcher.triage-spare"})
		reset := r.resetResult(r.reset(r.catalog().OverridesRevision, assistantwire.ModelOverrideScopeKindPurpose, op, false))
		if reset.UndoReceipt == "" {
			t.Fatalf("%s: no undo receipt: %+v", op, reset)
		}
		keyless := launchers[1]
		keyless.KeySealed = ""
		r.put(LaunchersManagedKey, []StoredLauncher{launchers[0], keyless, launchers[2]})
		r.h.triagePlugins = []string{"Mail"}
		before := r.row(op)
		w := r.restore(reset.UndoReceipt)
		requireOverrideStatus(t, w, http.StatusUnprocessableEntity, "triage_model_in_use")
		if !strings.Contains(w.Body.String(), `"plugins":["Mail"]`) {
			t.Fatalf("%s: no plugins in %s", op, w.Body)
		}
		r.unchanged(op, before)
	}
}
