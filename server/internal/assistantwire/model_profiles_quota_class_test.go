package assistantwire

import (
	"encoding/json"
	"testing"
)

// A tier's quota class is the one it states; left out, it follows the role: review stages, read-only roles, the
// supervision role and the deep presets judge, every other tier executes.
func TestModelTierQuotaClass(t *testing.T) {
	for _, c := range []struct {
		name string
		tier ModelTier
		want string
	}{
		{"fast", ModelTier{}, QuotaClassExecution},
		{"build", ModelTier{Aliases: []string{"quick"}}, QuotaClassExecution},
		{"deep", ModelTier{}, QuotaClassJudgment},
		{"@strong", ModelTier{}, QuotaClassJudgment},
		{"architect", ModelTier{Aliases: []string{"max"}}, QuotaClassJudgment},
		{SuperviseRole, ModelTier{}, QuotaClassJudgment},
		{"reader", ModelTier{Readonly: true}, QuotaClassJudgment},
		{"check", ModelTier{PipelineKind: RolePipelineStageKindReview}, QuotaClassJudgment},
		{"deep", ModelTier{QuotaClass: QuotaClassExecution}, QuotaClassExecution},
		{"fast", ModelTier{QuotaClass: QuotaClassJudgment}, QuotaClassJudgment},
		{"fast", ModelTier{QuotaClass: "nonsense"}, QuotaClassExecution},
	} {
		if got := c.tier.QuotaClassFor(c.name); got != c.want {
			t.Errorf("tier %q %+v: quota class %q, want %q", c.name, c.tier, got, c.want)
		}
	}
	for in, want := range map[string]string{"": "", " judgment ": QuotaClassJudgment, "execution": QuotaClassExecution} {
		if got, ok := CanonicalQuotaClass(in); !ok || got != want {
			t.Errorf("CanonicalQuotaClass(%q) = %q, %v", in, got, ok)
		}
	}
	if _, ok := CanonicalQuotaClass("Judgment"); ok {
		t.Error("an unknown quota class is accepted")
	}
	// The field is left out of the stored tier until the owner states it, and survives a round trip when stated.
	if raw, _ := json.Marshal(ModelTier{Launcher: "a"}); containsQuotaClass(raw) {
		t.Errorf("an unstated quota class is stored: %s", raw)
	}
	stated := ModelTier{Launcher: "a", QuotaClass: QuotaClassJudgment}
	raw, _ := json.Marshal(stated)
	var back ModelTier
	if err := json.Unmarshal(raw, &back); err != nil || back.QuotaClass != QuotaClassJudgment || !containsQuotaClass(raw) {
		t.Errorf("round trip: %s %v", raw, err)
	}
	if stated.Equal(ModelTier{Launcher: "a"}) {
		t.Error("tiers that differ only in quota class compare equal")
	}
}

func containsQuotaClass(raw []byte) bool {
	var m map[string]json.RawMessage
	_ = json.Unmarshal(raw, &m)
	_, ok := m["quota_class"]
	return ok
}
