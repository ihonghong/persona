package codexresume_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexresume"
)

func turn(id, status string, texts ...string) codexresume.Turn {
	return codexresume.NewTurn(id, status, texts)
}

func TestPlanTargetCountsUserInputsFromTheEnd(t *testing.T) {
	after := 4
	turns := []codexresume.Turn{
		turn("a", "completed", "repeat"),
		turn("b", "completed", "image follows", ""),
		turn("c", "completed", "repeat"),
		turn("d", "completed", "last"),
	}
	idx, prompt, err := codexresume.PlanTarget(turns, codexresume.NewOptions("re peat", 2, &after))
	if err != nil || idx != 0 || prompt != "repeat" {
		t.Fatalf("target %d %q %v", idx, prompt, err)
	}
	after = 3
	if _, _, err := codexresume.PlanTarget(turns, codexresume.NewOptions("repeat", 2, &after)); err == nil {
		t.Fatal("a moved message was accepted")
	}
}

func TestPlanTargetRejectsMidTurnAndBusy(t *testing.T) {
	if _, _, err := codexresume.PlanTarget(
		[]codexresume.Turn{turn("a", "completed", "initial", "steer")},
		codexresume.NewOptions("steer", 1, nil),
	); err == nil {
		t.Fatal("rewound across an earlier input in the same turn")
	}
	if _, _, err := codexresume.PlanTarget(
		[]codexresume.Turn{turn("a", "inProgress", "repeat")},
		codexresume.NewOptions("repeat", 1, nil),
	); err == nil {
		t.Fatal("rewound during an unfinished turn")
	}
}

func TestResumeLauncherStaysInTheHome(t *testing.T) {
	cases := []struct {
		launcher string
		argv     []string
		found    bool
		remote   bool
		want     string
	}{
		{"", nil, false, false, "codex"},
		{"claude", nil, false, false, "codex"},
		{"cx", []string{"codex", "-m", "gpt-6"}, true, false, "cx"},
		{"rem", []string{"codex", "--remote", "ws://x"}, true, true, "codex"},
		{"home", []string{"CODEX_HOME=/else", "codex"}, true, false, "codex"},
		{"nope", nil, false, false, "codex"},
	}
	for _, tc := range cases {
		if got := codexresume.ResumeLauncher(tc.launcher, tc.argv, tc.found, tc.remote); got != tc.want {
			t.Errorf("%q: %q want %q", tc.launcher, got, tc.want)
		}
	}
}
