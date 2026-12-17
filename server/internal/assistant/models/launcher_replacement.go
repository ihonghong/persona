package models

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
)

// Default automatic launcher replacement and fallback priority:
// Antigravity (agy) first, Claude-family second, other non-Codex launchers third,
// and Codex/GPT last as a fallback (and reserved for runbook/ops work or when no
// non-Codex alternative is usable).
const (
	replacementPriorityAgy    = 0
	replacementPriorityClaude = 1
	replacementPriorityOther  = 2
	replacementPriorityCodex  = 3
)

// ReplacementAgentKind normalizes a launcher's resolved agent metadata (or canonical
// built-in launcher name when agent metadata is absent) into a coarse family used
// for automatic replacement ordering. Unknown custom wrappers return "" so their
// relative order is preserved without guessing.
func ReplacementAgentKind(name, agent string) string {
	switch strings.ToLower(strings.TrimSpace(agent)) {
	case "agy", "antigravity":
		return "agy"
	case "claude", "claude-code":
		return "claude"
	case "codex", "openai", "gpt":
		return "codex"
	case "":
	default:
		return strings.ToLower(strings.TrimSpace(agent))
	}
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "agy", "antigravity":
		return "agy"
	case "claude", "claude-code":
		return "claude"
	case "codex", "codex-app", "codex_app":
		return "codex"
	case "pi", "cursor", "opencode", "omp", "traex":
		return strings.ToLower(strings.TrimSpace(name))
	default:
		return ""
	}
}

// replacementPriority returns the default automatic replacement rank (lower wins):
// agy (0) > Claude family & unmarked default wrappers (1) > other non-Codex agents (2) > Codex (3).
// Unmarked custom wrappers (empty agent and non-built-in name) share the Claude-family
// tier so existing custom Claude-wrapper lists retain their declared relative order
// while still yielding to agy and ranking ahead of Codex.
func replacementPriority(name, agent string) int {
	switch ReplacementAgentKind(name, agent) {
	case "agy":
		return replacementPriorityAgy
	case "claude", "":
		return replacementPriorityClaude
	case "codex":
		return replacementPriorityCodex
	default:
		return replacementPriorityOther
	}
}

// isCodexReplacement reports whether a launcher runs Codex/GPT.
func isCodexReplacement(name, agent string) bool {
	return ReplacementAgentKind(name, agent) == "codex"
}

// RunbookOpsTokens identify tiers or tasks explicitly scoped to mechanical runbook /
// deployment / operations execution where Codex may remain eligible as a fallback.
var RunbookOpsTokens = []string{
	"deploy", "deployment", "ops", "operation", "operations",
	"runbook", "playbook", "release", "infra", "sre",
	"maintenance", "oncall", "patrol", "mechanical",
}

// DevWorkTokens identify development, debugging, design, or research work that
// should never be automatically routed to Codex while a non-Codex launcher is usable.
var DevWorkTokens = []string{
	"dev", "development", "code", "coding", "debug", "debugging",
	"design", "architect", "architecture", "research", "implement",
	"implementation", "core", "feature", "refactor", "review",
	"investigate", "investigation", "fix", "bug",
}

// IsRunbookOpsTask reports whether a task is explicitly scoped to mechanical
// runbook/ops execution: its tier/description wins when a tier is named,
// otherwise its title/why text. Read-only tasks and ordinary engineering,
// debugging, design or research work return false so Codex stays a last resort.
func IsRunbookOpsTask(tier, tierDesc string, readonly bool, title, why string) bool {
	if strings.TrimSpace(tier) != "" {
		return IsRunbookOpsTier(tier, tierDesc)
	}
	return !readonly && IsRunbookOpsTaskText(title, why)
}

// IsRunbookOpsTaskText reports whether a task's title/why text explicitly
// describes mechanical runbook/ops execution, returning false for ordinary
// development, debugging, design or research work.
func IsRunbookOpsTaskText(title, why string) bool {
	combined := strings.ToLower(strings.TrimSpace(title + " " + why))
	if combined == "" {
		return false
	}
	if ContainsWordToken(combined, DevWorkTokens) ||
		ContainsAnySubstring(combined, "开发", "研发", "编码", "排查", "调试", "设计", "架构", "研究") { // i18n-ignore
		return false
	}
	return ContainsWordToken(combined, RunbookOpsTokens) ||
		ContainsAnySubstring(combined, "运维", "部署", "照手册", "按手册", "手册执行", "巡检", "值守") // i18n-ignore
}

// IsRunbookOpsTier reports whether a tier's name or description explicitly scopes it
// to mechanical runbook/ops work (for example "deploy" / "Follow a runbook") rather
// than development, debugging, design, or research.
func IsRunbookOpsTier(name, description string) bool {
	nameLower := strings.ToLower(strings.TrimSpace(name))
	descLower := strings.ToLower(strings.TrimSpace(description))
	if ContainsWordToken(nameLower, DevWorkTokens) || ContainsWordToken(descLower, DevWorkTokens) {
		return false
	}
	if ContainsWordToken(nameLower, RunbookOpsTokens) || ContainsWordToken(descLower, RunbookOpsTokens) {
		return true
	}
	// Match localized runbook/ops tier descriptions without overriding engineering descriptions.
	if ContainsAnySubstring(descLower, "开发", "研发", "编码", "排查", "调试", "设计", "架构", "研究") { // i18n-ignore
		return false
	}
	return ContainsAnySubstring(descLower, "运维", "部署", "照手册", "按手册", "手册执行", "巡检", "值守") // i18n-ignore
}

func ContainsWordToken(text string, tokens []string) bool {
	if text == "" {
		return false
	}
	fields := strings.FieldsFunc(text, func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'))
	})
	for _, f := range fields {
		if slices.Contains(tokens, f) {
			return true
		}
	}
	return false
}

func ContainsAnySubstring(text string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(text, sub) {
			return true
		}
	}
	return false
}

// ReplacementReadonlyCompatible reports whether a launcher with the given agent and
// source can run a read-only task (Claude Code, Antigravity companion, or Codex).
func ReplacementReadonlyCompatible(name, agent, source string) bool {
	switch ReplacementAgentKind(name, agent) {
	case "claude", "":
		return true
	case "agy":
		return compat.Source(source) == proto.HostAgy
	case "codex":
		return true
	default:
		return false
	}
}

// SortReplacementOrder stably orders items by default replacement priority
// (agy > Claude family > other non-Codex > Codex), preserving relative order
// within each priority tier.
func SortReplacementOrder[T any](items []T, key func(T) (name, agent string)) {
	slices.SortStableFunc(items, func(a, b T) int {
		na, aa := key(a)
		nb, ab := key(b)
		pa, pb := replacementPriority(na, aa), replacementPriority(nb, ab)
		if pa != pb {
			if pa < pb {
				return -1
			}
			return 1
		}
		return 0
	})
}

// SelectReplacementCandidates filters and orders automatic replacement candidates:
//   - always orders agy > Claude family > other non-Codex > Codex;
//   - when allowCodexWithOthers is false (non-ops work) and at least one non-Codex
//     candidate is available, Codex candidates are omitted so Codex is only used as
//     a last-resort fallback.
func SelectReplacementCandidates[T any](items []T, key func(T) (name, agent string), allowCodexWithOthers bool) []T {
	if len(items) == 0 {
		return nil
	}
	out := slices.Clone(items)
	SortReplacementOrder(out, key)
	if !allowCodexWithOthers {
		var nonCodex []T
		for _, item := range out {
			name, agent := key(item)
			if !isCodexReplacement(name, agent) {
				nonCodex = append(nonCodex, item)
			}
		}
		if len(nonCodex) > 0 {
			return nonCodex
		}
	}
	return out
}
