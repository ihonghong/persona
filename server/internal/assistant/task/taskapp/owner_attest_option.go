package taskapp

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// WhyOwnerAcceptance is the task_review why_owner value for acceptance /
// closeout cards (mirrors the assistant root constant).
const WhyOwnerAcceptance = "acceptance"

// BuildAttestation binds an explicit owner choice to a delivery snapshot.
func BuildAttestation(id, askID, label, why, mode, gate string,
	prs, issues []string, heads map[string]string, rev *int64, at time.Time) assistantwire.TodoOwnerAttestation {
	var revision int
	if rev != nil {
		revision = int(*rev)
	}
	return assistantwire.TodoOwnerAttestation{
		DecisionID: id, AskID: askID, OptionLabel: label, WhyOwner: why,
		CompletionMode: mode, Gate: gate, DeliveryPrs: slices.Clone(prs), DeliveryIssues: slices.Clone(issues),
		PrHeads: heads, RepoRevision: revision, AttestedAt: at,
	}
}

// AttestationMatches reports whether an attestation's normalized snapshot
// still matches the current delivery facts. Any change invalidates it.
func AttestationMatches(att assistantwire.TodoOwnerAttestation, mode, gate string,
	prs, issues []string, heads map[string]string, rev *int64) bool {
	if att.CompletionMode != mode || !DeliveryGateCovers(att.Gate, gate) {
		return false
	}
	if !slices.Equal(att.DeliveryPrs, prs) || !slices.Equal(att.DeliveryIssues, issues) {
		return false
	}
	if PRHeadsChanged(att.PrHeads, heads) {
		return false
	}
	if rev != nil && att.RepoRevision != int(*rev) {
		return false
	}
	return true
}

// LiftableUnverified reports whether an explicit verified gate's
// merged-but-no-deployment-target rejection may be lifted by an attestation.
func LiftableUnverified(mode assistantwire.CompletionMode, state string, merged, attests bool) bool {
	return attests && merged && mode == assistantwire.CompletionModeVerified && state == "unverified"
}

// IsAttestationOption reports whether an explicit owner option choice is an
// affirmative deployment/acceptance attestation. Only explicit, non-default
// selections call it.
func IsAttestationOption(whyOwner string, option assistantwire.TodoDecisionOption) bool {
	if option.AttestsDelivery {
		return true
	}
	if strings.TrimSpace(whyOwner) != WhyOwnerAcceptance {
		return false
	}
	label := strings.Trim(strings.ToLower(strings.TrimSpace(option.Label)), "。.!！?？")
	_, ok := attestationPositiveLabels[label]
	return ok
}

// AnswerAttests reports whether an answer records a delivery attestation (#33743): only the owner's own press on the
// card (ownerPress), as for GrantsExecute, never a default or an answer a conversation records for them with
// task_decided, and only on an attestation option.
func AnswerAttests(ownerPress, byDefault bool, whyOwner string, option assistantwire.TodoDecisionOption) bool {
	return ownerPress && !byDefault && IsAttestationOption(whyOwner, option)
}

var attestationPositiveLabels = map[string]struct{}{
	"approve": {}, "approved": {}, "accept": {}, "accepted": {}, "confirm": {},
	"confirmed": {}, "approve and close": {}, "approve & close": {},
	"accept and close": {}, "confirm and close": {}, "yes, close": {},
	"yes close": {}, "close it": {}, "close the task": {}, "close out": {},
	"it is live": {}, "it's live": {}, "deployed": {}, "verified": {},
	"looks good": {}, "lgtm": {}, "pass": {}, "passed": {},
	"通过": {}, "验收通过": {}, "确认通过": {}, "同意": {}, "可以": {}, "确认": {},
	"确认上线": {}, "已上线": {}, "上线完成": {}, "部署完成": {}, "可以结项": {},
	"确认结项": {}, "通过，结项": {}, "通过,结项": {}, "通过并结项": {}, "结项": {},
	"同意结项": {}, "确认验收": {}, "验收": {}, "没问题": {},
	"承認": {}, "承認する": {}, "確認": {}, "確認する": {}, "完了": {}, "クローズ": {},
	"結了": {}, "承認してクローズ": {}, "クローズしてよい": {}, "リリース済み": {},
	"デプロイ済み": {},
}
