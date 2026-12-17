package taskapp

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ObservedDeliveryPRHeads collects non-empty trimmed head OIDs keyed by normalized PR key.
func ObservedDeliveryPRHeads(prs []string, normalize, headOf func(string) string) map[string]string {
	var heads map[string]string
	for _, pr := range prs {
		key := normalize(pr)
		if key == "" {
			continue
		}
		if head := strings.TrimSpace(headOf(pr)); head != "" {
			if heads == nil {
				heads = map[string]string{}
			}
			heads[key] = head
		}
	}
	return heads
}

const (
	DeliveryGateOff    = "off"
	DeliveryGateMerged = "merged"
	DeliveryGateLive   = "live"
)

func DeliveryFloor(configured *string, legacy *bool) string {
	if configured != nil {
		switch *configured {
		case DeliveryGateOff, DeliveryGateMerged, DeliveryGateLive:
			return *configured
		}
	}
	if legacy == nil {
		return DeliveryGateMerged
	}
	if *legacy {
		return DeliveryGateLive
	}
	return DeliveryGateOff
}

func EffectiveDeliveryGate(floor string, mode assistantwire.CompletionMode) string {
	if mode == assistantwire.CompletionModeVerified || floor == DeliveryGateLive {
		return DeliveryGateLive
	}
	if mode == assistantwire.CompletionModeLanded {
		return DeliveryGateMerged
	}
	return floor
}

func DeliveryGateCovers(checked, required string) bool {
	switch checked {
	case DeliveryGateLive:
		return true
	case DeliveryGateMerged:
		return required == DeliveryGateMerged || required == DeliveryGateOff
	case DeliveryGateOff:
		return required == DeliveryGateOff
	}
	return false
}

func ValidateDeliveryMode(floor string, current, requested assistantwire.CompletionMode) error {
	if requested == "" {
		return nil
	}
	next := EffectiveDeliveryGate(floor, requested)
	if EffectiveDeliveryGate(next, current) != next || next == DeliveryGateOff && dropsPRCommitment(current, requested) {
		return i18n.Err("assistant-tasks.delivery_commitment", i18n.Args{"mode": current})
	}
	if requested != assistantwire.CompletionModeInherit && EffectiveDeliveryGate(DeliveryGateOff, requested) != next {
		return i18n.Err("assistant-tasks.delivery_floor", i18n.Args{"mode": requested, "gate": floor})
	}
	return nil
}

func dropsPRCommitment(current, requested assistantwire.CompletionMode) bool {
	switch current {
	case assistantwire.CompletionModeReady:
		return requested != current
	case assistantwire.CompletionModeDraft:
		return requested == assistantwire.CompletionModeInherit
	}
	return false
}
