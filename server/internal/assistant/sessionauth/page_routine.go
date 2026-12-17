package sessionauth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"
)

// PageRoutinePendingStartLifetime bounds the bridge between a returned page-routine start and its durable run record.
const PageRoutinePendingStartLifetime = 15 * time.Minute

type pageRoutineAttestationKey struct{}

// PageRoutineAttestation is the node-provided model_source.routine claim. Its zero value is unknown and authorizes
// nothing; only WithPageRoutineAttestation marks a claim as known.
type PageRoutineAttestation struct {
	known   bool
	routine string
}

// WithPageRoutineAttestation attaches a node's routine claim to one discovery request.
func WithPageRoutineAttestation(ctx context.Context, known bool, routine string) context.Context {
	return context.WithValue(ctx, pageRoutineAttestationKey{}, PageRoutineAttestation{known: known, routine: routine})
}

// PageRoutineAttestationOf returns the request's routine claim, or the unknown zero value.
func PageRoutineAttestationOf(ctx context.Context) PageRoutineAttestation {
	a, _ := ctx.Value(pageRoutineAttestationKey{}).(PageRoutineAttestation)
	return a
}

// Known reports whether the node supplied model_source evidence.
func (a PageRoutineAttestation) Known() bool { return a.known }

// Routine returns the claimed routine ID, empty when the node explicitly says this is not a routine.
func (a PageRoutineAttestation) Routine() string { return a.routine }

// PageRoutineAuthorization classifies a refusal without exposing its underlying error to structured logs.
type PageRoutineAuthorization struct {
	outcome string
	reason  string
	err     error
}

// PageRoutineAuthorizationError constructs a policy denial with a stable metadata reason.
func PageRoutineAuthorizationError(reason string, err error) error {
	return &PageRoutineAuthorization{outcome: "denied", reason: reason, err: err}
}

// PageRoutineUnavailable constructs an identity/store unavailability with a stable metadata reason.
func PageRoutineUnavailable(reason string, err error) error {
	return &PageRoutineAuthorization{outcome: "unavailable", reason: reason, err: err}
}

// Error returns the safe caller-facing error text.
func (e *PageRoutineAuthorization) Error() string { return e.err.Error() }

// Unwrap exposes the underlying error for errors.Is/As, not for structured authorization logs.
func (e *PageRoutineAuthorization) Unwrap() error { return e.err }

// Outcome returns denied or unavailable.
func (e *PageRoutineAuthorization) Outcome() string { return e.outcome }

// Reason returns the stable non-private reason code.
func (e *PageRoutineAuthorization) Reason() string { return e.reason }

// PageRoutineCursorFingerprint identifies the effective routine grant without putting IDs or error text directly in a
// discovery cursor. Only the routine/page IDs and the stable outcome/reason feed the digest.
func PageRoutineCursorFingerprint(routine, page string, err error) string {
	state := "allowed"
	if err != nil {
		state = "denied"
		var auth *PageRoutineAuthorization
		if errors.As(err, &auth) {
			state = auth.outcome + ":" + auth.reason
		}
	}
	digest := sha256.Sum256([]byte(routine + "\x00" + page + "\x00" + state))
	return hex.EncodeToString(digest[:16])
}

// PageRoutineStart is the private startup identity correlated with a node-attested routine on first discovery. The
// zero value carries no authorization. Its fields are private so only the book can bind or resequence a live start.
type PageRoutineStart struct {
	id        string
	machine   string
	routine   string
	page      string
	runID     string
	requested string
	session   string
	startedAt time.Time
	createdAt time.Time
	sequence  uint64
}

// NewPageRoutineStart constructs one startup identity for a PageRoutineStartBook. Callers normally use Begin; this
// constructor also covers an identity rebuilt from a durable delayed dispatch after a hub restart.
func NewPageRoutineStart(id, machine, routine, page, runID, requested, session string, startedAt, createdAt time.Time, sequence uint64) *PageRoutineStart {
	return &PageRoutineStart{id: id, machine: machine, routine: routine, page: page, runID: runID, requested: requested,
		session: session, startedAt: startedAt, createdAt: createdAt, sequence: sequence}
}

// ID returns the hub-created startup identifier.
func (p *PageRoutineStart) ID() string { return p.id }

// Routine returns the routine this start may authorize.
func (p *PageRoutineStart) Routine() string { return p.routine }

// Page returns the only page this start may authorize.
func (p *PageRoutineStart) Page() string { return p.page }

// RunID returns the preassigned current-run identity.
func (p *PageRoutineStart) RunID() string { return p.runID }

// StartedAt returns when this run's authorization window began.
func (p *PageRoutineStart) StartedAt() time.Time { return p.startedAt }

func (p *PageRoutineStart) clone() *PageRoutineStart {
	if p == nil {
		return nil
	}
	out := *p
	return &out
}

func (p *PageRoutineStart) expired(now time.Time) bool {
	return p == nil || now.Sub(p.createdAt) > PageRoutinePendingStartLifetime
}

// PageRoutineStartBook correlates hub-created starts with the node-attested model_source.routine on first discovery.
// A binding outlives StartTaskConversation only until RecordRun or abandoned-start expiry, never as a second durable
// grant. The zero book is ready to use.
type PageRoutineStartBook struct {
	mu        sync.Mutex
	sequence  uint64
	pending   map[string]*PageRoutineStart
	bySession map[[2]string]*PageRoutineStart
}

func (b *PageRoutineStartBook) removeLocked(pending *PageRoutineStart) {
	delete(b.pending, pending.id)
	for key, bound := range b.bySession {
		if bound == pending {
			delete(b.bySession, key)
		}
	}
}

// Begin records a fresh hub-created start and returns its opaque startup identifier.
func (b *PageRoutineStartBook) Begin(machine, routine, page, runID, requested string, startedAt, createdAt time.Time) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sequence++
	id := fmt.Sprintf("page-start-%d", b.sequence)
	pending := NewPageRoutineStart(id, machine, routine, page, runID, requested, "", startedAt, createdAt, b.sequence)
	if b.pending == nil {
		b.pending = map[string]*PageRoutineStart{}
	}
	if b.bySession == nil {
		b.bySession = map[[2]string]*PageRoutineStart{}
	}
	b.pending[id] = pending
	if requested != "" {
		b.bySession[[2]string{machine, requested}] = pending
	}
	return id
}

// Bind attaches the runtime-chosen session to a pending start. changed says whether discovery should publish a new
// revision; an unknown id is an idempotent no-op.
func (b *PageRoutineStartBook) Bind(id, machine, session string) (changed bool, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	pending := b.pending[id]
	if pending == nil {
		return false, nil
	}
	if pending.machine != machine {
		return false, errors.New("the node returned a page routine start on a different machine")
	}
	key := [2]string{machine, session}
	if existing := b.bySession[key]; existing != nil && existing != pending {
		return false, errors.New("the node returned a session already bound to another page routine start")
	}
	changed = pending.session != session || b.bySession[key] != pending
	if pending.requested != "" && pending.requested != session {
		old := [2]string{machine, pending.requested}
		if b.bySession[old] == pending {
			delete(b.bySession, old)
		}
	}
	pending.session = session
	b.bySession[key] = pending
	return changed, nil
}

// Finish removes a pending start and reports whether it existed.
func (b *PageRoutineStartBook) Finish(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	pending := b.pending[id]
	if pending == nil {
		return false
	}
	b.removeLocked(pending)
	return true
}

// Bound returns a snapshot of the pending start bound to machine/session. A machine-less tool-fold lookup succeeds only
// when exactly one candidate has that session. Expired entries are removed and never returned.
func (b *PageRoutineStartBook) Bound(machine, session string, now time.Time) (*PageRoutineStart, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var pending *PageRoutineStart
	if machine == "" {
		for key, candidate := range b.bySession {
			if key[1] != session {
				continue
			}
			if pending != nil && pending != candidate {
				return nil, false
			}
			pending = candidate
		}
	} else {
		pending = b.bySession[[2]string{machine, session}]
	}
	if pending.expired(now) {
		if pending != nil {
			b.removeLocked(pending)
		}
		return nil, false
	}
	return pending.clone(), pending != nil
}

// Recover inserts an identity rebuilt from a durable delayed dispatch. A different pending run already bound to the
// session makes the identity ambiguous and keeps both the old book and the caller unauthorized.
func (b *PageRoutineStartBook) Recover(recovered *PageRoutineStart) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := [2]string{recovered.machine, recovered.session}
	if existing := b.bySession[key]; existing != nil && existing.runID != recovered.runID {
		return errors.New("page routine startup identity is unavailable")
	}
	b.sequence++
	stored := recovered.clone()
	stored.sequence = b.sequence
	if b.pending == nil {
		b.pending = map[string]*PageRoutineStart{}
	}
	if b.bySession == nil {
		b.bySession = map[[2]string]*PageRoutineStart{}
	}
	b.pending[stored.id] = stored
	b.bySession[key] = stored
	return nil
}

// Resolve binds an as-yet unknown fresh session. New-node attestation names routine; the old-node fallback requires
// exactly one in-flight manager start and one compatible pending start. Missing or ambiguous evidence never falls
// through to ordinary page access.
func (b *PageRoutineStartBook) Resolve(machine, session, routine string, attested bool, startCount int, now time.Time) (out *PageRoutineStart, found, expired, ambiguous bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var candidates []*PageRoutineStart
	for _, pending := range b.pending {
		if pending.machine != machine {
			continue
		}
		if pending.expired(now) {
			b.removeLocked(pending)
			expired = true
			continue
		}
		candidates = append(candidates, pending)
	}
	if attested && routine == "" {
		return nil, false, expired, false
	}
	var matched []*PageRoutineStart
	for _, pending := range candidates {
		if attested {
			if pending.routine != routine || pending.requested != "" && pending.requested != session ||
				pending.session != "" && pending.session != session {
				continue
			}
			matched = append(matched, pending)
		} else if startCount == 1 && len(candidates) == 1 &&
			(pending.requested == "" || pending.requested == session) && (pending.session == "" || pending.session == session) {
			matched = append(matched, pending)
		}
	}
	if len(matched) != 1 {
		return nil, false, expired, len(candidates) > 0 || attested && routine != ""
	}
	pending := matched[0]
	key := [2]string{machine, session}
	if existing := b.bySession[key]; existing != nil && existing != pending {
		return nil, false, expired, true
	}
	pending.session = session
	b.bySession[key] = pending
	return pending.clone(), true, expired, false
}

// Newest returns the newest live pending start for routine as a snapshot.
func (b *PageRoutineStartBook) Newest(routine string, now time.Time) *PageRoutineStart {
	b.mu.Lock()
	defer b.mu.Unlock()
	var newest *PageRoutineStart
	for _, pending := range b.pending {
		if pending.expired(now) {
			b.removeLocked(pending)
			continue
		}
		if pending.routine == routine && (newest == nil || pending.sequence > newest.sequence) {
			newest = pending
		}
	}
	return newest.clone()
}

// FinalizeRun completes the newest pending start matching a durable run's routine, session, machine and run identity.
func (b *PageRoutineStartBook) FinalizeRun(routine, runID, machine, session string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	var finalized *PageRoutineStart
	for _, pending := range b.pending {
		sessionMatches := pending.session == session || pending.session == "" && pending.requested != "" && pending.requested == session
		if pending.routine == routine && sessionMatches && pending.machine == machine &&
			(pending.runID == "" || pending.runID == runID) && (finalized == nil || pending.sequence > finalized.sequence) {
			finalized = pending
		}
	}
	if finalized == nil {
		return false
	}
	b.removeLocked(finalized)
	return true
}

// PendingCount returns the number of in-flight starts for tests and diagnostics.
func (b *PageRoutineStartBook) PendingCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.pending)
}

// PageRoutineStarts returns the page-routine startup book owned by the same in-flight authorization registry.
func (b *Starts) PageRoutineStarts() *PageRoutineStartBook { return &b.pageRoutines }
