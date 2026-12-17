package models

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Switching Sorting's operations off and on, against a real database: each that may be switched off goes off, stays
// off when switched off again, comes back with false or null, and shows as such in the catalog; the others refuse;
// several switches stay apart.
func TestTriageOperationSwitchCyclesPostgres(t *testing.T) {
	t.Run("all_five_disableable_children_off_on_off_and_parent_off_child_on", func(t *testing.T) {
		r, launchers, patch := sortingEditRig(t)
		ctx := t.Context()

		// Non-disableable purposes refuse disabled:true with 400.
		for id, rev := range map[string]string{
			"inbox.triage":                        "3",
			"kb":                                  "0",
			assistantwire.PurposeInboxTriageItem:  "0",
			assistantwire.PurposeInboxTriageRoute: "0",
		} {
			requireOverrideStatus(t, patch(id, `{"revision":`+rev+`,"disabled":true}`), http.StatusBadRequest, "")
		}

		// Toggle every disableable operation off -> idempotent off -> on (false) -> off -> on (null).
		disableable := []string{
			assistantwire.PurposeInboxTriageGroup,
			assistantwire.PurposeInboxTriageRecheck,
			assistantwire.PurposeInboxTriagePromise,
			assistantwire.PurposeInboxTriageTitle,
			assistantwire.PurposeAgentNaming,
		}
		for _, op := range disableable {
			requireOverrideStatus(t, patch(op, `{"revision":0,"disabled":true}`), http.StatusOK, "")
			if !r.c.PurposeDisabled(ctx, op) {
				t.Fatalf("%s not disabled after true", op)
			}
			// Usability reports false while switched off.
			if u, err := r.c.purposeModelUsability(ctx, assistantwire.ModelsUsableParams{Purpose: op}); err != nil || u.Usable {
				t.Fatalf("%s usability while off = %+v, %v", op, u, err)
			}
			// Inheritance view reports model_state="disabled" with no status/circuit/limit warnings.
			inhRes := r.request(http.MethodGet, "/api/v1/model-config?view=inheritance", r.h.manager, "full", "en", nil)
			requireOverrideStatus(t, inhRes, http.StatusOK, "")
			var inh struct{ Purposes []ModelPurpose }
			if err := json.Unmarshal(inhRes.Body.Bytes(), &inh); err != nil {
				t.Fatal(err)
			}
			var found *ModelPurpose
			for i := range inh.Purposes {
				if inh.Purposes[i].ID == op {
					found = &inh.Purposes[i]
					break
				}
			}
			if found == nil || !found.Disabled || !found.CanDisable || found.Inheritance == nil ||
				found.Inheritance.ModelState != assistantwire.ModelInheritanceStateDisabled ||
				found.Status != ModelUnverified || found.Circuit != nil || found.Limit != nil || found.APIWarning != "" {
				t.Fatalf("%s inheritance row while off: %+v", op, found)
			}
			// Idempotent disabled:true exercises expected-only PurposeDisabledKey in CompareSettingsRevisions.
			requireOverrideStatus(t, patch(op, `{"revision":1,"disabled":true}`), http.StatusOK, "")
			// Turn back on with false.
			requireOverrideStatus(t, patch(op, `{"revision":2,"disabled":false}`), http.StatusOK, "")
			if r.c.PurposeDisabled(ctx, op) {
				t.Fatalf("%s still disabled after false", op)
			}
			if u, err := r.c.purposeModelUsability(ctx, assistantwire.ModelsUsableParams{Purpose: op}); err != nil || !u.Usable {
				t.Fatalf("%s usability after re-enable = %+v, %v", op, u, err)
			}
			// Turn off again, then turn on with null.
			requireOverrideStatus(t, patch(op, `{"revision":3,"disabled":true}`), http.StatusOK, "")
			requireOverrideStatus(t, patch(op, `{"revision":4,"disabled":null}`), http.StatusOK, "")
			if r.c.PurposeDisabled(ctx, op) {
				t.Fatalf("%s still disabled after null", op)
			}
		}

		// Parent off (inbox.triage on keyless-api) with child overridden to working launcher.triage-prim.
		r.h.triagePlugins = nil
		r.binding("inbox.triage", assistantwire.ModelBinding{Provider: "launcher.keyless-api"})
		r.binding(assistantwire.PurposeInboxTriageItem, assistantwire.ModelBinding{Provider: "launcher.triage-prim", Model: "m-prim"})
		r.binding(assistantwire.PurposeAgentNaming, assistantwire.ModelBinding{Provider: "launcher.triage-prim", Model: "m-prim"})
		if _, err := r.c.PurposeModel("inbox.triage").Complete(ctx, "", "parent", 8); !ai.IsNotConfigured(err) {
			t.Fatalf("expected parent inbox.triage unconfigured, got %v", err)
		}
		for _, op := range []string{assistantwire.PurposeInboxTriageItem, assistantwire.PurposeAgentNaming} {
			u, err := r.c.purposeModelUsability(ctx, assistantwire.ModelsUsableParams{Purpose: op})
			if err != nil || !u.Usable || u.Model != "m-prim" {
				t.Fatalf("child %s with parent off: usability=%+v err=%v", op, u, err)
			}
		}
		_ = launchers
	})

	t.Run("multiple_switches_preserved_in_disabled_set", func(t *testing.T) {
		r, _, patch := sortingEditRig(t)
		ctx := t.Context()
		requireOverrideStatus(t, patch(assistantwire.PurposeInboxTriageGroup, `{"revision":0,"disabled":true}`), http.StatusOK, "")
		requireOverrideStatus(t, patch(assistantwire.PurposeInboxTriageTitle, `{"revision":0,"disabled":true}`), http.StatusOK, "")
		if !r.c.PurposeDisabled(ctx, assistantwire.PurposeInboxTriageGroup) || !r.c.PurposeDisabled(ctx, assistantwire.PurposeInboxTriageTitle) {
			t.Fatal("second switch clobbered first switch in assistant.purposes_disabled")
		}
		requireOverrideStatus(t, patch(assistantwire.PurposeInboxTriageGroup, `{"revision":1,"disabled":false}`), http.StatusOK, "")
		if r.c.PurposeDisabled(ctx, assistantwire.PurposeInboxTriageGroup) || !r.c.PurposeDisabled(ctx, assistantwire.PurposeInboxTriageTitle) {
			t.Fatal("re-enabling group affected sibling title")
		}
	})
}
