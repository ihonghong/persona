package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

type settleIntegrationHub struct {
	*resumeFakeHub
	mu          sync.Mutex
	itemsBySess map[string][]proto.Item
	errMachines map[string]error
	judgeReply  string
	judgeStatus int
	judgeCalls  atomic.Int32
	listCalls   atomic.Int64
	itemReads   atomic.Int64
	judgeBodies []string
	connected   map[string]time.Time
}

func newSettleIntegrationHub(t *testing.T, judgeReply string) *settleIntegrationHub {
	t.Helper()
	h := &settleIntegrationHub{
		resumeFakeHub: newResumeFakeHub(),
		itemsBySess:   map[string][]proto.Item{},
		errMachines:   map[string]error{},
		judgeReply:    judgeReply,
		connected: map[string]time.Time{
			"server": time.Now().Add(-time.Hour),
			"box":    time.Now().Add(-time.Hour),
			"box2":   time.Now().Add(-time.Hour),
		},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		isJudge := strings.Contains(string(body), "verdict")
		if isJudge {
			h.judgeCalls.Add(1)
		}
		h.mu.Lock()
		if isJudge {
			h.judgeBodies = append(h.judgeBodies, string(body))
		}
		reply, status := h.judgeReply, h.judgeStatus
		h.mu.Unlock()
		if isJudge && status >= 400 {
			http.Error(w, `{"error":{"message":"transient judge outage"}}`, status)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"content":     []any{map[string]any{"type": "text", "text": reply}},
			"stop_reason": "end_turn",
		})
	}))
	t.Cleanup(srv.Close)
	keyPath := filepath.Join(t.TempDir(), "judge.key")
	if err := os.WriteFile(keyPath, []byte("test-key-"+t.Name()), 0o600); err != nil {
		t.Fatal(err)
	}
	h.hello.Models.AI = ai.Config{BaseURL: srv.URL, APIKeyFile: keyPath, Model: "fake"}
	return h
}

func (h *settleIntegrationHub) setItems(sid string, items ...proto.Item) {
	h.mu.Lock()
	h.itemsBySess[sid] = append([]proto.Item(nil), items...)
	h.mu.Unlock()
}

func (h *settleIntegrationHub) setMachineErr(machine string, err error) {
	h.mu.Lock()
	if err == nil {
		delete(h.errMachines, machine)
	} else {
		h.errMachines[machine] = err
	}
	h.mu.Unlock()
}

func (h *settleIntegrationHub) setConnectedAt(machine string, at time.Time) {
	h.mu.Lock()
	h.connected[machine] = at
	h.mu.Unlock()
}

func (h *settleIntegrationHub) setJudgeStatus(code int) {
	h.mu.Lock()
	h.judgeStatus = code
	h.mu.Unlock()
}

func (h *settleIntegrationHub) Devices(ctx context.Context) ([]assistant.Device, error) {
	h.mu.Lock()
	errBox2 := h.errMachines["box2"]
	h.mu.Unlock()
	return []assistant.Device{
		{ID: "server", Name: "Server", Online: true, Reachable: true},
		{ID: "box", Name: "Box", Online: true, Reachable: true},
		{ID: "box2", Name: "Box2", Online: errBox2 == nil, Reachable: errBox2 == nil},
	}, nil
}

func (h *settleIntegrationHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistantwire.DeviceSessionsList {
		h.listCalls.Add(1)
	}
	h.mu.Lock()
	merr := h.errMachines[p.Device]
	h.mu.Unlock()
	if merr != nil {
		return nil, merr
	}
	if p.Method == assistantwire.DeviceSessionItems {
		h.itemReads.Add(1)
		var args struct {
			SessionID string `json:"session_id"`
		}
		raw, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(raw, &args)
		h.mu.Lock()
		items := append([]proto.Item(nil), h.itemsBySess[args.SessionID]...)
		h.mu.Unlock()
		return json.Marshal(map[string]any{"items": items})
	}
	if p.Method == "session.info" {
		var args struct {
			SessionID string `json:"session_id"`
		}
		raw, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(raw, &args)
		h.resumeFakeHub.mu.Lock()
		for _, s := range h.resumeFakeHub.sessions[p.Device] {
			if s.SessionID == args.SessionID {
				h.resumeFakeHub.mu.Unlock()
				return json.Marshal(map[string]any{"session": s})
			}
		}
		h.resumeFakeHub.mu.Unlock()
		return nil, errors.New("session not found")
	}
	if p.Method == assistantwire.DeviceSessionGet {
		var args struct {
			SessionID string `json:"session_id"`
		}
		raw, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(raw, &args)
		h.resumeFakeHub.mu.Lock()
		for _, s := range h.resumeFakeHub.sessions[p.Device] {
			if s.SessionID == args.SessionID {
				h.resumeFakeHub.mu.Unlock()
				return json.Marshal(map[string]any{"session": s, "ok": true})
			}
		}
		h.resumeFakeHub.mu.Unlock()
		return json.Marshal(map[string]any{"ok": false})
	}
	if p.Method == assistantwire.DeviceSessionSendOnce || p.Method == assistantwire.DeviceAssistantSend {
		var m map[string]any
		b, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(b, &m)
		h.resumeFakeHub.mu.Lock()
		h.resumeFakeHub.sends = append(h.resumeFakeHub.sends, m)
		h.resumeFakeHub.mu.Unlock()
		return json.RawMessage(`{}`), nil
	}
	return h.resumeFakeHub.DeviceCall(ctx, p)
}

type settleIntegrationDevices struct {
	*devices.Devices
	hub *settleIntegrationHub
}

func (d *settleIntegrationDevices) Has(id string) bool {
	return id == "server" || id == "box" || id == "box2"
}
func (d *settleIntegrationDevices) Canonical(id string) string { return id }
func (d *settleIntegrationDevices) Summary(id string) (devices.Summary, bool) {
	if !d.Has(id) {
		return devices.Summary{}, false
	}
	d.hub.mu.Lock()
	err := d.hub.errMachines[id]
	d.hub.mu.Unlock()
	return devices.Summary{ID: id, Name: id, Online: err == nil, Reachable: err == nil}, true
}
func (d *settleIntegrationDevices) List() []devices.Summary {
	var out []devices.Summary
	for _, id := range []string{"server", "box", "box2"} {
		s, _ := d.Summary(id)
		out = append(out, s)
	}
	return out
}
func (d *settleIntegrationDevices) ConnectedNodeIDs() []string {
	return []string{"server", "box", "box2"}
}
func (d *settleIntegrationDevices) ConnectedAt(id string) time.Time {
	d.hub.mu.Lock()
	defer d.hub.mu.Unlock()
	return d.hub.connected[id]
}
func (d *settleIntegrationDevices) Shown(id string) (devices.Shown, bool) {
	return devices.Shown{Listed: d.Has(id)}, d.Has(id)
}
func (d *settleIntegrationDevices) Sessions(id string) ([]proto.Session, bool) {
	d.hub.listCalls.Add(1)
	if !d.Has(id) {
		return nil, false
	}
	d.hub.mu.Lock()
	err := d.hub.errMachines[id]
	d.hub.mu.Unlock()
	if err != nil {
		return nil, false
	}
	d.hub.resumeFakeHub.mu.Lock()
	defer d.hub.resumeFakeHub.mu.Unlock()
	return append([]proto.Session(nil), d.hub.resumeFakeHub.sessions[id]...), true
}
func (d *settleIntegrationDevices) Session(id, sid string) (proto.Session, bool) {
	list, ok := d.Sessions(id)
	if !ok {
		return proto.Session{}, false
	}
	for _, c := range list {
		if c.SessionID == sid {
			return c, true
		}
	}
	return proto.Session{}, false
}
func (d *settleIntegrationDevices) PhysicalAliases(id string) []string { return nil }
func (d *settleIntegrationDevices) Call(ctx context.Context, id, method string, params any) (json.RawMessage, error) {
	raw, _ := json.Marshal(params)
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: id, Method: method, Params: raw})
}

func openIsolatedManagerDBWithURL(t *testing.T) (*db.DB, string) {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	own, done, err := dbtest.Own(ctx, base)
	if err != nil {
		t.Fatalf("dbtest.Own: %v", err)
	}
	t.Cleanup(done)
	database, err := db.Open(ctx, own, db.ManagerSet)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(database.Close)
	return database, own
}

func openIsolatedManagerDB(t *testing.T) *db.DB {
	database, _ := openIsolatedManagerDBWithURL(t)
	return database
}

func closedCodexItems(now time.Time, turnID, answer string) []proto.Item {
	return []proto.Item{
		{ID: "u-" + turnID, Role: "user", Kind: proto.KindText, Text: "Finish the task", TS: now.Add(-2 * time.Second)},
		{ID: "a-" + turnID, Role: "assistant", Kind: proto.KindText, Text: answer, TS: now.Add(-time.Second)},
		{ID: "end-" + turnID, Kind: "turn_duration", TS: now, TurnDuration: &proto.TurnDuration{TurnID: turnID}},
	}
}

func openCodexItems(now time.Time, answer string) []proto.Item {
	return []proto.Item{
		{ID: "u-open", Role: "user", Kind: proto.KindText, Text: "Finish the task", TS: now.Add(-2 * time.Second)},
		{ID: "a-open", Role: "assistant", Kind: proto.KindText, Text: answer, TS: now.Add(-time.Second)},
	}
}

func safeTestLogf(t *testing.T) func(string, ...any) {
	t.Helper()
	var done atomic.Bool
	t.Cleanup(func() { done.Store(true) })
	return func(format string, args ...any) {
		if !done.Load() {
			t.Logf(format, args...)
		}
	}
}

func setupRealStoreSupervisedTask(t *testing.T, withFleet bool) (*assistant.Service, *settleIntegrationHub, *db.DB, string, string) {
	t.Helper()
	database := openIsolatedManagerDB(t)
	ctx := t.Context()
	if err := database.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":    "server",
		"main":          "main0001",
		"done_delay_ms": 1,
	}); err != nil {
		t.Fatal(err)
	}
	hub := newSettleIntegrationHub(t, `{"verdict":"done","reason":"all criteria verified"}`)
	hub.setSessions("server", proto.Session{
		SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
	})
	parentID := "01a27900-parent"
	now := time.Now().UTC()
	hub.setSessions("box", proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Codex parent", Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app",
		Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: now, Rev: 10,
	})
	hub.setItems(parentID, closedCodexItems(now, "turn-1", "Round 1 completed and tests pass.")...)

	opts := assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return database },
		Logf:  safeTestLogf(t),
	}
	if withFleet {
		opts.Devices = &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub}
	}
	s := assistant.New(opts)
	t.Cleanup(s.Close)
	if _, err := runToolOn(t, s, "server", "main0001", "agent_send", map[string]any{
		"machine": "box", "session_id": parentID, "text": "Fix the bug",
		"task": map[string]any{"title": "Fix bug", "done_when": []string{"tests pass"}},
	}); err != nil {
		t.Fatalf("agent_send adopt: %v", err)
	}
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
	}
	var list struct {
		Todos []staleTodoDetail `json:"todos"`
	}
	if err := json.Unmarshal(body, &list); err != nil || len(list.Todos) != 1 {
		t.Fatalf("expected 1 todo, got %d (%s)", len(list.Todos), body)
	}
	return s, hub, database, list.Todos[0].ID, parentID
}

func TestStuckAndAllStoppedSupervisionMessagesNameSettleHolder(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	database, dsn := openIsolatedManagerDBWithURL(t)
	ctx := t.Context()
	if err := database.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":    "server",
		"main":          "main0001",
		"done_delay_ms": 1,
	}); err != nil {
		t.Fatal(err)
	}
	hub := newSettleIntegrationHub(t, `{"verdict":"done","reason":"done"}`)
	hub.setSessions("server", proto.Session{
		SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
	})
	parentID := "01a27900-vis-parent"
	childID := "01a27901-vis-child"
	old := time.Now().UTC().Add(-2 * time.Hour)
	hub.setSessions("box", proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Codex parent", Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app",
		Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: old, Rev: 10,
	})
	hub.setItems(parentID, closedCodexItems(old, "turn-vis", "Parent finished.")...)
	hub.setItems(childID, openCodexItems(old, "Child left open.")...)

	s1 := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return database }, Logf: safeTestLogf(t)})
	t.Cleanup(s1.Close)
	if _, err := runToolOn(t, s1, "server", "main0001", "agent_send", map[string]any{
		"machine": "box", "session_id": parentID, "text": "Fix the bug",
		"task": map[string]any{"title": "Fix visibility bug", "done_when": []string{"tests pass"}},
	}); err != nil {
		t.Fatalf("agent_send adopt: %v", err)
	}
	code, body := resumeHTTPJSON(t, s1, http.MethodGet, "/api/v1/todos", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
	}
	var list struct {
		Todos []staleTodoDetail `json:"todos"`
	}
	if err := json.Unmarshal(body, &list); err != nil || len(list.Todos) != 1 {
		t.Fatalf("expected 1 todo, got %d", len(list.Todos))
	}
	todoID := list.Todos[0].ID
	if _, _, err := database.AutoLinkUnlinkedTodoAgent(ctx, todoID, "box", childID, "Half-done child", "/code/app", "codex", "", "spawned", "box/"+parentID, old.Add(time.Second), nil); err != nil {
		t.Fatalf("link child: %v", err)
	}
	// Backdate task timestamps in Postgres so the fresh service's startup sweep sees >1h stopped.
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`UPDATE todos SET created_at = $1, updated_at = $1 WHERE id = $2`,
		`UPDATE todo_agents SET linked_at = $1 WHERE todo_id = $2`,
		`UPDATE todo_supervision SET updated_at = $1, followed_up_at = NULL WHERE todo_id = $2`,
	} {
		if _, err := conn.Exec(ctx, q, old, todoID); err != nil {
			_ = conn.Close(ctx)
			t.Fatalf("backdate %s: %v", q, err)
		}
	}
	_ = conn.Close(ctx)

	hub.setSessions("box",
		proto.Session{SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Codex parent", Status: proto.StatusDone, State: proto.StateIdle, Cwd: "/code/app",
			LastText: "Parent finished.", UpdatedAt: old, StateSince: old, Rev: 11},
		proto.Session{SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_history",
			Title: "Half-done child", Status: proto.StatusOffline, State: proto.StateOffline, Cwd: "/code/app",
			IsSubagent: true, ParentSessionID: parentID,
			Capabilities: &proto.SessionCapabilities{Read: true}, ReadOnlyReason: "Agent stopped",
			UpdatedAt: old, StateSince: old, Rev: 4},
	)
	hub.resumeFakeHub.mu.Lock()
	hub.resumeFakeHub.sends = nil
	hub.resumeFakeHub.mu.Unlock()

	s2 := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return database }, Logf: safeTestLogf(t)})
	t.Cleanup(s2.Close)
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s2.Run(runCtx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	var relayText, stuckText string
	waitSettleUntil(t, "stuck supervision relay and ledger name settle holder", 5*time.Second, func() bool {
		var relayDoc, stuckDoc json.RawMessage
		_, _ = database.Setting(ctx, "assistant.relay", &relayDoc)
		_, _ = database.Setting(ctx, "assistant.stuck_watch", &stuckDoc)
		relayText, stuckText = string(relayDoc), string(stuckDoc)
		return strings.Contains(relayText, "signal=stuck") &&
			strings.Contains(relayText, "settle held by: box / Half-done child (offline (codex_history))") &&
			strings.Contains(stuckText, "settle held by: box / Half-done child (offline (codex_history))")
	})
	if !strings.Contains(relayText, "signal=stuck") ||
		!strings.Contains(relayText, "settle held by: box / Half-done child (offline (codex_history))") {
		t.Fatalf("stuck supervision relay did not name settle holder:\nrelay=%s\nstuck=%s", relayText, stuckText)
	}
	// An unproven open-turn codex_history child must not emit all_stopped (which would suppress orphan/stalled signals).
	if strings.Contains(relayText, "signal=all_stopped") {
		t.Fatalf("unproven open-turn codex_history child must not emit all_stopped:\nrelay=%s", relayText)
	}
	if !strings.Contains(stuckText, "settle held by: box / Half-done child (offline (codex_history))") {
		t.Fatalf("stuck ledger did not record settle holder: %s", stuckText)
	}
}

func linkSpawnedChild(t *testing.T, s *assistant.Service, todoID, machine, childID, title, parentRef string) {
	t.Helper()
	ctx := t.Context()
	s.SessionsChanged(ctx, assistant.DeviceSessions{
		MachineID: machine,
		Connected: time.Now().UTC(),
		Sessions: []proto.Session{{
			SessionID: childID, MachineID: machine, Agent: "codex", Title: title,
			Cwd: "/code/app", Status: proto.StatusWorking, State: proto.StateWorking,
			SpawnFrom: todoID + "@" + parentRef, UpdatedAt: time.Now().UTC(),
		}},
	})
	waitSettleUntil(t, "spawned child linked on todo", 3*time.Second, func() bool {
		got := readStaleTodo(t, s, todoID)
		for _, a := range got.Agents {
			if a.MachineID == machine && a.SessionID == childID && a.ReleasedAt == nil {
				return true
			}
		}
		return false
	})
}

func waitSettleUntil(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	if cond() {
		return
	}
	deadline := time.Now().Add(timeout)
	tk := time.NewTicker(15 * time.Millisecond)
	defer tk.Stop()
	for range tk.C {
		if cond() {
			return
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func runSupervisionSweeps(t *testing.T, s *assistant.Service, hub *settleIntegrationHub, minSweeps int64) {
	t.Helper()
	runCtx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	before := hub.listCalls.Load()
	go func() {
		defer close(done)
		s.Run(runCtx)
	}()
	waitSettleUntil(t, "supervision sweeps completed", 5*time.Second, func() bool {
		return hub.listCalls.Load()-before >= minSweeps
	})
	cancel()
	<-done
}

func TestStoppedHistorySpawnedChildDoesNotBlockSettleAndAccept(t *testing.T) {
	s, hub, _, todoID, parentID := setupRealStoreSupervisedTask(t, true)
	ctx := t.Context()
	childID := "01a27901-child"
	now := time.Now().UTC()

	// Link a Codex-native spawned sub-agent AFTER the parent (so supersededAgents does NOT drop it).
	linkSpawnedChild(t, s, todoID, "box", childID, "Codex subagent", "box/"+parentID)

	childRow := proto.Session{
		SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_history",
		Title: "Codex subagent", Cwd: "/code/app", IsSubagent: true, ParentSessionID: parentID,
		Status: proto.StatusOffline, State: proto.StateOffline,
		Capabilities: &proto.SessionCapabilities{Read: true}, ReadOnlyReason: "Agent stopped",
		UpdatedAt: now.Add(2 * time.Second), Rev: 5,
	}
	hub.setItems(childID, closedCodexItems(now, "child-turn-1", "Subagent finished checks.")...)

	// Round 1 completes -> enters pending_review.
	hub.setSessions("box",
		proto.Session{SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Codex parent", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app", UpdatedAt: now, Rev: 11},
		childRow,
	)
	s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
	// Simulate prior review/rework state so round 2 sets supervision.resumed_at.
	hub.setSessions("box",
		proto.Session{SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Codex parent", Status: proto.StatusDone, State: proto.StateUnread, Cwd: "/code/app",
			LastText: "Round 1 completed.", UpdatedAt: now.Add(3 * time.Second), Rev: 12},
		childRow,
	)
	s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
	waitSettleUntil(t, "round 1 pending_review", 5*time.Second, func() bool {
		got := readStaleTodo(t, s, todoID)
		return got.Supervision != nil && got.Supervision.State == "pending_review" && got.Supervision.ResumedAt == nil
	})

	// Round 2 starts -> sets resumed_at in Postgres.
	t2 := time.Now().UTC()
	hub.setSessions("box",
		proto.Session{SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Codex parent", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app", UpdatedAt: t2, Rev: 13},
		childRow,
	)
	s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
	if cur := readStaleTodo(t, s, todoID); cur.Supervision == nil || cur.Supervision.ResumedAt == nil {
		t.Fatalf("expected resumed_at set for round 2, got %+v", cur.Supervision)
	}

	// Parent reports done and finishes round 2 while spawned child remains stopped codex_history.
	if _, err := runAgentToolOn(t, s, "box", parentID, "report_to_supervisor", map[string]any{
		"kind": "done", "text": "Round 2 finished", "evidence": []string{"tests pass"},
	}); err != nil {
		t.Fatalf("report_to_supervisor(done): %v", err)
	}
	hub.setItems(parentID, closedCodexItems(t2.Add(time.Second), "turn-2", "Round 2 completed and tests pass.")...)
	hub.setSessions("box",
		proto.Session{SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Codex parent", Status: proto.StatusDone, State: proto.StateUnread, Cwd: "/code/app",
			LastText: "Round 2 completed and tests pass.", UpdatedAt: t2.Add(time.Second), Rev: 14},
		childRow,
	)
	s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})

	waitSettleUntil(t, "round 2 judged and resumed_at cleared", 5*time.Second, func() bool {
		got := readStaleTodo(t, s, todoID)
		return got.Supervision != nil && got.Supervision.State == "pending_review" && got.Supervision.ResumedAt == nil
	})

	// Acceptance must now succeed and close the to-do in Postgres.
	if res, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
		"todo_id": todoID, "verdict": "accepted", "note": "Verified round 2", "checks": acceptChecks(),
	}); err != nil {
		t.Fatalf("task_review(accepted) failed: %v (%s)", err, res)
	}
	if cur := readStaleTodo(t, s, todoID); cur.DoneAt == nil || cur.Supervision.State != "accepted" {
		t.Fatalf("expected accepted closed todo, got done_at=%v sup=%+v", cur.DoneAt, cur.Supervision)
	}
}

func TestWorkingAndUnreachableChildStillDeferSettleAndRefusalNamesHolder(t *testing.T) {
	t.Run("child really working defers settle", func(t *testing.T) {
		s, hub, _, todoID, parentID := setupRealStoreSupervisedTask(t, false)
		ctx := t.Context()
		childID := "01a27901-working"

		// Establish prior review so a resumed round sets resumed_at.
		runDoneCheck(t, s, todoID)
		waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
		})
		callsBefore := hub.judgeCalls.Load()

		linkSpawnedChild(t, s, todoID, "box", childID, "Active child", "box/"+parentID)
		s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})

		t2 := time.Now().UTC()
		hub.setItems(parentID, closedCodexItems(t2, "turn-2", "Parent done, waiting on child.")...)
		hub.setSessions("box",
			proto.Session{SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
				Title: "Codex parent", Status: proto.StatusDone, State: proto.StateIdle, Cwd: "/code/app", UpdatedAt: t2, Rev: 20},
			proto.Session{SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
				Title: "Active child", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app", UpdatedAt: t2, Rev: 3},
		)
		listsBefore := hub.listCalls.Load()
		s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
		waitSettleUntil(t, "deferred settle inspected sessions", 3*time.Second, func() bool {
			return hub.listCalls.Load() > listsBefore
		})

		if got := hub.judgeCalls.Load(); got != callsBefore {
			t.Fatalf("judge ran while child was working: calls=%d want %d", got, callsBefore)
		}
		if cur := readStaleTodo(t, s, todoID); cur.Supervision.ResumedAt == nil {
			t.Fatal("resumed_at cleared while child was still working")
		}
		if _, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
			"todo_id": todoID, "verdict": "accepted", "note": "LGTM", "checks": acceptChecks(),
		}); err == nil || !strings.Contains(err.Error(), "new round of work") {
			t.Fatalf("expected standard stale accept refusal while child works, got %v", err)
		}
	})

	t.Run("child machine unreachable defers settle and refusal names machine", func(t *testing.T) {
		s, hub, _, todoID, parentID := setupRealStoreSupervisedTask(t, false)
		ctx := t.Context()
		childID := "01a27901-remote"

		runDoneCheck(t, s, todoID)
		waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
		})
		callsBefore := hub.judgeCalls.Load()

		linkSpawnedChild(t, s, todoID, "box2", childID, "Remote child", "box/"+parentID)
		s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
		hub.setMachineErr("box2", errors.New("node box2 offline"))

		t2 := time.Now().UTC()
		hub.setItems(parentID, closedCodexItems(t2, "turn-2", "Parent done.")...)
		hub.setSessions("box", proto.Session{
			SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Codex parent", Status: proto.StatusDone, State: proto.StateIdle, Cwd: "/code/app", UpdatedAt: t2, Rev: 21,
		})
		listsBefore := hub.listCalls.Load()
		s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
		waitSettleUntil(t, "deferred settle inspected sessions", 3*time.Second, func() bool {
			return hub.listCalls.Load() > listsBefore
		})

		if got := hub.judgeCalls.Load(); got != callsBefore {
			t.Fatalf("judge ran while child machine was unreachable: calls=%d want %d", got, callsBefore)
		}
		_, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
			"todo_id": todoID, "verdict": "accepted", "note": "LGTM", "checks": acceptChecks(),
		})
		if err == nil || !strings.Contains(err.Error(), "box2") || !strings.Contains(err.Error(), "machine unreachable") {
			t.Fatalf("expected accept refusal naming unreachable machine box2, got: %v", err)
		}
	})

	t.Run("stopped history child with open turn defers settle and refusal names holder", func(t *testing.T) {
		s, hub, _, todoID, parentID := setupRealStoreSupervisedTask(t, false)
		ctx := t.Context()
		childID := "01a27901-open-turn"

		runDoneCheck(t, s, todoID)
		waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
		})
		callsBefore := hub.judgeCalls.Load()

		linkSpawnedChild(t, s, todoID, "box", childID, "Half-done child", "box/"+parentID)
		s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})

		t2 := time.Now().UTC()
		hub.setItems(parentID, closedCodexItems(t2, "turn-2", "Parent done.")...)
		hub.setItems(childID, openCodexItems(t2, "Still working on step 2")...)
		hub.setSessions("box",
			proto.Session{SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
				Title: "Codex parent", Status: proto.StatusDone, State: proto.StateIdle, Cwd: "/code/app", UpdatedAt: t2, Rev: 22},
			proto.Session{SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_history",
				Title: "Half-done child", Status: proto.StatusOffline, State: proto.StateOffline, Cwd: "/code/app",
				Capabilities: &proto.SessionCapabilities{Read: true}, ReadOnlyReason: "Agent stopped", UpdatedAt: t2, Rev: 4},
		)
		listsBefore := hub.listCalls.Load()
		s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
		waitSettleUntil(t, "deferred settle inspected sessions", 3*time.Second, func() bool {
			return hub.listCalls.Load() > listsBefore
		})

		if got := hub.judgeCalls.Load(); got != callsBefore {
			t.Fatalf("judge ran while stopped child had an open turn: calls=%d want %d", got, callsBefore)
		}
		_, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
			"todo_id": todoID, "verdict": "accepted", "note": "LGTM", "checks": acceptChecks(),
		})
		if err == nil || !strings.Contains(err.Error(), "all agents have stopped") || !strings.Contains(err.Error(), "Half-done child") {
			t.Fatalf("expected accept refusal naming stopped child holding settle, got: %v", err)
		}
	})
}

func TestRecoveryTickJudgesUnjudgedResumedRoundExactlyOnce(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	s, hub, _, todoID, parentID := setupRealStoreSupervisedTask(t, false)
	ctx := t.Context()
	childID := "01a27901-recover"

	// Complete round 1, then start round 2 so supervision.resumed_at is persisted in Postgres,
	// without firing TurnEnded (simulating a missed or previously deferred settle).
	runDoneCheck(t, s, todoID)
	waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
	})
	linkSpawnedChild(t, s, todoID, "box", childID, "Stopped child", "box/"+parentID)
	s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
	callsBefore := hub.judgeCalls.Load()

	t2 := time.Now().UTC()
	hub.setItems(parentID, closedCodexItems(t2, "turn-recover", "Round 2 verified.")...)
	hub.setItems(childID, closedCodexItems(t2, "child-recover", "Child finished.")...)
	hub.setSessions("box",
		proto.Session{SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Codex parent", Status: proto.StatusDone, State: proto.StateIdle, Cwd: "/code/app",
			LastText: "Round 2 verified.", UpdatedAt: t2, Rev: 30},
		proto.Session{SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_history",
			Title: "Stopped child", Status: proto.StatusOffline, State: proto.StateOffline, Cwd: "/code/app",
			IsSubagent: true, ParentSessionID: parentID,
			Capabilities: &proto.SessionCapabilities{Read: true}, ReadOnlyReason: "Agent stopped",
			UpdatedAt: t2.Add(time.Second), Rev: 6},
	)

	// Start the real supervision loop: its startup sweep recovers the stuck resumed_at round.
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(runCtx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	waitSettleUntil(t, "recovery sweep clears resumed_at and enters pending_review", 5*time.Second, func() bool {
		got := readStaleTodo(t, s, todoID)
		return got.Supervision != nil && got.Supervision.State == "pending_review" && got.Supervision.ResumedAt == nil
	})
	cancel()
	<-done
	runSupervisionSweeps(t, s, hub, 2)
	if delta := hub.judgeCalls.Load() - callsBefore; delta != 1 {
		t.Fatalf("recovery judged %d times for one round, want exactly 1", delta)
	}
	if res, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
		"todo_id": todoID, "verdict": "accepted", "note": "Accepted after recovery", "checks": acceptChecks(),
	}); err != nil {
		t.Fatalf("task_review(accepted) after recovery failed: %v (%s)", err, res)
	}
}

func TestRecoveryTickSkipsRunningRounds(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	now := time.Now().UTC()
	for _, tc := range []struct {
		name string
		edit func(*proto.Session)
	}{
		{"working", func(c *proto.Session) { c.Status, c.State = proto.StatusWorking, proto.StateWorking }},
		{"background work", func(c *proto.Session) {
			c.Status, c.State, c.BackgroundWorking = proto.StatusDone, proto.StateWorking, true
			c.Background = []proto.BackgroundTask{{ID: "bg-1", Kind: proto.BackgroundTaskKindShell, StartedAt: now}}
		}},
		{"pending interaction", func(c *proto.Session) {
			c.Status, c.State, c.PendingInteractions = proto.StatusDone, proto.StateNeedsYou, 1
		}},
		{"compaction running", func(c *proto.Session) {
			c.Status, c.State = proto.StatusDone, proto.StateIdle
			c.Compaction = &proto.Compaction{State: proto.CompactionRunning, StartedAt: now}
		}},
		{"transient wait", func(c *proto.Session) {
			c.Status, c.State = proto.StatusDone, proto.StateIdle
			c.Work = &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitTransient, WakeAt: now.Add(time.Hour)}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub, _, todoID, parentID := setupRealStoreSupervisedTask(t, false)
			ctx := t.Context()

			runDoneCheck(t, s, todoID)
			waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
			})
			s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
			callsBefore := hub.judgeCalls.Load()

			row := proto.Session{
				SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
				Title: "Codex parent", Status: proto.StatusDone, State: proto.StateIdle,
				Cwd: "/code/app", UpdatedAt: time.Now().UTC(), Rev: 50,
			}
			tc.edit(&row)
			hub.setSessions("box", row)

			runSupervisionSweeps(t, s, hub, 4)

			if got := hub.judgeCalls.Load(); got != callsBefore {
				t.Fatalf("%s: recovery falsely judged running round (calls=%d, want %d)", tc.name, got, callsBefore)
			}
			if cur := readStaleTodo(t, s, todoID); cur.Supervision == nil || cur.Supervision.ResumedAt == nil {
				t.Fatalf("%s: recovery falsely cleared resumed_at", tc.name)
			}
		})
	}
}

func TestCodexDoneWhileOfflineThenReconnectReachesSettle(t *testing.T) {
	for _, tc := range []struct {
		name           string
		reconnectedRow func(parentID string, now time.Time) proto.Session
		closed         bool
		wantJudged     bool
	}{
		{
			name: "codex app-server done while offline then reconnect",
			reconnectedRow: func(parentID string, now time.Time) proto.Session {
				return proto.Session{
					SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
					Title: "Codex parent", Status: proto.StatusDone, State: proto.StateUnread,
					Cwd: "/code/app", LastText: "Completed while laptop slept.", UpdatedAt: now, Rev: 41,
				}
			},
			closed:     true,
			wantJudged: true,
		},
		{
			name: "codex exited to codex_history while offline then reconnect",
			reconnectedRow: func(parentID string, now time.Time) proto.Session {
				return proto.Session{
					SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_history",
					Title: "Codex parent", Status: proto.StatusOffline, State: proto.StateOffline,
					Cwd: "/code/app", LastText: "Completed and exited while offline.",
					Capabilities:   &proto.SessionCapabilities{Read: true, Terminal: true},
					ReadOnlyReason: "Agent stopped", UpdatedAt: now, Rev: 42,
				}
			},
			closed:     true,
			wantJudged: true,
		},
		{
			name: "codex reconnect with still-open turn does not falsely settle",
			reconnectedRow: func(parentID string, now time.Time) proto.Session {
				return proto.Session{
					SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
					Title: "Codex parent", Status: proto.StatusDone, State: proto.StateUnread,
					Cwd: "/code/app", LastText: "Partial progress", UpdatedAt: now, Rev: 43,
				}
			},
			closed:     false,
			wantJudged: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub, _, todoID, parentID := setupRealStoreSupervisedTask(t, true)

			// Complete round 1 so round 2 marks resumed_at.
			runDoneCheck(t, s, todoID)
			waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
			})
			callsBefore := hub.judgeCalls.Load()

			// Publish working session on connection 1 (before sleep).
			conn1 := time.Now().Add(-10 * time.Minute)
			hub.setConnectedAt("box", conn1)
			working := proto.Session{
				SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
				Title: "Codex parent", Status: proto.StatusWorking, State: proto.StateWorking,
				Cwd: "/code/app", UpdatedAt: conn1, Rev: 40,
			}
			hub.setSessions("box", working)
			rawWorking, _ := json.Marshal(map[string]any{"sessions": []proto.Session{working}})
			s.NodeEvent("box", "sessions.changed", rawWorking)
			waitSettleUntil(t, "round 2 resumed_at set by working session event", 3*time.Second, func() bool {
				got := readStaleTodo(t, s, todoID)
				return got.Supervision != nil && got.Supervision.ResumedAt != nil
			})

			// Node reconnects on connection 2 after sleeping; turn already finished (or is still open).
			conn2 := time.Now().UTC()
			if tc.closed {
				hub.setItems(parentID, closedCodexItems(conn2, "offline-turn-2", "Completed while offline.")...)
			} else {
				hub.setItems(parentID, openCodexItems(conn2, "Partial progress")...)
			}
			hub.setConnectedAt("box", conn2)
			repub := tc.reconnectedRow(parentID, conn2)
			hub.setSessions("box", repub)
			rawRepub, _ := json.Marshal(map[string]any{"sessions": []proto.Session{repub}})
			s.NodeEvent("box", "sessions.changed", rawRepub)

			if tc.wantJudged {
				waitSettleUntil(t, "reconnected codex session settled and judged", 5*time.Second, func() bool {
					got := readStaleTodo(t, s, todoID)
					return got.Supervision != nil && got.Supervision.State == "pending_review" && got.Supervision.ResumedAt == nil
				})
				if res, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
					"todo_id": todoID, "verdict": "accepted", "note": "Accepted after reconnect", "checks": acceptChecks(),
				}); err != nil {
					t.Fatalf("task_review(accepted) after reconnect failed: %v (%s)", err, res)
				}
			} else {
				waitSettleUntil(t, "reconnect inspected open transcript", 3*time.Second, func() bool {
					return hub.itemReads.Load() > 0
				})
				if got := hub.judgeCalls.Load(); got != callsBefore {
					t.Fatalf("open turn after reconnect was falsely judged: calls=%d want %d", got, callsBefore)
				}
				if cur := readStaleTodo(t, s, todoID); cur.Supervision.ResumedAt == nil {
					t.Fatal("open turn after reconnect falsely cleared resumed_at")
				}
			}
		})
	}
}

func TestAdversarialOpenTurnAfterReconnectMustNotSettleOnSupervisionTick(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	s, hub, _, todoID, parentID := setupRealStoreSupervisedTask(t, true)

	runDoneCheck(t, s, todoID)
	waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
	})
	callsBefore := hub.judgeCalls.Load()

	conn1 := time.Now().Add(-10 * time.Minute)
	hub.setConnectedAt("box", conn1)
	working := proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Codex parent", Status: proto.StatusWorking, State: proto.StateWorking,
		Cwd: "/code/app", UpdatedAt: conn1, Rev: 40,
	}
	hub.setSessions("box", working)
	rawWorking, _ := json.Marshal(map[string]any{"sessions": []proto.Session{working}})
	s.NodeEvent("box", "sessions.changed", rawWorking)
	waitSettleUntil(t, "round 2 resumed_at set", 3*time.Second, func() bool {
		got := readStaleTodo(t, s, todoID)
		return got.Supervision != nil && got.Supervision.ResumedAt != nil
	})

	conn2 := time.Now().UTC()
	hub.setItems(parentID, openCodexItems(conn2, "Partial answer without turn end")...)
	hub.setConnectedAt("box", conn2)
	repub := proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Codex parent", Status: proto.StatusDone, State: proto.StateUnread,
		Cwd: "/code/app", LastText: "Partial answer without turn end", UpdatedAt: conn2, Rev: 41,
	}
	hub.setSessions("box", repub)
	rawRepub, _ := json.Marshal(map[string]any{"sessions": []proto.Session{repub}})
	s.NodeEvent("box", "sessions.changed", rawRepub)

	runSupervisionSweeps(t, s, hub, 4)

	if got := hub.judgeCalls.Load(); got != callsBefore {
		t.Fatalf("open turn after reconnect was falsely judged on supervision tick: calls=%d want %d", got, callsBefore)
	}
	if cur := readStaleTodo(t, s, todoID); cur.Supervision == nil || cur.Supervision.ResumedAt == nil || cur.Supervision.State == "pending_review" {
		t.Fatalf("open turn after reconnect mutated supervision: %+v", cur.Supervision)
	}
}

func TestAdversarialInterruptedTurnMustNotBeJudgedByRecoveryTick(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	s, hub, _, todoID, parentID := setupRealStoreSupervisedTask(t, false)
	ctx := t.Context()

	runDoneCheck(t, s, todoID)
	waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
	})
	callsBefore := hub.judgeCalls.Load()

	s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
	t2 := time.Now().UTC()
	hub.setItems(parentID, closedCodexItems(t2, "turn-err-2", "API Error: 500 internal server error")...)
	hub.setSessions("box", proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Codex parent", Status: proto.StatusDone, State: proto.StateUnread,
		Cwd: "/code/app", TurnError: "API Error: 500 internal server error",
		LastText: "API Error: 500 internal server error", UpdatedAt: t2, Rev: 51,
	})
	s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})

	runSupervisionSweeps(t, s, hub, 4)

	if got := hub.judgeCalls.Load(); got != callsBefore {
		t.Fatalf("interrupted turn was falsely judged by recovery tick: calls=%d want %d", got, callsBefore)
	}
	if cur := readStaleTodo(t, s, todoID); cur.Supervision == nil || cur.Supervision.State == "pending_review" {
		t.Fatalf("interrupted turn falsely entered pending_review: %+v", cur.Supervision)
	}
}

func TestAdversarialStoppedChildMustNotSupersedeMissingParent(t *testing.T) {
	for _, parentMissing := range []bool{false, true} {
		name := "bare offline parent"
		if parentMissing {
			name = "missing parent"
		}
		t.Run(name, func(t *testing.T) {
			restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
			t.Cleanup(restore)

			s, hub, _, todoID, parentID := setupRealStoreSupervisedTask(t, false)
			ctx := t.Context()
			childID := "01a27901-raw-child"

			runDoneCheck(t, s, todoID)
			waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
			})
			linkSpawnedChild(t, s, todoID, "box", childID, "Stopped child", "box/"+parentID)
			s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
			callsBefore := hub.judgeCalls.Load()

			t2 := time.Now().UTC()
			hub.setItems(childID, closedCodexItems(t2, "child-closed", "Child finished.")...)
			// Raw undecorated codex_history child row (State == "") linked AFTER the parent.
			childRaw := proto.Session{
				SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_history",
				Title: "Stopped child", Cwd: "/code/app", IsSubagent: true, ParentSessionID: parentID,
				Status: proto.StatusOffline, State: "",
				Capabilities: &proto.SessionCapabilities{Read: true}, ReadOnlyReason: "Agent stopped",
				UpdatedAt: t2, Rev: 9,
			}
			if parentMissing {
				hub.setSessions("box", childRaw)
			} else {
				// Bare offline parent with no stop provenance and empty State.
				parentBare := proto.Session{
					SessionID: parentID, MachineID: "box", Agent: "codex",
					Title: "Codex parent", Cwd: "/code/app",
					Status: proto.StatusOffline, State: "", UpdatedAt: t2, Rev: 15,
				}
				hub.setSessions("box", parentBare, childRaw)
			}
			s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: childID})

			runSupervisionSweeps(t, s, hub, 4)

			if got := hub.judgeCalls.Load(); got != callsBefore {
				t.Fatalf("%s: stopped child superseded parent and triggered judge: calls=%d want %d", name, got, callsBefore)
			}
			if cur := readStaleTodo(t, s, todoID); cur.Supervision == nil || cur.Supervision.ResumedAt == nil || cur.Supervision.State == "pending_review" {
				t.Fatalf("%s: task falsely settled: %+v", name, cur.Supervision)
			}
		})
	}
}

func TestAdversarialTransientJudgeFailureDoesNotBurstRejudgeInSingleTick(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	s, hub, database, todoID, parentID := setupRealStoreSupervisedTask(t, false)
	ctx := t.Context()

	runDoneCheck(t, s, todoID)
	waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
	})
	s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
	callsBefore := hub.judgeCalls.Load()

	t2 := time.Now().UTC()
	hub.setJudgeStatus(http.StatusInternalServerError)
	hub.setItems(parentID, closedCodexItems(t2, "turn-500", "Round 2 done.")...)
	hub.setSessions("box", proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Codex parent", Status: proto.StatusDone, State: proto.StateIdle,
		Cwd: "/code/app", LastText: "Round 2 done.", UpdatedAt: t2, Rev: 60,
	})

	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(runCtx)
	}()
	// Wait for the initial attempt + immediateRetry and persisted JudgeFailures backoff, then confirm
	// a subsequent sweep on a fresh Service respects the backoff without burst re-judging.
	waitSettleUntil(t, "initial judge attempt and persisted judge failure backoff", 8*time.Second, func() bool {
		if hub.judgeCalls.Load() < callsBefore+2 {
			return false
		}
		var raw json.RawMessage
		if ok, err := database.Setting(ctx, "assistant.task_turns", &raw); err != nil || !ok {
			return false
		}
		var doc struct {
			Turns map[string]struct {
				JudgeFailures int `json:"judge_failures"`
			} `json:"turns"`
		}
		return json.Unmarshal(raw, &doc) == nil && doc.Turns[todoID].JudgeFailures >= 1
	})
	cancel()
	<-done

	s2 := assistant.New(assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return database },
		Logf:  safeTestLogf(t),
	})
	t.Cleanup(s2.Close)
	runSupervisionSweeps(t, s2, hub, 2)

	if delta := hub.judgeCalls.Load() - callsBefore; delta > 2 {
		t.Fatalf("transient HTTP 500 judge failure burst %d judge requests in one tick, want <= 2", delta)
	}
}

func TestAdversarialReconnectRaceWithStoppedChildJudgesOpenParentTurn(t *testing.T) {
	s, hub, _, todoID, parentID := setupRealStoreSupervisedTask(t, true)
	childID := "01a27901-race-child"

	runDoneCheck(t, s, todoID)
	waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
	})
	linkSpawnedChild(t, s, todoID, "box", childID, "Stopped child", "box/"+parentID)
	callsBefore := hub.judgeCalls.Load()

	conn1 := time.Now().Add(-10 * time.Minute)
	hub.setConnectedAt("box", conn1)
	childStopped := proto.Session{
		SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_history",
		Title: "Stopped child", Cwd: "/code/app", IsSubagent: true, ParentSessionID: parentID,
		Status: proto.StatusOffline, State: proto.StateOffline,
		Capabilities: &proto.SessionCapabilities{Read: true}, ReadOnlyReason: "Agent stopped",
		UpdatedAt: conn1, Rev: 5,
	}
	hub.setItems(childID, closedCodexItems(conn1, "child-race", "Child done.")...)
	parentWorking := proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Codex parent", Status: proto.StatusWorking, State: proto.StateWorking,
		Cwd: "/code/app", UpdatedAt: conn1, Rev: 70,
	}
	hub.setSessions("box", parentWorking, childStopped)
	rawWorking, _ := json.Marshal(map[string]any{"sessions": []proto.Session{parentWorking, childStopped}})
	s.NodeEvent("box", "sessions.changed", rawWorking)
	waitSettleUntil(t, "round 2 resumed_at set", 3*time.Second, func() bool {
		got := readStaleTodo(t, s, todoID)
		return got.Supervision != nil && got.Supervision.ResumedAt != nil
	})

	// Reconnect without starting s.Run(): parent has StatusDone + openCodexItems alongside stopped child.
	conn2 := time.Now().UTC()
	hub.setItems(parentID, openCodexItems(conn2, "Still working after reconnect")...)
	hub.setConnectedAt("box", conn2)
	parentOpen := proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Codex parent", Status: proto.StatusDone, State: proto.StateUnread,
		Cwd: "/code/app", LastText: "Still working after reconnect", UpdatedAt: conn2, Rev: 71,
	}
	hub.setSessions("box", parentOpen, childStopped)
	readsBefore := hub.itemReads.Load()
	rawRepub, _ := json.Marshal(map[string]any{"sessions": []proto.Session{parentOpen, childStopped}})
	s.NodeEvent("box", "sessions.changed", rawRepub)
	waitSettleUntil(t, "multi-agent reconnect inspected transcripts", 3*time.Second, func() bool {
		return hub.itemReads.Load() > readsBefore
	})

	if got := hub.judgeCalls.Load(); got != callsBefore {
		t.Fatalf("multi-agent reconnect raced and judged open parent turn: calls=%d want %d", got, callsBefore)
	}
	if cur := readStaleTodo(t, s, todoID); cur.Supervision == nil || cur.Supervision.ResumedAt == nil || cur.Supervision.State == "pending_review" {
		t.Fatalf("multi-agent reconnect mutated supervision for open parent turn: %+v", cur.Supervision)
	}
}
