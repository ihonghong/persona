package capabilityadapt_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/capability/capabilityadapt"
)

// Entry translation: a read-only task is readonly; plan, default, acceptEdits and auto are workspace;
// bypassPermissions is full; anything else tells nothing.
func TestLevelTranslatesWhatStartedTheSession(t *testing.T) {
	for _, tc := range []struct {
		readonly bool
		mode     string
		want     string
	}{
		{true, "bypassPermissions", "readonly"},
		{false, "plan", "workspace"},
		{false, "default", "workspace"},
		{false, "acceptEdits", "workspace"},
		{false, "auto", "workspace"},
		{false, "bypassPermissions", "full"},
		{false, "", ""},
		{false, "yolo", ""},
	} {
		if got := capabilityadapt.Level(tc.readonly, tc.mode).Level; got != tc.want {
			t.Errorf("Level(%v, %q) = %q, want %q", tc.readonly, tc.mode, got, tc.want)
		}
	}
}

// A read-only session's safe command, web read and report are allowed; its write, unsafe command and plan exit are
// refused; its question and an unknown tool go to the card's route. A workspace session's write goes to the route too.
// A report counts only from Persona's own tools, and a built-in tool only when it is not one of them.
func TestRuleReadsTheCardAsCapabilityDecides(t *testing.T) {
	for _, tc := range []struct {
		level, kind, tool string
		safe              bool
		verdict, reason   string
	}{
		{"readonly", "permission", "Bash", true, "allow", ""},
		{"readonly", "permission", "Bash", false, "deny", "readonly_write"},
		{"readonly", "permission", "WebFetch", false, "allow", ""},
		{"readonly", "permission", "WebSearch", false, "allow", ""},
		{"readonly", "permission", "report_to_supervisor", false, "allow", ""},
		{"readonly", "permission", "a2a_report", false, "allow", ""},
		{"readonly", "permission", "Edit", false, "deny", "readonly_write"},
		{"readonly", "permission", "Write", true, "deny", "readonly_write"},
		{"readonly", "plan", "ExitPlanMode", false, "deny", "readonly_plan_exit"},
		{"readonly", "question", "AskUserQuestion", false, "defer", ""},
		{"readonly", "permission", "agent_send", false, "defer", ""},
		{"workspace", "permission", "Edit", false, "defer", ""},
		{"workspace", "permission", "Bash", true, "allow", ""},
		{"workspace", "plan", "ExitPlanMode", false, "defer", ""},
		{"full", "permission", "WebFetch", false, "allow", ""},
		{"", "permission", "WebFetch", false, "defer", ""},
	} {
		persona := slices.Contains([]string{"report_to_supervisor", "a2a_report", "agent_send"}, tc.tool)
		r := capabilityadapt.Rule(tc.level, tc.kind, tc.tool, persona, tc.safe)
		if r.Verdict != tc.verdict || r.Reason != tc.reason {
			t.Errorf("Rule(%q, %q, %q, %v) = %s %s, want %s %s", tc.level, tc.kind, tc.tool, tc.safe, r.Verdict, r.Reason, tc.verdict, tc.reason)
		}
	}
}

// A tool another server names like a report, or a Persona tool named like a built-in, decides nothing.
func TestRuleReadsWhoseToolItIs(t *testing.T) {
	for _, tc := range []struct {
		tool    string
		persona bool
		want    string
	}{
		{"persona_tools_search", true, "allow"}, {"persona_tools_search", false, "defer"}, {"todo_decisions", true, "allow"}, {"todo_repositories_get", true, "allow"},
		{"report_to_supervisor", true, "allow"},
		{"report_to_supervisor", false, "defer"},
		{"Bash", true, "defer"},
		{"Edit", true, "defer"},
		{"Edit", false, "deny"},
	} {
		if got := capabilityadapt.Rule("readonly", "permission", tc.tool, tc.persona, false).Verdict; got != tc.want {
			t.Errorf("Rule(readonly, %q, persona=%v) = %s, want %s", tc.tool, tc.persona, got, tc.want)
		}
	}
}

func TestVerifiedWorkspaceWrite(t *testing.T) {
	for _, tool := range []string{"Edit", "MultiEdit", "Write", "NotebookEdit", "Bash"} {
		for level, want := range map[string]string{"readonly": "deny", "workspace": "allow", "full": "defer", "plan": "defer"} {
			if r := capabilityadapt.VerifiedRule(level, "permission", tool, false, false, true); r.Verdict != want {
				t.Errorf("%s %s: %+v", level, tool, r)
			}
		}
	}
	for _, tool := range []string{"Edit", "ExitPlanMode", "send"} {
		if r := capabilityadapt.VerifiedRule("workspace", "permission", tool, true, false, true); r.Verdict != "defer" {
			t.Errorf("foreign tool %s: %+v", tool, r)
		}
	}
}

func TestDelegatedInspection(t *testing.T) {
	for _, level := range []string{"readonly", "workspace", "full"} {
		for _, v := range []struct{ persona, grant bool }{{true, true}, {true, false}, {false, true}} {
			got := capabilityadapt.ScopedRule(level, "permission", "docs_find", v.persona, false, false, v.grant)
			if (got.Verdict == "allow") != (v.persona && v.grant) {
				t.Fatalf("%s %+v: %+v", level, v, got)
			}
		}
	}
}
