package settings

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The compact Assistant tool surface and pinned skill summaries are bounded by these four byte budgets.
// Each is saved by the owner through persona_settings; an unset or out-of-range value keeps the shipped default.
const (
	defaultToolStartupBudgetBytes      = 20_000
	defaultToolDiscoveryBudgetBytes    = 40_000
	defaultPinnedSkillSummaryBytes     = 8 << 10
	defaultPinnedSkillSummaryItemBytes = 2 << 10
	minToolBudgetBytes                 = 1024
	maxToolBudgetBytes                 = 128_000
	minPinnedSkillSummaryBytes         = 1024
	maxPinnedSkillSummaryBytes         = 32 << 10
	minPinnedSkillSummaryItemBytes     = 256
	maxPinnedSkillSummaryItemBytes     = 8 << 10
)

// ValidToolStartupBudgetBytes reports whether value is an accepted compact tool startup budget, 1 KiB to 128 KiB.
func ValidToolStartupBudgetBytes(value int) bool {
	return value >= minToolBudgetBytes && value <= maxToolBudgetBytes
}

// ToolStartupBudget returns the saved compact tool startup budget, or 20,000 bytes when unset or out of range.
func ToolStartupBudget(saved *int) int {
	if saved != nil && ValidToolStartupBudgetBytes(*saved) {
		return *saved
	}
	return defaultToolStartupBudgetBytes
}

// ValidateToolStartupBudgetBytes refuses a startup budget update outside the accepted range; an absent update is valid.
func ValidateToolStartupBudgetBytes(update *int) error {
	if update != nil && !ValidToolStartupBudgetBytes(*update) {
		return i18n.Err("assistant-settings_tool.bad_tool_startup_budget_bytes")
	}
	return nil
}

// ValidToolDiscoveryBudgetBytes reports whether value is an accepted tool discovery budget, 1 KiB to 128 KiB.
func ValidToolDiscoveryBudgetBytes(value int) bool {
	return value >= minToolBudgetBytes && value <= maxToolBudgetBytes
}

// ToolDiscoveryBudget returns the saved tool discovery (search) budget, or 40,000 bytes when unset or out of range.
func ToolDiscoveryBudget(saved *int) int {
	if saved != nil && ValidToolDiscoveryBudgetBytes(*saved) {
		return *saved
	}
	return defaultToolDiscoveryBudgetBytes
}

// ValidateToolDiscoveryBudgetBytes refuses a discovery budget update outside the accepted range; an absent update is valid.
func ValidateToolDiscoveryBudgetBytes(update *int) error {
	if update != nil && !ValidToolDiscoveryBudgetBytes(*update) {
		return i18n.Err("assistant-settings_tool.bad_tool_discovery_budget_bytes")
	}
	return nil
}

// ValidPinnedSkillSummaryBytes reports whether value is an accepted total pinned skill summary budget, 1 KiB to 32 KiB.
func ValidPinnedSkillSummaryBytes(value int) bool {
	return value >= minPinnedSkillSummaryBytes && value <= maxPinnedSkillSummaryBytes
}

// PinnedSkillSummaryBudget returns the saved total pinned skill summary budget, or 8 KiB when unset or out of range.
func PinnedSkillSummaryBudget(saved *int) int {
	if saved != nil && ValidPinnedSkillSummaryBytes(*saved) {
		return *saved
	}
	return defaultPinnedSkillSummaryBytes
}

// ValidatePinnedSkillSummaryBytes refuses a total budget update outside the accepted range; an absent update is valid.
func ValidatePinnedSkillSummaryBytes(update *int) error {
	if update != nil && !ValidPinnedSkillSummaryBytes(*update) {
		return i18n.Err("assistant-settings_tool.bad_pinned_skill_summary_bytes")
	}
	return nil
}

// ValidPinnedSkillSummaryItemBytes reports whether value is an accepted per-skill pinned summary budget, 256 B to 8 KiB.
func ValidPinnedSkillSummaryItemBytes(value int) bool {
	return value >= minPinnedSkillSummaryItemBytes && value <= maxPinnedSkillSummaryItemBytes
}

// PinnedSkillSummaryItemBudget returns the saved per-skill pinned summary budget, or 2 KiB when unset or out of range.
func PinnedSkillSummaryItemBudget(saved *int) int {
	if saved != nil && ValidPinnedSkillSummaryItemBytes(*saved) {
		return *saved
	}
	return defaultPinnedSkillSummaryItemBytes
}

// ValidatePinnedSkillSummaryItemBudget refuses a per-skill budget update outside the accepted range; an absent update is valid.
func ValidatePinnedSkillSummaryItemBudget(update *int) error {
	if update != nil && !ValidPinnedSkillSummaryItemBytes(*update) {
		return i18n.Err("assistant-settings_tool.bad_pinned_skill_summary_item_bytes")
	}
	return nil
}

// BudgetIntNames are the adjustable budget setting names shared with the settings catalog.
var BudgetIntNames = []string{
	"tool_startup_budget_bytes", "tool_discovery_budget_bytes",
	"pinned_skill_summary_bytes", "pinned_skill_summary_item_bytes",
}

// BudgetCatalogKey returns the persona_settings key for a budget name.
func BudgetCatalogKey(name string) string { return "assistant." + name }

// BudgetIntRange returns the accepted range for a budget name.
func BudgetIntRange(name string) (int, int) {
	switch name {
	case "tool_startup_budget_bytes", "tool_discovery_budget_bytes":
		return minToolBudgetBytes, maxToolBudgetBytes
	case "pinned_skill_summary_bytes":
		return minPinnedSkillSummaryBytes, maxPinnedSkillSummaryBytes
	default:
		return minPinnedSkillSummaryItemBytes, maxPinnedSkillSummaryItemBytes
	}
}

// BudgetIntKeys returns the bad, unchanged, change and saved i18n keys for a budget name.
func BudgetIntKeys(name string) (bad, unchanged, change, saved string) {
	return "assistant-settings_tool.bad_" + name, "assistant-settings_tool.unchanged_" + name,
		"assistant-settings_tool.change_" + name, "assistant-settings_tool.saved_" + name
}

// BudgetIntValue returns the effective value of a budget name.
func BudgetIntValue(b assistantwire.ToolBudgets, name string) int {
	switch name {
	case "tool_startup_budget_bytes":
		return ToolStartupBudget(b.ToolStartupBudgetBytes)
	case "tool_discovery_budget_bytes":
		return ToolDiscoveryBudget(b.ToolDiscoveryBudgetBytes)
	case "pinned_skill_summary_bytes":
		return PinnedSkillSummaryBudget(b.PinnedSkillSummaryBytes)
	default:
		return PinnedSkillSummaryItemBudget(b.PinnedSkillSummaryItemBytes)
	}
}

// BudgetIntField returns the stored field for a budget name.
func BudgetIntField(b *assistantwire.ToolBudgets, name string) **int {
	switch name {
	case "tool_startup_budget_bytes":
		return &b.ToolStartupBudgetBytes
	case "tool_discovery_budget_bytes":
		return &b.ToolDiscoveryBudgetBytes
	case "pinned_skill_summary_bytes":
		return &b.PinnedSkillSummaryBytes
	default:
		return &b.PinnedSkillSummaryItemBytes
	}
}

// EffectiveToolBudgets resolves the four saved budgets to their effective values.
func EffectiveToolBudgets(b assistantwire.ToolBudgets) (startup, discovery, summary, item int) {
	return ToolStartupBudget(b.ToolStartupBudgetBytes), ToolDiscoveryBudget(b.ToolDiscoveryBudgetBytes),
		PinnedSkillSummaryBudget(b.PinnedSkillSummaryBytes), PinnedSkillSummaryItemBudget(b.PinnedSkillSummaryItemBytes)
}

// SavedToolBudgets returns the valid saved tool startup and discovery budgets, or zero while unset.
func SavedToolBudgets(b assistantwire.ToolBudgets) (startup, discovery int) {
	if b.ToolStartupBudgetBytes != nil && ValidToolStartupBudgetBytes(*b.ToolStartupBudgetBytes) {
		startup = *b.ToolStartupBudgetBytes
	}
	if b.ToolDiscoveryBudgetBytes != nil && ValidToolDiscoveryBudgetBytes(*b.ToolDiscoveryBudgetBytes) {
		discovery = *b.ToolDiscoveryBudgetBytes
	}
	return startup, discovery
}

// SavedPinnedSkillBudgets returns the valid saved pinned skill summary budgets, or zero while unset.
func SavedPinnedSkillBudgets(b assistantwire.ToolBudgets) (summary, item int) {
	if b.PinnedSkillSummaryBytes != nil && ValidPinnedSkillSummaryBytes(*b.PinnedSkillSummaryBytes) {
		summary = *b.PinnedSkillSummaryBytes
	}
	if b.PinnedSkillSummaryItemBytes != nil && ValidPinnedSkillSummaryItemBytes(*b.PinnedSkillSummaryItemBytes) {
		item = *b.PinnedSkillSummaryItemBytes
	}
	return summary, item
}

// SOTAToolBudgets builds the compact-surface reply field, or nil while neither tool budget is saved.
func SOTAToolBudgets(b assistantwire.ToolBudgets) *assistantwire.SOTAToolBudgets {
	startup, discovery := SavedToolBudgets(b)
	if startup == 0 && discovery == 0 {
		return nil
	}
	return &assistantwire.SOTAToolBudgets{StartupBytes: startup, DiscoveryBytes: discovery}
}

// ToolBudgetsTouched reports whether the update names any budget field.
func ToolBudgetsTouched(b assistantwire.ToolBudgets) bool {
	return b.ToolStartupBudgetBytes != nil || b.ToolDiscoveryBudgetBytes != nil ||
		b.PinnedSkillSummaryBytes != nil || b.PinnedSkillSummaryItemBytes != nil
}

// ValidateBudgetSettings checks the working-rules and tool budget fields together.
func ValidateBudgetSettings(notes *int, b assistantwire.ToolBudgets) error {
	if err := ValidateAgentNotesDispatchBytes(notes); err != nil {
		return err
	}
	if err := ValidateToolStartupBudgetBytes(b.ToolStartupBudgetBytes); err != nil {
		return err
	}
	if err := ValidateToolDiscoveryBudgetBytes(b.ToolDiscoveryBudgetBytes); err != nil {
		return err
	}
	if err := ValidatePinnedSkillSummaryBytes(b.PinnedSkillSummaryBytes); err != nil {
		return err
	}
	return ValidatePinnedSkillSummaryItemBudget(b.PinnedSkillSummaryItemBytes)
}

// ApplyToolBudgets copies the non-nil budget fields of patch into dst.
func ApplyToolBudgets(dst *assistantwire.ToolBudgets, patch assistantwire.ToolBudgets) {
	if patch.ToolStartupBudgetBytes != nil {
		dst.ToolStartupBudgetBytes = patch.ToolStartupBudgetBytes
	}
	if patch.ToolDiscoveryBudgetBytes != nil {
		dst.ToolDiscoveryBudgetBytes = patch.ToolDiscoveryBudgetBytes
	}
	if patch.PinnedSkillSummaryBytes != nil {
		dst.PinnedSkillSummaryBytes = patch.PinnedSkillSummaryBytes
	}
	if patch.PinnedSkillSummaryItemBytes != nil {
		dst.PinnedSkillSummaryItemBytes = patch.PinnedSkillSummaryItemBytes
	}
}

// ToolBudgetsView resolves the effective budget values for the assistant view.
func ToolBudgetsView(b assistantwire.ToolBudgets) assistantwire.ToolBudgetsView {
	startup, discovery, summary, item := EffectiveToolBudgets(b)
	return assistantwire.ToolBudgetsView{
		ToolStartupBudgetBytes: startup, ToolDiscoveryBudgetBytes: discovery,
		PinnedSkillSummaryBytes: summary, PinnedSkillSummaryItemBytes: item,
	}
}
