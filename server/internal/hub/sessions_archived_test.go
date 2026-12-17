package hub

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestArchivedExactLookupSearchAndInfoOverlay(t *testing.T) {
	h := newTestHub(t)
	m := newMachine(h, MachineConfig{ID: "box", Name: "Workstation"})
	h.machines, h.byID[m.cfg.ID] = []*Machine{m}, m

	changedAt := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	src := &proto.ArchiveSource{
		Kind:   proto.ArchiveSourceTaskRetired,
		Action: proto.ArchiveActionTaskRetired,
		TodoID: "todo_abc",
	}

	live := proto.Session{
		MachineID: "box",
		SessionID: "live-1",
		Title:     "Quarterly release",
		Cwd:       "/work/app",
		Agent:     "claude",
		Status:    proto.StatusIdle,
		State:     proto.StateIdle,
		UpdatedAt: changedAt.Add(-time.Hour),
	}
	arch := proto.Session{
		MachineID:        "box",
		SessionID:        "legacy.ses_offline_001",
		Title:            "Quarterly release archived",
		Cwd:              "/work/app",
		Agent:            "codex",
		Status:           proto.StatusOffline,
		State:            proto.StateOffline,
		Archived:         true,
		ArchiveChangedAt: &changedAt,
		ReadOnlyReason:   "Runtime disconnected",
		UpdatedAt:        changedAt.Add(-30 * time.Minute),
	}
	arch.SetArchiveSource(src)
	deletedArch := proto.Session{
		MachineID: "box",
		SessionID: "arch-deleted",
		Title:     "Quarterly release deleted",
		Agent:     "codex",
		Status:    proto.StatusOffline,
		State:     proto.StateOffline,
		Archived:  true,
		UpdatedAt: changedAt.Add(-2 * time.Hour),
	}
	deletedArch.SetDeleted(true)

	m.sessions = []proto.Session{live}
	m.setArchived(assistantwire.AssistantID, []proto.Session{arch, deletedArch})

	// 1. Exact lookup without include_archived returns empty for archived session.
	miss := runtimePage(t, h, "summary=0&limit=50&machine_id=box&session_id=legacy.ses_offline_001")
	if miss.Total != 0 || len(miss.Sessions) != 0 {
		t.Fatalf("exact lookup without include_archived returned %+v", miss)
	}

	// 2. Exact lookup with include_archived=1 returns the archived session with archive_source.
	hit := runtimePage(t, h, "summary=0&limit=50&machine_id=box&session_id=legacy.ses_offline_001&include_archived=1")
	if hit.Total != 1 || len(hit.Sessions) != 1 || !hit.Sessions[0].Archived || !hit.Sessions[0].ArchiveSource().Equal(src) {
		t.Fatalf("exact lookup with include_archived=1 = %+v", hit)
	}

	// 3. Deleted archived session stays hidden even with include_archived=1.
	gone := runtimePage(t, h, "summary=0&limit=50&machine_id=box&session_id=arch-deleted&include_archived=1")
	if gone.Total != 0 || len(gone.Sessions) != 0 {
		t.Fatalf("deleted archived session leaked: %+v", gone)
	}

	// 4. Ranked search without include_archived finds only live session; with include_archived=1 finds both.
	qBase := "search=" + url.QueryEscape("Quarterly release") + "&summary=1&roots=1&limit=40"
	activeOnly := searchRuntime(t, h, qBase)
	if activeOnly.Total != 1 || activeOnly.Sessions[0].SessionID != "live-1" {
		t.Fatalf("active-only search = %+v", activeOnly)
	}
	withArch := searchRuntime(t, h, qBase+"&include_archived=1")
	if withArch.Total != 2 || withArch.Sessions[0].SessionID != "live-1" || withArch.Sessions[1].SessionID != "legacy.ses_offline_001" || !withArch.Sessions[1].Archived {
		t.Fatalf("search with include_archived=1 = %+v", withArch)
	}
	onlyArch := searchRuntime(t, h, "search="+url.QueryEscape("is:archived Quarterly")+"&summary=1&roots=1&limit=40&include_archived=1")
	if onlyArch.Total != 1 || onlyArch.Sessions[0].SessionID != "legacy.ses_offline_001" {
		t.Fatalf("is:archived search = %+v", onlyArch)
	}

	// 5. GET /api/v1/sessions/{mid}/{sid}/info falls back to archived snapshot when machine is offline.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/box/legacy.ses_offline_001/info", nil)
	req.SetPathValue("mid", "box")
	req.SetPathValue("sid", "legacy.ses_offline_001")
	w := httptest.NewRecorder()
	h.extensionReadable(h.withMachine(h.sessionInfo))(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("offline archived /info: %d %s", w.Code, w.Body)
	}
	var offlineInfo proto.Session
	if err := json.Unmarshal(w.Body.Bytes(), &offlineInfo); err != nil {
		t.Fatal(err)
	}
	if !offlineInfo.Archived || offlineInfo.Title != arch.Title || offlineInfo.ReadOnlyReason != arch.ReadOnlyReason || !offlineInfo.ArchiveSource().Equal(src) {
		t.Fatalf("offline archived /info = %+v", offlineInfo)
	}

	// 6. Online node /info gets archived + archive_changed_at + archive_source overlaid.
	ctx, cancel := context.WithCancel(context.Background())
	h2nR, h2nW := io.Pipe()
	n2hR, n2hW := io.Pipe()
	hubSide := rpc.New("h", h2nW)
	nodeSide := rpc.New("n", n2hW)
	nodeSide.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "session.info" {
			return map[string]any{"session_id": "legacy.ses_offline_001", "model": "gpt-5", "cwd": "/work/app"}, nil
		}
		return nil, &rpc.Error{Code: "unknown_method", Message: method}
	}
	go func() { _ = hubSide.Serve(ctx, n2hR) }()
	go func() { _ = nodeSide.Serve(ctx, h2nR) }()
	t.Cleanup(func() { cancel(); _ = h2nW.Close(); _ = n2hW.Close() })
	m.peer = hubSide

	wOnline := httptest.NewRecorder()
	h.extensionReadable(h.withMachine(h.sessionInfo))(wOnline, req)
	if wOnline.Code != http.StatusOK {
		t.Fatalf("online archived /info: %d %s", wOnline.Code, wOnline.Body)
	}
	var onlineInfo map[string]any
	if err := json.Unmarshal(wOnline.Body.Bytes(), &onlineInfo); err != nil {
		t.Fatal(err)
	}
	if onlineInfo["archived"] != true || onlineInfo["model"] != "gpt-5" || onlineInfo["archive_source"] == nil || onlineInfo["archive_changed_at"] == nil {
		t.Fatalf("online archived /info missing overlaid fields: %+v", onlineInfo)
	}
}

func TestRelayHTTPForwardsSanitizedClientHeader(t *testing.T) {
	h := newTestHub(t)
	h.cfg.Token = "master-token"
	hubIn, assistantOut := io.Pipe()
	assistantIn, hubOut := io.Pipe()
	hp := rpc.New("hub", hubOut)
	ap := rpc.New("assistant", assistantOut)
	got := make(chan assistantwire.HTTPRequest, 2)
	ap.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		if method != assistantwire.MethodHTTP {
			return nil, &rpc.Error{Code: "unknown_method", Message: method}
		}
		var req assistantwire.HTTPRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, err
		}
		got <- req
		return assistantwire.HTTPResponse{Status: http.StatusOK, Body: []byte(`{"ok":true}`)}, nil
	}
	go func() { _ = hp.Serve(context.Background(), hubIn) }()
	go func() { _ = ap.Serve(context.Background(), assistantIn) }()
	t.Cleanup(func() {
		hp.Close(io.EOF)
		ap.Close(io.EOF)
		_ = hubIn.Close()
		_ = assistantIn.Close()
		_ = hubOut.Close()
		_ = assistantOut.Close()
	})
	helloed := make(chan struct{})
	close(helloed)
	h.bus.current = map[string]*busConn{busAssistant: {peer: hp, helloed: helloed, presence: busPresence{Capabilities: []string{assistantwire.CapabilityAgentSessionArchives}}}}
	routes := h.routes()

	// Valid X-Persona-Client is forwarded cleanly.
	r := httptest.NewRequest(http.MethodPost, "/api/v1/model-profiles/economy/apply", nil)
	r.RemoteAddr = "127.0.0.1:12345"
	r.Header.Set("Authorization", "Bearer master-token")
	r.Header.Set(assistantwire.ClientHeader, "ios-app/3.0+400")
	r.Header.Set("X-Persona-Client-Protocol", "2")
	r.Header.Set("X-Persona-Min-Hub-Protocol", "1")
	w := httptest.NewRecorder()
	routes.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d %s", w.Code, w.Body)
	}
	req := <-got
	if vals := req.Header[assistantwire.ClientHeader]; len(vals) != 1 || vals[0] != "ios-app/3.0+400" {
		t.Fatalf("relayed %s = %v, want [ios-app/3.0+400]", assistantwire.ClientHeader, vals)
	}

	// Malformed X-Persona-Client is stripped before reaching the manager.
	rBad := httptest.NewRequest(http.MethodPost, "/api/v1/model-profiles/economy/apply", nil)
	rBad.RemoteAddr = "127.0.0.1:12345"
	rBad.Header.Set("Authorization", "Bearer master-token")
	rBad.Header.Set(assistantwire.ClientHeader, "not valid / client")
	rBad.Header.Set("X-Persona-Client-Protocol", "2")
	rBad.Header.Set("X-Persona-Min-Hub-Protocol", "1")
	wBad := httptest.NewRecorder()
	routes.ServeHTTP(wBad, rBad)
	if wBad.Code != http.StatusOK {
		t.Fatalf("bad client status = %d %s", wBad.Code, wBad.Body)
	}
	reqBad := <-got
	if vals := reqBad.Header[assistantwire.ClientHeader]; len(vals) != 0 {
		t.Fatalf("malformed %s was not stripped: %v", assistantwire.ClientHeader, vals)
	}
}
