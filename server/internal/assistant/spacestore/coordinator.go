package spacestore

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

type Store struct {
	ctx         context.Context
	db          Repository
	fleet       Fleet
	log         func(string, ...any)
	lanes       sync.Map
	seen        sync.Map
	windowStart time.Time
}

type lane struct {
	serial                sync.Mutex
	queue                 sync.Mutex
	running, dirty, force bool
	idle                  chan struct{}
	checked               map[string]bool
	retry                 map[string]bool
	intermediate, manual  map[string]string
}

func (s *Store) lane(slug string) *lane {
	if v, ok := s.lanes.Load(slug); ok {
		return v.(*lane)
	}
	v, _ := s.lanes.LoadOrStore(slug, &lane{checked: map[string]bool{}, retry: map[string]bool{}, intermediate: map[string]string{}, manual: map[string]string{}})
	return v.(*lane)
}

// Signal coalesces invalidations without retaining the content that prompted them.
// Routine sweeps verify each synchronized machine once per process.
func (s *Store) Signal(slug string, force bool) {
	l := s.lane(slug)
	l.queue.Lock()
	defer l.queue.Unlock()
	l.dirty = true
	l.force = l.force || force
	if l.running {
		return
	}
	l.running = true
	l.idle = make(chan struct{})
	go s.drain(slug, l)
}

func (s *Store) drain(slug string, l *lane) {
	for {
		l.queue.Lock()
		if !l.dirty || s.ctx.Err() != nil {
			l.running = false
			close(l.idle)
			l.queue.Unlock()
			return
		}
		force := l.force
		l.dirty, l.force = false, false
		l.queue.Unlock()
		l.serial.Lock()
		ctx, cancel := context.WithTimeout(s.ctx, time.Minute)
		err := s.synchronize(ctx, slug, l, force)
		cancel()
		l.serial.Unlock()
		if errors.Is(err, db.ErrSpaceDocChanged) {
			s.Signal(slug, true)
		} else if err != nil && !errors.Is(err, context.Canceled) {
			s.log("space document: slug=%s sync: %v", slug, err)
		}
	}
}

func (s *Store) Wait(ctx context.Context, slug string) error {
	l := s.lane(slug)
	l.queue.Lock()
	done := l.idle
	l.queue.Unlock()
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type preparing struct{}

func (s *Store) prepare(ctx context.Context, id, slug string) error {
	v, err := s.db.SpaceDoc(ctx, slug)
	if err != nil || v.Revision == 0 || !s.spaceSyncMachineAllowed(ctx, id, slug, v.Provisional) {
		return errUnavailable
	}
	return s.fleet.Prepare(context.WithValue(ctx, preparing{}, slug), id, slug)
}

// BeforePrepare runs before the directory lock. A refresh from the worker already owns the lane.
func (s *Store) BeforePrepare(ctx context.Context, slug, machine string) {
	if ctx.Value(preparing{}) == slug {
		return
	}
	// Preparing a directory only seeds missing files with exclusive creation.
	// Sync eligibility and import failures must not gate sessions or tasks.
	_, why, err := s.ensure(ctx, slug)
	if err != nil {
		s.log("space document: slug=%s machine_id=%s probe failed: %v", slug, machine, err)
	} else if why != "" {
		s.log("space document: slug=%s machine_id=%s probe refused code=%s", slug, machine, why)
	}
}

// Prepared notices a directory first created after the last delivery pass.
// A worker's own refresh must never recursively schedule another delivery.
func (s *Store) Prepared(ctx context.Context, slug, machine, digest string) {
	if digest == "" || ctx.Value(preparing{}) == slug {
		return
	}
	v, err := s.db.SpaceDoc(ctx, slug)
	if err != nil || v.Revision == 0 || v.Provisional && !s.spaceSyncMachineAllowed(ctx, machine, slug, true) {
		return
	}
	if v.Digest != digest {
		s.Signal(slug, true)
	}
}
