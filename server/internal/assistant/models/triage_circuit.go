package models

import (
	"cmp"
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Sorting's operations and Sorting's error-rate circuit (PurposeHealthBook). Before the operations were split off
// (triage_operations.go) their calls were Sorting's own, so one window saw them all and opened for all of them at
// once. Each operation keeps a window of its own now, for what is its alone (an answer cut short, a request the
// provider refuses as it is), but while it runs on Sorting's own connection and model (the owner gave it none of its
// own) it goes by Sorting's circuit first, as Sorting's own calls do (acquireSorting):
//
//   - Sorting's circuit open, or its half-open probe already out: the call goes to Sorting's fallbacks, or fails fast
//     or passes through as Sorting's calls do, and its own circuit is not asked;
//   - Sorting's open time over: the one call that gets Sorting's probe goes to the primary, unless the connection is
//     held or its computer offline, when the probe is put off and the call goes to the fallbacks, as Sorting's own
//     probe would be; every other call meanwhile goes to the fallbacks. The probe's success closes Sorting's circuit
//     and a provider failure opens it again; a failure that is the request's own releases the probe;
//   - Sorting's circuit closed: the operation's own circuit decides, and its call, its own probe included, counts in
//     Sorting's window as well when it succeeds or fails for a reason that says something about the provider (an
//     upstream error, a timeout, a refused key, a rate limit), so an outage opens Sorting's circuit, and with it every
//     operation's, after as many failures as before the split.

// sharedCircuit is a circuit a call counts in besides its own: Sorting's, for one of its operations. probe says the
// call is that circuit's half-open probe, token the probe's generation.
type sharedCircuit struct {
	key   PurposeHealthKey
	probe bool
	token uint64
}

// sortingCircuitKey is the key of Sorting's circuit that a call of operation id on binding b, with circuit key key,
// shares: true when id is one of Sorting's operations and b is on Sorting's own provider and model.
func (s *Component) sortingCircuitKey(ctx context.Context, id string, b assistantwire.ModelBinding, key PurposeHealthKey) (PurposeHealthKey, bool) {
	if !TriageOperation(id) {
		return PurposeHealthKey{}, false
	}
	sorting, err := s.ResolveModel(ctx, "inbox.triage")
	if err != nil || sorting.Provider != b.Provider || sorting.Model != b.Model {
		return PurposeHealthKey{}, false
	}
	return PurposeHealthKey{Purpose: "inbox.triage", Provider: key.Provider, Model: key.Model}, true
}

// acquireSorting takes Sorting's decision for a call of operation id on binding b (its connection c, its circuit key
// key). shares is false when the call does not share Sorting's circuit. through is false when Sorting's circuit sends
// the call to the fallbacks; sh is then Sorting's circuit, holding no probe. With through true, sh is what the call
// counts in Sorting's window, as its probe when sh.probe.
func (s *Component) acquireSorting(ctx context.Context, id string, b assistantwire.ModelBinding, c ai.Config, key PurposeHealthKey) (sh sharedCircuit, through, shares bool) {
	sortingKey, shares := s.sortingCircuitKey(ctx, id, b, key)
	if !shares {
		return sharedCircuit{}, true, false
	}
	sh = sharedCircuit{key: sortingKey}
	decision, token := s.purposeHealth.Acquire(sortingKey)
	switch decision {
	case purposeRouteFallback:
		return sh, false, true
	case PurposeRouteProbe:
		// As for Sorting's own probe: a held connection or an offline computer cannot probe, so the probe waits for
		// the hold to end (or a fresh open time) and the call goes to the fallbacks.
		if pause := ai.Held(c); pause != nil {
			s.purposeHealth.deferProbeUntil(sortingKey, token, pause.Until)
			return sh, false, true
		}
		if s.viaMachineUnavailable(ctx, c.ViaMachine) {
			s.purposeHealth.deferProbeUntil(sortingKey, token, time.Time{})
			return sh, false, true
		}
		sh.probe, sh.token = true, token
	}
	return sh, true, true
}

// releaseShared gives back the probes of shared circuits a call held and did not run.
func (b *PurposeHealthBook) releaseShared(shared []sharedCircuit) {
	for _, sh := range shared {
		if sh.probe {
			b.ReleaseProbe(sh.key, sh.token)
		}
	}
}

// providerFailure says whether err, a failed call, says something about the provider and model rather than about
// the request: what one operation's failure tells Sorting's window (purposeFailureKindFor).
func providerFailure(err error) bool {
	switch purposeFailureKind(err) {
	case assistantwire.PurposeFailureTimeout, assistantwire.PurposeFailureRateLimit, assistantwire.PurposeFailureAuth,
		assistantwire.PurposeFailureUpstream:
		return true
	}
	return false
}

// recordShared counts one of Sorting's operations' calls in Sorting's window, sh, as well: its success, or a failure
// that says something about the provider, as sh's probe when the call holds it. A failure that is the request's own
// says nothing of the provider: a probe it held is given back for the next call.
func (b *PurposeHealthBook) recordShared(sh sharedCircuit, err error, logf func(string, ...any)) {
	if err != nil && !providerFailure(err) {
		b.releaseShared([]sharedCircuit{sh})
		return
	}
	b.Record(sh.key, err, sh.probe, sh.token, false, logf)
}

// openSnapshot is key's circuit while it is not closed; nil otherwise.
func (b *PurposeHealthBook) openSnapshot(key PurposeHealthKey) *assistantwire.PurposeModelHealth {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	e := b.Entries[key]
	if e == nil || e.State == assistantwire.PurposeCircuitClosed {
		return nil
	}
	snap := e.snapshot(key)
	return &snap
}

// circuitFor is the circuit purpose p's row shows: its own (PurposeSnapshot) while it is tripped; else, for one of
// Sorting's operations on Sorting's own provider and model, Sorting's while that is tripped, since the operation's
// calls follow it; else its own as it is.
func (s *Component) circuitFor(ctx context.Context, p ModelPurpose, config ai.Config) *assistantwire.PurposeModelHealth {
	model := cmp.Or(config.Model, p.Effective.Model)
	own := s.purposeHealth.PurposeSnapshot(p.ID, p.Effective.Provider, model)
	if own != nil && own.State != assistantwire.PurposeCircuitClosed {
		return own
	}
	if key, shares := s.sortingCircuitKey(ctx, p.ID, p.Effective, PurposeHealthKey{Provider: p.Effective.Provider, Model: model}); shares {
		if sorting := s.purposeHealth.openSnapshot(key); sorting != nil {
			return sorting
		}
	}
	return own
}
