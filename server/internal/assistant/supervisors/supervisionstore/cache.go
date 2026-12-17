package supervisionstore

import (
	"context"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/supervisors"
	a "github.com/nwverse/persona/server/internal/assistant/supervisors/supervisorsadapt"
	"github.com/nwverse/persona/server/internal/prompts"
)

type Record a.Record

func (r Record) IsDirection() bool { return a.Record(r).Kind() == supervisors.ScopeDirection() }
func (r Record) IsSpace() bool     { return a.Record(r).Kind() == supervisors.ScopeSpace() }

// Cache belongs to one service. Published maps are immutable.
// Only refreshers wait for I/O. A commit advances generation under mu.
type Cache struct {
	mu                sync.Mutex
	refresh           sync.Mutex
	generation        uint64
	last              *snapshot
	until             time.Time
	err               error
	hasProfile        bool
	profileMain       string
	profileBackground string
	profileLeaders    []string
}
type snapshot struct {
	byID, bySpace map[string]Record
	all           []Record
}

func (c *Cache) Invalidate() { c.Forget() }

// ProfileChanged keeps the last-good role index consistent with a committed profile.
func (c *Cache) ProfileChanged(main, background string, leaders []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++
	c.until = time.Time{}
	c.hasProfile = true
	c.profileMain = main
	c.profileBackground = background
	c.profileLeaders = slices.Clone(leaders)
	if c.last == nil {
		return
	}
	next := newSnapshot()
	for _, id := range leaders {
		if id == main || id == background {
			continue
		}
		if old := c.last.byID[id]; old.IsDirection() {
			next.add(old)
		} else {
			next.add(Record{ID: id, Scope: "direction"})
		}
	}
	for _, v := range c.last.all {
		if v.IsSpace() && v.ID != main && v.ID != background {
			next.add(v)
		}
	}
	c.last = next
}

// Shared connects short-lived directories to a service-owned cache.
func (d Directory) Shared(c *Cache, leaders []string, tracks func(context.Context, func(string, string, string)), changed func(context.Context, []string, []string)) Directory {
	d.cache = c
	d.leaders, d.tracks, d.changed = leaders, tracks, changed
	return d
}

func (s *snapshot) add(v Record) {
	if !v.IsDirection() && !v.IsSpace() {
		return
	}
	if v.ID == "" {
		return
	}
	if _, ok := s.byID[v.ID]; ok {
		return
	}
	if v.IsSpace() {
		s.bySpace[v.Space] = v
	}
	s.byID[v.ID] = v
	s.all = append(s.all, v)
}

func (d Directory) load(ctx context.Context, s *snapshot) error {
	if d.repo == nil {
		for _, id := range d.leaders {
			if id != d.main && id != d.background {
				s.add(Record{ID: id, Scope: "direction"})
			}
		}
		if d.tracks != nil {
			d.tracks(ctx, func(slug, id, name string) {
				if slug != "" && id != d.main && id != d.background {
					if name == "" {
						name = slug
					}
					s.add(Record{ID: id, Space: slug, Scope: "space", Name: name})
				}
			})
		}
		return nil
	}
	return d.repo.Transaction(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT s.conversation_id,s.scope,s.space_slug,
 CASE WHEN s.scope='space' THEN coalesce(nullif(t.title,''),s.space_slug) ELSE s.name END,
 s.machine_id,s.outside_json,s.projects_json,s.notes,s.created_at
 FROM assistant_supervisors s LEFT JOIN assistant_tracks t ON t.slug=s.space_slug
 WHERE s.ended_at IS NULL AND (s.scope='direction' OR (t.slug IS NOT NULL AND t.archived_at IS NULL))
 ORDER BY s.scope,s.sort_order,s.space_slug,s.seat_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v Record
			if err := rows.Scan(&v.ID, &v.Scope, &v.Space, &v.Name, &v.MachineID, &v.Outside, &v.Projects, &v.Notes, &v.CreatedAt); err != nil {
				return err
			}
			s.add(v)
		}
		return rows.Err()
	})
}

func newSnapshot() *snapshot {
	return &snapshot{byID: make(map[string]Record), bySpace: make(map[string]Record)}
}

func (d Directory) read(ctx context.Context) (*snapshot, error) {
	c := d.cache
	c.mu.Lock()
	if time.Now().Before(c.until) {
		defer c.mu.Unlock()
		return c.last, c.err
	}
	c.mu.Unlock()

	c.refresh.Lock()
	defer c.refresh.Unlock()
	c.mu.Lock()
	if time.Now().Before(c.until) {
		defer c.mu.Unlock()
		return c.last, c.err
	}
	mark := c.generation
	fallback := c.last == nil || c.err != nil
	if c.hasProfile {
		d.main, d.background, d.leaders = c.profileMain, c.profileBackground, c.profileLeaders
	}
	c.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	fresh := newSnapshot()
	err := d.load(ctx, fresh)
	if err != nil {
		log.Printf("refresh active supervisors: %v", err)
		if fallback {
			fresh = newSnapshot()
			memory := d
			memory.repo = nil
			_ = memory.load(ctx, fresh)
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if mark != c.generation {
		// Never publish a read that crossed a commit.
		if c.last != nil {
			return c.last, c.err
		}
		return fresh, err
	}
	if err != nil {
		if fallback {
			c.last, c.err = fresh, err
		}
		c.until = time.Now().Add(200 * time.Millisecond)
	} else {
		c.last, c.err, c.until = fresh, nil, time.Now().Add(2*time.Second)
	}
	return c.last, c.err
}

func clone(v Record) Record {
	v.Projects = slices.Clone(v.Projects)
	v.Outside = slices.Clone(v.Outside)
	if v.CreatedAt != nil {
		at := *v.CreatedAt
		v.CreatedAt = &at
	}
	return v
}

func (d Directory) ActiveSupervisor(ctx context.Context, id string) (Record, bool) {
	s, _ := d.read(ctx)
	v, ok := s.byID[id]
	return clone(v), ok
}

func (d Directory) SpaceSupervisorOf(ctx context.Context, slug string) (Record, bool) {
	s, _ := d.read(ctx)
	v, ok := s.bySpace[slug]
	return clone(v), ok
}

// SpaceContextRole exposes only this space's active seat. A new session without an ID is a member.
func (d Directory) SpaceContextRole(ctx context.Context, slug, sessionID string) (role, supervisorID, supervisorName string) {
	seat, ok := d.SpaceSupervisorOf(ctx, slug)
	if !ok {
		return prompts.SpaceRoleMember, "", ""
	}
	if sessionID != "" && seat.ID == sessionID {
		return prompts.SpaceRoleSupervisor, "", ""
	}
	return prompts.SpaceRoleMember, seat.ID, seat.Name
}

func (d Directory) ActiveSupervisors(ctx context.Context) ([]Record, error) {
	s, err := d.read(ctx)
	out := make([]Record, 0, len(s.all))
	for _, v := range s.all {
		out = append(out, clone(v))
	}
	return out, err
}

// ActiveIDs enumerates both scopes for runtime policies only.
func (d Directory) ActiveIDs(ctx context.Context) []string {
	snap, _ := d.read(ctx)
	ids := make([]string, 0, len(snap.all))
	for _, seat := range snap.all {
		ids = append(ids, seat.ID)
	}
	return ids
}

func (d Directory) Spaces(ctx context.Context) ([]Record, error) {
	all, err := d.ActiveSupervisors(ctx)
	return slices.DeleteFunc(all, func(v Record) bool { return !v.IsSpace() }), err
}

// Place resolves the entire custody walk against one snapshot. A lead
// must be placed before a member, since the ledger keeps the first role.
func (d Directory) Place(ctx context.Context, ids []string, home func(string) (string, bool), place func(string, string, bool)) {
	snap, _ := d.read(ctx)
	for _, id := range ids {
		slug, known := home(id)
		if !known || slug == "" {
			continue
		}
		lead := snap.bySpace[slug].ID
		if lead != "" && lead != d.main {
			place(lead, slug, true)
		}
		if lead != id {
			place(id, slug, false)
		}
	}
}

// Forget removes known revocations from the fallback as well. A database
// outage immediately after commit cannot resurrect an ended seat.
func (c *Cache) Forget(ids ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++
	c.until = time.Time{}
	if c.last == nil || len(ids) == 0 {
		return
	}
	next := newSnapshot()
	for _, v := range c.last.all {
		if !slices.Contains(ids, v.ID) {
			next.add(v)
		}
	}
	c.last = next
}
