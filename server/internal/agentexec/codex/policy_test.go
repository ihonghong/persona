package codex_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestEffortRefusal(t *testing.T) {
	if err := codex.EffortRefusal([]string{"low", "high"}, "high"); err != nil {
		t.Fatalf("valid effort refused: %v", err)
	}
	if err := codex.EffortRefusal(nil, "high"); err == nil || !strings.Contains(err.Error(), "不支持设置思考强度") {
		t.Fatalf("empty levels should refuse with the no-effort message, got %v", err)
	}
	err := codex.EffortRefusal([]string{"low", "high"}, "max")
	if err == nil || !strings.Contains(err.Error(), "max") || !strings.Contains(err.Error(), "low / high") {
		t.Fatalf("unknown effort should list choices, got %v", err)
	}
}

func TestReconcileEffort(t *testing.T) {
	cases := []struct {
		name string
		meta codex.ModelEfforts
		want string
	}{
		{"empty", codex.NewModelEfforts(nil, "", nil), ""},
		{"default valid", codex.NewModelEfforts([]string{"low", "medium", "high"}, "medium", nil), "medium"},
		{"default invalid falls to first", codex.NewModelEfforts([]string{"low", "high"}, "x", nil), "low"},
		{"medium preferred", codex.NewModelEfforts([]string{"low", "medium", "high"}, "", nil), "medium"},
		{"first fallback", codex.NewModelEfforts([]string{"low", "high"}, "", nil), "low"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := codex.ReconcileEffort(tc.meta); got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
		})
	}
}

func TestSpeedPolicy(t *testing.T) {
	if got := codex.TierID("standard"); got != "default" {
		t.Fatalf("standard -> %q", got)
	}
	if got := codex.TierID("fast"); got != "priority" {
		t.Fatalf("fast -> %q", got)
	}
	if got := codex.TierID("ultrafast"); got != "ultrafast" {
		t.Fatalf("passthrough -> %q", got)
	}
	if !codex.ValidSpeedTier("priority") || codex.ValidSpeedTier("-bad") || codex.ValidSpeedTier("") {
		t.Fatal("ValidSpeedTier mismatch")
	}

	tiers := []proto.ServiceTier{
		{ID: "standard", Name: "Standard"},
		{ID: "fast", Name: "Fast"},
		{ID: "fast", Name: "Dup"},
		{ID: "bad id!", Name: "Bad"},
	}
	choices := codex.SpeedChoices(tiers)
	if len(choices) != 2 {
		t.Fatalf("choices = %+v, want default + priority", choices)
	}
	if choices[1].ID != "priority" || choices[1].Name != "Fast" {
		t.Fatalf("normalised choice wrong: %+v", choices[1])
	}
	if codex.SpeedChoices([]proto.ServiceTier{{ID: "standard"}}) != nil {
		t.Fatal("only Standard should yield no picker")
	}
	if got := codex.NativeSpeed(tiers, "priority"); got != "fast" {
		t.Fatalf("canonical priority maps to native %q", got)
	}
	if got := codex.NativeSpeed(tiers, "default"); got != "standard" {
		t.Fatalf("default maps to native %q", got)
	}
}

func TestRetryWait(t *testing.T) {
	if got := codex.RetryWait(0); got != 5*time.Second {
		t.Fatalf("fails=0 -> %v", got)
	}
	if got := codex.RetryWait(1); got != 5*time.Second {
		t.Fatalf("fails=1 -> %v", got)
	}
	if got := codex.RetryWait(4); got != 40*time.Second {
		t.Fatalf("fails=4 -> %v", got)
	}
	if got := codex.RetryWait(9); got != time.Minute {
		t.Fatalf("capped -> %v", got)
	}
}

func TestRequestKey(t *testing.T) {
	if got := codex.RequestKey(json.RawMessage(`"abc"`)); got != `s:"abc"` {
		t.Fatalf("string key %q", got)
	}
	if got := codex.RequestKey(json.RawMessage(`7`)); got != "n:7" {
		t.Fatalf("number key %q", got)
	}
	if got := codex.RequestKey(json.RawMessage(`{bad`)); got != "" {
		t.Fatalf("bad json key %q", got)
	}
	if got := codex.RequestKey(json.RawMessage(`true`)); got != "" {
		t.Fatalf("bool id key %q", got)
	}
}
