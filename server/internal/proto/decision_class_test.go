package proto

import (
	"encoding/json"
	"testing"
)

func TestDecisionClassValidAndHigher(t *testing.T) {
	all := []DecisionClass{
		DecisionDirection,
		DecisionOwnerKnows,
		DecisionOutward,
		DecisionMoney,
		DecisionIrreversible,
		DecisionInPerson,
	}
	for _, c := range all {
		if !c.Valid() {
			t.Errorf("%q should be valid", c)
		}
	}
	for _, bad := range []DecisionClass{"", "unknown", "internal", "none"} {
		if bad.Valid() {
			t.Errorf("%q should not be valid", bad)
		}
	}
	if got := HigherDecisionClass(DecisionDirection, DecisionOutward); got != DecisionOutward {
		t.Errorf("HigherDecisionClass(direction, outward) = %q, want outward", got)
	}
	if got := HigherDecisionClass(DecisionIrreversible, DecisionMoney); got != DecisionIrreversible {
		t.Errorf("HigherDecisionClass(irreversible, money) = %q, want irreversible", got)
	}
	if got := HigherDecisionClass(DecisionDirection, DecisionInPerson); got != DecisionInPerson {
		t.Errorf("HigherDecisionClass(direction, in_person) = %q, want in_person", got)
	}
	if got := HigherDecisionClass("", DecisionOwnerKnows); got != DecisionOwnerKnows {
		t.Errorf("HigherDecisionClass('', owner_knows) = %q, want owner_knows", got)
	}
	if got := HigherDecisionClass("", ""); got != "" {
		t.Errorf("HigherDecisionClass('', '') = %q, want empty", got)
	}
}

func TestSettingDecisionClass(t *testing.T) {
	cases := []struct {
		key       string
		action    string
		hasFields bool
		want      DecisionClass
	}{
		{"", "set", false, ""},
		{"mail.accounts", "add", true, DecisionInPerson},
		{"mail.accounts", "add", false, DecisionInPerson},
		{"mail.accounts", "remove", false, DecisionIrreversible},
		{"assistant.recording_audio_days", "set", false, DecisionIrreversible},
		{"modules", "set", false, DecisionIrreversible},
		{"assistant.modules", "set", false, DecisionIrreversible},
		{"extension.sample-ext.enabled", "set", false, DecisionIrreversible},
		{"extension..enabled", "set", false, DecisionOwnerKnows},
		{"assistant.outbound_identity", "set", false, DecisionOutward},
		{"assistant.outbound_voice_gate", "set", false, DecisionOutward},
		{"assistant.outbound_compose_mode", "set", false, DecisionOutward},
		{"assistant.outbound_doc_brief_mode", "set", false, DecisionOutward},
		{"assistant.chat_reply_relay", "set", false, DecisionOutward},
		{"assistant.launcher", "set", false, DecisionMoney},
		{"execution.discovered_opt_in", "set", false, DecisionMoney},
		{"assistant.limit_fallbacks", "set", false, DecisionMoney},
		{"assistant.machine_fallbacks", "set", false, DecisionDirection},
		{"assistant.machine_fallback_minutes", "set", false, DecisionDirection},
		{"model_profiles.tiers", "set", false, DecisionMoney},
		{"models.main", "set", false, DecisionMoney},
		{"assistant.notes", "set", false, DecisionOwnerKnows},
		{"inbox.rules", "set", false, DecisionOwnerKnows},
		{"inbox.rules.mail", "set", false, DecisionOwnerKnows},
		{"notifications.low_distraction", "set", false, DecisionOwnerKnows},
		{"urgent_call.rules", "add", false, DecisionOwnerKnows},
		{"assistant.todos_v2_auto_seen", "set", false, DecisionOwnerKnows},
		{"assistant.todos_v2_quiet_hours", "set", false, DecisionOwnerKnows},
		{"agents.hidden_dirs", "add", false, DecisionOwnerKnows},
		{"agents.blocked_herdr_sessions", "add", false, DecisionOwnerKnows},
		{"agents.blocked_claude_dirs", "add", false, DecisionOwnerKnows},
		{"agents.blocked_codex_dirs", "add", false, DecisionOwnerKnows},
		{"extension.demo", "set", false, DecisionOwnerKnows},
		{"assistant.delivery_gate", "set", false, DecisionInPerson},
		{"assistant.done_needs_delivery", "set", false, DecisionInPerson},
		{"direction.d1.prompt", "set", false, DecisionDirection},
		{"tasks.trust", "add", false, DecisionDirection},
	}
	for _, tc := range cases {
		if got := SettingDecisionClass(tc.key, tc.action, tc.hasFields); got != tc.want {
			t.Errorf("SettingDecisionClass(%q, %q, %v) = %q, want %q", tc.key, tc.action, tc.hasFields, got, tc.want)
		}
	}
}

func TestConnectorVerbDecisionClass(t *testing.T) {
	for verb, want := range map[string]DecisionClass{
		"send":      DecisionOutward,
		"reply":     DecisionOutward,
		"comment":   DecisionOutward,
		"publish":   DecisionOutward,
		"buy":       DecisionMoney,
		"pay":       DecisionMoney,
		"subscribe": DecisionMoney,
		"delete":    DecisionIrreversible,
		"remove":    DecisionIrreversible,
		"move":      DecisionIrreversible,
		"archive":   DecisionIrreversible,
		"":          "",
		"read":      "",
	} {
		if got := ConnectorVerbDecisionClass(verb); got != want {
			t.Errorf("ConnectorVerbDecisionClass(%q) = %q, want %q", verb, got, want)
		}
	}
}

func TestInternalMaintenanceApprovalRejectsDecisionClass(t *testing.T) {
	ix := Interaction{
		Kind:      IxPermission,
		ToolName:  "enkeep_rerun",
		ToolInput: json.RawMessage(`{"force":true}`),
	}
	if !InternalMaintenanceApproval(ix) {
		t.Fatal("untagged enkeep_rerun should be recognized as internal maintenance")
	}
	ix.DecisionClass = DecisionIrreversible
	if InternalMaintenanceApproval(ix) {
		t.Fatal("DecisionClass-stamped interaction must not be treated as internal maintenance")
	}
}
