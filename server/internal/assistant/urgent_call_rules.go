package assistant

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/i18n"
)

// urgent_call.rules and assistant.urgent_call.* in persona_settings (docs/assistant/urgent-call.md): the owner's
// urgent-call rules, Feishu oncall trigger settings, trusted bot whitelist, and undoable auto-tightenings. Every
// change goes through the owner's approval card and commits through urgentcall's Postgres revision CAS.

const urgentRulesSettingKey = "urgent_call.rules"

func wrapUrgentChange(key, action, unchanged, before, after string, cardText func(i18n.Lang) string, apply func(context.Context) (string, error)) *ownChange {
	if unchanged != "" {
		return &ownChange{summary: unchanged}
	}
	ch := &ownChange{cardText: cardText, apply: apply}
	if before != "" || after != "" {
		ch.preview = &settingChangePreview{before: before, after: after}
		ch.proposalDigest = settingProposalDigest(key, action, before, after)
	}
	return ch
}

func urgentCallOwnSettings(s *Service) []ownSetting {
	out := []ownSetting{s.urgentRulesSetting()}
	s.urgentcall().SettingEntries(func(key string, actions []string, get func(context.Context) (string, error),
		prepare func(context.Context, string, json.RawMessage) (string, string, string, func(i18n.Lang) string, func(context.Context) (string, error), error)) {
		wrap := func(ctx context.Context, action string, raw json.RawMessage) (*ownChange, error) {
			u, b, a, ct, ap, err := prepare(ctx, action, raw)
			if err != nil {
				return nil, err
			}
			return wrapUrgentChange(key, action, u, b, a, ct, ap), nil
		}
		o := ownSetting{Setting: settings.ManagerEntry(key, actions), get: get}
		if slices.Contains(actions, "set") {
			o.set = func(ctx context.Context, raw json.RawMessage) (*ownChange, error) { return wrap(ctx, "set", raw) }
		} else {
			o.change = wrap
		}
		out = append(out, o)
	})
	return out
}

func (s *Service) urgentRulesSetting() ownSetting {
	return ownSetting{Setting: Setting{Key: urgentRulesSettingKey, Title: "What counts as urgent (urgent calls)",
		Actions: []string{"get", "add", "update", "remove"},
		About: "the rules an urgent_call with why rule must match; the built-in ones are money_loss, harm and agent_disaster. " +
			"Add one only when the owner asked to be called about that kind of matter, in their words, after reading it back to them",
		Value: `add: {"text": "<the kind of matter, in the owner's words>"}; update: {"id", "text"}; remove: {"id"}`},
		get: s.getUrgentRules, change: s.changeUrgentRules}
}

func (s *Service) getUrgentRules(ctx context.Context) (string, error) {
	return s.urgentcall().FormatRulesSummary(ctx)
}

func (s *Service) changeUrgentRules(ctx context.Context, action string, raw json.RawMessage) (*ownChange, error) {
	u, b, a, ct, ap, err := s.urgentcall().PrepareRuleChange(ctx, action, raw)
	if err != nil {
		return nil, err
	}
	return wrapUrgentChange(urgentRulesSettingKey, action, u, b, a, ct, ap), nil
}
