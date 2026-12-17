package integration_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// TestDequeuedSteerTimeoutMarksRetryNoSecondEsc exercises review finding P1-4
// through the real durable relay queue: the first dequeue send gets a
// steer_timeout, the head is persisted with interrupt_attempted=true, and the
// backoff-expired dequeue retry pins interject_background=false so no second
// Escape can be sent even with the legacy switch on and the new guard off.
func TestDequeuedSteerTimeoutMarksRetryNoSecondEsc(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
	st := newSetupTestStore()
	hub := newSetupTestHub(clock)
	const conv = "conv_steer_q6"
	hub.sessions = []proto.Session{
		{SessionID: conv, MachineID: "server", Assistant: true, Status: proto.StatusIdle},
	}
	st.seedSetting("assistant", map[string]any{
		"machine_id":           "server",
		"main":                 conv,
		"interject_background": true, // legacy switch ON; guard left off
	})
	now := clock.Now()
	st.seedSetting(relaySettingKey, map[string]any{
		"queue": map[string]any{conv: []map[string]any{{
			"from": "conv2", "from_title": "Planning", "tool": "conversation_send",
			"text": "decision?", "at": now, "queued_at": now, "interject": true,
		}}},
	})
	hub.setFail(conv, &rpc.Error{Code: "steer_timeout", Message: "steer timeout"})

	svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Modules: nil, RelayNow: clock.Now, Logf: func(string, ...any) {}})
	ctx := context.Background()
	trigger := func() {
		svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
	}
	trigger()
	waitUntil(t, "first steer_timeout attempt", func() bool { return hub.attemptCount(conv) == 1 })
	waitUntil(t, "interrupt_attempted persisted on queue head", func() bool {
		heads := savedQueueHeads(st, conv)
		return len(heads) == 1 && heads[0]["interrupt_attempted"] == true
	})

	first := hub.attemptsFor(conv)
	if len(first) != 1 || first[0].Interject != true {
		t.Fatalf("first attempt interject=%v, want true (legacy)", first)
	}

	// Recovery succeeds; advance past the 30s relay backoff and re-trigger the
	// dequeue path. The persisted mark must pin the retry to false.
	hub.setFail(conv, nil)
	clock.Advance(31 * time.Second)
	trigger()
	waitUntil(t, "retry delivered", func() bool {
		return hub.attemptCount(conv) == 2 && len(hub.deliveredTo(conv)) == 1
	})
	attempts := hub.attemptsFor(conv)
	if len(attempts) != 2 {
		t.Fatalf("expected 2 attempts, got %d", len(attempts))
	}
	if attempts[1].Interject != false {
		t.Fatalf("retry interject=%v, want false from persisted interrupt_attempted", attempts[1].Interject)
	}
	if raw := st.rawSetting(relaySettingKey); !json.Valid(raw) {
		t.Fatalf("relay setting not valid JSON after retry: %s", raw)
	}
}
