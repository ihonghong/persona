package integration_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

type rr3ReceiptBody struct {
	State   string `json:"state"`
	Cause   string `json:"cause"`
	Summary string `json:"summary"`
	Error   string `json:"error"`
}

func readTodoReceipts(t *testing.T, database *db.DB, todoID string) []rr3ReceiptBody {
	t.Helper()
	rows, err := database.FeedByRef(t.Context(), todoID, []string{"receipt"}, 50)
	if err != nil {
		t.Fatalf("FeedByRef(%s): %v", todoID, err)
	}
	out := make([]rr3ReceiptBody, 0, len(rows))
	for _, r := range rows {
		var rb rr3ReceiptBody
		_ = json.Unmarshal(r.Body, &rb)
		out = append(out, rb)
	}
	return out
}

func mainSendsCount(hub *rrHub) int {
	hub.resumeFakeHub.mu.Lock()
	defer hub.resumeFakeHub.mu.Unlock()
	return len(hub.resumeFakeHub.sends)
}

// N-1 (M1): native turn interruption (Claude Esc / Codex turn_aborted, with partial reply or no output)
// must emit an interrupted receipt + supervision notice and must NOT be judged as done.
func TestRR3NativeAbortIsToldNotSwallowed(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	now := time.Now().UTC()
	prompt := proto.Item{ID: "u1", Kind: proto.KindText, Role: "user", Text: "Fix login crash", TS: now.Add(-3 * time.Second)}
	reply := proto.Item{ID: "a1", Kind: proto.KindText, Role: "assistant", Text: "Halfway through fix", TS: now.Add(-2 * time.Second)}
	esc := proto.Item{ID: "n1", Kind: proto.KindNotice, Role: "system", Text: transcript.InterruptedNotice, TS: now.Add(-time.Second)}

	for _, tc := range []struct {
		name, agent string
		items       []proto.Item
	}{
		{"claude esc after partial reply", "claude", []proto.Item{prompt, reply, esc}},
		{"codex turn_aborted after partial reply", "codex", []proto.Item{prompt, reply, esc}},
		{"claude esc with no output", "claude", []proto.Item{prompt, esc}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub, database, todoID, parentID := setupRRTaskWithDB(t, false)
			ctx := t.Context()

			sendsBefore := mainSendsCount(hub)
			callsBefore := hub.judgeCalls.Load()
			hub.setItems(parentID, tc.items...)
			hub.setSessions("box", proto.Session{
				SessionID: parentID, MachineID: "box", Agent: tc.agent, Title: "Worker",
				Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app", UpdatedAt: time.Now().UTC(), Rev: 20,
			})
			s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
			hub.setSessions("box", proto.Session{
				SessionID: parentID, MachineID: "box", Agent: tc.agent, Title: "Worker",
				Status: proto.StatusDone, State: proto.StateUnread, Cwd: "/code/app", UpdatedAt: time.Now().UTC(), Rev: 21,
			})
			s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})

			var gotReceipt rr3ReceiptBody
			waitSettleUntil(t, "interrupted receipt written", 3*time.Second, func() bool {
				for _, rb := range readTodoReceipts(t, database, todoID) {
					if rb.State == "interrupted" && rb.Cause == "user_stopped" {
						gotReceipt = rb
						return true
					}
				}
				return false
			})
			wantEn := i18n.T("en", "assistant-tasks.user_stopped")
			wantZh := i18n.T("zh-Hans", "assistant-tasks.user_stopped")
			if (gotReceipt.Summary != wantEn && gotReceipt.Summary != wantZh) || gotReceipt.Error != "" {
				t.Fatalf("%s: native abort receipt should use localized user_stopped copy without model error or raw error, got %+v", tc.name, gotReceipt)
			}
			waitSettleUntil(t, "supervisor notified of interruption", 3*time.Second, func() bool {
				return mainSendsCount(hub) > sendsBefore
			})
			if delta := hub.judgeCalls.Load() - callsBefore; delta != 0 {
				t.Fatalf("%s: natively interrupted turn judged %d times, want 0", tc.name, delta)
			}
		})
	}
}

// N-1 (M2): Persona's own Stop (UserStopped) when the transcript contains InterruptedNotice must still
// emit the stopped receipt (cause=stopped) rather than being swallowed or blamed on the model.
func TestRR3PersonaStopWithNotice(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	database := openIsolatedManagerDB(t)
	ctx := t.Context()
	now := time.Now().UTC()
	if err := database.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":    "server",
		"main":          "main0001",
		"done_delay_ms": 1,
	}); err != nil {
		t.Fatal(err)
	}
	if err := database.PutSetting(ctx, "assistant.task_reporters", map[string]any{
		"lark1": map[string]any{"machine_id": "server", "at": now.Format(time.RFC3339Nano)},
	}); err != nil {
		t.Fatal(err)
	}
	hub := newRRHub(t, `{"verdict":"done","reason":"done"}`)
	hub.setSessions("server",
		proto.Session{SessionID: "main0001", MachineID: "server", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant"},
		proto.Session{SessionID: "lark1", MachineID: "server", Assistant: true, Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/home/u/.persona/assistant"},
	)
	parentID := "01a27900-stop-parent"
	hub.setSessions("box", proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "claude", Title: "Worker",
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app", UpdatedAt: now, Rev: 10,
	})
	s := assistant.New(assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return database },
		Logf:  safeTestLogf(t),
	})
	t.Cleanup(s.Close)

	if _, err := runToolOn(t, s, "server", "lark1", "agent_send", map[string]any{
		"machine": "box", "session_id": parentID, "text": "Fix crash",
		"task": map[string]any{"title": "Fix crash", "done_when": []string{"tests pass"}},
	}); err != nil {
		t.Fatalf("agent_send adopt from reporter: %v", err)
	}
	code, body := resumeHTTPJSON(t, s, "GET", "/api/v1/todos", nil)
	if code != 200 {
		t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
	}
	var list struct {
		Todos []staleTodoDetail `json:"todos"`
	}
	if err := json.Unmarshal(body, &list); err != nil || len(list.Todos) != 1 {
		t.Fatalf("expected 1 todo, got %d (%s)", len(list.Todos), body)
	}
	todoID := list.Todos[0].ID

	hub.setItems(parentID,
		proto.Item{ID: "u1", Kind: proto.KindText, Role: "user", Text: "Fix crash", TS: now.Add(-2 * time.Second)},
		proto.Item{ID: "n1", Kind: proto.KindNotice, Role: "system", Text: transcript.InterruptedNotice, TS: now.Add(-time.Second)},
	)
	hub.setSessions("box", proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "claude", Title: "Worker",
		Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app", UpdatedAt: now, Rev: 20,
	})
	s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
	s.UserStopped(ctx, assistant.SessionRef{MachineID: "server", SessionID: "lark1"})
	hub.setSessions("box", proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "claude", Title: "Worker",
		Status: proto.StatusDone, State: proto.StateUnread, Cwd: "/code/app", UpdatedAt: time.Now().UTC(), Rev: 21,
	})
	s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})

	waitSettleUntil(t, "stopped receipt written", 3*time.Second, func() bool {
		for _, rb := range readTodoReceipts(t, database, todoID) {
			if rb.State == "interrupted" && rb.Cause == "stopped" {
				return true
			}
		}
		return false
	})
	if got := hub.judgeCalls.Load(); got != 0 {
		t.Fatalf("Persona Stop turn judged %d times, want 0", got)
	}
}

// N-1 (M3): a resumed round ending in native abort must notify the supervisor, never judge,
// explain that the latest round was interrupted on task_review(accepted) instead of promising a judgment,
// and recover once if the ledger recorded turnInterrupted without emitting a receipt/signal.
func TestRR3ResumedRoundNativeAbort(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	s, hub, database, todoID, parentID := setupRRTaskWithDB(t, false)
	ctx := t.Context()

	runDoneCheck(t, s, todoID)
	waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
	})

	s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
	waitSettleUntil(t, "round 2 resumed_at set", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
	})
	callsBefore := hub.judgeCalls.Load()
	sendsBefore := mainSendsCount(hub)

	t2 := time.Now().UTC()
	hub.setItems(parentID, abortedCodexItems(t2, "r2-abort", "Partial edit before abort")...)
	hub.setSessions("box", proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Codex parent", Status: proto.StatusDone, State: proto.StateUnread,
		Cwd: "/code/app", LastText: "Partial edit before abort", UpdatedAt: t2, Rev: 35,
	})
	s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})

	waitSettleUntil(t, "interrupted receipt for resumed round", 3*time.Second, func() bool {
		for _, rb := range readTodoReceipts(t, database, todoID) {
			if rb.State == "interrupted" && rb.Cause == "user_stopped" {
				return true
			}
		}
		return false
	})
	waitSettleUntil(t, "supervision message for resumed native abort", 3*time.Second, func() bool {
		return mainSendsCount(hub) > sendsBefore
	})

	runSupervisionSweeps(t, s, hub.settleIntegrationHub, 4)

	if delta := hub.judgeCalls.Load() - callsBefore; delta != 0 {
		t.Fatalf("aborted resumed round judged %d times, want 0", delta)
	}
	_, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
		"todo_id": todoID, "verdict": "accepted", "note": "looks done", "checks": acceptChecks(),
	})
	if err == nil {
		t.Fatal("expected task_review(accepted) to be refused on interrupted round")
	}
	if !strings.Contains(err.Error(), "interrupted") || strings.Contains(err.Error(), "waiting for completion judgment") {
		t.Fatalf("accept refusal should explain interrupted round, got: %v", err)
	}

	// Recovery path: simulate a persisted ledger turnInterrupted that never emitted a receipt or signal
	// (e.g. crash right after takeTurn) on a fresh task, restart on a new Service, and confirm recovery emits once.
	sR, hubR, dbR, todoR, parentR := setupRRTaskWithDB(t, false)
	runDoneCheck(t, sR, todoR)
	waitSettleUntil(t, "recovery round 1 pending_review", 3*time.Second, func() bool {
		return readStaleTodo(t, sR, todoR).Supervision.State == "pending_review"
	})
	sR.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentR})
	waitSettleUntil(t, "recovery round 2 resumed_at set", 3*time.Second, func() bool {
		return readStaleTodo(t, sR, todoR).Supervision.ResumedAt != nil
	})
	tR := time.Now().UTC()
	hubR.setItems(parentR, abortedCodexItems(tR, "r2-recov-abort", "Halfway before crash")...)
	hubR.setSessions("box", proto.Session{
		SessionID: parentR, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Codex parent", Status: proto.StatusDone, State: proto.StateUnread,
		Cwd: "/code/app", LastText: "Halfway before crash", UpdatedAt: tR, Rev: 45,
	})
	sR.Close()
	if err := dbR.PutSetting(ctx, "assistant.task_turns", map[string]any{
		"since": tR.Add(-time.Hour).Format(time.RFC3339Nano),
		"turns": map[string]any{
			todoR: map[string]any{
				"machine": "box",
				"session": parentR,
				"key":     "r2-recov-abort#notice",
				"rev":     45,
				"seen":    tR.Format(time.RFC3339Nano),
				"state":   "interrupted",
				"work":    tR.Add(-time.Second).Format(time.RFC3339Nano),
				"at":      tR.Format(time.RFC3339Nano),
			},
		},
	}); err != nil {
		t.Fatalf("seed unsent interrupted turn: %v", err)
	}
	receiptsBeforeRecov := len(readTodoReceipts(t, dbR, todoR))
	sendsBeforeRecov := mainSendsCount(hubR)
	callsBeforeRecov := hubR.judgeCalls.Load()

	s2 := assistant.New(assistant.Options{
		Hub:   hubR,
		Store: func() assistant.Store { return dbR },
		Logf:  safeTestLogf(t),
	})
	t.Cleanup(s2.Close)
	runCtx2, cancel2 := context.WithCancel(ctx)
	done2 := make(chan struct{})
	go func() {
		defer close(done2)
		s2.Run(runCtx2)
	}()
	waitSettleUntil(t, "recovery emits interrupted receipt and notice once", 5*time.Second, func() bool {
		return len(readTodoReceipts(t, dbR, todoR)) > receiptsBeforeRecov && mainSendsCount(hubR) > sendsBeforeRecov
	})
	cancel2()
	<-done2
	runSupervisionSweeps(t, s2, hubR.settleIntegrationHub, 2)

	if got := len(readTodoReceipts(t, dbR, todoR)) - receiptsBeforeRecov; got != 1 {
		t.Fatalf("expected exactly 1 recovered interrupted receipt, got %d", got)
	}
	if delta := hubR.judgeCalls.Load() - callsBeforeRecov; delta != 0 {
		t.Fatalf("recovery of interrupted turn judged %d times, want 0", delta)
	}
}

// N-2 (M5): when a logical conversation's root machine is offline while its active segment runs on an
// online machine, freshness checks must evaluate the execution target so settle and sweeps proceed.
func TestRR3LogicalRootAwayStillReached(t *testing.T) {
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

	// Seed logical conversation origin-mac/chat-switched whose active segment runs on target-box/phys-target.
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("pgx.Connect: %v", err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `INSERT INTO logical_conversations(machine_id, session_id, history, epoch, revision) VALUES('origin-mac', 'chat-switched', 'hist-1', 2, 42)`); err != nil {
		t.Fatalf("insert logical_conversations: %v", err)
	}
	if _, err := conn.Exec(ctx, `INSERT INTO conversation_segments(id, logical_machine, logical_session, ordinal, machine_id, session_id, engine, source_history, seq_offset, state)
		VALUES('seg-1', 'origin-mac', 'chat-switched', 1, 'origin-mac', 'chat-switched', 'codex', 'hist-1', 0, 'retired'),
		      ('seg-2', 'origin-mac', 'chat-switched', 2, 'target-box', 'phys-target', 'codex', 'hist-2', 10, 'active')`); err != nil {
		t.Fatalf("insert conversation_segments: %v", err)
	}

	hub := &logicalRRHub{rrHub: newRRHub(t, `{"verdict":"done","reason":"switched worker done"}`)}
	now := time.Now().UTC()
	hub.setConnectedAt("server", now.Add(-time.Hour))
	hub.setConnectedAt("origin-mac", now.Add(-time.Hour))
	hub.setConnectedAt("target-box", now.Add(-time.Hour))
	hub.setSessions("server", proto.Session{
		SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
	})
	hub.setSessions("origin-mac")
	hub.setSessions("target-box", proto.Session{
		SessionID: "phys-target", MachineID: "target-box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Switched worker", Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app",
		Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: now, Rev: 10,
	})
	hub.setItems("phys-target", closedCodexItems(now, "sw-1", "Done on target-box.")...)
	hub.setItems("chat-switched", closedCodexItems(now, "sw-1", "Done on target-box.")...)

	baseDevs := &logicalRRDevices{
		rrDevices: &rrDevices{
			settleIntegrationDevices: &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub.settleIntegrationHub},
			rr:                       hub.rrHub,
		},
	}
	s := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return database },
		Devices: baseDevs,
		Logf:    safeTestLogf(t),
	})
	t.Cleanup(s.Close)

	// Adopt logical conversation origin-mac/chat-switched while origin-mac is offline and target-box is online.
	hub.setMachineErr("origin-mac", context.DeadlineExceeded)
	if _, err := runToolOn(t, s, "server", "main0001", "agent_send", map[string]any{
		"machine": "origin-mac", "session_id": "chat-switched", "text": "Fix bug on switched host",
		"task": map[string]any{"title": "Logical switched task", "done_when": []string{"tests pass"}},
	}); err != nil {
		t.Fatalf("agent_send logical adopt: %v", err)
	}
	code, body := resumeHTTPJSON(t, s, "GET", "/api/v1/todos", nil)
	if code != 200 {
		t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
	}
	var list struct {
		Todos []staleTodoDetail `json:"todos"`
	}
	if err := json.Unmarshal(body, &list); err != nil || len(list.Todos) != 1 {
		t.Fatalf("expected 1 todo, got %d (%s)", len(list.Todos), body)
	}
	todoID := list.Todos[0].ID

	// Start and end a turn on origin-mac/chat-switched while origin-mac stays offline.
	s.TurnStarted(ctx, assistant.SessionRef{MachineID: "origin-mac", SessionID: "chat-switched"})
	t2 := time.Now().UTC()
	hub.setItems("phys-target", closedCodexItems(t2, "sw-2", "Completed on target-box.")...)
	hub.setItems("chat-switched", closedCodexItems(t2, "sw-2", "Completed on target-box.")...)
	hub.setSessions("target-box", proto.Session{
		SessionID: "phys-target", MachineID: "target-box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Switched worker", Status: proto.StatusDone, State: proto.StateIdle, Cwd: "/code/app",
		LastText: "Completed on target-box.", Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: t2, Rev: 12,
	})
	s.TurnEnded(ctx, assistant.SessionRef{MachineID: "origin-mac", SessionID: "chat-switched"})

	waitSettleUntil(t, "logical task settled while root machine offline", 5*time.Second, func() bool {
		cur := readStaleTodo(t, s, todoID)
		return cur.Supervision != nil && cur.Supervision.State == "pending_review" && cur.Supervision.ResumedAt == nil
	})
}

type logicalRRHub struct {
	*rrHub
}

func (h *logicalRRHub) Devices(ctx context.Context) ([]assistant.Device, error) {
	h.mu.Lock()
	errOrigin := h.errMachines["origin-mac"]
	errTarget := h.errMachines["target-box"]
	h.mu.Unlock()
	return []assistant.Device{
		{ID: "server", Name: "Server", Online: true, Reachable: true},
		{ID: "origin-mac", Name: "Origin Mac", Online: errOrigin == nil, Reachable: errOrigin == nil},
		{ID: "target-box", Name: "Target Box", Online: errTarget == nil, Reachable: errTarget == nil},
	}, nil
}

func (h *logicalRRHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == "devices.list" {
		devs, _ := h.Devices(ctx)
		return json.Marshal(map[string]any{"devices": devs})
	}
	return h.rrHub.DeviceCall(ctx, p)
}

type logicalRRDevices struct {
	*rrDevices
}

func (d *logicalRRDevices) Has(id string) bool {
	return id == "server" || id == "origin-mac" || id == "target-box" || d.rrDevices.Has(id)
}

func (d *logicalRRDevices) ConnectedNodeIDs() []string {
	var out []string
	for _, id := range []string{"server", "origin-mac", "target-box"} {
		if s, ok := d.Summary(id); ok && s.Online {
			out = append(out, id)
		}
	}
	return out
}

func (d *logicalRRDevices) List() []devices.Summary {
	var out []devices.Summary
	for _, id := range []string{"server", "origin-mac", "target-box"} {
		if s, ok := d.Summary(id); ok {
			out = append(out, s)
		}
	}
	return out
}

func (d *logicalRRDevices) Summary(id string) (devices.Summary, bool) {
	if !d.Has(id) {
		return devices.Summary{}, false
	}
	d.rr.mu.Lock()
	err := d.rr.errMachines[id]
	d.rr.mu.Unlock()
	return devices.Summary{ID: id, Name: id, Online: err == nil, Reachable: err == nil}, true
}

func (d *logicalRRDevices) Shown(id string) (devices.Shown, bool) {
	if !d.Has(id) {
		return devices.Shown{}, false
	}
	d.rr.mu.Lock()
	err := d.rr.errMachines[id]
	d.rr.mu.Unlock()
	return devices.Shown{Listed: err == nil}, true
}

func (d *logicalRRDevices) Sessions(id string) ([]proto.Session, bool) {
	if !d.Has(id) {
		return nil, false
	}
	d.rr.mu.Lock()
	err := d.rr.errMachines[id]
	d.rr.mu.Unlock()
	if err != nil {
		return nil, false
	}
	d.rr.resumeFakeHub.mu.Lock()
	defer d.rr.resumeFakeHub.mu.Unlock()
	return append([]proto.Session(nil), d.rr.resumeFakeHub.sessions[id]...), true
}

func (d *logicalRRDevices) CallNode(ctx context.Context, id, method string, raw json.RawMessage) (json.RawMessage, error) {
	return d.rr.DeviceCall(ctx, assistant.DeviceCall{Device: id, Method: method, Params: raw})
}

func (d *logicalRRDevices) Call(ctx context.Context, id, method string, params any) (json.RawMessage, error) {
	raw, _ := json.Marshal(params)
	return d.CallNode(ctx, id, method, raw)
}

func (d *logicalRRDevices) Session(id, sid string) (proto.Session, bool) {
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

// R-1 (M4): a non-representative, proven-stopped, read-only history child whose last turn was aborted
// must not hold settle forever; the representative's native close settles and judges exactly once,
// recording the aborted sub-agent in both the receipt and judgment context.
func TestRR3AbortedHistoryChildHoldsForever(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	s, hub, database, todoID, parentID := setupRRTaskWithDB(t, false)
	ctx := t.Context()
	childID := "01a27901-rr3-aborted-child"

	runDoneCheck(t, s, todoID)
	waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
	})
	linkSpawnedChild(t, s, todoID, "box", childID, "Aborted child", "box/"+parentID)
	s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
	callsBefore := hub.judgeCalls.Load()

	t2 := time.Now().UTC()
	hub.setItems(parentID, closedCodexItems(t2, "p-2", "Parent done; all criteria verified.")...)
	hub.setItems(childID, abortedCodexItems(t2, "c-aborted", "Half done before abort")...)
	hub.setSessions("box",
		proto.Session{SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Codex parent", Status: proto.StatusDone, State: proto.StateIdle, Cwd: "/code/app", UpdatedAt: t2, Rev: 31},
		proto.Session{SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_history",
			Title: "Aborted child", Status: proto.StatusOffline, State: proto.StateOffline,
			IsSubagent: true, ParentSessionID: parentID, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true}, ReadOnlyReason: "Agent stopped", UpdatedAt: t2, Rev: 8},
	)
	s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})

	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(runCtx)
	}()
	waitSettleUntil(t, "round 2 judged once despite aborted history child", 5*time.Second, func() bool {
		cur := readStaleTodo(t, s, todoID)
		return cur.Supervision.ResumedAt == nil && cur.Supervision.State == "pending_review"
	})
	cancel()
	<-done
	runSupervisionSweeps(t, s, hub.settleIntegrationHub, 2)

	if delta := hub.judgeCalls.Load() - callsBefore; delta != 1 {
		t.Fatalf("expected exactly 1 judgment, got delta=%d", delta)
	}
	if _, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
		"todo_id": todoID, "verdict": "accepted", "note": "parent verified everything", "checks": acceptChecks(),
	}); err != nil {
		t.Fatalf("task_review(accepted) failed after parent settled: %v", err)
	}
	hub.mu.Lock()
	lastJudge := ""
	if len(hub.judgeBodies) > 0 {
		lastJudge = hub.judgeBodies[len(hub.judgeBodies)-1]
	}
	hub.mu.Unlock()
	if !strings.Contains(lastJudge, "interrupted/aborted") {
		t.Fatalf("judge context did not mention aborted child: %s", lastJudge)
	}
	foundNote := false
	for _, rb := range readTodoReceipts(t, database, todoID) {
		if rb.State == "done" && strings.Contains(rb.Summary, "Aborted child") {
			foundNote = true
			break
		}
	}
	if !foundNote {
		t.Fatalf("done receipt did not mention aborted sub-agent: %+v", readTodoReceipts(t, database, todoID))
	}
}

// Nit 6: SessionPendingWorkVeto must apply unconditionally even after report_to_supervisor(done).
func TestRR3BReportedDoneStillPending(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	for _, tc := range []struct {
		name string
		edit func(*proto.Session)
	}{
		{"queued input", func(c *proto.Session) { c.Queued = []string{"follow-up instruction"} }},
		{"queued relayed", func(c *proto.Session) { c.QueuedRelayed = 1 }},
		{"idle starting", func(c *proto.Session) { c.Status, c.State, c.Starting = proto.StatusIdle, proto.StateIdle, true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub, todoID, parentID := setupRRTask(t, true)
			ctx := t.Context()

			runDoneCheck(t, s, todoID)
			waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
			})
			s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
			if _, err := runAgentToolOn(t, s, "box", parentID, "report_to_supervisor", map[string]any{
				"kind": "done", "text": "Finished round 2",
			}); err != nil {
				t.Fatalf("report_to_supervisor(done): %v", err)
			}
			callsBefore := hub.judgeCalls.Load()

			t2 := time.Now().UTC()
			hub.setItems(parentID, closedCodexItems(t2, "done-pending", "Finished round 2.")...)
			row := proto.Session{
				SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
				Title: "Codex parent", Status: proto.StatusDone, State: proto.StateIdle,
				Cwd: "/code/app", UpdatedAt: t2, Rev: 40,
			}
			tc.edit(&row)
			hub.setSessions("box", row)
			s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})

			runSupervisionSweeps(t, s, hub.settleIntegrationHub, 4)

			if delta := hub.judgeCalls.Load() - callsBefore; delta != 0 {
				t.Fatalf("%s: reported-done session with pending work judged %d times, want 0", tc.name, delta)
			}
			if cur := readStaleTodo(t, s, todoID); cur.Supervision.ResumedAt == nil || cur.Supervision.State == "pending_review" {
				t.Fatalf("%s: reported-done session with pending work settled: %+v", tc.name, cur.Supervision)
			}
		})
	}
}

// Nit 1 (C1b): when a multi-session reconnect batch fails to read a live child (with newer UpdatedAt)
// while the parent on the same reconnect batch has an open transcript, ReconnectConfirm carries the
// full batch so recheck validates every member and refuses to settle the open parent.
func TestRR3C1bReconnectBatchReadFailureOpenParent(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
	ctx := t.Context()
	childID := "01a27901-c1b-live-child"

	runDoneCheck(t, s, todoID)
	waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
	})
	linkSpawnedChild(t, s, todoID, "box", childID, "Live child", "box/"+parentID)
	callsBefore := hub.judgeCalls.Load()

	// Both working on connection 1.
	conn1 := time.Now().UTC().Add(-2 * time.Minute)
	hub.setConnectedAt("box", conn1)
	pWork := proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Codex parent", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app", UpdatedAt: conn1, Rev: 70,
	}
	cWork := proto.Session{
		SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Live child", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app", UpdatedAt: conn1, Rev: 20,
	}
	hub.setSessions("box", cWork, pWork)
	raw1, _ := json.Marshal(map[string]any{"sessions": []proto.Session{cWork, pWork}})
	s.NodeEvent("box", "sessions.changed", raw1)
	waitSettleUntil(t, "round 2 resumed_at set", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
	})

	// Connection 2: child listed first with newer UpdatedAt (closed), parent open; first read fails on child.
	conn2 := time.Now().UTC()
	hub.setConnectedAt("box", conn2)
	hub.setItems(childID, closedCodexItems(conn2, "c1b-child-end", "Child finished.")...)
	hub.setItems(parentID, openCodexItems(conn2, "Parent still open")...)
	hub.failItemsCount.Store(1)
	cDone := proto.Session{
		SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Live child", Status: proto.StatusDone, State: proto.StateIdle, Cwd: "/code/app",
		UpdatedAt: conn2.Add(time.Second), Rev: 21,
	}
	pDone := proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Codex parent", Status: proto.StatusDone, State: proto.StateUnread, Cwd: "/code/app",
		UpdatedAt: conn2, Rev: 71,
	}
	hub.setSessions("box", cDone, pDone)
	raw2, _ := json.Marshal(map[string]any{"sessions": []proto.Session{cDone, pDone}})
	s.NodeEvent("box", "sessions.changed", raw2)

	var doc struct {
		Revision int64            `json:"revision"`
		Waits    []map[string]any `json:"waits"`
	}
	waitSettleUntil(t, "reconnect_confirm persisted", 3*time.Second, func() bool {
		var raw json.RawMessage
		ok, err := database.Setting(ctx, "assistant.delayed_waits", &raw)
		if err != nil || !ok || json.Unmarshal(raw, &doc) != nil {
			return false
		}
		for _, w := range doc.Waits {
			rec, _ := w["receipt"].(map[string]any)
			if rec != nil && rec["reconnect_confirm"] == true {
				return true
			}
		}
		return false
	})

	// Backdate the persisted wait and drive s.Run on the same Service so the recheck runs immediately
	// without depending on new JSON fields or a restart reload.
	readsBeforeRecheck := hub.itemReads.Load()
	for i := range doc.Waits {
		doc.Waits[i]["at"] = time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
	}
	if err := database.PutSetting(ctx, "assistant.delayed_waits", doc); err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(runCtx)
	}()
	waitSettleUntil(t, "batch reconnect_confirm completed", 5*time.Second, func() bool {
		var raw json.RawMessage
		if ok, err := database.Setting(ctx, "assistant.delayed_waits", &raw); err != nil || !ok {
			return false
		}
		var curDoc struct {
			Waits []map[string]any `json:"waits"`
		}
		return json.Unmarshal(raw, &curDoc) == nil && len(curDoc.Waits) == 0
	})
	waitSettleUntil(t, "recheck read transcripts", 3*time.Second, func() bool {
		return hub.itemReads.Load()-readsBeforeRecheck >= 2 || hub.judgeCalls.Load() > callsBefore
	})
	cancel()
	<-done
	runSupervisionSweeps(t, s, hub.settleIntegrationHub, 2)

	if delta := hub.judgeCalls.Load() - callsBefore; delta != 0 {
		t.Fatalf("C1b batch recheck falsely settled open parent: delta=%d want 0", delta)
	}
	if reads := hub.itemReads.Load() - readsBeforeRecheck; reads < 2 {
		hub.mu.Lock()
		sids := append([]string(nil), hub.readSIDs...)
		hub.mu.Unlock()
		t.Fatalf("expected batch recheck to read both child and parent (reads=%d, want >= 2, readSIDs=%v)", reads, sids)
	}
	if cur := readStaleTodo(t, s, todoID); cur.Supervision.ResumedAt == nil || cur.Supervision.State == "pending_review" {
		t.Fatalf("C1b batch recheck mutated supervision on open parent: %+v", cur.Supervision)
	}
}

// Nit 2 (C1d): when a closed child triggers settle while the representative parent is confirmed open
// (read && !named), settle must release its receipt without scheduling an infinite +30s persisted wait.
func TestRR3C1dOpenParentNoInfiniteRecheck(t *testing.T) {
	s, hub, database, todoID, parentID := setupRRTaskWithDB(t, false)
	ctx := t.Context()
	childID := "01a27901-c1d-child"

	runDoneCheck(t, s, todoID)
	waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
	})
	linkSpawnedChild(t, s, todoID, "box", childID, "Closed child", "box/"+parentID)
	s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
	callsBefore := hub.judgeCalls.Load()

	t2 := time.Now().UTC()
	hub.setItems(parentID, openCodexItems(t2, "Still halfway")...)
	hub.setItems(childID, closedCodexItems(t2, "c1d-end", "Child done.")...)
	hub.setSessions("box",
		proto.Session{SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Codex parent", Status: proto.StatusDone, State: proto.StateUnread, Cwd: "/code/app", UpdatedAt: t2, Rev: 31},
		proto.Session{SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_history",
			Title: "Closed child", Status: proto.StatusOffline, State: proto.StateOffline,
			IsSubagent: true, ParentSessionID: parentID, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true}, ReadOnlyReason: "Agent stopped", UpdatedAt: t2, Rev: 8},
	)
	readsBefore := hub.itemReads.Load()
	s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: childID})
	waitSettleUntil(t, "settle inspected parent open transcript", 3*time.Second, func() bool {
		return hub.itemReads.Load() > readsBefore
	})
	s.Close()

	if delta := hub.judgeCalls.Load() - callsBefore; delta != 0 {
		t.Fatalf("open parent falsely judged: delta=%d", delta)
	}
	var raw json.RawMessage
	if ok, err := database.Setting(ctx, "assistant.delayed_waits", &raw); err == nil && ok {
		var curDoc struct {
			Waits []map[string]any `json:"waits"`
		}
		if json.Unmarshal(raw, &curDoc) == nil && len(curDoc.Waits) != 0 {
			t.Fatalf("expected no persisted 30s recheck loop for confirmed-open parent, got %d waits: %s", len(curDoc.Waits), raw)
		}
	}
}

// Nit 3 (C3): when a machine leaves (Reachable=false) while a ReconnectConfirm wait is pending,
// the wait is completed/dropped instead of rewriting Postgres every 30s; when the machine returns on
// a new connection with a closed transcript, the new reconnect path settles and judges once.
func TestRR3C3MachineAwayDropsReconnectConfirm(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
	ctx := t.Context()

	runDoneCheck(t, s, todoID)
	waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
	})
	callsBefore := hub.judgeCalls.Load()

	conn1 := time.Now().UTC().Add(-2 * time.Minute)
	hub.setConnectedAt("box", conn1)
	pWork := proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Codex parent", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app", UpdatedAt: conn1, Rev: 80,
	}
	hub.setSessions("box", pWork)
	raw1, _ := json.Marshal(map[string]any{"sessions": []proto.Session{pWork}})
	s.NodeEvent("box", "sessions.changed", raw1)
	waitSettleUntil(t, "round 2 resumed_at set", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
	})

	conn2 := time.Now().UTC()
	hub.setConnectedAt("box", conn2)
	endAt := time.Now().UTC()
	hub.setItems(parentID, closedCodexItems(endAt, "c3-end", "Finished before disconnect.")...)
	hub.failItemsCount.Store(1)
	pDone := proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Codex parent", Status: proto.StatusDone, State: proto.StateIdle, Cwd: "/code/app", UpdatedAt: endAt, Rev: 81,
	}
	hub.setSessions("box", pDone)
	raw2, _ := json.Marshal(map[string]any{"sessions": []proto.Session{pDone}})
	s.NodeEvent("box", "sessions.changed", raw2)

	var doc struct {
		Revision int64            `json:"revision"`
		Waits    []map[string]any `json:"waits"`
	}
	waitSettleUntil(t, "reconnect_confirm persisted", 3*time.Second, func() bool {
		var raw json.RawMessage
		ok, err := database.Setting(ctx, "assistant.delayed_waits", &raw)
		return err == nil && ok && json.Unmarshal(raw, &doc) == nil && len(doc.Waits) > 0
	})

	// Machine leaves before the recheck fires; backdate the wait on the SAME Service so reconcileDelayedWaits
	// claims it immediately while box is unreachable (Reachable=false). A buggy implementation reschedules
	// the wait into the future (at > checkStart) instead of dropping it.
	hub.setMachineErr("box", context.DeadlineExceeded)
	checkStart := time.Now().UTC()
	for i := range doc.Waits {
		doc.Waits[i]["at"] = checkStart.Add(-time.Minute).Format(time.RFC3339Nano)
	}
	if err := database.PutSetting(ctx, "assistant.delayed_waits", doc); err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(runCtx)
	}()
	var awayWaits []map[string]any
	waitSettleUntil(t, "backdated reconnect_confirm processed while machine away", 5*time.Second, func() bool {
		var raw json.RawMessage
		if ok, err := database.Setting(ctx, "assistant.delayed_waits", &raw); err != nil || !ok {
			return false
		}
		var curDoc struct {
			Waits []map[string]any `json:"waits"`
		}
		if json.Unmarshal(raw, &curDoc) != nil {
			return false
		}
		awayWaits = curDoc.Waits
		if len(curDoc.Waits) == 0 {
			return true
		}
		// Detect premature reschedule (regression): wait released with a future deadline and no active claim.
		if claim, _ := curDoc.Waits[0]["claim"].(string); claim != "" {
			return false
		}
		atStr, _ := curDoc.Waits[0]["at"].(string)
		at, err := time.Parse(time.RFC3339Nano, atStr)
		return err == nil && at.After(checkStart)
	})
	if len(awayWaits) != 0 {
		cancel()
		<-done
		t.Fatalf("expected reconnect_confirm dropped while machine away, got %d rescheduled wait(s): %+v", len(awayWaits), awayWaits)
	}
	if delta := hub.judgeCalls.Load() - callsBefore; delta != 0 {
		cancel()
		<-done
		t.Fatalf("judged while machine away: delta=%d want 0", delta)
	}

	// Machine returns on connection 3 with closed transcript: settles and judges once.
	conn3 := time.Now().UTC().Add(time.Second)
	hub.setMachineErr("box", nil)
	hub.setConnectedAt("box", conn3)
	pDone3 := pDone
	pDone3.UpdatedAt, pDone3.Rev = conn3, 82
	hub.setSessions("box", pDone3)
	raw3, _ := json.Marshal(map[string]any{"sessions": []proto.Session{pDone3}})
	s.NodeEvent("box", "sessions.changed", raw3)

	waitSettleUntil(t, "settled once after machine returns on new connection", 5*time.Second, func() bool {
		cur := readStaleTodo(t, s, todoID)
		return cur.Supervision.ResumedAt == nil && cur.Supervision.State == "pending_review"
	})
	cancel()
	<-done

	if delta := hub.judgeCalls.Load() - callsBefore; delta != 1 {
		t.Fatalf("expected 1 judgment after machine return, got delta=%d", delta)
	}
}

// Nit 11: a transient session.get RPC error during ReconnectConfirm must NOT drop the wait;
// it must retain and reschedule the wait for retry rather than deleting it.
func TestRR3Nit11SessionReadErrorRetriesReconnectConfirm(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
	ctx := t.Context()

	runDoneCheck(t, s, todoID)
	waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
	})

	conn1 := time.Now().UTC().Add(-2 * time.Minute)
	hub.setConnectedAt("box", conn1)
	pWork := proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Codex parent", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app", UpdatedAt: conn1, Rev: 90,
	}
	hub.setSessions("box", pWork)
	raw1, _ := json.Marshal(map[string]any{"sessions": []proto.Session{pWork}})
	s.NodeEvent("box", "sessions.changed", raw1)
	waitSettleUntil(t, "round 2 resumed_at set", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
	})

	conn2 := time.Now().UTC()
	hub.setConnectedAt("box", conn2)
	hub.setItems(parentID, closedCodexItems(conn2, "nit11-end", "Done.")...)
	hub.failItemsCount.Store(1)
	pDone := proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Codex parent", Status: proto.StatusDone, State: proto.StateIdle, Cwd: "/code/app", UpdatedAt: conn2, Rev: 91,
	}
	hub.setSessions("box", pDone)
	raw2, _ := json.Marshal(map[string]any{"sessions": []proto.Session{pDone}})
	s.NodeEvent("box", "sessions.changed", raw2)

	var doc struct {
		Revision int64            `json:"revision"`
		Waits    []map[string]any `json:"waits"`
	}
	waitSettleUntil(t, "reconnect_confirm persisted", 3*time.Second, func() bool {
		var raw json.RawMessage
		ok, err := database.Setting(ctx, "assistant.delayed_waits", &raw)
		return err == nil && ok && json.Unmarshal(raw, &doc) == nil && len(doc.Waits) > 0
	})

	// Stop s, inject transient session.get RPC errors on s2 (without Devices so sessionState calls hub.DeviceCall).
	// Align linked_at to Postgres microsecond precision so receiptRecheckCurrent reaches runReconnectEndRecheck.
	s.Close()
	hub.failSessGetCnt.Store(10)
	checkStart := time.Now().UTC()
	for i := range doc.Waits {
		doc.Waits[i]["at"] = checkStart.Add(-time.Minute).Format(time.RFC3339Nano)
		if rec, _ := doc.Waits[i]["receipt"].(map[string]any); rec != nil {
			if la, _ := rec["linked_at"].(string); la != "" {
				if parsed, err := time.Parse(time.RFC3339Nano, la); err == nil {
					rec["linked_at"] = parsed.Truncate(time.Microsecond).Format(time.RFC3339Nano)
				}
			}
		}
	}
	if err := database.PutSetting(ctx, "assistant.delayed_waits", doc); err != nil {
		t.Fatal(err)
	}

	s2 := assistant.New(assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return database },
		Logf:  safeTestLogf(t),
	})
	t.Cleanup(s2.Close)
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s2.Run(runCtx)
	}()
	var afterWaits []map[string]any
	waitSettleUntil(t, "reconnect_confirm processed after transient session.get error", 5*time.Second, func() bool {
		if hub.failSessGetCnt.Load() == 10 {
			return false // session.get has not been attempted yet
		}
		var raw json.RawMessage
		if ok, err := database.Setting(ctx, "assistant.delayed_waits", &raw); err != nil || !ok {
			return false
		}
		var curDoc struct {
			Waits []map[string]any `json:"waits"`
		}
		if json.Unmarshal(raw, &curDoc) != nil {
			return false
		}
		afterWaits = curDoc.Waits
		if len(curDoc.Waits) == 0 {
			return true
		}
		if claim, _ := curDoc.Waits[0]["claim"].(string); claim != "" {
			return false
		}
		atStr, _ := curDoc.Waits[0]["at"].(string)
		at, err := time.Parse(time.RFC3339Nano, atStr)
		return err == nil && at.After(checkStart)
	})
	cancel()
	<-done
	if len(afterWaits) != 1 {
		t.Fatalf("expected reconnect_confirm retained and rescheduled after transient session.get error, got %d waits: %+v", len(afterWaits), afterWaits)
	}
}

// Nit 5: an unfresh/offline peer machine on a task must not block watchTurn from replaying an
// already-persisted untold turn signal for another reachable agent's completed turn.
func TestRR3Nit5WatchTurnUnfreshMachineDoesNotBlockSignalReplay(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
	ctx := t.Context()
	childID := "01a27901-box2-offline-peer"

	now := time.Now().UTC()
	linkSpawnedChild(t, s, todoID, "box2", childID, "Remote peer", "box/"+parentID)
	hub.setSessions("box", proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Codex parent", Status: proto.StatusDone, State: proto.StateIdle, Cwd: "/code/app",
		UpdatedAt: now, Rev: 15,
	})
	hub.setSessions("box2", proto.Session{
		SessionID: childID, MachineID: "box2", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Remote peer", Status: proto.StatusDone, State: proto.StateIdle, Cwd: "/code/app",
		UpdatedAt: now, Rev: 5,
	})
	hub.setItems(parentID, closedCodexItems(now, "nit5-done", "Parent finished.")...)
	// Stop s first, clear any queued relay/dedup, then seed an untold turn signal (sigUnjudged,
	// which only watchTurn -> replayTurnSignal can emit) and make box2 offline/unfresh while keeping
	// its retained row so watchTurn sees an unfresh peer.
	s.Close()
	_ = database.PutSetting(ctx, "assistant.relay", map[string]any{})
	_ = database.PutSetting(ctx, "assistant.supervision_dedup", map[string]any{})
	const uniqueDetail = "nit5-unique-untold-unjudged-signal"
	if err := database.PutSetting(ctx, "assistant.task_turns", map[string]any{
		"since": now.Add(-time.Hour).Format(time.RFC3339Nano),
		"turns": map[string]any{
			todoID: map[string]any{
				"machine": "box",
				"session": parentID,
				"key":     "nit5-done",
				"rev":     15,
				"seen":    now.Format(time.RFC3339Nano),
				"state":   "done",
				"work":    now.Add(-time.Minute).Format(time.RFC3339Nano),
				"at":      now.Format(time.RFC3339Nano),
				"receipt": true,
				"judged": map[string]any{
					"err": "judge unavailable before restart",
					"at":  now.Format(time.RFC3339Nano),
				},
				"signal": map[string]any{
					"kind":    "unjudged",
					"key":     "nit5-replay-key",
					"machine": "box",
					"detail":  uniqueDetail,
				},
			},
		},
	}); err != nil {
		t.Fatalf("seed untold turn signal: %v", err)
	}
	hub.setRetainedOffline("box2", true)
	hub.resumeFakeHub.mu.Lock()
	hub.resumeFakeHub.sends = nil
	hub.resumeFakeHub.mu.Unlock()

	baseDevs2 := &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub.settleIntegrationHub}
	s2 := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return database },
		Devices: &rrDevices{settleIntegrationDevices: baseDevs2, rr: hub},
		Logf:    safeTestLogf(t),
	})
	t.Cleanup(s2.Close)
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s2.Run(runCtx)
	}()
	// Assert that watchTurn actually replayed the seeded untold turn signal (key "nit5-replay-key"
	// queued/recorded and signal=unjudged with uniqueDetail delivered to the supervisor).
	foundSend, foundKey := false, false
	deadline := time.Now().Add(3 * time.Second)
	tk := time.NewTicker(15 * time.Millisecond)
	defer tk.Stop()
	for {
		hub.resumeFakeHub.mu.Lock()
		for _, m := range hub.resumeFakeHub.sends {
			b, _ := json.Marshal(m)
			if strings.Contains(string(b), "signal=unjudged") && strings.Contains(string(b), uniqueDetail) {
				foundSend = true
				break
			}
		}
		hub.resumeFakeHub.mu.Unlock()
		for _, settingKey := range []string{"assistant.relay", "assistant.supervision_dedup"} {
			var raw json.RawMessage
			if ok, err := database.Setting(ctx, settingKey, &raw); err == nil && ok && strings.Contains(string(raw), "nit5-replay-key") {
				foundKey = true
				break
			}
		}
		if (foundSend && foundKey) || !time.Now().Before(deadline) {
			break
		}
		<-tk.C
	}
	cancel()
	<-done
	if !foundSend || !foundKey {
		hub.resumeFakeHub.mu.Lock()
		b, _ := json.Marshal(hub.resumeFakeHub.sends)
		hub.resumeFakeHub.mu.Unlock()
		t.Fatalf("untold turn signal nit5-replay-key not replayed despite unfresh peer machine (foundSend=%v foundKey=%v); sends=%s", foundSend, foundKey, b)
	}
}
