package integration_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// q2Hub wraps the backlog setup hub so the A2A loop's Hello carries urgent
// interrupt enabled and session.interrupt calls are counted.
type q2Hub struct {
	*setupTestHub
	mu         sync.Mutex
	interrupts int
}

func (h *q2Hub) Hello(ctx context.Context) (assistant.Hello, error) {
	hello, err := h.setupTestHub.Hello(ctx)
	hello.Agents.A2A = assistantwire.A2AConfig{UrgentInterrupt: true}
	return hello, err
}

func (h *q2Hub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == "session.interrupt" {
		h.mu.Lock()
		h.interrupts++
		h.mu.Unlock()
		return json.Marshal(map[string]any{"ok": true})
	}
	return h.setupTestHub.DeviceCall(ctx, call)
}

func (h *q2Hub) interruptCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.interrupts
}

// q2A2AStore serves the A2A loop's claim/list reads from seeded rows and
// records whether the blocked task was ever updated with a preempt mark.
type q2A2AStore struct {
	*setupTestStore
	mu             sync.Mutex
	claimCalls     int
	updates        int
	urgent         db.A2ARow
	workingSibling db.A2ARow
}

func (s *q2A2AStore) A2ACreate(context.Context, db.A2ARow) (*db.A2ARow, error) {
	return nil, nil
}
func (s *q2A2AStore) A2ARequest(context.Context, string, string) (*db.A2ARow, error) {
	return nil, nil
}
func (s *q2A2AStore) A2AGet(_ context.Context, id string) (*db.A2ARow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == s.urgent.ID {
		r := s.urgent
		return &r, nil
	}
	return nil, nil
}
func (s *q2A2AStore) A2AList(_ context.Context, _, _, _, _, state string, _ string, _ bool, _ *time.Time, _ int) ([]db.A2ARow, error) {
	if state == "working" {
		return []db.A2ARow{s.workingSibling}, nil
	}
	return nil, nil
}
func (s *q2A2AStore) A2ACount(context.Context, string, string, string, string, string, *time.Time) (int, error) {
	return 1, nil
}
func (s *q2A2AStore) A2AUpdate(_ context.Context, row *db.A2ARow, _ time.Time, _ *time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.updates++
	if row.ID == s.urgent.ID {
		s.urgent = *row
	}
	return true, nil
}

var _ interface {
	A2AClaim(context.Context, int) ([]db.A2ARow, error)
} = (*q2A2AStore)(nil)

func (s *q2A2AStore) A2AClaim(_ context.Context, _ int) ([]db.A2ARow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.claimCalls++
	return []db.A2ARow{s.urgent}, nil
}
func (s *q2A2AStore) A2AReady(context.Context, string, string) error { return nil }
func (s *q2A2AStore) A2ADispatches(context.Context, string, string, string, time.Time) ([]db.A2ARow, error) {
	return nil, nil
}
func (s *q2A2AStore) A2ALaunchesForTargets(context.Context, string, []string) ([]db.A2ARow, error) {
	return nil, nil
}

func (s *q2A2AStore) claimCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.claimCalls
}

func (s *q2A2AStore) updateCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.updates
}

func (s *q2A2AStore) preempted() (time.Time, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var body struct {
		PreemptedAt time.Time `json:"preempted_at"`
		Events      []struct {
			DeliveryReason string `json:"delivery_reason"`
		} `json:"events"`
	}
	_ = json.Unmarshal(s.urgent.Body, &body)
	reason := ""
	if len(body.Events) > 0 {
		reason = body.Events[0].DeliveryReason
	}
	return body.PreemptedAt, reason
}

// TestA2AProcessQueuedGuardBlocksPreemptMark drives the real A2A delivery loop
// through the public Run entry. With the owner-turn guard on and an owner turn
// active on the worker session, the urgent interrupt task must be rejected at
// the final same-turn gate: zero session.interrupt calls, no PreemptedAt and no
// interrupted waiting reason persisted (#33624 review P1-1 A2A ordering).
func TestA2AProcessQueuedGuardBlocksPreemptMark(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
	base := newSetupTestStore()
	st := &q2A2AStore{setupTestStore: base}
	hub := &q2Hub{setupTestHub: newSetupTestHub(clock)}
	const worker = "worker-q2"
	hub.sessions = []proto.Session{
		{SessionID: worker, MachineID: "server", Assistant: true, Status: proto.StatusWorking, Agent: "claude"},
	}
	on := true
	st.seedSetting("assistant", map[string]any{
		"machine_id":                    "server",
		"main":                          "main-q2",
		"relay_no_interrupt_owner_turn": on,
	})

	urgentBody, err := json.Marshal(map[string]any{
		"interrupt": true, "priority": "p0",
		"events": []map[string]any{{"seq": 1, "kind": "message", "delivery": "queued", "at": clock.Now()}},
	})
	if err != nil {
		t.Fatal(err)
	}
	st.urgent = db.A2ARow{
		ID: "urg-q2", Owner: "owner", Request: "req-q2",
		TargetMachine: "server", TargetSession: worker,
		SourceMachine: "server", SourceSession: "main-q2",
		State: "queued", Revision: 1, Body: urgentBody,
	}
	siblingBody, _ := json.Marshal(map[string]any{"priority": "normal"})
	st.workingSibling = db.A2ARow{
		ID: "norm-q2", State: "working",
		TargetMachine: "server", TargetSession: worker, Body: siblingBody,
	}

	svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, RelayNow: clock.Now, Logf: t.Logf})
	ctx := context.Background()
	svc.UserSpoke(ctx, assistant.SessionRef{MachineID: "server", SessionID: worker})

	runCtx, cancel := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() { defer close(stopped); svc.Run(runCtx) }()
	defer func() { cancel(); <-stopped }()

	waitUntil(t, "a2a loop claimed the urgent task", func() bool { return st.claimCount() >= 1 })
	// A2AClaim is called again only after the first claim's worker group has
	// fully joined (a2aLoop's workers.Wait), so the second claim is a
	// happens-before proof that the final same-turn gate and every write after
	// it have settled for the first processing pass. No fixed sleep is used.
	waitUntil(t, "first claim worker group settled", func() bool { return st.claimCount() >= 2 })

	if n := hub.interruptCount(); n != 0 {
		t.Fatalf("guard blocked but session.interrupt called %d times", n)
	}
	if u := st.updateCount(); u != 0 {
		t.Fatalf("blocked preempt must not persist any A2A row update, got %d", u)
	}
	preemptedAt, reason := st.preempted()
	if !preemptedAt.IsZero() {
		t.Fatalf("blocked preempt must not persist PreemptedAt, got %v", preemptedAt)
	}
	if reason == relaypriority.TurnInterruptedWaitingReason {
		t.Fatal("blocked preempt must not record the interrupted waiting reason")
	}
}
