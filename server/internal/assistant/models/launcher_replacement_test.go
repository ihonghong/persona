package models

import (
	"testing"
)

func TestReplacementPriorityAndTaskClassification(t *testing.T) {
	if pAgy, pClaude, pWrapper, pPi, pCodex :=
		replacementPriority("agy", "agy"),
		replacementPriority("claude", "claude"),
		replacementPriority("gw-custom", ""),
		replacementPriority("pi", "pi"),
		replacementPriority("codex", "codex"); !(pAgy < pClaude && pClaude == pWrapper && pWrapper < pPi && pPi < pCodex) {
		t.Fatalf("unexpected priority order: agy=%d claude=%d wrapper=%d pi=%d codex=%d",
			pAgy, pClaude, pWrapper, pPi, pCodex)
	}

	cases := []struct {
		name string
		tier string
		desc string
		want bool
	}{
		{name: "dev tier", tier: "dev", desc: "Development, debugging and research", want: false},
		{name: "core tier", tier: "core", desc: "Core design and implementation", want: false},
		{name: "research tier", tier: "research", desc: "Long-context research", want: false},
		{name: "deploy tier", tier: "deploy", desc: "Follow a runbook", want: true},
		{name: "ops tier", tier: "ops", desc: "Routine operations", want: true},
		{name: "localized ops desc", tier: "custom", desc: "按手册执行运维部署", want: true},
		{name: "mixed dev and deploy stays non-ops", tier: "dev-deploy", desc: "Development and deployment", want: false},
	}
	for _, tc := range cases {
		if got := IsRunbookOpsTier(tc.tier, tc.desc); got != tc.want {
			t.Errorf("%s: isRunbookOpsTier(%q, %q) = %v, want %v", tc.name, tc.tier, tc.desc, got, tc.want)
		}
	}
}

func TestIsRunbookOpsTaskText(t *testing.T) {
	cases := []struct {
		name       string
		tier, desc string
		readonly   bool
		title, why string
		want       bool
	}{
		{"tier wins over text", "dev", "Development", false, "deploy the thing", "runbook", false},
		{"ops tier", "deploy", "Follow a runbook", false, "Fix bug", "", true},
		{"readonly text never ops", "", "", true, "运维巡检", "照手册执行", false},
		{"english ops text", "", "", false, "Run the deployment", "follow the runbook", true},
		{"chinese ops text", "", "", false, "按手册巡检值守", "", true},
		{"engineering text", "", "", false, "Fix a debug bug", "架构设计与研究", false},
		{"empty text", "", "", false, "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsRunbookOpsTask(tc.tier, tc.desc, tc.readonly, tc.title, tc.why); got != tc.want {
				t.Fatalf("IsRunbookOpsTask = %v, want %v", got, tc.want)
			}
		})
	}
}
