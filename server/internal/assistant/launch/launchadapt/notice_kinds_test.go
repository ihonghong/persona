package launchadapt

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/launch"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Every notice the resolver records reaches the wire as one of the declared kinds.
func TestNoticeKindsAreDeclaredOnTheWire(t *testing.T) {
	declared := []assistantwire.LaunchNoticeKind{
		assistantwire.LaunchNoticeModelUnverified, assistantwire.LaunchNoticeDefaultModelReplaced,
		assistantwire.LaunchNoticeDefaultEffortDropped, assistantwire.LaunchNoticeDefaultSpeedDowngraded,
		assistantwire.LaunchNoticeCapabilityClamped, assistantwire.LaunchNoticeBridgedExperimental,
		assistantwire.LaunchNoticePairSwitchedReadonly, assistantwire.LaunchNoticePairSwitchedUnhealthy, assistantwire.LaunchNoticePairSwitchedSignedOut, assistantwire.LaunchNoticePairUsedUnhealthy,
	}
	var seen []assistantwire.LaunchNoticeKind
	for _, k := range []launch.NoticeKind{
		launch.NoticeKindModelUnverified(), launch.NoticeKindDefaultModelReplaced(), launch.NoticeKindDefaultEffortDropped(),
		launch.NoticeKindDefaultSpeedDowngraded(), launch.NoticeKindCapabilityClamped(), launch.NoticeKindBridgedExperimental(),
		launch.NoticeKindPairSwitchedReadonly(), launch.NoticeKindPairSwitchedUnhealthy(), launch.NoticeKindPairSwitchedSignedOut(), launch.NoticeKindPairUsedUnhealthy(),
	} {
		word := readNoticeKind(k)
		if !slices.Contains(declared, word) || slices.Contains(seen, word) {
			t.Errorf("notice word %q: not declared, or twice", word)
		}
		seen = append(seen, word)
	}
}
