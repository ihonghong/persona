package assistantwire

// ToolBudgets holds the saved byte budgets for the compact Assistant tool surface and pinned skill
// summaries. A nil field keeps the shipped default (20000 startup, 40000 discovery, 8 KiB total and 2 KiB per item).
type ToolBudgets struct {
	ToolStartupBudgetBytes      *int `json:"tool_startup_budget_bytes,omitempty"`
	ToolDiscoveryBudgetBytes    *int `json:"tool_discovery_budget_bytes,omitempty"`
	PinnedSkillSummaryBytes     *int `json:"pinned_skill_summary_bytes,omitempty"`
	PinnedSkillSummaryItemBytes *int `json:"pinned_skill_summary_item_bytes,omitempty"`
}

// ToolBudgetsView is the effective budget projection sent in the assistant view.
type ToolBudgetsView struct {
	ToolStartupBudgetBytes      int `json:"tool_startup_budget_bytes"`
	ToolDiscoveryBudgetBytes    int `json:"tool_discovery_budget_bytes"`
	PinnedSkillSummaryBytes     int `json:"pinned_skill_summary_bytes"`
	PinnedSkillSummaryItemBytes int `json:"pinned_skill_summary_item_bytes"`
}
