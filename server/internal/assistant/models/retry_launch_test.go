package models

import "testing"

func TestSwitchingRetryLauncher(t *testing.T) {
	cases := []struct {
		name string
		from string
		to   string
		want bool
	}{
		{"different launchers", "agy", "claude-kuka", true},
		{"same launcher", "codex", "codex", false},
		{"blank target is a bare retry", "agy", "", false},
		{"blank source but named target is a switch", "", "claude", true},
		{"surrounding spaces trimmed", " agy ", "claude", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SwitchingRetryLauncher(tc.from, tc.to); got != tc.want {
				t.Fatalf("SwitchingRetryLauncher(%q,%q) = %v, want %v", tc.from, tc.to, got, tc.want)
			}
		})
	}
}

func TestRetrySwitchBinding(t *testing.T) {
	const effort, speed, runtime, channel, host = "xhigh", "fast", "agy", "native", "agy"

	t.Run("launcher switch drops every launcher-bound choice", func(t *testing.T) {
		gotEffort, gotSpeed, gotRuntime, gotChannel, gotHost := RetrySwitchBinding(
			effort, speed, runtime, channel, host, "agy", "claude-kuka")
		if gotEffort != "" || gotSpeed != "" || gotRuntime != "" || gotChannel != "" || gotHost != "" {
			t.Fatalf("switch kept stale binding: %q %q %q %q %q", gotEffort, gotSpeed, gotRuntime, gotChannel, gotHost)
		}
	})

	t.Run("same launcher keeps the choices even at a high effort", func(t *testing.T) {
		gotEffort, gotSpeed, gotRuntime, gotChannel, gotHost := RetrySwitchBinding(
			effort, speed, runtime, channel, host, "agy", "agy")
		if gotEffort != effort || gotSpeed != speed || gotRuntime != runtime || gotChannel != channel || gotHost != host {
			t.Fatalf("same-launcher retry changed the binding: %q %q %q %q %q", gotEffort, gotSpeed, gotRuntime, gotChannel, gotHost)
		}
	})

	t.Run("blank target is a bare retry that keeps the binding", func(t *testing.T) {
		gotEffort, _, gotRuntime, _, _ := RetrySwitchBinding(
			effort, speed, runtime, channel, host, "agy", "")
		if gotEffort != effort || gotRuntime != runtime {
			t.Fatalf("bare retry must keep the binding: effort=%q runtime=%q", gotEffort, gotRuntime)
		}
	})
}
