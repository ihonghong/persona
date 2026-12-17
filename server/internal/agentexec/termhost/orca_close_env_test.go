package termhost_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/termhost"
)

func TestOrcaProcInFront(t *testing.T) {
	for stat, front := range map[string]bool{
		"42 (claude) S 1 42 42 34816 42 4194304":      true,
		"42 (claude code) S 1 42 42 34816 77 4194304": false, // background: another group has the terminal
		"42 (claude) T 1 42 42 34816 42 4194304":      false, // stopped
		"":                                            false,
		"no-paren":                                    false,
	} {
		if got := termhost.OrcaProcInFront(stat); got != front {
			t.Errorf("OrcaProcInFront(%q) = %v, want %v", stat, got, front)
		}
	}
}

func TestOrcaCloseEnvMatches(t *testing.T) {
	env := "PATH=/bin\x00PERSONA_AGENT=1\x00" + termhost.OrcaPaneEnv + "=tab1:leaf1\x00"
	if !termhost.OrcaCloseEnvMatches(env, "tab1:leaf1") {
		t.Error("expected the marked pane to match")
	}
	if termhost.OrcaCloseEnvMatches(env, "tab1:other") {
		t.Error("a different pane must not match")
	}
	if termhost.OrcaCloseEnvMatches("PERSONA_AGENT=0\x00"+termhost.OrcaPaneEnv+"=tab1:leaf1", "tab1:leaf1") {
		t.Error("a non-Persona agent must not match")
	}
}
