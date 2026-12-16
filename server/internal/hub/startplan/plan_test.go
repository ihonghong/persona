package startplan

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgentStartPlanPreservesAdmission(t *testing.T) {
	var dst assistantwire.AgentStartParams
	if err := json.Unmarshal([]byte(`{"machine_id":"box","plan":{"launcher":"old","async":true},
		"params":{"prompt":"original","cwd":"/work","op_id":"accepted","require_launcher":true,"effort":"old","runtime":"codex"}}`), &dst); err != nil {
		t.Fatal(err)
	}
	var plan assistantwire.AgentStartPlan
	if err := json.Unmarshal([]byte(`{"machine_id":"box","launcher":"chosen","model":"chosen-model","exec":{"spec":{"runtime":"codex"}},
		"prompt":"replacement","cwd":"/other","op_id":"other","require_launcher":false,"resume_session_id":"other",
		"configured":true,"work_session":true,"resume_outside_health":true,"params":{"external":true}}`), &plan); err != nil {
		t.Fatal(err)
	}
	if err := Apply(dst, plan); err != nil {
		t.Fatal(err)
	}
	p := dst.Params
	if p["prompt"] != "original" || p["cwd"] != "/work" || p["op_id"] != "accepted" || p["require_launcher"] != true ||
		p["launcher"] != "chosen" || p["model"] != "chosen-model" || p["exec"] != *plan.Exec || p["async"] != false {
		t.Fatalf("node request: %v", p)
	}
	for _, key := range []string{"resume_session_id", "configured", "work_session", "resume_outside_health", "external", "effort", "runtime"} {
		if _, ok := p[key]; ok {
			t.Fatalf("unexpected %s in node request", key)
		}
	}
}

func TestAgentStartPlanRejectsOverrides(t *testing.T) {
	for _, tc := range []struct{ name, intent, plan string }{
		{"missing plan", `{}`, `{"params":{"launcher":"old"}}`},
		{"machine", `{}`, `{"machine_id":"other","launcher":"cli"}`},
		{"unsolicited async", `{}`, `{"machine_id":"box","launcher":"cli","async":true}`},
		{"runtime requires sync", `{"async":true}`, `{"machine_id":"box","launcher":"codex","async":true}`},
		{"unknown ceiling", `{"capability":"unknown"}`, `{"machine_id":"box","launcher":"cli","permission_mode":"bypassPermissions"}`},
		{"permission", `{"permission_mode":"default"}`, `{"machine_id":"box","launcher":"cli","permission_mode":"auto"}`},
		{"readonly hook removed", `{"capability":"readonly"}`, `{"machine_id":"box","launcher":"cli","permission_mode":"plan"}`},
		{"workspace", `{"capability":"workspace"}`, `{"machine_id":"box","launcher":"cli","permission_mode":"bypassPermissions"}`},
		{"post approval", `{"capability":"plan"}`, `{"machine_id":"box","launcher":"cli","permission_mode":"plan","plan_then":"bypassPermissions"}`},
		{"resume", `{"resume_session_id":"existing"}`, `{"machine_id":"box","launcher":"replacement"}`},
		{"resume harness", `{"resume_session_id":"existing","agent_type":"codex"}`, `{"machine_id":"box","agent_type":"claude"}`},
		{"strict channel", `{"work_session":true,"launcher":"cli","agent_type":"codex","channel":"native:codex"}`, `{"machine_id":"box","launcher":"cli","agent_type":"codex","exec":{"spec":{"runtime":"codex","channel":"other"}}}`},
		{"strict harness", `{"work_session":true,"launcher":"cli","agent_type":"claude"}`, `{"machine_id":"box","launcher":"cli","agent_type":"codex"}`},
		{"strict model", `{"work_session":true,"launcher":"cli","model":"chosen"}`, `{"machine_id":"box","launcher":"cli","model":"other"}`},
		{"strict effort", `{"work_session":true,"launcher":"cli","effort":"high"}`, `{"machine_id":"box","launcher":"cli","effort":"low"}`},
		{"alternate model", `{"work_session":true,"launcher":"cli"}`, `{"machine_id":"box","launcher":"cli","explicit_model":"other"}`},
		{"nested model", `{"work_session":true,"launcher":"cli"}`, `{"machine_id":"box","launcher":"cli","exec":{"spec":{"model":"other"}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dst := assistantwire.AgentStartParams{MachineID: "box"}
			var plan assistantwire.AgentStartPlan
			if err := json.Unmarshal([]byte(tc.intent), &dst.Plan); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tc.plan), &plan); err != nil {
				t.Fatal(err)
			}
			if err := Apply(dst, plan); err == nil {
				t.Fatal("accepted unsafe plan")
			}
		})
	}
}

func TestAgentStartPlanPermissionAliases(t *testing.T) {
	for _, capability := range []string{"default", "acceptEdits", "auto", "bypassPermissions", "dontask", "  AcCePtEdItS  ", "unknown"} {
		t.Run(capability, func(t *testing.T) {
			in := assistantwire.AgentStartIntent{Capability: capability}
			full := capability == "bypassPermissions" || capability == "dontask"
			for _, tc := range []struct {
				mode, then string
				want       bool
			}{
				{"acceptEdits", "", capability != "unknown"},
				{proto.ModeBypass, "", full},
				{proto.ModePlan, proto.ModeBypass, full},
			} {
				plan := assistantwire.AgentStartPlan{AgentStartSelection: assistantwire.AgentStartSelection{PermissionMode: tc.mode}, PlanThen: tc.then}
				if allowedPermission(in, plan) != tc.want {
					t.Errorf("mode %q, plan_then %q: want allowed=%t", tc.mode, tc.then, tc.want)
				}
			}
		})
	}
}

func TestAgentStartPlanKeepsReadonly(t *testing.T) {
	for _, tc := range []struct {
		name, requested, mode, then string
		hook, want                  bool
	}{
		{"default plan", "", proto.ModePlan, "", true, true},
		{"explicit bypass", proto.ModeBypass, proto.ModeBypass, "", true, true},
		{"missing hook", proto.ModeBypass, proto.ModeBypass, "", false, false},
		{"unsolicited bypass", "", proto.ModeBypass, "", true, false},
		{"changed mode", proto.ModePlan, proto.ModeBypass, "", true, false},
		{"bypass with continuation", proto.ModeBypass, proto.ModeBypass, "default", true, false},
		{"elevated continuation", "", proto.ModePlan, proto.ModeBypass, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var dst assistantwire.AgentStartParams
			if err := json.Unmarshal([]byte(`{"machine_id":"box","params":{},"plan":{"capability":"readonly"}}`), &dst); err != nil {
				t.Fatal(err)
			}
			dst.Plan.PermissionMode = tc.requested
			plan := assistantwire.AgentStartPlan{MachineID: "box", EnforceReadonly: tc.hook, PlanThen: tc.then,
				AgentStartSelection: assistantwire.AgentStartSelection{Launcher: "claude", PermissionMode: tc.mode}}
			err := Apply(dst, plan)
			if (err == nil) != tc.want {
				t.Fatalf("want allowed=%t, got %v", tc.want, err)
			}
			if tc.want && (dst.Params["enforce_readonly"] != true || dst.Params["permission_mode"] != tc.mode) {
				t.Fatalf("readonly projection: %v", dst.Params)
			}
		})
	}
}
