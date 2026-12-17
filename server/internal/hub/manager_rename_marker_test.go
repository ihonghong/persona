package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
)

// TestBuiltinAssistantRenameMarkerKeepsOwnerChoice is the finding-5 regression: an owner who explicitly renames
// the built-in assistant to the same literal as the seeded default ("助手") must keep that name in every UI language;
// without the marker the untouched seed is projected to the request language.
func TestBuiltinAssistantRenameMarkerKeepsOwnerChoice(t *testing.T) {
	h := newTestHub(t)
	store := newMemManagerStore()
	h.bus.idents = store
	t.Cleanup(func() {
		for _, c := range h.stopBus() {
			_ = c.ws.CloseNow()
		}
	})
	ctx := context.Background()
	if err := store.SaveBusIdentity(ctx, db.BusIdentity{
		ID: assistantwire.AssistantID, Role: bus.RoleManager, Name: defaultBuiltinMgrName,
	}, "token-hash"); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h.routes())
	t.Cleanup(srv.Close)

	getBuiltinName := func(lang string) string {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/managers", nil)
		req.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Accept-Language": {lang}}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /api/v1/managers (%s): %d %s", lang, resp.StatusCode, body)
		}
		var out struct {
			Managers []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"managers"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatal(err)
		}
		for _, m := range out.Managers {
			if m.ID == assistantwire.AssistantID {
				return m.Name
			}
		}
		t.Fatal("built-in manager absent from roster")
		return ""
	}

	// The untouched seed is localized for an English request.
	if got := getBuiltinName("en"); got != "Assistant" {
		t.Fatalf("before explicit rename, en name = %q, want Assistant", got)
	}

	// The owner explicitly saves the seed literal as the built-in's name.
	patchBody, _ := json.Marshal(map[string]string{"name": defaultBuiltinMgrName})
	req, _ := http.NewRequest(http.MethodPatch, srv.URL+"/api/v1/managers/"+assistantwire.AssistantID, bytes.NewReader(patchBody))
	req.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH rename = %d, want 200", resp.StatusCode)
	}

	// The explicit choice now wins in every language instead of being re-localized.
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		if got := getBuiltinName(lang); got != defaultBuiltinMgrName {
			t.Fatalf("after explicit rename to seed literal, %s name = %q, want %q", lang, got, defaultBuiltinMgrName)
		}
	}

	// The rename marker is persisted for future roster reads.
	var custom bool
	found, err := store.Setting(ctx, managerBuiltinNameCustomKey, &custom)
	if err != nil || !found || !custom {
		t.Fatalf("rename marker not persisted: found=%v custom=%v err=%v", found, custom, err)
	}
}

// TestSignInIdentityHonorsRenameMarker covers the sign-in page and mesh branding surface (round-2 finding 5):
// before the marker, the seed literal is treated as an unrenamed default and suppressed (brand fallback); after an
// explicit rename marker, the owner's chosen name — even the seed literal itself — reaches customDefaultManagerName
// and meshSignInIdentity.
func TestSignInIdentityHonorsRenameMarker(t *testing.T) {
	h := newTestHub(t)
	store := newMemManagerStore()
	h.bus.idents = store
	ctx := context.Background()
	if err := store.SaveBusIdentity(ctx, db.BusIdentity{
		ID: assistantwire.AssistantID, Role: bus.RoleManager, Name: defaultBuiltinMgrName,
	}, "token-hash"); err != nil {
		t.Fatal(err)
	}

	// Untouched seed: the sign-in custom name is suppressed and mesh branding stays default (nil record).
	if got := h.customDefaultManagerName(ctx); got != "" {
		t.Fatalf("without marker customDefaultManagerName = %q, want empty", got)
	}
	if mesh := h.meshSignInIdentity(ctx); mesh != nil {
		t.Fatalf("without marker mesh identity = %+v, want nil default branding", mesh)
	}

	// The owner explicitly saved the seed literal as the built-in name (the PATCH handler writes this marker).
	if err := store.PutSetting(ctx, managerBuiltinNameCustomKey, true); err != nil {
		t.Fatal(err)
	}
	if got := h.customDefaultManagerName(ctx); got != defaultBuiltinMgrName {
		t.Fatalf("with marker customDefaultManagerName = %q, want the owner-chosen seed literal", got)
	}
	mesh := h.meshSignInIdentity(ctx)
	if mesh == nil || mesh.AssistantName != defaultBuiltinMgrName {
		t.Fatalf("with marker mesh identity = %+v, want the owner-chosen name", mesh)
	}
}

// A manager's hello names the assistant only when the owner gave it a name: "" for the untouched seed and for the
// default brand, so a default hub's hello is what it was; the owner's name for the default manager; another manager's
// own name for it.
func TestManagerHelloCarriesTheAssistantsName(t *testing.T) {
	h := newTestHub(t)
	store := newMemManagerStore()
	h.bus.idents = store
	ctx := context.Background()
	for _, b := range []db.BusIdentity{
		{ID: assistantwire.AssistantID, Role: bus.RoleManager, Name: defaultBuiltinMgrName},
		{ID: "work", Role: bus.RoleManager, Name: "Work desk"},
	} {
		if err := store.SaveBusIdentity(ctx, b, "token-hash-"+b.ID); err != nil {
			t.Fatal(err)
		}
	}
	hello := h.managerHelloFor(ctx, assistantwire.AssistantID)
	if raw, _ := json.Marshal(hello); hello.AssistantName != "" || bytes.Contains(raw, []byte("assistant_name")) {
		t.Fatalf("an unnamed assistant's hello names it: %s", raw)
	}
	if got := h.managerHelloFor(ctx, "work").AssistantName; got != "Work desk" {
		t.Fatalf("another manager's hello names it %q, want its own name", got)
	}
	long := strings.Repeat("N", 80)
	for name, want := range map[string]string{"Nova": "Nova", defaultBrandName: "", " Nova\n<b>Bot</b> ": "Nova b Bot /b", long: long[:64]} {
		if _, err := store.RenameBusIdentity(ctx, assistantwire.AssistantID, name); err != nil {
			t.Fatal(err)
		}
		if err := store.PutSetting(ctx, managerBuiltinNameCustomKey, true); err != nil {
			t.Fatal(err)
		}
		if got := h.managerHelloFor(ctx, assistantwire.AssistantID).AssistantName; got != want {
			t.Fatalf("renamed %q: the hello names the assistant %q, want %q", name, got, want)
		}
	}
}
