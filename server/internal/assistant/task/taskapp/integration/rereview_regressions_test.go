package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

type rrHub struct {
	*settleIntegrationHub
	itemReads       atomic.Int32
	failItemsCount  atomic.Int32
	failSessGetCnt  atomic.Int32
	readSIDs        []string
	retainedMachine map[string]bool // machine is unreachable for RPC/Summary, but Sessions() still returns retained cached list
}

func newRRHub(t *testing.T, judgeReply string) *rrHub {
	t.Helper()
	return &rrHub{
		settleIntegrationHub: newSettleIntegrationHub(t, judgeReply),
		retainedMachine:      map[string]bool{},
	}
}

func (h *rrHub) setRetainedOffline(machine string, offline bool) {
	h.mu.Lock()
	if offline {
		h.retainedMachine[machine] = true
		h.errMachines[machine] = errors.New("node " + machine + " disconnected")
	} else {
		delete(h.retainedMachine, machine)
		delete(h.errMachines, machine)
	}
	h.mu.Unlock()
}

func (h *rrHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistantwire.DeviceSessionGet && h.failSessGetCnt.Add(-1) >= 0 {
		return nil, errors.New("transient session.get RPC error")
	}
	if p.Method == assistantwire.DeviceSessionItems {
		h.itemReads.Add(1)
		var args struct {
			SessionID string `json:"session_id"`
		}
		raw, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(raw, &args)
		h.mu.Lock()
		h.readSIDs = append(h.readSIDs, args.SessionID)
		h.mu.Unlock()
		if h.failItemsCount.Add(-1) >= 0 {
			return nil, errors.New("transient session.items read error")
		}
	}
	return h.settleIntegrationHub.DeviceCall(ctx, p)
}

type rrDevices struct {
	*settleIntegrationDevices
	rr *rrHub
}

func (d *rrDevices) Summary(id string) (devices.Summary, bool) {
	if !d.Has(id) {
		return devices.Summary{}, false
	}
	d.rr.mu.Lock()
	err := d.rr.errMachines[id]
	d.rr.mu.Unlock()
	return devices.Summary{ID: id, Name: id, Online: err == nil, Reachable: err == nil}, true
}

func (d *rrDevices) Shown(id string) (devices.Shown, bool) {
	if !d.Has(id) {
		return devices.Shown{}, false
	}
	d.rr.mu.Lock()
	err := d.rr.errMachines[id]
	d.rr.mu.Unlock()
	return devices.Shown{Listed: err == nil}, true
}

// Sessions mimics devices.Devices.Sessions: a disconnected node may still retain its last cached list.
func (d *rrDevices) Sessions(id string) ([]proto.Session, bool) {
	d.rr.listCalls.Add(1)
	if !d.Has(id) {
		return nil, false
	}
	d.rr.mu.Lock()
	retained := d.rr.retainedMachine[id]
	err := d.rr.errMachines[id]
	d.rr.mu.Unlock()
	if err != nil && !retained {
		return nil, false
	}
	d.rr.resumeFakeHub.mu.Lock()
	defer d.rr.resumeFakeHub.mu.Unlock()
	return append([]proto.Session(nil), d.rr.resumeFakeHub.sessions[id]...), true
}

func (d *rrDevices) Session(id, sid string) (proto.Session, bool) {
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

func (d *rrDevices) Call(ctx context.Context, id, method string, params any) (json.RawMessage, error) {
	raw, _ := json.Marshal(params)
	return d.rr.DeviceCall(ctx, assistant.DeviceCall{Device: id, Method: method, Params: raw})
}

func setupRRTaskWithDB(t *testing.T, withFleet bool) (*assistant.Service, *rrHub, *db.DB, string, string) {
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
	hub := newRRHub(t, `{"verdict":"done","reason":"all criteria verified"}`)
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
	hub.setItems(parentID, closedCodexItems(now, "turn-1", "Round 1 done.")...)

	opts := assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return database },
		Logf:  safeTestLogf(t),
	}
	if withFleet {
		baseDevs := &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub.settleIntegrationHub}
		opts.Devices = &rrDevices{settleIntegrationDevices: baseDevs, rr: hub}
	}
	s := assistant.New(opts)
	t.Cleanup(s.Close)
	if _, err := runToolOn(t, s, "server", "main0001", "agent_send", map[string]any{
		"machine": "box", "session_id": parentID, "text": "Fix the bug",
		"task": map[string]any{"title": "Fix bug", "done_when": []string{"tests pass"}},
	}); err != nil {
		t.Fatalf("agent_send adopt: %v", err)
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
	return s, hub, database, list.Todos[0].ID, parentID
}

func setupRRTask(t *testing.T, withFleet bool) (*assistant.Service, *rrHub, string, string) {
	s, hub, _, todoID, parentID := setupRRTaskWithDB(t, withFleet)
	return s, hub, todoID, parentID
}

func abortedCodexItems(now time.Time, id, partial string) []proto.Item {
	return []proto.Item{
		{ID: "u-" + id, Role: "user", Kind: proto.KindText, Text: "Finish the task", TS: now.Add(-2 * time.Second)},
		{ID: "a-" + id, Role: "assistant", Kind: proto.KindText, Text: partial, TS: now.Add(-time.Second)},
		{ID: "n-" + id, Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice, TS: now},
	}
}

// P0-A (reconnect): both parent and child working -> reconnect -> parent done+open, child history+closed.
// Child's verified close must NOT settle or judge parent's open turn.
func TestRRBothReconnectOpenParent(t *testing.T) {
	s, hub, todoID, parentID := setupRRTask(t, true)
	childID := "01a27901-both-child"

	runDoneCheck(t, s, todoID)
	waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
	})
	linkSpawnedChild(t, s, todoID, "box", childID, "Child worker", "box/"+parentID)
	callsBefore := hub.judgeCalls.Load()

	conn1 := time.Now().Add(-10 * time.Minute)
	hub.setConnectedAt("box", conn1)
	pWork := proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Codex parent", Status: proto.StatusWorking, State: proto.StateWorking,
		Cwd: "/code/app", UpdatedAt: conn1, Rev: 20,
	}
	cWork := proto.Session{
		SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Child worker", Status: proto.StatusWorking, State: proto.StateWorking,
		IsSubagent: true, ParentSessionID: parentID, Cwd: "/code/app", UpdatedAt: conn1, Rev: 5,
	}
	hub.setSessions("box", pWork, cWork)
	raw1, _ := json.Marshal(map[string]any{"sessions": []proto.Session{pWork, cWork}})
	s.NodeEvent("box", "sessions.changed", raw1)
	waitSettleUntil(t, "round 2 resumed_at set", 3*time.Second, func() bool {
		got := readStaleTodo(t, s, todoID)
		return got.Supervision != nil && got.Supervision.ResumedAt != nil
	})

	conn2 := time.Now().UTC()
	hub.setItems(parentID, openCodexItems(conn2, "Halfway through analysis")...)
	hub.setItems(childID, closedCodexItems(conn2, "child-closed-2", "Subagent finished.")...)
	hub.setConnectedAt("box", conn2)
	pDoneOpen := proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Codex parent", Status: proto.StatusDone, State: proto.StateUnread,
		Cwd: "/code/app", LastText: "Halfway through analysis", UpdatedAt: conn2, Rev: 21,
	}
	cHistClosed := proto.Session{
		SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_history",
		Title: "Child worker", Status: proto.StatusOffline, State: proto.StateOffline,
		IsSubagent: true, ParentSessionID: parentID, Cwd: "/code/app",
		Capabilities: &proto.SessionCapabilities{Read: true}, ReadOnlyReason: "Agent stopped",
		UpdatedAt: conn2, Rev: 6,
	}
	hub.setSessions("box", pDoneOpen, cHistClosed)
	readsBefore := hub.itemReads.Load()
	raw2, _ := json.Marshal(map[string]any{"sessions": []proto.Session{pDoneOpen, cHistClosed}})
	s.NodeEvent("box", "sessions.changed", raw2)
	waitSettleUntil(t, "reconnect batch inspected transcripts", 3*time.Second, func() bool {
		return hub.itemReads.Load() > readsBefore
	})
	s.Close()

	if delta := hub.judgeCalls.Load() - callsBefore; delta != 0 {
		t.Fatalf("delta=%d want 0; state=%+v", delta, readStaleTodo(t, s, todoID).Supervision)
	}
	if cur := readStaleTodo(t, s, todoID); cur.Supervision.ResumedAt == nil || cur.Supervision.State == "pending_review" {
		t.Fatalf("open parent falsely settled: %+v", cur.Supervision)
	}
}

// P0-A (non-reconnect): direct TurnEnded on parent while parent transcript is open and child is closed codex_history.
func TestRRSubagentDoneOpen(t *testing.T) {
	s, hub, todoID, parentID := setupRRTask(t, false)
	ctx := t.Context()
	childID := "01a27901-open-parent-direct"

	runDoneCheck(t, s, todoID)
	waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
	})
	linkSpawnedChild(t, s, todoID, "box", childID, "Closed child", "box/"+parentID)
	s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
	callsBefore := hub.judgeCalls.Load()

	t2 := time.Now().UTC()
	hub.setItems(parentID, openCodexItems(t2, "Partial parent reply without turn end")...)
	hub.setItems(childID, closedCodexItems(t2, "child-end", "Child done.")...)
	hub.setSessions("box",
		proto.Session{SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Codex parent", Status: proto.StatusDone, State: proto.StateUnread,
			Cwd: "/code/app", LastText: "Partial parent reply without turn end", UpdatedAt: t2, Rev: 25},
		proto.Session{SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_history",
			Title: "Closed child", Status: proto.StatusOffline, State: proto.StateOffline,
			IsSubagent: true, ParentSessionID: parentID, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true}, ReadOnlyReason: "Agent stopped",
			UpdatedAt: t2, Rev: 7},
	)
	readsBefore := hub.itemReads.Load()
	s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
	waitSettleUntil(t, "settle inspected parent transcript", 3*time.Second, func() bool {
		return hub.itemReads.Load() > readsBefore
	})
	s.Close()

	if delta := hub.judgeCalls.Load() - callsBefore; delta != 0 {
		t.Fatalf("delta=%d want 0; state=%+v", delta, readStaleTodo(t, s, todoID).Supervision)
	}
	if cur := readStaleTodo(t, s, todoID); cur.Supervision.ResumedAt == nil || cur.Supervision.State == "pending_review" {
		t.Fatalf("open parent turn falsely settled: %+v", cur.Supervision)
	}
}

// P0-B & R-1: a non-representative read-only codex_history child whose last turn aborted does not
// hold settle forever (parent's native close settles once and notes the aborted child), whereas a
// sole interrupted codex_history session must NOT settle as done.
func TestRRAbortedHistoryChildAndSingle(t *testing.T) {
	t.Run("non-representative aborted history child allows parent settle once", func(t *testing.T) {
		s, hub, todoID, parentID := setupRRTask(t, false)
		ctx := t.Context()
		childID := "01a27901-aborted-child"

		runDoneCheck(t, s, todoID)
		waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
		})
		linkSpawnedChild(t, s, todoID, "box", childID, "Aborted child", "box/"+parentID)
		s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
		callsBefore := hub.judgeCalls.Load()

		t2 := time.Now().UTC()
		hub.setItems(parentID, closedCodexItems(t2, "p-2", "Parent done.")...)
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
		waitSettleUntil(t, "round 2 settled despite non-representative aborted child", 5*time.Second, func() bool {
			cur := readStaleTodo(t, s, todoID)
			return cur.Supervision.ResumedAt == nil && cur.Supervision.State == "pending_review"
		})
		if delta := hub.judgeCalls.Load() - callsBefore; delta != 1 {
			t.Fatalf("expected 1 judgment, got delta=%d", delta)
		}
		hub.mu.Lock()
		lastJudge := ""
		if len(hub.judgeBodies) > 0 {
			lastJudge = hub.judgeBodies[len(hub.judgeBodies)-1]
		}
		hub.mu.Unlock()
		if !stringContains(lastJudge, "interrupted/aborted") {
			t.Fatalf("expected judge prompt to record aborted sub-agent, got: %s", lastJudge)
		}
	})

	t.Run("single history session interrupted does not judge", func(t *testing.T) {
		restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
		t.Cleanup(restore)

		s, hub, todoID, parentID := setupRRTask(t, false)
		ctx := t.Context()

		runDoneCheck(t, s, todoID)
		waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
		})
		s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
		callsBefore := hub.judgeCalls.Load()

		t2 := time.Now().UTC()
		hub.setItems(parentID, abortedCodexItems(t2, "single-aborted", "Interrupted halfway")...)
		hub.setSessions("box", proto.Session{
			SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_history",
			Title: "Codex parent", Status: proto.StatusOffline, State: proto.StateOffline, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true, Terminal: true}, ReadOnlyReason: "Agent stopped",
			UpdatedAt: t2, Rev: 32,
		})

		runSupervisionSweeps(t, s, hub.settleIntegrationHub, 4)

		if delta := hub.judgeCalls.Load() - callsBefore; delta != 0 {
			t.Fatalf("interrupted history session judged: delta=%d want 0", delta)
		}
		if cur := readStaleTodo(t, s, todoID); cur.Supervision.State == "pending_review" {
			t.Fatalf("interrupted history session entered pending_review: %+v", cur.Supervision)
		}
	})
}

// P0-C: disconnected machine retaining cached session list AND same-Rev new connection with open transcript.
func TestRRStaleProofAcrossDisconnectAndSameRevReconnect(t *testing.T) {
	t.Run("retained list on disconnected child machine must not settle and refusal must not claim all stopped", func(t *testing.T) {
		s, hub, todoID, parentID := setupRRTask(t, true)
		ctx := t.Context()
		childID := "01a27901-box2-child"

		runDoneCheck(t, s, todoID)
		waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
		})
		linkSpawnedChild(t, s, todoID, "box2", childID, "Remote child", "box/"+parentID)
		s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
		callsBefore := hub.judgeCalls.Load()

		t2 := time.Now().UTC()
		hub.setItems(childID, closedCodexItems(t2, "box2-closed-1", "Remote child closed.")...)
		hub.setSessions("box2", proto.Session{
			SessionID: childID, MachineID: "box2", Agent: "codex", SourceKind: "codex_history",
			Title: "Remote child", Status: proto.StatusOffline, State: proto.StateOffline,
			Cwd: "/code/app", Capabilities: &proto.SessionCapabilities{Read: true}, ReadOnlyReason: "Agent stopped",
			UpdatedAt: t2, Rev: 10,
		})
		hub.setSessions("box", proto.Session{
			SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Codex parent", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app", UpdatedAt: t2, Rev: 40,
		})
		// Warm up b.closed cache via a refused accept check while box2 is reachable.
		_, _ = runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
			"todo_id": todoID, "verdict": "accepted", "note": "warm", "checks": acceptChecks(),
		})

		// Now box2 disconnects, retaining its stale cached session list.
		hub.setRetainedOffline("box2", true)
		t3 := t2.Add(time.Second)
		hub.setItems(parentID, closedCodexItems(t3, "p-3", "Parent done.")...)
		hub.setSessions("box", proto.Session{
			SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Codex parent", Status: proto.StatusDone, State: proto.StateIdle, Cwd: "/code/app", UpdatedAt: t3, Rev: 41,
		})
		listsBefore := hub.listCalls.Load()
		s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
		waitSettleUntil(t, "settle inspected sessions with disconnected box2", 3*time.Second, func() bool {
			return hub.listCalls.Load() > listsBefore
		})

		if delta := hub.judgeCalls.Load() - callsBefore; delta != 0 {
			t.Fatalf("settled despite disconnected box2 retaining cached list: delta=%d", delta)
		}
		_, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
			"todo_id": todoID, "verdict": "accepted", "note": "LGTM", "checks": acceptChecks(),
		})
		if err == nil || !containsAll(err.Error(), "box2", "machine unreachable") {
			t.Fatalf("expected refusal naming unreachable box2, got: %v", err)
		}
		if containsAll(err.Error(), "all agents have stopped") {
			t.Fatalf("refusal contradicted itself by claiming all agents stopped while box2 unreachable: %v", err)
		}
	})

	t.Run("same Rev on new connection with open transcript must not reuse old closed proof", func(t *testing.T) {
		s, hub, todoID, parentID := setupRRTask(t, true)
		ctx := t.Context()
		childID := "01a27901-samerev-child"

		runDoneCheck(t, s, todoID)
		waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
		})
		linkSpawnedChild(t, s, todoID, "box", childID, "Child same rev", "box/"+parentID)
		s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
		callsBefore := hub.judgeCalls.Load()

		conn1 := time.Now().Add(-5 * time.Minute)
		hub.setConnectedAt("box", conn1)
		hub.setItems(childID, closedCodexItems(conn1, "c-closed-old", "Old closed.")...)
		pWork := proto.Session{
			SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Codex parent", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app", UpdatedAt: conn1, Rev: 50,
		}
		cOld := proto.Session{
			SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_history",
			Title: "Child same rev", Status: proto.StatusOffline, State: proto.StateOffline,
			Cwd: "/code/app", Capabilities: &proto.SessionCapabilities{Read: true}, ReadOnlyReason: "Agent stopped",
			UpdatedAt: conn1, Rev: 9,
		}
		hub.setSessions("box", pWork, cOld)
		raw1, _ := json.Marshal(map[string]any{"sessions": []proto.Session{pWork, cOld}})
		s.NodeEvent("box", "sessions.changed", raw1)
		// Warm up b.closed cache for childID at Rev: 9 on conn1.
		_, _ = runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
			"todo_id": todoID, "verdict": "accepted", "note": "warm", "checks": acceptChecks(),
		})

		// New connection conn2: child has SAME Rev: 9, newer UpdatedAt, and an OPEN transcript.
		conn2 := time.Now().UTC()
		hub.setConnectedAt("box", conn2)
		hub.setItems(childID, openCodexItems(conn2, "New open turn same byte size")...)
		hub.setItems(parentID, closedCodexItems(conn2, "p-closed-2", "Parent done.")...)
		pDone := proto.Session{
			SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Codex parent", Status: proto.StatusDone, State: proto.StateIdle, Cwd: "/code/app", UpdatedAt: conn2, Rev: 51,
		}
		cSameRevOpen := cOld
		cSameRevOpen.UpdatedAt = conn2
		hub.setSessions("box", pDone, cSameRevOpen)
		raw2, _ := json.Marshal(map[string]any{"sessions": []proto.Session{pDone, cSameRevOpen}})
		readsBefore := hub.itemReads.Load()
		s.NodeEvent("box", "sessions.changed", raw2)
		s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
		waitSettleUntil(t, "new connection re-read child transcript", 3*time.Second, func() bool {
			return hub.itemReads.Load() > readsBefore
		})
		s.Close()

		if delta := hub.judgeCalls.Load() - callsBefore; delta != 0 {
			t.Fatalf("reused stale closed proof across new connection with same Rev: delta=%d", delta)
		}
		if cur := readStaleTodo(t, s, todoID); cur.Supervision.ResumedAt == nil || cur.Supervision.State == "pending_review" {
			t.Fatalf("falsely settled with same-Rev open child: %+v", cur.Supervision)
		}
	})
}

// P1-D & Nit N1: starting sibling, queued parent, future wake, and usage-limit stop causes must block settle.
func TestRRSettleVetoesStartingQueuedWakeUsageLimit(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	now := time.Now().UTC()
	for _, tc := range []struct {
		name      string
		withChild bool
		edit      func(parent, child *proto.Session)
	}{
		{
			name:      "starting sibling (idle + Starting)",
			withChild: true,
			edit: func(_ *proto.Session, child *proto.Session) {
				child.SourceKind = ""
				child.Status, child.State, child.Starting = proto.StatusIdle, proto.StateIdle, true
			},
		},
		{
			name:      "queued parent input",
			withChild: false,
			edit: func(parent, _ *proto.Session) {
				parent.Queued = []string{"Follow-up instruction"}
			},
		},
		{
			name:      "future wake waiting on agent",
			withChild: false,
			edit: func(parent, _ *proto.Session) {
				parent.Work = &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitAgent, WakeAt: now.Add(time.Hour)}
			},
		},
		{
			name:      "usage limit codex_history child",
			withChild: true,
			edit: func(_ *proto.Session, child *proto.Session) {
				child.Capabilities = &proto.SessionCapabilities{Read: true, StopCause: proto.StopUsageLimit}
			},
		},
		{
			name:      "terminal read-only usage limit child",
			withChild: true,
			edit: func(_ *proto.Session, child *proto.Session) {
				child.SourceKind = ""
				child.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopUsageLimit}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub, todoID, parentID := setupRRTask(t, true)
			ctx := t.Context()

			runDoneCheck(t, s, todoID)
			waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
			})
			childID := "01a27901-veto-child"
			if tc.withChild {
				linkSpawnedChild(t, s, todoID, "box", childID, "Veto child", "box/"+parentID)
			}
			s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
			callsBefore := hub.judgeCalls.Load()

			t2 := time.Now().UTC()
			hub.setItems(parentID, closedCodexItems(t2, "p-veto", "Parent done.")...)
			hub.setItems(childID, closedCodexItems(t2, "c-veto", "Child done.")...)
			parent := proto.Session{
				SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
				Title: "Codex parent", Status: proto.StatusDone, State: proto.StateIdle, Cwd: "/code/app",
				LastText: "Parent done.", UpdatedAt: t2, Rev: 60,
			}
			child := proto.Session{
				SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_history",
				Title: "Veto child", Status: proto.StatusOffline, State: proto.StateOffline,
				IsSubagent: true, ParentSessionID: parentID, Cwd: "/code/app",
				Capabilities: &proto.SessionCapabilities{Read: true}, ReadOnlyReason: "Agent stopped",
				UpdatedAt: t2, Rev: 12,
			}
			tc.edit(&parent, &child)
			if tc.withChild {
				hub.setSessions("box", parent, child)
			} else {
				hub.setSessions("box", parent)
			}
			s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})

			runSupervisionSweeps(t, s, hub.settleIntegrationHub, 4)

			if delta := hub.judgeCalls.Load() - callsBefore; delta != 0 {
				t.Fatalf("%s: veto bypassed and judge ran %d times", tc.name, delta)
			}
			if cur := readStaleTodo(t, s, todoID); cur.Supervision.ResumedAt == nil || cur.Supervision.State == "pending_review" {
				t.Fatalf("%s: falsely settled: %+v", tc.name, cur.Supervision)
			}
		})
	}
}

// P0-A2: after a first session.items read failure on reconnect, the persisted delayed retry must
// re-verify the same connection and native turn end rather than falling through to ordinary settle.
func TestRRReadFailureToOpenReconnectPG(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
	ctx := t.Context()

	runDoneCheck(t, s, todoID)
	waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
	})
	callsBefore := hub.judgeCalls.Load()

	conn1 := time.Now().Add(-10 * time.Minute)
	hub.setConnectedAt("box", conn1)
	pWork := proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Codex parent", Status: proto.StatusWorking, State: proto.StateWorking,
		Cwd: "/code/app", UpdatedAt: conn1, Rev: 80,
	}
	hub.setSessions("box", pWork)
	raw1, _ := json.Marshal(map[string]any{"sessions": []proto.Session{pWork}})
	s.NodeEvent("box", "sessions.changed", raw1)
	waitSettleUntil(t, "round 2 resumed_at set", 3*time.Second, func() bool {
		got := readStaleTodo(t, s, todoID)
		return got.Supervision != nil && got.Supervision.ResumedAt != nil
	})

	// Reconnect: inject 1 read failure on session.items, subsequent reads return an open turn.
	conn2 := time.Now().UTC()
	hub.setConnectedAt("box", conn2)
	hub.setItems(parentID, openCodexItems(conn2, "Still halfway after reconnect")...)
	hub.failItemsCount.Store(1)
	readsBefore := hub.itemReads.Load()
	pDone := proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Codex parent", Status: proto.StatusDone, State: proto.StateUnread,
		Cwd: "/code/app", LastText: "Still halfway after reconnect", UpdatedAt: conn2, Rev: 81,
	}
	hub.setSessions("box", pDone)
	raw2, _ := json.Marshal(map[string]any{"sessions": []proto.Session{pDone}})
	s.NodeEvent("box", "sessions.changed", raw2)

	// Wait for the durable reconnect_confirm delayed wait to be persisted in Postgres.
	var doc struct {
		Revision int64            `json:"revision"`
		Waits    []map[string]any `json:"waits"`
	}
	waitSettleUntil(t, "reconnect_confirm delayed wait persisted", 3*time.Second, func() bool {
		var raw json.RawMessage
		ok, err := database.Setting(ctx, "assistant.delayed_waits", &raw)
		if err != nil || !ok || json.Unmarshal(raw, &doc) != nil {
			return false
		}
		for _, w := range doc.Waits {
			if rec, _ := w["receipt"].(map[string]any); rec != nil && rec["reconnect_confirm"] == true {
				return true
			}
		}
		return false
	})

	// Stop the first service before restoring on s2 so only s2's reconnect_confirm recheck executes the retry read.
	s.Close()
	readsBeforeRecheck := hub.itemReads.Load()

	// Backdate the persisted wait so a restarted service immediately claims and executes the reconnect retry.
	for i := range doc.Waits {
		doc.Waits[i]["at"] = time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
	}
	if err := database.PutSetting(ctx, "assistant.delayed_waits", doc); err != nil {
		t.Fatal(err)
	}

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
	// Wait for the restored reconnect_confirm retry to execute and complete (waits emptied).
	waitSettleUntil(t, "reconnect_confirm retry completed", 5*time.Second, func() bool {
		var raw json.RawMessage
		if ok, err := database.Setting(ctx, "assistant.delayed_waits", &raw); err != nil || !ok {
			return false
		}
		var curDoc struct {
			Waits []map[string]any `json:"waits"`
		}
		return json.Unmarshal(raw, &curDoc) == nil && len(curDoc.Waits) == 0
	})
	cancel()
	<-done
	runSupervisionSweeps(t, s2, hub.settleIntegrationHub, 2)

	if readsDuringRecheck := hub.itemReads.Load() - readsBeforeRecheck; readsDuringRecheck < 1 {
		t.Fatalf("expected reconnect_confirm recheck itself to read open transcript (readsDuringRecheck=%d, want >= 1)", readsDuringRecheck)
	}
	if reads := hub.itemReads.Load() - readsBefore; reads < 2 {
		t.Fatalf("expected retry to re-read transcript (reads=%d, want >= 2)", reads)
	}
	if delta := hub.judgeCalls.Load() - callsBefore; delta != 0 {
		t.Fatalf("delayed reconnect retry falsely judged open turn: delta=%d want 0", delta)
	}
	if cur := readStaleTodo(t, s2, todoID); cur.Supervision.ResumedAt == nil || cur.Supervision.State == "pending_review" {
		t.Fatalf("delayed reconnect retry mutated supervision on open turn: %+v", cur.Supervision)
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if !stringContains(s, sub) {
			return false
		}
	}
	return true
}

func stringContains(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexString(s, sub) >= 0)
}

func indexString(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
