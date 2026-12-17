package tooltelemetry

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
)

func intp(v int) *int { return &v }

func TestConfiguredBudgetsReachTheCompactProjection(t *testing.T) {
	now := time.Now()
	tools := []proto.Tool{{Name: "ask_user"}, {Name: "task_plan"}}
	base := NewCatalog(tools, nil, &assistantwire.ToolVisibilityPolicies{}, true, false, "exclude")
	// Default: 20,000 startup and the 26,000 / 40,000 reference discovery profiles.
	def := base.WithMainSurface(nil, true, "", "en", nil).projectSOTASurface(toolfold.SceneMain, nil, nil, now)
	if def.state.BudgetBytes() != 20_000 || def.budget.Profiles[0].DiscoveryBudgetBytes != 26_000 || def.budget.Profiles[1].DiscoveryBudgetBytes != 40_000 {
		t.Fatalf("default budgets changed: startup=%d profiles=%+v", def.state.BudgetBytes(), def.budget.Profiles)
	}
	// Saved budgets: startup 12,000, discovery 30,000 (caps Antigravity at 26,000 and Claude Code at 30,000).
	configured := base.WithMainSurface(nil, true, "", "en", nil).WithBudgets(assistantwire.ToolBudgets{ToolStartupBudgetBytes: intp(12_000), ToolDiscoveryBudgetBytes: intp(30_000)}).projectSOTASurface(toolfold.SceneMain, nil, nil, now)
	if configured.state.BudgetBytes() != 12_000 {
		t.Fatalf("configured startup = %d, want 12000", configured.state.BudgetBytes())
	}
	if configured.budget.Profiles[0].DiscoveryBudgetBytes != 26_000 || configured.budget.Profiles[1].DiscoveryBudgetBytes != 30_000 {
		t.Fatalf("configured discovery profiles = %+v", configured.budget.Profiles)
	}
	// load_all_tools on: no compact projection is produced at all (the legacy path decides every tool direct).
	loadAll := NewCatalog(tools, nil, &assistantwire.ToolVisibilityPolicies{}, true, true, "exclude").WithSOTASurface(nil, true, "", "en", nil).WithBudgets(assistantwire.ToolBudgets{ToolStartupBudgetBytes: intp(12_000), ToolDiscoveryBudgetBytes: intp(30_000)})
	if loadAll.compactSurface(toolfold.SceneMain) && loadAll.loadAll {
		t.Fatal("load_all_tools must keep the surface legacy")
	}
	if states, _ := loadAll.loadingStates(toolfold.SceneMain, nil, nil, now); states["ask_user"] != assistantwire.CapabilityStateEager || states["task_plan"] != assistantwire.CapabilityStateEager {
		t.Fatalf("load_all_tools did not keep every tool eager: %v", states)
	}
}

func TestPinnedSkillsCarrySavedBudgets(t *testing.T) {
	store := testDatabase(t)
	c := New("owner", func() Database { return store }, t.Logf)
	if _, err := c.savePins(t.Context(), false, []assistantwire.CapabilityPin{
		{Kind: assistantwire.CapabilitySkill, Name: "shared", Scene: "*", Mode: assistantwire.CapabilityPinned},
	}); err != nil {
		t.Fatal(err)
	}
	if out := c.PinnedSkills(t.Context(), false, "en"); out.LimitBytes != 0 || out.ItemLimitBytes != 0 {
		t.Fatalf("unset budgets were sent: %+v", out)
	}
	c.WithToolBudgets(func(context.Context) assistantwire.ToolBudgets {
		return assistantwire.ToolBudgets{PinnedSkillSummaryBytes: intp(12 << 10), PinnedSkillSummaryItemBytes: intp(3 << 10)}
	})
	if out := c.PinnedSkills(t.Context(), false, "en"); out.LimitBytes != 12<<10 || out.ItemLimitBytes != 3<<10 {
		t.Fatalf("saved budgets were not sent: %+v", out)
	}
}

func TestConfiguredBudgetsReachDiscoveryReply(t *testing.T) {
	c := New("owner", nil, t.Logf)
	reply := map[string]any{}
	c.ApplyMainSurface(t.Context(), reply, assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen}, "session", "en", nil, nil)
	if b, ok := reply["sota_budgets"]; ok && b != nil {
		t.Fatalf("unset budgets sent: %+v", b)
	}
	c.WithToolBudgets(func(context.Context) assistantwire.ToolBudgets {
		return assistantwire.ToolBudgets{ToolStartupBudgetBytes: intp(12_000), ToolDiscoveryBudgetBytes: intp(30_000)}
	})
	c.ApplyMainSurface(t.Context(), reply, assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen}, "session", "en", nil, nil)
	b, ok := reply["sota_budgets"].(*assistantwire.SOTAToolBudgets)
	if !ok || b.StartupBytes != 12_000 || b.DiscoveryBytes != 30_000 {
		t.Fatalf("configured budgets not sent: %+v", reply["sota_budgets"])
	}
}
