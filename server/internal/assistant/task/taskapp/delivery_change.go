package taskapp

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// NormalizeAttKey is the lowercased key used to compare owner attestation PR
// refs with delivery snapshot keys.
func NormalizeAttKey(raw string) string {
	return strings.TrimSpace(strings.ToLower(raw))
}

// PRHeadsChanged reports whether a tracked PR head moved between snapshots.
// Empty old/new heads are not evidence of a change.
func PRHeadsChanged(before, after map[string]string) bool {
	for k, oldHead := range before {
		if oldHead == "" {
			continue
		}
		if newHead := after[k]; newHead != "" && newHead != oldHead {
			return true
		}
	}
	return false
}

// LegacyStageCovers reports whether every current delivery PR was already
// named by the legacy review stage.
func LegacyStageCovers(stagePR string, stagePRs, currentPRs []string) bool {
	allowed := map[string]bool{}
	for _, raw := range append([]string{stagePR}, stagePRs...) {
		if key := NormalizeAttKey(raw); key != "" {
			allowed[key] = true
		}
	}
	for _, pr := range currentPRs {
		if !allowed[NormalizeAttKey(pr)] {
			return false
		}
	}
	return true
}

// DeliveryChangeReason classifies why two delivery snapshots differ. The root
// package passes the review proofs' fields positionally; the pure comparison
// owns no exported record type ("completion", "links", "repository", "delivery").
func DeliveryChangeReason(
	bMode assistantwire.CompletionMode, bGate string, bSnapshot bool, bPRs, bIssues []string, bHeads map[string]string, bRev *int64, bStage bool, bStagePR string, bStagePRs []string,
	aMode assistantwire.CompletionMode, aGate string, aSnapshot bool, aPRs, aIssues []string, aHeads map[string]string, aRev *int64, aStage bool, aStagePR string, aStagePRs []string,
) string {
	if bMode != aMode || (bGate != "" && !DeliveryGateCovers(bGate, aGate)) {
		return "completion"
	}
	if bSnapshot && aSnapshot {
		if !slices.Equal(bPRs, aPRs) || !slices.Equal(bIssues, aIssues) {
			if bStage && aStage && (bStagePR != aStagePR || !slices.Equal(bStagePRs, aStagePRs)) {
				return "links"
			}
			return "repository"
		}
		if PRHeadsChanged(bHeads, aHeads) {
			return "delivery"
		}
		if bGate == "" {
			return "delivery"
		}
		return ""
	}
	if !bStage {
		return "delivery"
	}
	if !aStage || bStagePR != aStagePR || !slices.Equal(bStagePRs, aStagePRs) {
		return "links"
	}
	if bGate == "" {
		return "delivery"
	}
	if (bRev == nil) != (aRev == nil) || bRev != nil && *bRev != *aRev {
		return "repository"
	}
	return ""
}
