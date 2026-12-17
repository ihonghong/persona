package models

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func (c *Component) AgyProfiles(ctx context.Context, machine string) assistantwire.AgyProfiles {
	if devices := c.host.DeviceLayer(); devices != nil {
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if raw, err := devices.CallNode(ctx, machine, assistantwire.AgyProfilesListRPC, nil); err == nil {
			var profiles assistantwire.AgyProfiles
			if json.Unmarshal(raw, &profiles) == nil && (profiles.PoolMode == assistantwire.AgyPoolExplicit || profiles.PoolMode.CrossAccount()) {
				return profiles
			}
		}
	}
	return assistantwire.AgyProfiles{}
}

func (c *Component) LimitFallbackOrder(ctx context.Context, current ConversationExecution, configured []string, isQuota, auto bool, limit int, launchers func(context.Context) ([]proto.Launcher, error)) []string {
	if proto.IsAgyAccountLauncher(current.Launcher) {
		profiles := c.AgyProfiles(ctx, current.Machine)
		if profiles.PoolMode == "" || !auto || current.Launcher != "agy" || slices.ContainsFunc(profiles.Profiles, func(profile assistantwire.AgyProfileView) bool {
			return profile.ID != "" || strings.HasPrefix(profile.Launcher, "agy@")
		}) {
			return c.agyLimitFallbackOrder(ctx, current, profiles, configured, isQuota)
		}
	}
	if !auto {
		return configured
	}
	available, _ := launchers(ctx)
	available = slices.DeleteFunc(slices.Clone(available), func(launcher proto.Launcher) bool {
		return strings.HasPrefix(launcher.Name, "agy@")
	})
	return autonomy.LimitFallbackOrder(available, current.Launcher, limit)
}

func (c *Component) agyLimitFallbackOrder(ctx context.Context, current ConversationExecution, profiles assistantwire.AgyProfiles, configured []string, isQuota bool) []string {
	var choices, other []string
	for _, name := range configured {
		if !proto.IsAgyAccountLauncher(name) {
			other = append(other, name)
		} else if name != current.Launcher {
			choices = append(choices, name)
		}
	}
	if profiles.PoolMode == "" {
		return other
	}
	automatic := profiles.PoolMode.CrossAccount() && isQuota
	if automatic {
		for _, profile := range profiles.Profiles {
			if profile.Launcher != current.Launcher && !slices.Contains(choices, profile.Launcher) {
				choices = append(choices, profile.Launcher)
			}
		}
	}
	if len(choices) == 0 {
		return other
	}
	for _, profile := range profiles.Profiles {
		if profile.Launcher == current.Launcher && profile.DuplicateOf != "" {
			choices = slices.DeleteFunc(choices, func(name string) bool { return name == profile.DuplicateOf })
			break
		}
	}
	eligible := c.RankAgyAccounts(ctx, current.Machine, current.Model, profiles, choices)
	if !automatic {
		return slices.DeleteFunc(slices.Clone(configured), func(name string) bool {
			return proto.IsAgyAccountLauncher(name) && !slices.Contains(eligible, name)
		})
	}
	return append(eligible, other...)
}

// LimitFallbackStillAllowed rechecks the saved choice without substituting a
// newly eligible account. An unavailable profile list leaves the switch queued.
func (c *Component) LimitFallbackStillAllowed(ctx context.Context, current, target ConversationExecution, row proto.Session) (allowed, known bool) {
	if target.Machine != current.Machine {
		return false, true
	}
	settings := c.host.Settings(ctx)
	configured := CleanLimitFallbacks(settings.limitFallbacks)
	if !proto.IsAgyAccountLauncher(current.Launcher) || !proto.IsAgyAccountLauncher(target.Launcher) {
		return settings.automaticLimitFallbacks || slices.Contains(configured, target.Launcher), true
	}
	profiles := c.AgyProfiles(ctx, current.Machine)
	if profiles.PoolMode == "" {
		return false, false
	}
	quota := c.host.LimitOfTurn(row).TurnErrorKind == proto.TurnErrorUsageLimit
	return slices.Contains(c.agyLimitFallbackOrder(ctx, current, profiles, configured, quota), target.Launcher), true
}

type agyAccountRank struct {
	launcher string
	headroom candidateHeadroom
	active   int
	priority int
}

func compareAgyAccounts(a, b agyAccountRank) int {
	if a.headroom.Known != b.headroom.Known {
		if a.headroom.Known {
			return -1
		}
		return 1
	}
	return cmp.Or(cmp.Compare(b.headroom.H, a.headroom.H), cmp.Compare(a.active, b.active), cmp.Compare(a.priority, b.priority))
}

func (c *Component) RankAgyAccounts(ctx context.Context, machine, model string, profiles assistantwire.AgyProfiles, allowed []string) []string {
	devices := c.host.DeviceLayer()
	if devices == nil || len(allowed) == 0 {
		return nil
	}
	active := make(map[string]int)
	sessions, _ := c.host.NodeSessionsWhere(machine, proto.ActiveAgySession)
	for _, session := range sessions {
		active[session.Launcher]++
	}
	accounts := devices.UsageAccounts(ctx)
	now := time.Now()
	var ranked []agyAccountRank
	for _, profile := range profiles.Profiles {
		name := profile.Launcher
		priority := slices.Index(allowed, name)
		if !proto.IsAgyAccountLauncher(name) || priority < 0 ||
			profile.Enabled != proto.BoolTrue || profile.SignedIn != proto.BoolTrue || profile.DuplicateOf != "" {
			continue
		}
		target := proto.Launcher{Name: name, Agent: "agy", QuotaScope: proto.AgyAccountScope(name, "")}
		if _, bad := c.CandidateLauncherHealth(ctx, machine, name, target.QuotaScope); bad {
			continue
		}
		if model != "" {
			if _, cooling := c.ModelCapacityCooldown(ctx, machine, name, target.QuotaScope, model, now); cooling {
				continue
			}
			if _, limited := c.ModelQuotaUnavailable(ctx, machine, name, model); limited {
				continue
			}
			if !c.LauncherModelSet(ctx, machine, name)[model] {
				if _, offered := c.ResolveLauncherModel(ctx, machine, name, model); !offered {
					continue
				}
			}
		} else if c.AgyDefaultModelExhausted(ctx, machine, name, "agy") {
			continue
		}
		local, _ := c.machineLocalAccounts(ctx, accounts, machine, "antigravity", target)
		headroom := headroomOfFor(local, "antigravity", model, now, CandidatePolicyPace)
		if !headroom.exhaustedUntil.IsZero() {
			continue
		}
		ranked = append(ranked, agyAccountRank{name, headroom, active[name], priority})
	}
	slices.SortFunc(ranked, compareAgyAccounts)
	out := make([]string, 0, len(ranked))
	for _, candidate := range ranked {
		out = append(out, candidate.launcher)
	}
	return out
}

func agyAccountFromDraft(draft assistantwire.LaunchDraftInput, launcher string) string {
	if draft.Runtime != "" && draft.Runtime != "agy" {
		return ""
	}
	if draft.Channel == "" {
		return launcher
	}
	if draft.Channel == proto.NativeChannel("agy") && (launcher == "" || launcher == "agy") {
		return "agy"
	}
	if name, ok := proto.ShellChannelLauncher(draft.Channel); ok && (launcher == "" || launcher == name) {
		return name
	}
	return ""
}

func (c *Component) pooledAgyLauncher(ctx context.Context, machine, launcher, model string) (string, string) {
	if !proto.IsAgyAccountLauncher(launcher) {
		return "", ""
	}
	profiles := c.AgyProfiles(ctx, machine)
	if profiles.PoolMode != assistantwire.AgyPoolPooled || len(profiles.Profiles) < 2 {
		return "", ""
	}
	if model == "" {
		rows, err := c.LauncherModelRows(ctx, machine, launcher, false)
		if err != nil {
			return "", ""
		}
		for _, row := range rows.Models {
			if row.Default {
				model = row.ID
				break
			}
		}
	}
	if strings.TrimSpace(model) == "" {
		return "", ""
	}
	choices := make([]string, 0, len(profiles.Profiles))
	for _, profile := range profiles.Profiles {
		choices = append(choices, profile.Launcher)
	}
	if ranked := c.RankAgyAccounts(ctx, machine, model, profiles, choices); len(ranked) > 0 && ranked[0] != launcher {
		return ranked[0], model
	}
	return "", ""
}
