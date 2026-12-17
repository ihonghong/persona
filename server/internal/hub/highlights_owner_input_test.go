package hub

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgentsHighlightsOwnerInput(t *testing.T) {
	h, ownerToken := newHighlightsHub(t)
	n := newAssistantNode(t, h)
	n.m.mu.Lock()
	n.m.online = true
	n.m.mu.Unlock()
	// The node reports the same two-day-old activity for each idle session. Its send stub leaves the
	// inventory alone so the manager's engagement record is the only signal that can lift a row into Focused.
	updated := time.Now().UTC().Add(-48 * time.Hour)
	editSessions(n.m, func([]proto.Session) []proto.Session {
		var rows []proto.Session
		for _, id := range []string{"legacy", "owner", "extension"} {
			rows = append(rows, proto.Session{SessionID: id, Status: proto.StatusIdle, Cwd: "/work",
				LastText: "Review the schedule", UpdatedAt: updated})
		}
		return rows
	})
	connectAssistant(t, h, &settingsStore{vals: map[string][]byte{}})
	extToken := extTokensOf(t, h).issue("example-extension", "Example", []string{extwire.ScopeAgentsControl})
	mux := h.routes()
	if got := focusedHighlightIDs(focusedHighlights(t, mux, ownerToken)); len(got) != 0 {
		t.Fatalf("Focused before input = %v, want empty", got)
	}

	// Older hubs omit sender. The two sends below exercise explicit person and other values through sendMessage.
	h.asst().userSpoke(t.Context(), assistantwire.UserSpokeParams{
		SessionRef: assistantwire.SessionRef{MachineID: "server", SessionID: "legacy"},
		At:         updated,
	})
	for _, send := range []struct{ session, token string }{{"owner", ownerToken}, {"extension", extToken}} {
		path := "/api/v1/sessions/server/" + send.session + "/messages"
		body := fmt.Sprintf(`{"text":"Check the result","client_msg_id":%q}`, "highlights-"+send.session)
		if code, out := call(t, mux, http.MethodPost, path, send.token, body); code != http.StatusOK {
			t.Fatalf("send to %s: %d %v", send.session, code, out)
		}
	}
	settleAssistant(h)

	items := focusedHighlights(t, mux, ownerToken)
	got := focusedHighlightIDs(items)
	slices.Sort(got) // the order of the two recent owner inputs is immaterial here
	if want := []string{"legacy", "owner"}; !slices.Equal(got, want) {
		t.Fatalf("Focused after input = %v, want %v", got, want)
	}
	for _, item := range items {
		if item.LastOpenedAt.IsZero() {
			t.Errorf("%s is missing the open time recorded with its input", item.SessionID)
		}
	}
}

func TestAgentsHighlightsExternalStart(t *testing.T) {
	h, ownerToken := newHighlightsHub(t)
	now := time.Now().UTC()
	rows := []proto.Session{
		{SessionID: "owner", Cwd: "/work/owner", Status: proto.StatusWorking, UpdatedAt: now.Add(-time.Hour)},
		{SessionID: "external", Cwd: "/work/external", Status: proto.StatusWorking, UpdatedAt: now.Add(-time.Minute)},
	}
	modelsNode(t, h, MachineConfig{ID: "box"}, func(method string, params map[string]any) (any, error) {
		if method == "session.start" {
			for _, row := range rows {
				if row.Cwd == params["cwd"] {
					return map[string]any{"session": row}, nil
				}
			}
			return nil, fmt.Errorf("unexpected start cwd %v", params["cwd"])
		}
		return map[string]any{}, nil
	})
	connectAssistant(t, h, &settingsStore{vals: map[string][]byte{}})
	extToken := extTokensOf(t, h).issue("example-extension", "Example", []string{extwire.ScopeAgentsControl})
	mux := h.routes()
	for i, token := range []string{ownerToken, extToken} {
		row := rows[i]
		body := fmt.Sprintf(`{"machine_id":"box","cwd":%q,"launcher":"claude","tab_name":%q}`, row.Cwd, row.SessionID)
		code, out := call(t, mux, http.MethodPost, "/api/v1/sessions", token, body)
		started, _ := out["session"].(map[string]any)
		if code != http.StatusOK || started["session_id"] != row.SessionID {
			t.Fatalf("start %s: %d %v", row.SessionID, code, out)
		}
	}
	// List the two starts from the node. With equal working scores, the newer external session
	// would sort first if the projection treated both starts as the owner's own work.
	editSessions(h.localMachine("box"), func([]proto.Session) []proto.Session { return slices.Clone(rows) })
	if got, want := focusedHighlightIDs(focusedHighlights(t, mux, ownerToken)), []string{"owner", "external"}; !slices.Equal(got, want) {
		t.Fatalf("Focused after starts = %v, want %v", got, want)
	}
}

func newHighlightsHub(t *testing.T) (*Hub, string) {
	t.Helper()
	h := newTestHub(t)
	h.store = newMeshStore()
	const ownerToken = "jd_highlights_owner"
	issueTestDeviceToken(t, h.store, "dev_highlights_owner", ownerToken)
	return h, ownerToken
}

func focusedHighlights(t *testing.T, mux http.Handler, token string) []assistantwire.HighlightsItem {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/agents/highlights", nil)
	r.RemoteAddr = "127.0.0.1:12345"
	r.Header = http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	r.Header.Set(ManagerHeader, assistantwire.AssistantID)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", r.URL.Path, w.Code, w.Body)
	}
	var out assistantwire.AgentsHighlights
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode Highlights: %v", err)
	}
	if out.Mode != assistantwire.HighlightsModeRules {
		t.Fatalf("Highlights mode = %q, want %q", out.Mode, assistantwire.HighlightsModeRules)
	}
	for _, group := range out.Groups {
		if group.Kind == assistantwire.HighlightsGroupFocused {
			return group.Items
		}
	}
	return nil
}

func focusedHighlightIDs(items []assistantwire.HighlightsItem) []string {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, string(item.SessionID))
	}
	return ids
}
