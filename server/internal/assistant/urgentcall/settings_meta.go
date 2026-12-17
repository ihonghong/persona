package urgentcall

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/answerlang"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// SettingEntries registers the server-declared urgent-call oncall and auto-tightening settings
// with persona_settings, matching the catalog in internal/assistant/settings and settingsmeta.
func (c *Component) SettingEntries(register func(
	key string,
	actions []string,
	get func(context.Context) (string, error),
	prepare func(ctx context.Context, action string, raw json.RawMessage) (
		unchanged string,
		before, after string,
		cardText func(i18n.Lang) string,
		apply func(context.Context) (string, error),
		err error,
	),
)) {
	getSet := []string{"get", "set"}

	register(settings.UrgentCallOncallEnabledKey, getSet,
		func(ctx context.Context) (string, error) {
			set, err := c.Settings(ctx)
			if err != nil {
				return "", err
			}
			tr := set.OncallTrigger()
			view := map[string]any{
				"enabled": tr.Enabled,
				"active":  tr.Enabled && len(tr.TrustedSenders) > 0,
			}
			if len(tr.TrustedSenders) == 0 {
				view["inactive_reason"] = i18n.T(c.host.Lang(ctx), "assistant-settings_tool.about_urgent_call_oncall_trusted_senders")
			}
			raw, _ := json.Marshal(view)
			return string(raw), nil
		},
		func(ctx context.Context, _ string, raw json.RawMessage) (string, string, string, func(i18n.Lang) string, func(context.Context) (string, error), error) {
			var next bool
			if err := json.Unmarshal(raw, &next); err != nil {
				return "", "", "", nil, nil, errors.New("value must be true or false")
			}
			set, err := c.Settings(ctx)
			if err != nil {
				return "", "", "", nil, nil, err
			}
			prev := set.OncallTrigger().Enabled
			if prev == next {
				return fmt.Sprintf("%s is already %v.", settings.UrgentCallOncallEnabledKey, next), "", "", nil, nil, nil
			}
			beforeStr, afterStr := strconv.FormatBool(prev), strconv.FormatBool(next)
			return "", beforeStr, afterStr,
				func(l i18n.Lang) string {
					return i18n.T(l, "assistant-settings_tool.change_urgent_call_oncall_enabled", i18n.Args{"before": beforeStr, "after": afterStr})
				},
				func(ctx context.Context) (string, error) {
					_, err := c.mutateSettings(ctx, func(s *CallSettings) (bool, error) {
						if s.Triggers == nil {
							s.Triggers = defaultTriggers()
						}
						tr := s.OncallTrigger()
						tr.Enabled = next
						s.Triggers[assistantwire.UrgentTriggerOncall] = tr
						return true, nil
					})
					if err != nil {
						return "", err
					}
					return fmt.Sprintf("%s set to %v.", settings.UrgentCallOncallEnabledKey, next), nil
				}, nil
		},
	)

	register(settings.UrgentCallOncallP0BreakQuietKey, getSet,
		func(ctx context.Context) (string, error) {
			set, err := c.Settings(ctx)
			if err != nil {
				return "", err
			}
			return strconv.FormatBool(set.OncallP0BreakQuiet), nil
		},
		func(ctx context.Context, _ string, raw json.RawMessage) (string, string, string, func(i18n.Lang) string, func(context.Context) (string, error), error) {
			var next bool
			if err := json.Unmarshal(raw, &next); err != nil {
				return "", "", "", nil, nil, errors.New("value must be true or false")
			}
			set, err := c.Settings(ctx)
			if err != nil {
				return "", "", "", nil, nil, err
			}
			if set.OncallP0BreakQuiet == next {
				return fmt.Sprintf("%s is already %v.", settings.UrgentCallOncallP0BreakQuietKey, next), "", "", nil, nil, nil
			}
			beforeStr, afterStr := strconv.FormatBool(set.OncallP0BreakQuiet), strconv.FormatBool(next)
			return "", beforeStr, afterStr,
				func(l i18n.Lang) string {
					return i18n.T(l, "assistant-settings_tool.change_urgent_call_oncall_p0_break_quiet", i18n.Args{"before": beforeStr, "after": afterStr})
				},
				func(ctx context.Context) (string, error) {
					_, err := c.mutateSettings(ctx, func(s *CallSettings) (bool, error) {
						s.OncallP0BreakQuiet = next
						return true, nil
					})
					if err != nil {
						return "", err
					}
					return fmt.Sprintf("%s set to %v.", settings.UrgentCallOncallP0BreakQuietKey, next), nil
				}, nil
		},
	)

	register(settings.UrgentCallOncallPushWindowKey, getSet,
		func(ctx context.Context) (string, error) {
			set, err := c.Settings(ctx)
			if err != nil {
				return "", err
			}
			return strconv.Itoa(set.OncallTrigger().PushWindowMinutes), nil
		},
		func(ctx context.Context, _ string, raw json.RawMessage) (string, string, string, func(i18n.Lang) string, func(context.Context) (string, error), error) {
			var next int
			if err := json.Unmarshal(raw, &next); err != nil || next < OncallPushWindowMin || next > OncallPushWindowMax {
				return "", "", "", nil, nil, fmt.Errorf("value must be an integer between %d and %d", OncallPushWindowMin, OncallPushWindowMax)
			}
			set, err := c.Settings(ctx)
			if err != nil {
				return "", "", "", nil, nil, err
			}
			prev := set.OncallTrigger().PushWindowMinutes
			if prev == next {
				return fmt.Sprintf("%s is already %d.", settings.UrgentCallOncallPushWindowKey, next), "", "", nil, nil, nil
			}
			beforeStr, afterStr := strconv.Itoa(prev), strconv.Itoa(next)
			return "", beforeStr, afterStr,
				func(l i18n.Lang) string {
					return i18n.T(l, "assistant-settings_tool.change_urgent_call_oncall_push_window_minutes", i18n.Args{"before": beforeStr, "after": afterStr})
				},
				func(ctx context.Context) (string, error) {
					_, err := c.mutateSettings(ctx, func(s *CallSettings) (bool, error) {
						if s.Triggers == nil {
							s.Triggers = defaultTriggers()
						}
						tr := s.OncallTrigger()
						tr.PushWindowMinutes = next
						s.Triggers[assistantwire.UrgentTriggerOncall] = tr
						return true, nil
					})
					if err != nil {
						return "", err
					}
					return fmt.Sprintf("%s set to %d.", settings.UrgentCallOncallPushWindowKey, next), nil
				}, nil
		},
	)

	register(settings.UrgentCallOncallMinSeverityKey, getSet,
		func(ctx context.Context) (string, error) {
			set, err := c.Settings(ctx)
			if err != nil {
				return "", err
			}
			return string(set.OncallTrigger().MinSeverity), nil
		},
		func(ctx context.Context, _ string, raw json.RawMessage) (string, string, string, func(i18n.Lang) string, func(context.Context) (string, error), error) {
			var s string
			if err := json.Unmarshal(raw, &s); err != nil {
				return "", "", "", nil, nil, errors.New(`value must be "P0" or "P1"`)
			}
			next := connectorwire.OncallSeverity(strings.ToUpper(strings.TrimSpace(s)))
			if !next.Known() {
				return "", "", "", nil, nil, errors.New(`value must be "P0" or "P1"`)
			}
			set, err := c.Settings(ctx)
			if err != nil {
				return "", "", "", nil, nil, err
			}
			prev := set.OncallTrigger().MinSeverity
			if prev == next {
				return fmt.Sprintf("%s is already %s.", settings.UrgentCallOncallMinSeverityKey, next), "", "", nil, nil, nil
			}
			return "", string(prev), string(next),
				func(l i18n.Lang) string {
					return i18n.T(l, "assistant-settings_tool.change_urgent_call_oncall_min_severity", i18n.Args{"before": string(prev), "after": string(next)})
				},
				func(ctx context.Context) (string, error) {
					_, err := c.mutateSettings(ctx, func(cs *CallSettings) (bool, error) {
						if cs.Triggers == nil {
							cs.Triggers = defaultTriggers()
						}
						tr := cs.OncallTrigger()
						tr.MinSeverity = next
						cs.Triggers[assistantwire.UrgentTriggerOncall] = tr
						return true, nil
					})
					if err != nil {
						return "", err
					}
					return fmt.Sprintf("%s set to %s.", settings.UrgentCallOncallMinSeverityKey, next), nil
				}, nil
		},
	)

	register(settings.UrgentCallOncallTrustedSendersKey, getSet,
		func(ctx context.Context) (string, error) {
			set, err := c.Settings(ctx)
			if err != nil {
				return "", err
			}
			rt, _ := c.loadRuntime(ctx)
			senders := set.OncallTrigger().TrustedSenders
			if senders == nil {
				senders = []string{}
			}
			cands := rt.Candidates
			if cands == nil {
				cands = []connectorwire.OncallSourceCandidate{}
			}
			view := map[string]any{
				"trusted_senders":     senders,
				"active":              len(senders) > 0,
				"observed_candidates": cands,
			}
			if len(senders) == 0 {
				view["inactive_reason"] = i18n.T(c.host.Lang(ctx), "assistant-settings_tool.about_urgent_call_oncall_trusted_senders")
			}
			raw, _ := json.Marshal(view)
			return string(raw), nil
		},
		func(ctx context.Context, _ string, raw json.RawMessage) (string, string, string, func(i18n.Lang) string, func(context.Context) (string, error), error) {
			var list []string
			if err := json.Unmarshal(raw, &list); err != nil {
				return "", "", "", nil, nil, errors.New("value must be a JSON array of Feishu bot app_id or open_bot_id strings")
			}
			next, verr := validateStringList(list, 32, 80, true)
			if verr != nil {
				return "", "", "", nil, nil, verr
			}
			set, err := c.Settings(ctx)
			if err != nil {
				return "", "", "", nil, nil, err
			}
			prev := set.OncallTrigger().TrustedSenders
			if prev == nil {
				prev = []string{}
			}
			if slices.Equal(prev, next) {
				return settings.UrgentCallOncallTrustedSendersKey + " is unchanged.", "", "", nil, nil, nil
			}
			beforeJSON, _ := json.Marshal(prev)
			afterJSON, _ := json.Marshal(next)
			return "", string(beforeJSON), string(afterJSON),
				func(l i18n.Lang) string {
					return i18n.T(l, "assistant-settings_tool.change_urgent_call_oncall_trusted_senders", i18n.Args{"before": string(beforeJSON), "after": string(afterJSON)})
				},
				func(ctx context.Context) (string, error) {
					_, err := c.mutateSettings(ctx, func(cs *CallSettings) (bool, error) {
						if cs.Triggers == nil {
							cs.Triggers = defaultTriggers()
						}
						tr := cs.OncallTrigger()
						tr.TrustedSenders = next
						cs.Triggers[assistantwire.UrgentTriggerOncall] = tr
						return true, nil
					})
					if err != nil {
						return "", err
					}
					return fmt.Sprintf("%s updated (%d trusted bot(s)).", settings.UrgentCallOncallTrustedSendersKey, len(next)), nil
				}, nil
		},
	)

	register(settings.UrgentCallOncallTrustedChatsKey, getSet,
		func(ctx context.Context) (string, error) {
			set, err := c.Settings(ctx)
			if err != nil {
				return "", err
			}
			chats := set.OncallTrigger().TrustedChats
			if chats == nil {
				chats = []string{}
			}
			raw, _ := json.Marshal(chats)
			return string(raw), nil
		},
		func(ctx context.Context, _ string, raw json.RawMessage) (string, string, string, func(i18n.Lang) string, func(context.Context) (string, error), error) {
			var list []string
			if err := json.Unmarshal(raw, &list); err != nil {
				return "", "", "", nil, nil, errors.New("value must be a JSON array of Feishu chat_id strings")
			}
			next, verr := validateStringList(list, 32, 80, false)
			if verr != nil {
				return "", "", "", nil, nil, verr
			}
			set, err := c.Settings(ctx)
			if err != nil {
				return "", "", "", nil, nil, err
			}
			prev := set.OncallTrigger().TrustedChats
			if prev == nil {
				prev = []string{}
			}
			if slices.Equal(prev, next) {
				return settings.UrgentCallOncallTrustedChatsKey + " is unchanged.", "", "", nil, nil, nil
			}
			beforeJSON, _ := json.Marshal(prev)
			afterJSON, _ := json.Marshal(next)
			return "", string(beforeJSON), string(afterJSON),
				func(l i18n.Lang) string {
					return i18n.T(l, "assistant-settings_tool.change_urgent_call_oncall_trusted_chats", i18n.Args{"before": string(beforeJSON), "after": string(afterJSON)})
				},
				func(ctx context.Context) (string, error) {
					_, err := c.mutateSettings(ctx, func(cs *CallSettings) (bool, error) {
						if cs.Triggers == nil {
							cs.Triggers = defaultTriggers()
						}
						tr := cs.OncallTrigger()
						tr.TrustedChats = next
						cs.Triggers[assistantwire.UrgentTriggerOncall] = tr
						return true, nil
					})
					if err != nil {
						return "", err
					}
					return fmt.Sprintf("%s updated (%d chat filter(s)).", settings.UrgentCallOncallTrustedChatsKey, len(next)), nil
				}, nil
		},
	)

	register(settings.UrgentCallAutoTighteningsKey, []string{"get", "remove"},
		func(ctx context.Context) (string, error) {
			set, err := c.Settings(ctx)
			if err != nil {
				return "", err
			}
			list := set.AutoTightenings
			if list == nil {
				list = []assistantwire.UrgentCallAutoTighten{}
			}
			raw, _ := json.Marshal(list)
			return string(raw), nil
		},
		func(ctx context.Context, action string, raw json.RawMessage) (string, string, string, func(i18n.Lang) string, func(context.Context) (string, error), error) {
			if action != "remove" {
				return "", "", "", nil, nil, fmt.Errorf("unknown action %q", action)
			}
			var target struct {
				Entry string `json:"id"`
				Rule  string `json:"rule_id"`
			}
			if err := json.Unmarshal(raw, &target); err != nil {
				return "", "", "", nil, nil, errors.New(`value must be {"id": "<entry id>"} or {"rule_id": "<rule id>"}`)
			}
			target.Entry = strings.TrimSpace(target.Entry)
			target.Rule = strings.TrimSpace(target.Rule)
			set, err := c.Settings(ctx)
			if err != nil {
				return "", "", "", nil, nil, err
			}
			idx := -1
			if target.Entry != "" {
				idx = slices.IndexFunc(set.AutoTightenings, func(r assistantwire.UrgentCallAutoTighten) bool { return r.Entry == target.Entry })
			} else if target.Rule != "" {
				for i := len(set.AutoTightenings) - 1; i >= 0; i-- {
					if set.AutoTightenings[i].Rule == target.Rule {
						idx = i
						break
					}
				}
			}
			if idx < 0 {
				return "", "", "", nil, nil, errors.New("no matching auto-tightening entry (get lists them)")
			}
			rec := set.AutoTightenings[idx]
			rule, ruleFound := Rule{}, false
			if i := slices.IndexFunc(set.Rules, func(r Rule) bool { return r.ID == rec.Rule }); i >= 0 {
				rule, ruleFound = set.Rules[i], true
			}
			beforeVal, afterVal := undoTightenPreview(rec)
			return "", beforeVal, afterVal,
				func(l i18n.Lang) string {
					// The card names a rule it turns back on by its words in the card's language, its id only when it is gone.
					ruleText := rec.Rule
					if ruleFound {
						ruleText = cmp.Or(RuleText(rule, answerlang.Of(string(l))), rec.Rule)
					}
					return i18n.T(l, "assistant-settings_tool.change_urgent_call_auto_tightenings_undo", i18n.Args{
						"effect": undoTightenEffectText(l, rec, ruleText),
					})
				},
				func(ctx context.Context) (string, error) {
					_, undone, err := c.UndoAutoTightenEntry(ctx, rec.Entry, rec.Rule)
					if err != nil {
						return "", err
					}
					if !undone {
						return "Auto-tightening entry was already undone.", nil
					}
					return fmt.Sprintf("Undid automatic tightening %s for rule %s.", rec.Entry, rec.Rule), nil
				}, nil
		},
	)
}

func undoTightenPreview(rec assistantwire.UrgentCallAutoTighten) (before, after string) {
	switch rec.Action {
	case assistantwire.UrgentTightenSeverityP0Only:
		prev := rec.PreviousMinSeverity
		if !prev.Known() {
			prev = connectorwire.OncallSeverityP1
		}
		cur := rec.CurrentMinSeverity
		if !cur.Known() {
			cur = connectorwire.OncallSeverityP0
		}
		return "min_severity=" + string(cur), "min_severity=" + string(prev)
	case assistantwire.UrgentTightenPushWindowLonger:
		prev := rec.PreviousPushWindowMin
		if prev < OncallPushWindowMin || prev > OncallPushWindowMax {
			prev = OncallPushWindowDefault
		}
		cur := rec.CurrentPushWindowMin
		if cur < OncallPushWindowMin || cur > OncallPushWindowMax {
			cur = min(prev+1, OncallPushWindowMax)
		}
		return fmt.Sprintf("push_window_minutes=%d", cur), fmt.Sprintf("push_window_minutes=%d", prev)
	case assistantwire.UrgentTightenQuietOverrideOff:
		return "p0_break_quiet=false", "p0_break_quiet=true"
	case assistantwire.UrgentTightenTriggerDisabled:
		return "oncall.enabled=false", "oncall.enabled=true"
	case assistantwire.UrgentTightenRuleDisabled:
		return rec.Rule + "=disabled", rec.Rule + "=enabled"
	default:
		return rec.Rule, "restored"
	}
}

// undoTightenEffectText formats a localized, concrete setting before -> after summary without exposing internal enum names (M-1).
// ruleText is what a disabled rule says.
func undoTightenEffectText(l i18n.Lang, rec assistantwire.UrgentCallAutoTighten, ruleText string) string {
	off := i18n.T(l, "assistant-settings_tool.urgent_call_state_off")
	on := i18n.T(l, "assistant-settings_tool.urgent_call_state_on")
	switch rec.Action {
	case assistantwire.UrgentTightenSeverityP0Only:
		prev := rec.PreviousMinSeverity
		if !prev.Known() {
			prev = connectorwire.OncallSeverityP1
		}
		cur := rec.CurrentMinSeverity
		if !cur.Known() {
			cur = connectorwire.OncallSeverityP0
		}
		return i18n.T(l, "assistant-settings_tool.change_urgent_call_oncall_min_severity", i18n.Args{
			"before": string(cur), "after": string(prev),
		})
	case assistantwire.UrgentTightenPushWindowLonger:
		prev := rec.PreviousPushWindowMin
		if prev < OncallPushWindowMin || prev > OncallPushWindowMax {
			prev = OncallPushWindowDefault
		}
		cur := rec.CurrentPushWindowMin
		if cur < OncallPushWindowMin || cur > OncallPushWindowMax {
			cur = min(prev+1, OncallPushWindowMax)
		}
		return i18n.T(l, "assistant-settings_tool.change_urgent_call_oncall_push_window_minutes", i18n.Args{
			"before": strconv.Itoa(cur), "after": strconv.Itoa(prev),
		})
	case assistantwire.UrgentTightenQuietOverrideOff:
		return i18n.T(l, "assistant-settings_tool.change_urgent_call_oncall_p0_break_quiet", i18n.Args{
			"before": off, "after": on,
		})
	case assistantwire.UrgentTightenTriggerDisabled:
		return i18n.T(l, "assistant-settings_tool.change_urgent_call_oncall_enabled", i18n.Args{
			"before": off, "after": on,
		})
	default:
		return i18n.T(l, "assistant-settings_tool.change_urgent_call_rule_reenable", i18n.Args{
			"rule": ruleText,
		})
	}
}

// PrepareRuleChange validates an urgent_call.rules add/update/remove mutation and returns its approval card text and apply callback.
func (c *Component) PrepareRuleChange(ctx context.Context, action string, raw json.RawMessage) (
	unchanged, before, after string,
	cardText func(i18n.Lang) string,
	apply func(context.Context) (string, error),
	err error,
) {
	var v struct {
		ID   string `json:"id"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", "", "", nil, nil, errors.New(`value must be {"id", "text"}`)
	}
	v.ID = strings.TrimSpace(v.ID)
	v.Text = strings.Join(strings.Fields(v.Text), " ")
	if c.host.Store() == nil {
		return "", "", "", nil, nil, errors.New("no database on this hub")
	}
	set, err := c.Settings(ctx)
	if err != nil {
		return "", "", "", nil, nil, err
	}
	language := c.Language(ctx)
	at := slices.IndexFunc(set.Rules, func(r Rule) bool { return r.ID == v.ID })
	if (action == "add" || action == "update") && (v.Text == "" || utf8.RuneCountInString(v.Text) > RuleTextMax) {
		return "", "", "", nil, nil, fmt.Errorf("text must be 1 to %d characters", RuleTextMax)
	}
	switch action {
	case "add":
		if len(set.Rules) >= RulesMax {
			return "", "", "", nil, nil, fmt.Errorf("the list already has %d rules: remove one first", RulesMax)
		}
		if slices.ContainsFunc(set.Rules, func(r Rule) bool { return strings.EqualFold(RuleText(r, language), v.Text) }) {
			return "That rule is already in the list.", "", "", nil, nil, nil
		}
		id := "r_" + randomHex(3)
		return "", "", "",
			func(l i18n.Lang) string {
				return i18n.T(l, "assistant-urgent_call.rule_add", i18n.Args{"text": v.Text})
			},
			func(ctx context.Context) (string, error) { return c.AddRule(ctx, id, v.Text) }, nil
	case "update", "remove":
		if at < 0 {
			return "", "", "", nil, nil, fmt.Errorf("no rule %q: get lists them", v.ID)
		}
		old := RuleText(set.Rules[at], language)
		if action == "update" {
			return "", old, v.Text,
				func(l i18n.Lang) string {
					return i18n.T(l, "assistant-urgent_call.rule_update", i18n.Args{"old": old, "text": v.Text})
				},
				func(ctx context.Context) (string, error) { return c.UpdateRule(ctx, v.ID, v.Text) }, nil
		}
		return "", "", "",
			func(l i18n.Lang) string {
				return i18n.T(l, "assistant-urgent_call.rule_remove", i18n.Args{"text": old})
			},
			func(ctx context.Context) (string, error) { return c.RemoveRule(ctx, v.ID) }, nil
	}
	return "", "", "", nil, nil, fmt.Errorf("unknown action %q", action)
}
