package nodekit

import "testing"

func TestMarkedLineDropsCarriageReturn(t *testing.T) {
	const m = "__PERSONA_LEGACY_PROFILE__"
	for _, tc := range []struct {
		out, want string
		found     bool
	}{
		{m + "\n", "", true},
		{m + "\r\n", "", true}, // PowerShell's WriteLine with the variable unset
		{"banner\r\n" + m + "C:\\Users\\example\\.claude\r\n", "C:\\Users\\example\\.claude", true},
		{m + "/home/example/.claude\n", "/home/example/.claude", true},
		{m + "old\n" + m + "new\n", "new", true},
		{"nothing here\r\n", "", false},
	} {
		got, found := MarkedLine(tc.out, m)
		if got != tc.want || found != tc.found {
			t.Errorf("MarkedLine(%q) = %q, %v; want %q, %v", tc.out, got, found, tc.want, tc.found)
		}
	}
}
