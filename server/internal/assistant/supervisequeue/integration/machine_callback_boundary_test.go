package integration_test

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestCallBoundaryForcesMachineCallbackInterject pins the send-boundary
// overwrite from review finding P1-1: a scheduled/machine resume may have the
// legacy interject_background=true pre-stamped, but the manager-attested
// callback marker plus the owner-turn guard must force it false at the single
// Service.call boundary. Owner sends and owner page taps keep their value.
func TestCallBoundaryForcesMachineCallbackInterject(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
	st := newSetupTestStore()
	hub := newSetupTestHub(clock)
	hub.sessions = []proto.Session{
		{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking},
	}
	st.seedSetting("assistant", map[string]any{
		"machine_id":                    "server",
		"main":                          "conv1",
		"interject_background":          true,
		"relay_no_interrupt_owner_turn": true,
	})
	svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Modules: nil, RelayNow: clock.Now, Logf: func(string, ...any) {}})
	ctx := context.Background()
	svc.UserSpoke(ctx, assistant.SessionRef{MachineID: "server", SessionID: "conv1"})

	// Machine scheduled resume: sendModel pre-stamped the legacy true; the
	// boundary must overwrite it to false even though the key was present.
	machineParams := map[string]any{
		"session_id": "conv1", "text": "scheduled follow-up", "resume_only": true,
		"task_execution": true, "interject_background": true,
	}
	if err := svc.Call(ctx, "server", assistant.DeviceAssistantSend, machineParams, nil); err != nil {
		t.Fatal(err)
	}
	if machineParams["interject_background"] != false {
		t.Fatalf("machine callback must be forced false, got %v", machineParams["interject_background"])
	}

	// Owner fresh send without a machine marker keeps the legacy default true.
	ownerParams := map[string]any{"session_id": "conv1", "text": "my message"}
	if err := svc.Call(ctx, "server", assistant.DeviceAssistantSend, ownerParams, nil); err != nil {
		t.Fatal(err)
	}
	if ownerParams["interject_background"] != true {
		t.Fatalf("owner send must keep legacy true, got %v", ownerParams["interject_background"])
	}

	// Owner page/view tap carries resume_only but no machine marker; its
	// explicit value is never overwritten.
	tapParams := map[string]any{"session_id": "conv1", "text": "tap", "resume_only": true, "interject_background": true}
	if err := svc.Call(ctx, "server", assistant.DeviceSessionSendOnce, tapParams, nil); err != nil {
		t.Fatal(err)
	}
	if tapParams["interject_background"] != true {
		t.Fatalf("owner tap must keep explicit true, got %v", tapParams["interject_background"])
	}

	// The node actually received the resolved values in order.
	attempts := hub.attemptsFor("conv1")
	if len(attempts) < 3 {
		t.Fatalf("expected 3 node sends, got %d", len(attempts))
	}
	if attempts[0].Interject != false {
		t.Fatalf("machine callback node param = %v, want false", attempts[0].Interject)
	}
	if attempts[1].Interject != true {
		t.Fatalf("owner send node param = %v, want true", attempts[1].Interject)
	}
	if attempts[2].Interject != true {
		t.Fatalf("owner tap node param = %v, want true", attempts[2].Interject)
	}
}
