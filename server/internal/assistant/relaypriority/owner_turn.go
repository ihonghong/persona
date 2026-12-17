package relaypriority

import "encoding/json"

// digestSignalsShape is the subset of a superviseSignal the relay parameter layer needs from an encoded digest.
type digestSignalsShape struct {
	InterruptAttempted bool `json:"interrupt_attempted"`
}

// LegacyInterjectInjection resolves the service.call default injection of the unrelated legacy
// interject_background switch when a caller did not set the parameter explicitly. machineCallback marks a
// resume_only relay/watch/scheduled/meeting wake rather than the owner's own fresh send. The owner-turn guard wins
// over the legacy switch for machine callbacks on an active owner turn: otherwise an external-watch / scheduled
// callback that bypasses sendRelay could still be re-injected with true and press Escape (#33624 review P1-1).
// Owner-initiated sends (no machine marker) keep the legacy default so an explicit owner send still preempts.
func LegacyInterjectInjection(legacyOn, guardOn, ownerTurnActive, machineCallback bool) (value bool, set bool) {
	if guardOn && ownerTurnActive && machineCallback {
		return false, true
	}
	if !legacyOn {
		return false, false
	}
	return true, true
}

// ApplyLegacyInterject fills a call param map's interject_background only when
// absent, applying the owner-turn guard to machine callbacks.
func ApplyLegacyInterject(params map[string]any, legacyOn, guardOn, ownerTurnActive bool) {
	if _, exists := params["interject_background"]; exists {
		return // an explicit value (true or false) always wins
	}
	callback, _ := params["resume_only"].(bool)
	if value, set := LegacyInterjectInjection(legacyOn, guardOn, ownerTurnActive, callback); set {
		params["interject_background"] = value
	}
}

// MachineResumeCallback reports whether params are a manager-generated machine
// resume/follow-up (scheduled task, external watch, meeting or A2A) rather than
// the owner's own send or an owner page/view tap. resume_only alone is not
// enough: owner taps also set it, but they never carry the manager-attested
// task/message-source markers that machine dispatches attach.
func MachineResumeCallback(params map[string]any) bool {
	resume, _ := params["resume_only"].(bool)
	if !resume {
		return false
	}
	if task, _ := params["task_execution"].(bool); task {
		return true
	}
	if src, ok := params["message_source"]; ok && src != nil {
		return true
	}
	if _, ok := params["a2a_interrupt"]; ok {
		return true
	}
	return false
}

// EnforceMachineCallbackInterject is the send-boundary verdict for a machine
// callback. Unlike ApplyLegacyInterject it OVERWRITES a pre-filled value:
// sendModel may already have stamped interject_background=true from the
// unrelated legacy switch before the guard runs, and the owner-turn guard must
// win at the actual boundary when the owner's turn is active (#33624 R2-Q1).
// Non-machine (owner) params keep their explicit value and otherwise get the
// legacy default.
func EnforceMachineCallbackInterject(params map[string]any, legacyOn, guardOn, ownerTurnActive bool) {
	if MachineResumeCallback(params) {
		if guardOn && ownerTurnActive {
			params["interject_background"] = false
			return
		}
		if _, exists := params["interject_background"]; !exists && legacyOn {
			params["interject_background"] = true
		}
		return
	}
	ApplyLegacyInterject(params, legacyOn, guardOn, ownerTurnActive)
}

// MarkDecisionInterruptAttempted sets the interrupt-attempted flag on every
// decision-reply signal after a steer timeout, so the persisted retry pins
// interject_background=false. The signal type stays in the root package; the
// traversal lives here to keep the root package's line ratchet (#33624 Q6).
func MarkDecisionInterruptAttempted[T any](signals []T, isDecision func(T) bool, mark func(*T)) {
	for i := range signals {
		if isDecision(signals[i]) {
			mark(&signals[i])
		}
	}
}

// DigestSignalsInterruptAttempted reports whether any encoded digest signal already had its interrupt time out
// unsettled. The signal marker is persisted with the pending outbox and travels in msg.Signals, so the relay send
// chokepoint can pin interject_background=false on the retry even when the guard is off (#33624 review P1-4).
func DigestSignalsInterruptAttempted(raw string) bool {
	if raw == "" {
		return false
	}
	var signals []digestSignalsShape
	if err := json.Unmarshal([]byte(raw), &signals); err != nil {
		return false
	}
	for _, g := range signals {
		if g.InterruptAttempted {
			return true
		}
	}
	return false
}

// OwnerTurnPreemptAllowed decides whether a machine-generated relay/A2A
// interrupt may preempt the owner's currently active turn (#33479).
//
//   - With no active owner turn, preemption is allowed by the existing rules.
//   - With the owner-turn guard enabled, no relay authorization (not even an
//     owner quote carried by a relay) overrides the gate; only the owner's own
//     explicit Steer/Send-now reaches the node outside this check.
//   - With the guard off, the legacy policy stands: only verified owner
//     authorization (an owner quote / owner device) may preempt.
func OwnerTurnPreemptAllowed(guardOn, ownerTurnActive, ownerAuthorized bool) bool {
	if !ownerTurnActive {
		return true
	}
	if guardOn {
		return false
	}
	return CanPreemptOwnerTurn(ownerAuthorized)
}

// SuppressInterject reports whether a relay message's interject intent must be
// dropped for the owner-turn guard. Owner card answers keep their intent: they
// are the owner's own answer to a pending card, not a machine relay.
func SuppressInterject(guardOn, ownerTurnActive, interject, owner bool) bool {
	return interject && !owner && guardOn && ownerTurnActive
}

// ApplyRelayInterject resolves and writes the interject_background param in one
// leaf call, keeping the root send path thin (#33624 root-line ratchet).
func ApplyRelayInterject(params map[string]any, interject, owner, guardOn, ownerTurnActive, interruptAlreadyAttempted bool) {
	if value, set := RelayInterjectParam(interject, owner, guardOn, ownerTurnActive, interruptAlreadyAttempted); set {
		params["interject_background"] = value
	}
}

// RelayInterjectParam resolves the explicit interject_background value a relay
// must carry to the node call layer, re-evaluating the guard at send time (the
// gate can arm in the gap between digest construction and the send). The
// second return is false when the caller should leave the parameter unset so
// the legacy interject_background setting keeps its existing default fallback.
// A non-owner relay under the guard on an active turn is always sent with an
// explicit false: otherwise the call layer would re-inject true from the
// unrelated legacy interject_background switch and revive the interrupt the
// guard removed (#33479). Owner-authored deliveries keep their existing behavior.
func RelayInterjectParam(interject, owner, guardOn, ownerTurnActive, interruptAlreadyAttempted bool) (value bool, set bool) {
	// A decision reply whose Esc already timed out is retried at the boundary: pin false so no legacy fallback or
	// second Escape can fire, independent of the guard switch (#33624 review P1-4).
	if interruptAlreadyAttempted {
		return false, true
	}
	if owner {
		if interject {
			return true, true
		}
		return false, false
	}
	if guardOn && ownerTurnActive {
		return false, true
	}
	if interject {
		return true, true
	}
	return false, false
}
