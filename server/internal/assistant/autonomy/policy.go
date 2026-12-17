package autonomy

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

type RiskTier = settings.RiskTier

const (
	TierUnknown             = settings.TierUnknown
	Tier0ReadOnly           = settings.Tier0ReadOnly
	Tier1InternalReversible = settings.Tier1InternalReversible
	Tier2OwnerSixClassSoft  = settings.Tier2OwnerSixClassSoft
	Tier3HardRedLine        = settings.Tier3HardRedLine
)

type AuthDisposition = assistantwire.AuthDisposition

const (
	DispositionDeny AuthDisposition = iota
	DispositionAllowSilent
	DispositionAllowAuditedReversible
	DispositionRequireOwnerOrGrant
	DispositionRequireOwnerHard
)

func EvaluateCallerTrust(c CallerContext) TrustDecision {
	d := verifyCaller(c)
	d.policy = c.policy
	return d
}

func (d TrustDecision) Trusted() bool { return d.allowed }

func (d TrustDecision) Policy() string { return d.policy }

func Authorize(trust TrustDecision, policy string, tier RiskTier) AuthDisposition {
	if tier == Tier3HardRedLine {
		return DispositionRequireOwnerHard
	}
	if !trust.Trusted() || policy != trust.Policy() || (policy != settings.OrchestrationGuided && policy != settings.OrchestrationAutonomous) {
		return DispositionDeny
	}
	switch tier {
	case Tier0ReadOnly:
		return DispositionAllowSilent
	case Tier1InternalReversible:
		return DispositionAllowAuditedReversible
	case Tier2OwnerSixClassSoft:
		return DispositionRequireOwnerOrGrant
	}
	return DispositionDeny
}

func (d TrustDecision) CanAudit() bool {
	return Authorize(d, d.policy, Tier1InternalReversible) == DispositionAllowAuditedReversible
}

// A hub card has no prepared rollback callback. Only the fixed display subset
// can be proven reversible without the setter's payload checks.
func displayChange(ix proto.Interaction) bool {
	if connector.HasRepeatedField(ix.ToolInput) || ix.ToolName != settings.ToolName || ix.OutwardWrite || ix.DecisionClass != "" && ix.DecisionClass != proto.DecisionDirection && ix.DecisionClass != proto.DecisionOwnerKnows {
		return false
	}
	var item settingsCardPayload
	return json.Unmarshal(ix.ToolInput, &item) == nil && (item.Action == "set" || item.Action == "reset" && item.Key == settings.UIPlacementsKey) && !item.Redacted && len(item.Changes) == 0 && settings.ReversibleSettingAutoApproved(item.Key)
}

func MarkTaintedFallback(ix *proto.Interaction) {
	var data map[string]json.RawMessage
	if json.Unmarshal(ix.ToolInput, &data) == nil && data != nil {
		data["tier1_fallback_tainted"] = json.RawMessage("true")
		ix.ToolInput, _ = json.Marshal(data)
	}
}
