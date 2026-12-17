package convswitch_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestFollowHandoffsHoldAFailedTargetForAWhile(t *testing.T) {
	var f convswitch.FollowHandoffs
	now := time.Unix(1000, 0)
	if f.Held("s", "codex", now) {
		t.Fatal("held before any failure")
	}
	f.Note("s", "codex", now, true)
	if !f.Held("s", "codex", now.Add(convswitch.FollowHandoffRetry-time.Second)) {
		t.Fatal("a failed handoff is tried again at once")
	}
	if f.Held("s", "claude", now) {
		t.Fatal("another target is held back too")
	}
	if f.Held("s", "codex", now.Add(convswitch.FollowHandoffRetry)) {
		t.Fatal("held past the retry window")
	}
	f.Note("s", "codex", now, false)
	if f.Held("s", "codex", now) {
		t.Fatal("a success did not forget the failure")
	}
}

func testSegment(id string, ordinal int, machine, sid, engine, launcher, state string) logwire.Segment {
	var s logwire.Segment
	s.ID, s.Ordinal, s.MachineID, s.SessionID = id, ordinal, machine, sid
	s.Engine, s.Launcher, s.State = engine, launcher, state
	return s
}

func TestPlanFollowHandoffMultiStageUsesActiveSegmentNotRoot(t *testing.T) {
	now := time.Unix(2000, 0)
	agents := func(_ string, l string) string { return l }

	t.Run("root is agy runtime, active segment 2 is claude on worker-b -> default agy hands off", func(t *testing.T) {
		rootRow := proto.Session{
			SessionID: "lead-multi", MachineID: "server", Assistant: true,
			Agent: "agy", Launcher: "agy", SourceKind: proto.SourceRuntime, SourceInstanceID: "agy",
		}
		lc := &db.LogicalConversation{
			MachineID: "server", SessionID: "lead-multi", Epoch: 2,
			Segments: []logwire.Segment{
				testSegment("seg-1", 1, "server", "lead-multi", "agy|runtime:agy", "agy", "retired"),
				testSegment("seg-2", 2, "worker-b", "phys-claude", "claude", "claude", "active"),
			},
		}
		req, ok := convswitch.PlanFollowHandoff("server", "lead-multi", rootRow, true, lc,
			assistantwire.ModelBinding{Provider: "launcher.agy", Model: "gemini-4-neon", Effort: "high"},
			true, now, nil, agents)
		if !ok {
			t.Fatal("expected multi-stage handoff from active claude segment to agy")
		}
		if req.ExpectedEpoch != 2 || req.MachineID != "worker-b" || req.Launcher != "agy" || req.Model != "gemini-4-neon" || req.Effort != "high" || !req.FollowsDefault {
			t.Fatalf("unexpected request: %+v", req)
		}
	})

	t.Run("root is claude, active segment 2 is agy runtime -> default codex hands off", func(t *testing.T) {
		rootRow := proto.Session{SessionID: "lead-multi", MachineID: "server", Assistant: true, Agent: "claude", Launcher: "claude"}
		lc := &db.LogicalConversation{
			MachineID: "server", SessionID: "lead-multi", Epoch: 2,
			Segments: []logwire.Segment{
				testSegment("seg-1", 1, "server", "lead-multi", "claude", "claude", "retired"),
				testSegment("seg-2", 2, "server", "phys-agy", "agy|runtime:agy", "agy", "active"),
			},
		}
		req, ok := convswitch.PlanFollowHandoff("server", "lead-multi", rootRow, true, lc,
			assistantwire.ModelBinding{Provider: "launcher.codex", Model: "gpt-5"},
			true, now, nil, agents)
		if !ok {
			t.Fatal("expected multi-stage handoff from active agy segment to codex")
		}
		if req.ExpectedEpoch != 2 || req.Launcher != "codex" || !req.FollowsDefault {
			t.Fatalf("unexpected request: %+v", req)
		}
	})

	t.Run("active switch in flight or deleted suppresses duplicate handoff", func(t *testing.T) {
		lc := &db.LogicalConversation{
			MachineID: "server", SessionID: "lead-multi", Epoch: 2,
			Switch: &db.ConversationSwitch{OperationID: "in-flight", Phase: "preparing"},
			Segments: []logwire.Segment{
				testSegment("seg-2", 2, "server", "phys-claude", "claude", "claude", "active"),
			},
		}
		if _, ok := convswitch.PlanFollowHandoff("server", "lead-multi", proto.Session{}, false, lc,
			assistantwire.ModelBinding{Provider: "launcher.agy"}, true, now, nil, agents); ok {
			t.Fatal("must not start a second switch while one is in flight")
		}
		lc.Switch = nil
		lc.Deleted = true
		if _, ok := convswitch.PlanFollowHandoff("server", "lead-multi", proto.Session{}, false, lc,
			assistantwire.ModelBinding{Provider: "launcher.agy"}, true, now, nil, agents); ok {
			t.Fatal("must not start a switch on a deleted conversation")
		}
	})
}

func TestPlanFollowHandoffSupportsRuntimeBidirectionalAndRejectsExternal(t *testing.T) {
	now := time.Unix(3000, 0)
	agents := func(_ string, l string) string {
		if proto.IsExternalLauncher(l) {
			return "claude"
		}
		return l
	}

	agyRow := proto.Session{
		SessionID: "chat-agy", MachineID: "server", Assistant: true,
		Agent: "agy", Launcher: "agy", SourceKind: proto.SourceRuntime, SourceInstanceID: "agy",
	}
	for _, target := range []string{"claude", "codex"} {
		req, ok := convswitch.PlanFollowHandoff("server", "chat-agy", agyRow, true, nil,
			assistantwire.ModelBinding{Provider: "launcher." + target}, true, now, nil, agents)
		if !ok || req.Launcher != target || req.ExpectedEpoch != 1 || !req.FollowsDefault {
			t.Fatalf("agy -> %s: ok=%v req=%+v", target, ok, req)
		}
	}

	for _, src := range []string{"claude", "codex"} {
		row := proto.Session{SessionID: "chat-" + src, MachineID: "server", Assistant: true, Agent: src, Launcher: src}
		req, ok := convswitch.PlanFollowHandoff("server", row.SessionID, row, true, nil,
			assistantwire.ModelBinding{Provider: "launcher.agy"}, true, now, nil, agents)
		if !ok || req.Launcher != "agy" || !req.FollowsDefault {
			t.Fatalf("%s -> agy: ok=%v req=%+v", src, ok, req)
		}
	}

	// Unidentified runtime (empty agent) must stay rejected.
	unknownRT := proto.Session{SessionID: "chat-rt", MachineID: "server", Assistant: true, Launcher: "custom-rt", SourceKind: proto.SourceRuntime}
	if _, ok := convswitch.PlanFollowHandoff("server", "chat-rt", unknownRT, true, nil,
		assistantwire.ModelBinding{Provider: "launcher.claude"}, true, now, nil, agents); ok {
		t.Fatal("unidentified runtime source must not hand off")
	}

	// External adapters must stay rejected as source, target, or segment.
	extName := proto.ExternalLauncherName("adapter", "demo")
	extRow := proto.Session{SessionID: "chat-ext", MachineID: "server", Assistant: true, Agent: "claude", Launcher: extName}
	if _, ok := convswitch.PlanFollowHandoff("server", "chat-ext", extRow, true, nil,
		assistantwire.ModelBinding{Provider: "launcher.codex"}, true, now, nil, agents); ok {
		t.Fatal("external source launcher must not hand off")
	}
	if _, ok := convswitch.PlanFollowHandoff("server", "chat-agy", agyRow, true, nil,
		assistantwire.ModelBinding{Provider: "launcher." + extName}, true, now, nil, agents); ok {
		t.Fatal("external target launcher must not hand off")
	}
	extSeg := &db.LogicalConversation{
		MachineID: "server", SessionID: "chat-ext-seg", Epoch: 2,
		Segments: []logwire.Segment{
			testSegment("seg-2", 2, "server", "phys-ext", "claude|external:"+extName, extName, "active"),
		},
	}
	if _, ok := convswitch.PlanFollowHandoff("server", "chat-ext-seg", proto.Session{}, false, extSeg,
		assistantwire.ModelBinding{Provider: "launcher.codex"}, true, now, nil, agents); ok {
		t.Fatal("external active segment must not hand off")
	}

	// Missing owner message content must not trigger a handoff.
	if _, ok := convswitch.PlanFollowHandoff("server", "chat-agy", agyRow, true, nil,
		assistantwire.ModelBinding{Provider: "launcher.claude"}, false, now, nil, agents); ok {
		t.Fatal("empty content must not hand off")
	}

	// FollowHandoffEndedTarget parses FollowsDefault requests only.
	rawFollow, _ := json.Marshal(convswitch.LogicalSwitchRequest{Launcher: "agy", FollowsDefault: true})
	if target, ok := convswitch.FollowHandoffEndedTarget(&db.ConversationSwitch{Request: rawFollow}); !ok || target != "agy" {
		t.Fatalf("FollowHandoffEndedTarget = %q, %v; want agy, true", target, ok)
	}
	rawManual, _ := json.Marshal(convswitch.LogicalSwitchRequest{Launcher: "agy"})
	if _, ok := convswitch.FollowHandoffEndedTarget(&db.ConversationSwitch{Request: rawManual}); ok {
		t.Fatal("manual switch should not be reported as a follow handoff")
	}
}

func TestPlanLogicalLeadPin(t *testing.T) {
	agents := func(_ string, l string) string {
		switch l {
		case "claude", "claude-work", "hosted-claude":
			return "claude"
		case "agy", "codex":
			return l
		}
		return ""
	}
	sameEngine := func(_ string, l string) (string, error) {
		if l == "hosted-claude" {
			return "claude|runtime:other", nil
		}
		return "claude", nil
	}

	if pick, ok := convswitch.PlanLogicalLeadPin("server", "worker-b", "claude", "claude", "", "claude-work", "claude-pinned", "high", agents, sameEngine, nil); !ok ||
		pick.MachineID != "worker-b" || pick.Launcher != "claude-work" || pick.Model != "claude-pinned" || pick.Effort != "high" {
		t.Fatalf("same-engine pin = %+v, %v", pick, ok)
	}
	if _, ok := convswitch.PlanLogicalLeadPin("server", "server", "claude", "claude", "own-model", "claude", "claude-pinned", "", agents, sameEngine, nil); ok {
		t.Fatal("segment with own model must not be overridden by direction pin")
	}
	if _, ok := convswitch.PlanLogicalLeadPin("server", "server", "claude", "claude", "", "codex", "gpt-5", "", agents, sameEngine, nil); ok {
		t.Fatal("cross-engine pin must not apply to active claude segment")
	}
	if _, ok := convswitch.PlanLogicalLeadPin("server", "server", "claude", "claude", "", "hosted-claude", "claude-pinned", "", agents, sameEngine, nil); ok {
		t.Fatal("different runtime connection must not apply as same-engine pin")
	}
	extName := proto.ExternalLauncherName("adapter", "demo")
	if _, ok := convswitch.PlanLogicalLeadPin("server", "server", extName, "claude|external:"+extName, "", "claude", "claude-pinned", "", agents, sameEngine, nil); ok {
		t.Fatal("external segment must not apply direction pin")
	}
	// A pin out of the segment's managed private profile is skipped like one of another engine; one inside it applies.
	claudeAll := func(string, string) string { return "claude" }
	leaves := func(from, to string) bool { return from == "gw-key" && to != "gw-key" && to != "gw-key-2" }
	if _, ok := convswitch.PlanLogicalLeadPin("server", "server", "gw-key", "claude", "", "claude", "", "", claudeAll, sameEngine, leaves); ok {
		t.Fatal("pin out of the managed profile must not apply to the active segment")
	}
	if pick, ok := convswitch.PlanLogicalLeadPin("server", "server", "gw-key", "claude", "", "gw-key-2", "", "high", claudeAll, sameEngine, leaves); !ok || pick.Launcher != "gw-key-2" {
		t.Fatalf("pin inside the managed profile = %+v, %v", pick, ok)
	}
}

func TestPlanLeadPinSkipsAPinOutOfTheManagedProfile(t *testing.T) {
	agents := func(_ string, l string) string { return "claude" }
	leaves := func(from, to string) bool { return from == "gw-key" && to == "claude" }
	row := proto.Session{Agent: "claude", Launcher: "gw-key"}
	if _, ok := convswitch.PlanLeadPin("server", "", row, true, "claude", "", "", agents, nil, leaves); ok {
		t.Fatal("pin out of the managed profile must not apply to an unswitched lead")
	}
	if pick, ok := convswitch.PlanLeadPin("server", "", row, true, "gw-key", "opus", "", agents, nil, leaves); !ok || pick.Launcher != "gw-key" || pick.Model != "opus" {
		t.Fatalf("pin inside the managed profile = %+v, %v", pick, ok)
	}
	row.Launcher = "claude"
	if pick, ok := convswitch.PlanLeadPin("server", "", row, true, "gw-key", "", "", agents, nil, leaves); !ok || pick.Launcher != "gw-key" {
		t.Fatalf("pin from a connection without a private profile = %+v, %v", pick, ok)
	}
}

func TestPlanFollowHandoffWithSourceCrossesSameKindRuntimeBoundary(t *testing.T) {
	now := time.Unix(4000, 0)
	agents := func(_ string, l string) string {
		switch l {
		case "claude", "team-api", "runtime", "runtime-alias", "runtime-two":
			return "claude"
		}
		return l
	}
	sources := func(_ string, l string) string {
		switch l {
		case "runtime", "runtime-alias":
			return "runtime"
		case "runtime-two":
			return "runtime-two"
		}
		return ""
	}

	nativeRow := proto.Session{SessionID: "main", MachineID: "server", Assistant: true, Agent: "claude", Launcher: "claude"}
	// Native claude -> same-kind runtime launcher without an explicit model requires a segment handoff.
	req, ok := convswitch.PlanFollowHandoffWithSource("server", "main", nativeRow, true, nil,
		assistantwire.ModelBinding{Provider: "launcher.runtime"}, true, now, nil, agents, sources)
	if !ok || req.Launcher != "runtime" || req.Model != "" || req.ExpectedEpoch != 1 || !req.FollowsDefault {
		t.Fatalf("native claude -> runtime: ok=%v req=%+v", ok, req)
	}

	// Native claude -> native/managed claude launcher keeps switching in place (no segment handoff).
	if _, ok := convswitch.PlanFollowHandoffWithSource("server", "main", nativeRow, true, nil,
		assistantwire.ModelBinding{Provider: "launcher.team-api"}, true, now, nil, agents, sources); ok {
		t.Fatal("native claude -> native/managed claude must not start a segment handoff")
	}

	// Runtime claude -> native claude or another runtime instance requires a segment handoff.
	rtRow := proto.Session{
		SessionID: "main", MachineID: "server", Assistant: true, Agent: "claude",
		Launcher: "runtime", SourceKind: proto.SourceRuntime, SourceInstanceID: "runtime",
	}
	for _, target := range []string{"claude", "runtime-two"} {
		req, ok := convswitch.PlanFollowHandoffWithSource("server", "main", rtRow, true, nil,
			assistantwire.ModelBinding{Provider: "launcher." + target}, true, now, nil, agents, sources)
		if !ok || req.Launcher != target || !req.FollowsDefault {
			t.Fatalf("runtime -> %s: ok=%v req=%+v", target, ok, req)
		}
	}

	// Runtime claude -> alias on the same runtime instance stays in place.
	if _, ok := convswitch.PlanFollowHandoffWithSource("server", "main", rtRow, true, nil,
		assistantwire.ModelBinding{Provider: "launcher.runtime-alias"}, true, now, nil, agents, sources); ok {
		t.Fatal("same runtime instance alias must not start a segment handoff")
	}

	// Multi-stage active segment uses segment engine runtime identity.
	lc := &db.LogicalConversation{
		MachineID: "server", SessionID: "main", Epoch: 2,
		Segments: []logwire.Segment{
			testSegment("seg-1", 1, "server", "main", "claude", "claude", "retired"),
			testSegment("seg-2", 2, "server", "phys-rt", "claude|runtime:runtime", "runtime", "active"),
		},
	}
	req, ok = convswitch.PlanFollowHandoffWithSource("server", "main", nativeRow, true, lc,
		assistantwire.ModelBinding{Provider: "launcher.claude"}, true, now, nil, agents, sources)
	if !ok || req.ExpectedEpoch != 2 || req.Launcher != "claude" || !req.FollowsDefault {
		t.Fatalf("multi-stage runtime -> native claude: ok=%v req=%+v", ok, req)
	}
}
