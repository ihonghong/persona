package tooltelemetry

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/toolfold"
)

// PinnedSkills selects the pins applicable to a directory. The common Assistant directory is used by several
// scenes and receives the shared (wildcard) choices. Dedicated space directories can honor their own scene.
func (c *Component) PinnedSkills(ctx context.Context, space bool, language string) assistantwire.PinnedSkillSelection {
	var out assistantwire.PinnedSkillSelection
	if c == nil {
		return out
	}
	p, err := c.readPins(ctx)
	if err != nil {
		return out
	}
	scene := toolfold.SceneSpace.Name()
	for key, mode := range p {
		if key.kind != assistantwire.CapabilitySkill || mode != assistantwire.CapabilityPinned {
			continue
		}
		if (space && key.scene == scene) || (key.scene == "*" && (!space || p[pinKey{key.capabilityKey, scene}] == "")) {
			out.Names = append(out.Names, key.name)
		}
	}
	if len(out.Names) > 0 {
		slices.Sort(out.Names)
		out.Language = language
		if c.toolBudgets != nil {
			out.LimitBytes, out.ItemLimitBytes = settings.SavedPinnedSkillBudgets(c.toolBudgets(ctx))
		}
	}
	return out
}
