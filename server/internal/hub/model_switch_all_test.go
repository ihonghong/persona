package hub

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// Switch all models goes only to the Manager the request names, and only when that Manager answers it: an older
// Manager is 404, so a client hides the entry.
func TestModelSwitchAllRelaysToTheExplicitCapableManager(t *testing.T) {
	h, srv, store := newBusHub(t)
	const target = "m-0a0b0d"
	defaultManager := connectFakeManager(t, h, srv, assistantwire.AssistantID, assistantwire.CapabilityModelOverrideWrites)
	capable := connectFakeManager(t, h, srv, target, assistantwire.CapabilityModelOverrideWrites, assistantwire.CapabilityModelSwitchAll)
	if !capable.hello.ModelSwitchAll {
		t.Fatal("Hub hello did not announce the Switch all route")
	}
	const phone, watch = "synthetic-switch-phone", "synthetic-switch-watch"
	for _, d := range []struct{ token, role, kind string }{{phone, roleFull, "phone"}, {watch, roleAnswer, "watch"}} {
		credential := db.DeviceToken{ID: d.token, Role: d.role, Kind: d.kind, Name: "Fixture"}
		requireNoError(t, store.CreateDeviceToken(t.Context(), credential, hashToken(d.token)))
		t.Cleanup(func() { _, _ = store.RevokeDeviceToken(context.Background(), credential.ID) })
	}
	for _, tc := range []struct {
		name, token, manager, query string
		want                        int
	}{
		{"full", phone, target, "", http.StatusOK},
		{"watch", watch, target, "", http.StatusForbidden},
		{"missing", phone, "", "", http.StatusBadRequest},
		{"query-only", phone, "", "?manager=" + target, http.StatusBadRequest},
		{"mismatch", phone, target, "?manager=" + assistantwire.AssistantID, http.StatusBadRequest},
		{"old-manager", phone, assistantwire.AssistantID, "", http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+assistantwire.ModelSwitchAllPath+tc.query, strings.NewReader(`{}`))
			requireNoError(t, err)
			req.Header = http.Header{"Authorization": {"Bearer " + tc.token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
			if tc.manager != "" {
				req.Header.Set(ManagerHeader, tc.manager)
			}
			resp, err := srv.Client().Do(req)
			requireNoError(t, err)
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			requireNoError(t, err)
			if resp.StatusCode != tc.want {
				t.Fatalf("response = %d %s, want %d", resp.StatusCode, body, tc.want)
			}
		})
	}
	select {
	case got := <-capable.got:
		if got != assistantwire.RouteModelSwitchAll {
			t.Fatalf("relayed %s, want %s", got, assistantwire.RouteModelSwitchAll)
		}
	default:
		t.Fatal("capable Manager did not receive Switch all")
	}
	if len(capable.got) != 0 || len(defaultManager.got) != 0 {
		t.Fatal("a refused Switch all crossed the Hub")
	}
}
