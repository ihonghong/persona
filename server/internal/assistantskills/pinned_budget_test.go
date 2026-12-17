package assistantskills

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestPinnedSectionConfiguredBudgets(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PERSONA_SKILLS_DIR", root)
	write := func(name, desc string) {
		t.Helper()
		writePinnedSharedSkill(t, root, name, desc)
	}
	names := []string{"alpha", "beta", "gamma"}
	for i, name := range names {
		write(name, strings.Repeat("abcdefghij", 60+10*i))
	}
	// Unconfigured limits keep today's 8 KiB total and 2 KiB per item.
	_, plain := PinnedSection(assistantwire.PinnedSkillSelection{Names: names, Language: "en"}, Selection{}, 0, 0)
	if plain == nil || plain.Limit != 8<<10 || plain.ItemLimit != 2<<10 {
		t.Fatalf("default limited report = %+v", plain)
	}
	// A zero-valued selection (an older manager) keeps the same defaults.
	if _, zero := PinnedSection(assistantwire.PinnedSkillSelection{Names: names, Language: "en"}, Selection{}); zero == nil || zero.Limit != 8<<10 || zero.ItemLimit != 2<<10 {
		t.Fatalf("zero limits report = %+v", zero)
	}
	// A smaller total budget truncates or drops later items so nothing exceeds it.
	section, small := PinnedSection(assistantwire.PinnedSkillSelection{Names: names, Language: "en"}, Selection{}, 600, 2048)
	if small == nil || small.Limit != 600 || small.ItemLimit != 2048 || small.Bytes != len(section) || len(section) > 600 {
		t.Fatalf("small total report = %+v (section %d bytes)", small, len(section))
	}
	if small.Items[0].Status != assistantwire.PinnedSkillTruncated && small.Items[0].Status != assistantwire.PinnedSkillIncluded {
		t.Fatalf("first item should still be included: %+v", small.Items[0])
	}
	if small.Items[len(small.Items)-1].Status == assistantwire.PinnedSkillIncluded {
		t.Fatalf("a 600 byte total must not include every item: %+v", small.Items)
	}
	// A larger item budget lets one item carry more than 2 KiB, and a smaller one caps every item.
	write("long", strings.Repeat("abcdefghij", 300))
	_, large := PinnedSection(assistantwire.PinnedSkillSelection{Names: []string{"long"}, Language: "en"}, Selection{}, 64<<10, 16<<10)
	if large == nil || large.ItemLimit != 16<<10 || large.Items[0].Status != assistantwire.PinnedSkillIncluded || large.Items[0].Bytes <= 2<<10 {
		t.Fatalf("large item budget did not take effect: %+v", large)
	}
	_, tiny := PinnedSection(assistantwire.PinnedSkillSelection{Names: []string{"long"}, Language: "en"}, Selection{}, 64<<10, 300)
	if tiny == nil || tiny.ItemLimit != 300 || tiny.Items[0].Bytes > 300 || tiny.Items[0].Status != assistantwire.PinnedSkillTruncated {
		t.Fatalf("small item budget did not cap the item: %+v", tiny)
	}
}
