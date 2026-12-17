package convswitch

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/proto"
)

type fallbackModelsHost struct {
	models.Host
	settings models.SettingsView
}

func (host *fallbackModelsHost) Settings(context.Context) models.SettingsView { return host.settings }

func TestLimitFallbackRechecksQueuedAgyToClaude(t *testing.T) {
	host := &fallbackModelsHost{}
	component := models.New(host)
	row := proto.Session{Launcher: "agy", TurnErrorKind: proto.TurnErrorUsageLimit}
	target := models.ConversationExecution{Machine: "server", Launcher: "claude"}
	for _, test := range []struct {
		saved     []string
		automatic bool
		want      bool
	}{
		{[]string{" claude "}, false, true},
		{[]string{"codex"}, false, false},
		{nil, false, false},
		{nil, true, true},
	} {
		host.settings = models.NewSettingsView("server", "", "", "agy", "", test.saved, false).WithAutomaticLimitFallbacks(test.automatic)
		allowed, known := component.LimitFallbackStillAllowed(t.Context(), models.ConversationExecution{Machine: "server", Launcher: "agy"}, target, row)
		if !known || allowed != test.want {
			t.Errorf("saved=%v automatic=%t: allowed=%t known=%t", test.saved, test.automatic, allowed, known)
		}
	}
}

// A usage-limit fallback's batch is due at its restore, or at its deadline while its forward switch waits in the busy
// queue; it is pending while its continuation is still to hand over, which no item state shows.
func TestLimitFallbackDueAndPending(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	item := func(outcome string) []ConversationSwitchItem {
		return []ConversationSwitchItem{{Machine: "server", ConversationID: "main-chat", Outcome: outcome}}
	}
	fb := func(done, continued bool, restoreAt time.Time) *ConversationSwitchFallback {
		return &ConversationSwitchFallback{ResetsAt: now.Add(time.Hour), RestoreAt: restoreAt, Done: done, Continued: continued}
	}
	state := ConversationSwitchState{Batches: []ConversationSwitchBatch{
		{ID: "a", Items: item(Switched), Fallback: fb(false, true, now.Add(3*time.Hour))},
		{ID: "b", Items: item(Switched), Fallback: fb(false, true, now.Add(2*time.Hour))},
		{ID: "c", Items: item(Switched), Fallback: fb(true, true, now)},
		{ID: "d", Items: item(Switched)},
	}}
	if got := limitFallbackDue(state); !got.Equal(now.Add(2 * time.Hour)) {
		t.Fatalf("due: %v", got)
	}
	if limitFallbackPending(state) {
		t.Fatal("pending with every continuation handed over")
	}
	state.Batches[0].Fallback.Continued = false
	if !limitFallbackPending(state) {
		t.Fatal("a continuation still to hand over is not pending")
	}
	if got := limitFallbackDue(ConversationSwitchState{}); !got.IsZero() {
		t.Fatalf("due with no fallback: %v", got)
	}
}
