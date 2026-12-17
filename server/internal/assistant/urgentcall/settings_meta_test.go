package urgentcall

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestUrgentCallSettingEntriesRoundTripAndCandidates(t *testing.T) {
	ctx := context.Background()
	c, _ := newProactiveTestEnv(t)

	// Record an observed oncall bot candidate so trusted_senders get surfaces it.
	c.RecordOncallCandidates(ctx, []connectorwire.OncallSourceCandidate{{
		SenderApp: "cli_example_oncall", SenderName: "Oncall Bot", Chat: "oc_oncall", ChatName: "Prod Alerts",
	}})

	type entry struct {
		actions []string
		get     func(context.Context) (string, error)
		prepare func(context.Context, string, json.RawMessage) (string, string, string, func(i18n.Lang) string, func(context.Context) (string, error), error)
	}
	reg := map[string]entry{}
	c.SettingEntries(func(
		key string,
		actions []string,
		get func(context.Context) (string, error),
		prepare func(context.Context, string, json.RawMessage) (string, string, string, func(i18n.Lang) string, func(context.Context) (string, error), error),
	) {
		reg[key] = entry{actions: actions, get: get, prepare: prepare}
	})

	wantKeys := []string{
		settings.UrgentCallOncallEnabledKey,
		settings.UrgentCallOncallP0BreakQuietKey,
		settings.UrgentCallOncallPushWindowKey,
		settings.UrgentCallOncallMinSeverityKey,
		settings.UrgentCallOncallTrustedSendersKey,
		settings.UrgentCallOncallTrustedChatsKey,
		settings.UrgentCallAutoTighteningsKey,
	}
	for _, k := range wantKeys {
		if _, ok := reg[k]; !ok {
			t.Fatalf("missing registered setting entry %q", k)
		}
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			loc := settings.LocalizeAgentKnowledgeSetting(assistantwire.Setting{Key: k}, lang)
			if strings.TrimSpace(loc.Title) == "" || strings.TrimSpace(loc.About) == "" || strings.TrimSpace(loc.Value) == "" {
				t.Errorf("key=%s lang=%s missing localized metadata: %+v", k, lang, loc)
			}
		}
	}

	// Empty trusted_senders reports active=false, inactive_reason, and observed candidate bots.
	rawSenders, err := reg[settings.UrgentCallOncallTrustedSendersKey].get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rawSenders, `"active":false`) || !strings.Contains(rawSenders, "cli_example_oncall") || !strings.Contains(rawSenders, "inactive_reason") {
		t.Fatalf("trusted_senders get = %s, want inactive_reason and observed candidate", rawSenders)
	}

	// Reject human open_id in trusted_senders.
	if _, _, _, _, _, err := reg[settings.UrgentCallOncallTrustedSendersKey].prepare(ctx, "set", json.RawMessage(`["ou_human_1"]`)); err == nil {
		t.Fatalf("expected error rejecting human open_id in trusted_senders")
	}

	// Set trusted_senders, oncall enabled, p0_break_quiet, push_window_minutes, min_severity, trusted_chats.
	apply := func(key, action, raw string) {
		t.Helper()
		unchanged, _, _, cardText, fn, err := reg[key].prepare(ctx, action, json.RawMessage(raw))
		if err != nil || unchanged != "" || fn == nil || cardText == nil {
			t.Fatalf("prepare(%s, %s, %s) = unchanged=%q err=%v", key, action, raw, unchanged, err)
		}
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			if strings.TrimSpace(cardText(lang)) == "" {
				t.Fatalf("empty cardText for %s lang=%s", key, lang)
			}
		}
		if _, err := fn(ctx); err != nil {
			t.Fatalf("apply(%s): %v", key, err)
		}
	}
	apply(settings.UrgentCallOncallTrustedSendersKey, "set", `["cli_example_oncall"]`)
	apply(settings.UrgentCallOncallTrustedChatsKey, "set", `["oc_oncall"]`)
	apply(settings.UrgentCallOncallEnabledKey, "set", `true`)
	apply(settings.UrgentCallOncallP0BreakQuietKey, "set", `true`)
	apply(settings.UrgentCallOncallPushWindowKey, "set", `5`)
	apply(settings.UrgentCallOncallMinSeverityKey, "set", `"P0"`)

	set, err := c.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tr := set.OncallTrigger()
	if !tr.Enabled || !set.OncallP0BreakQuiet || tr.PushWindowMinutes != 5 || tr.MinSeverity != connectorwire.OncallSeverityP0 ||
		len(tr.TrustedSenders) != 1 || tr.TrustedSenders[0] != "cli_example_oncall" || len(tr.TrustedChats) != 1 {
		t.Fatalf("unexpected saved settings: %+v", set)
	}

	// Trigger auto-tightening and undo it via auto_tightenings remove.
	st := c.CallStore()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	for _, id := range []string{"call_sm_1", "call_sm_2"} {
		_ = st.InsertUrgentCall(ctx, db.UrgentCall{
			ID: id, MachineID: "hub-box", Conversation: "main_conv", Matter: "oncall:" + id,
			Title: "t", Why: WhyRule, RuleID: string(assistantwire.UrgentTriggerOncall), State: CallEnded, Attempt: 1, CreatedAt: now,
		})
		if _, err := c.RecordCallFeedback(ctx, id, assistantwire.CallFeedbackPushEnough, now); err != nil {
			t.Fatal(err)
		}
	}
	tightJSON, err := reg[settings.UrgentCallAutoTighteningsKey].get(ctx)
	if err != nil || !strings.Contains(tightJSON, string(assistantwire.UrgentTightenQuietOverrideOff)) {
		t.Fatalf("auto_tightenings get = %s err=%v", tightJSON, err)
	}
	apply(settings.UrgentCallAutoTighteningsKey, "remove", `{"rule_id":"oncall"}`)
	afterUndo, _ := c.Settings(ctx)
	if !afterUndo.OncallP0BreakQuiet || len(afterUndo.AutoTightenings) != 0 {
		t.Fatalf("undo via setting entry did not restore state: %+v", afterUndo)
	}
}
