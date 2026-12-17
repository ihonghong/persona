package settings

import "testing"

func TestBudgetSettingsDefaultsAndValidation(t *testing.T) {
	if got := ToolStartupBudget(nil); got != 20_000 {
		t.Fatalf("default startup budget = %d, want 20000", got)
	}
	if got := ToolDiscoveryBudget(nil); got != 40_000 {
		t.Fatalf("default discovery budget = %d, want 40000", got)
	}
	if got := PinnedSkillSummaryBudget(nil); got != 8<<10 {
		t.Fatalf("default pinned skill summary budget = %d, want 8192", got)
	}
	if got := PinnedSkillSummaryItemBudget(nil); got != 2<<10 {
		t.Fatalf("default pinned skill summary item budget = %d, want 2048", got)
	}
	// A saved value inside the range is used; one outside it falls back to the default.
	for _, tc := range []struct {
		name  string
		valid func(int) bool
		eff   func(*int) int
		def   int
		lo    int
		hi    int
	}{
		{"startup", ValidToolStartupBudgetBytes, ToolStartupBudget, 20_000, 1024, 128_000},
		{"discovery", ValidToolDiscoveryBudgetBytes, ToolDiscoveryBudget, 40_000, 1024, 128_000},
		{"summary", ValidPinnedSkillSummaryBytes, PinnedSkillSummaryBudget, 8 << 10, 1024, 32 << 10},
		{"item", ValidPinnedSkillSummaryItemBytes, PinnedSkillSummaryItemBudget, 2 << 10, 256, 8 << 10},
	} {
		lo, hi := tc.lo, tc.hi
		if !tc.valid(lo) || !tc.valid(hi) || tc.valid(lo-1) || tc.valid(hi+1) || tc.valid(0) || tc.valid(-1) {
			t.Errorf("%s valid() accepts the wrong range: want [%d,%d]", tc.name, lo, hi)
		}
		if got := tc.eff(&lo); got != lo {
			t.Errorf("%s effective(saved=%d) = %d", tc.name, lo, got)
		}
		bad := hi + 1
		if got := tc.eff(&bad); got != tc.def {
			t.Errorf("%s effective(saved out of range) = %d, want default %d", tc.name, got, tc.def)
		}
	}
	if ValidateToolStartupBudgetBytes(nil) != nil || ValidateToolDiscoveryBudgetBytes(nil) != nil ||
		ValidatePinnedSkillSummaryBytes(nil) != nil || ValidatePinnedSkillSummaryItemBudget(nil) != nil {
		t.Fatal("an absent update must be valid")
	}
	bad := 1
	for _, v := range []func(*int) error{ValidateToolStartupBudgetBytes, ValidateToolDiscoveryBudgetBytes, ValidatePinnedSkillSummaryBytes, ValidatePinnedSkillSummaryItemBudget} {
		if v(&bad) == nil {
			t.Error("an out-of-range update must be refused")
		}
	}
}
