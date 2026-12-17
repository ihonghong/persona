package settings

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/settingshape"
)

// ProfileCache coordinates reads of the scalar profile and the joint profile and membership snapshot.
// A profile is immutable once published. A pointer identifies its pairing, not the age of a database read.
type ProfileCache[P any] struct {
	mu sync.Mutex
	profileReadMark[P]
	pending      *int64 // revision before a write whose acknowledgement was lost
	at, pairedAt time.Time
	writeGen     uint64
	loading      chan struct{}
	loadMark     profileReadMark[P]
}

type profileReadMark[P any] struct {
	cached *P
	gen    uint64 // saves and store changes
	reads  uint64 // accepted reads and invalidations, including repeated expiry
}

const profileFresh = 5 * time.Second

func (b *ProfileCache[P]) Snapshot() (*P, time.Time, uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.cached, b.at, b.gen
}

func (b *ProfileCache[P]) Fresh(storeless bool) *P {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pending != nil || (!storeless && time.Since(b.at) >= profileFresh) {
		return nil
	}
	return b.cached
}

// Replace installs an authoritative local profile, including a storeless manager's only copy.
func (b *ProfileCache[P]) Replace(p *P, at time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.gen++
	b.cached, b.at, b.pending, b.writeGen = p, at, nil, b.gen
	b.pairedAt = time.Time{}
}

func (b *ProfileCache[P]) Expire() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.expireLocked()
}

func (b *ProfileCache[P]) Invalidate(before *int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.gen++
	b.expireLocked()
	if before != nil {
		b.pending = before
	}
}

func (b *ProfileCache[P]) expireLocked() {
	b.at, b.pairedAt = time.Time{}, time.Time{}
	b.reads++
}

// An equal scalar can retain the profile paired with the book, but cannot renew the book's lease.
// On a collision return the winner's identity, so the book can keep an earlier admitted pair.
func (b *ProfileCache[P]) publishRead(mark profileReadMark[P], p *P, started time.Time, paired bool) (*P, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.profileReadMark != mark {
		return b.cached, false
	}
	if !reflect.DeepEqual(b.cached, p) {
		b.cached = p
	}
	if paired {
		b.pairedAt = started
	}
	b.at, b.pending, b.writeGen = started, nil, 0
	b.reads++
	return b.cached, true
}

// PairedRead lets the book verify the exact cached profile and publish a pair under its own lock.
// A scalar publication can retain a pairing but cannot renew its lease.
func (b *ProfileCache[P]) PairedRead(retry bool) (*P, bool, *int64, func(*P) (*P, bool)) {
	b.mu.Lock()
	mark, pending := b.profileReadMark, b.pending
	fresh := !retry && time.Since(b.at) < profileFresh && time.Since(b.pairedAt) < profileFresh
	b.mu.Unlock()
	started := time.Now()
	return mark.cached, fresh, pending, func(p *P) (*P, bool) { return b.publishRead(mark, p, started, true) }
}

// InstallGroup carries forward the last confirmed side row if the separate digest read failed.
// The resulting profile is available as a fallback but is never considered fresh.
func (b *ProfileCache[P]) InstallGroup(p *P, digest *int, err error, previous func(P) *int, withDigest func(P, *int) P) {
	b.mu.Lock()
	defer b.mu.Unlock()
	at := time.Now()
	if err != nil {
		at = time.Time{}
		if b.cached != nil {
			digest = previous(*b.cached)
		}
	}
	*p = withDigest(*p, digest)
	b.gen++
	b.cached, b.at, b.pending, b.writeGen = p, at, nil, b.gen
}

// Reload checks the durable profile even when a recent read is cached.
// A storeless manager keeps its in-memory profile as the authoritative copy.
func (b *ProfileCache[P]) Reload(ctx context.Context, store func() platform.Store, withDigest func(P, *int) P, logf func(string, ...any)) (*P, bool) {
	b.Expire()
	return b.Load(ctx, store, withDigest, logf)
}

// RefreshSources observes independent edits on manager.updated without
// expiring the joint cache on an unchanged row. A failed read may use the
// last good profile but must not interpret an outage as an empty row.
func (b *ProfileCache[P]) RefreshSources(ctx context.Context, oldInputs, newInputs DomainInputs,
	store func() platform.Store, withDigest func(P, *int) P, logf func(string, ...any), project func(P) SavedDefaults) SourceChanges {
	previous, _, _ := b.Snapshot()
	current, ok := b.load(ctx, store, withDigest, logf, true)
	if !ok {
		current, _, _ = b.Snapshot()
		if current == nil {
			return externalChanges(oldInputs, newInputs)
		}
	}
	saved := project(*current)
	changes := Compare(oldInputs, newInputs, saved)
	if previous != nil && previous != current {
		changes = changes.withProfiles(oldInputs, newInputs, project(*previous), saved)
	}
	return changes
}

func (b *ProfileCache[P]) Load(ctx context.Context, store func() platform.Store, withDigest func(P, *int) P, logf func(string, ...any)) (*P, bool) {
	return b.load(ctx, store, withDigest, logf, false)
}

func (b *ProfileCache[P]) load(ctx context.Context, store func() platform.Store, withDigest func(P, *int) P, logf func(string, ...any), retry bool) (*P, bool) {
	var firstGen uint64
	var hasFirstGen bool
	for {
		st := store()
		b.mu.Lock()
		if b.cached != nil && b.pending == nil && (st == nil || !retry && time.Since(b.at) < profileFresh) {
			v := b.cached
			b.mu.Unlock()
			return v, true
		}
		mark, pending := b.profileReadMark, b.pending
		if !hasFirstGen {
			firstGen, hasFirstGen = mark.gen, true
		}
		if !retry && b.loading != nil && b.loadMark == mark {
			wait := b.loading
			b.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, false
			}
		}
		done := make(chan struct{})
		b.loading, b.loadMark = done, mark
		b.mu.Unlock()
		p, ok, repeat := b.loadOnce(ctx, st, mark, pending, firstGen, done, withDigest, logf)
		if !repeat {
			return p, ok
		}
		retry = true
	}
}

func (b *ProfileCache[P]) loadOnce(
	ctx context.Context,
	st platform.Store,
	mark profileReadMark[P],
	pending *int64,
	firstGen uint64,
	done chan struct{},
	withDigest func(P, *int) P,
	logf func(string, ...any),
) (*P, bool, bool) {
	defer func() {
		b.mu.Lock()
		if b.loading == done {
			b.loading = nil
		}
		b.mu.Unlock()
		close(done)
	}()
	if pending != nil {
		if err := WaitForWrite(ctx, st, ProfileKey, *pending); err != nil {
			logf("assistant: wait for profile write: %v", err)
			return nil, false, false
		}
	}
	var record P
	started := time.Now()
	digest, err := ReadProfile(ctx, st, &record)
	if err != nil {
		// A receipt may arrive after a newer shared-store SELECT. Always attempt the
		// reread first. Only an outage can fall back to a fresh write confirmed since
		// this GET began, never to an expired observation or an unconfirmed edit.
		b.mu.Lock()
		if ctx.Err() == nil && b.writeGen != firstGen && b.writeGen == b.gen && b.cached != nil && b.pending == nil && time.Since(b.at) < profileFresh {
			v := b.cached
			b.mu.Unlock()
			return v, true, false
		}
		b.mu.Unlock()
		logf("assistant: settings: %v", err)
		return nil, false, false
	}
	record = withDigest(record, digest)
	if p, accepted := b.publishRead(mark, &record, started, false); accepted {
		return p, true, false
	}
	if ctx.Err() != nil {
		return nil, false, false
	}
	return nil, false, true
}

// Update requires the manager's profile change lock. No cache lock spans I/O or application callbacks.
// If only a side row was written, a newer read invalidates the candidate pair rather than being overwritten.
func Update[T any](ctx context.Context, b *ProfileCache[settingshape.Preserving[T]], st platform.Store,
	withDigest func(settingshape.Preserving[T], *int) settingshape.Preserving[T],
	change func(*T, ProfileEdit, *ChangeSet) error, check func(T) error, sideRowOnly func(T) bool,
	save func(context.Context, ProfileEdit, settingshape.Preserving[T]) error, unread error, logf func(string, ...any)) (T, CommitResult, error) {
	var zero T
	b.mu.Lock()
	mark, pending := b.profileReadMark, b.pending
	b.mu.Unlock()
	if pending != nil {
		if err := WaitForWrite(ctx, st, ProfileKey, *pending); err != nil {
			return zero, CommitResult{}, unread
		}
	}
	started := time.Now()
	var record settingshape.Preserving[T]
	write, digest, err := ReadForEdit(ctx, st, &record)
	if err != nil {
		logf("assistant: settings: %v", err)
		return zero, CommitResult{}, unread
	}
	record = withDigest(record, digest)
	if st == nil && mark.cached != nil {
		record = *mark.cached
	}
	v := record.Value()
	if check != nil {
		if err := check(v); err != nil {
			return zero, CommitResult{}, err
		}
	}
	var changes ChangeSet
	if err := change(&v, write, &changes); err != nil {
		return zero, CommitResult{}, err
	}
	// Custom writers own their side rows, even when the menu is unchanged.
	if save == nil && changes.noOp() {
		return record.Value(), CommitResult{noOp: true}, nil
	}
	record = record.With(v)
	if st != nil {
		if save != nil {
			err = save(ctx, write, record)
		} else {
			err = write.Put(ctx, map[string]any{ProfileKey: record})
		}
		if err != nil {
			return zero, CommitResult{}, b.writeError(write, changes.planned && save == nil, err)
		}
	} else if save != nil {
		// A storeless manager can reject an invalid edit, but cannot commit its side rows.
		return zero, CommitResult{}, errors.New("no database on this hub")
	}
	sideOnly := sideRowOnly != nil && sideRowOnly(v)
	b.mu.Lock()
	collided := sideOnly && mark != b.profileReadMark
	b.gen++
	if collided {
		// Only the independent digest was committed. Neither the pre-edit profile nor
		// the previous joint view is an authoritative result of this write.
		b.expireLocked()
	} else {
		b.cached, b.at, b.pending, b.writeGen = &record, time.Now(), nil, b.gen
		if sideOnly {
			b.at = started
		}
	}
	b.mu.Unlock()
	return v, CommitResult{menu: changes.menu, collided: collided}, nil
}

// Only a revisioned write can be fenced on the next read. Preserve the
// original errors of existing guarded writers.
func (b *ProfileCache[P]) writeError(write ProfileEdit, planned bool, err error) error {
	conditional := planned && Conditional(write.store)
	if !conditional && len(write.guards) == 0 {
		return err
	}
	if errors.Is(err, ErrProfileConflict) {
		b.Invalidate(nil)
		return err
	}
	if _, rolledBack := errors.AsType[*db.SettingsRollbackError](err); rolledBack {
		return err
	}
	b.Invalidate(&write.revision)
	if conditional {
		return fmt.Errorf("%w: %w", ErrCommitUnknown, err)
	}
	return err
}
