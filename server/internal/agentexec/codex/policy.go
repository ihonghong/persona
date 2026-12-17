package codex

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// EffortLevels are Codex's reasoning efforts, weakest first: the Codex settings
// page's choices and what a thread offers when its app-server model/list does
// not name its model.
var EffortLevels = proto.CodexEffortLevels

// ModelEfforts is what model/list says about a model's efforts.
type ModelEfforts struct {
	levels []string            // weakest first; empty: it takes none
	def    string              // what it runs with when the thread sets none
	tiers  []proto.ServiceTier // native model/list speed choices
}

// NewModelEfforts builds the catalog record from the parsed model/list fields.
func NewModelEfforts(levels []string, def string, tiers []proto.ServiceTier) ModelEfforts {
	return ModelEfforts{levels: levels, def: def, tiers: tiers}
}

// Levels returns the offered efforts, weakest first; empty means the model takes none.
func (m ModelEfforts) Levels() []string { return m.levels }

// Default returns what the model runs with when the thread sets no effort.
func (m ModelEfforts) Default() string { return m.def }

// Tiers returns the native model/list speed choices.
func (m ModelEfforts) Tiers() []proto.ServiceTier { return m.tiers }

// EffortRefusal explains why effort is not a level a model taking levels can be
// set to (empty levels: the model takes no effort). nil when it is one. The
// app-server route and the terminal route hold a pick to the same rule.
func EffortRefusal(levels []string, effort string) error {
	if len(levels) == 0 {
		return fmt.Errorf("这个会话的模型不支持设置思考强度")
	}
	if !slices.Contains(levels, effort) {
		return fmt.Errorf("这个会话的模型不支持思考强度 %s（可选：%s）", effort, strings.Join(levels, " / "))
	}
	return nil
}

// ReconcileEffort picks a valid effort on meta when a model switch leaves the
// previous effort incompatible.
func ReconcileEffort(meta ModelEfforts) string {
	if len(meta.levels) == 0 {
		return ""
	}
	if meta.def != "" && slices.Contains(meta.levels, meta.def) {
		return meta.def
	}
	if slices.Contains(meta.levels, "medium") {
		return "medium"
	}
	return meta.levels[0]
}

// TierID maps a canonical service-tier choice to the ID advertised by an
// app-server. Older native catalogs used "fast".
func TierID(tier string) string {
	switch tier {
	case "standard":
		return "default"
	case "fast":
		return "priority"
	default:
		return tier
	}
}

// SpeedChoices builds the canonical speed picker from the tiers a model
// advertises, normalising legacy IDs and de-duplicating. It returns nil when
// there is no choice beyond Standard.
func SpeedChoices(tiers []proto.ServiceTier) []proto.ServiceTier {
	choices := []proto.ServiceTier{{ID: "default", Name: "Standard"}}
	seen := map[string]bool{"default": true}
	for _, choice := range tiers {
		choice.ID = TierID(choice.ID)
		if !ValidSpeedTier(choice.ID) || seen[choice.ID] {
			continue
		}
		choices = append(choices, choice)
		seen[choice.ID] = true
	}
	if len(choices) < 2 {
		return nil
	}
	return choices
}

// ValidSpeedTier reports whether a canonical tier id is a safe shell/identifier
// token.
func ValidSpeedTier(tier string) bool {
	return tier != "" && len(tier) <= 64 && strings.IndexFunc(tier, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-')
	}) == -1 && tier[0] != '-'
}

// NativeSpeed translates a canonical choice to the ID advertised by the
// app-server. Older native catalogs used "fast".
func NativeSpeed(tiers []proto.ServiceTier, want string) string {
	if len(SpeedChoices(tiers)) == 0 {
		return ""
	}
	for _, choice := range tiers {
		if TierID(choice.ID) == want {
			return choice.ID
		}
	}
	if want == "default" {
		return want
	}
	return ""
}

// RetryFirst is the initial endpoint backoff.
const RetryFirst = 5 * time.Second

// RetryMost is the capped endpoint backoff.
const RetryMost = time.Minute

// RetrySlack lets an attempt due within half a tick go with the current call.
const RetrySlack = RetryFirst / 2

// RetryWait is how long after an attempt the next goes, after fails attempts
// in a row having failed.
func RetryWait(fails int) time.Duration {
	if fails > 5 { // 5 s << 4 is past the most already
		return RetryMost
	}
	return min(RetryFirst<<max(fails-1, 0), RetryMost)
}
