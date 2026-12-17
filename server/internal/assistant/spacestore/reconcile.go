package spacestore

import (
	"context"
	"errors"
	"slices"

	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	doc "github.com/nwverse/persona/server/internal/spacedoc/spacedocadapt"
)

// A restart loses the in-flight marker. Reconstruct possible state-only writes
// from the retained user regions and states before treating a file as a new edit.
func knownCopy(v db.SpaceDoc, history []db.SpaceDoc, digest, watermark, mid string) bool {
	if digest == v.Digest || digest == watermark || digest == mid {
		return true
	}
	versions := append(history, v)
	states := map[string]bool{}
	for _, h := range versions {
		if digest == h.Digest {
			return true
		}
		states[doc.Read(h.Content).State] = true
	}
	for _, h := range versions {
		for state := range states {
			if edit := doc.ApplyStateUpdate(h.Content, state); edit.Refused == "" && edit.Digest == digest {
				return true
			}
		}
	}
	return false
}

// reconcile only imports from previously synchronized computers. A first delivery
// saves a divergent local copy for recovery, including after explicit adoption.
func (s *Store) reconcile(ctx context.Context, l *lane, v db.SpaceDoc, m target, cur w.SpaceMD, watermark string, imported *string) (db.SpaceDoc, error) {
	if cur.Digest == v.Digest || cur.Digest == watermark || cur.Digest == l.intermediate[m.id] {
		return v, nil
	}
	h, err := s.db.SpaceDocHistory(ctx, v.Slug)
	if err != nil {
		return v, err
	}
	if knownCopy(v, h, cur.Digest, watermark, l.intermediate[m.id]) {
		return v, nil
	}
	next := v
	next.Content, next.Digest = cur.Content, cur.Digest
	if watermark == "" || *imported != "" {
		saved, err := s.db.ChangeSpaceDoc(ctx, v, next, "snapshot", "")
		if err == nil && watermark != "" {
			s.log("space document: slug=%s machine_id=%s conflicting rollback edit saved as snapshot, imported_from=%s", v.Slug, m.id, *imported)
		}
		return saved, err
	}
	next.Source = "human_edit"
	saved, err := s.db.ChangeSpaceDoc(ctx, v, next, "reconcile", m.id)
	if err == nil {
		*imported = m.id
	}
	return saved, err
}

func (s *Store) synchronize(ctx context.Context, slug string, l *lane, force bool) error {
	if dir := s.fleet.Directory(ctx, slug); dir == "" {
		return nil
	}
	v, err := s.db.SpaceDoc(ctx, slug)
	if err != nil || v.Revision == 0 {
		return err
	}
	targets, err := s.targets(ctx, slug)
	if err != nil {
		return err
	}
	if v.Provisional {
		var why string
		v, why, err = s.probe(ctx, v, slug, targets)
		if err != nil {
			return err
		}
		if why != "" {
			_, err = refusal(why)
			return err
		}
		force = force || !v.Provisional
	}
	if i := slices.IndexFunc(targets, func(m target) bool { return m.id == v.Machine }); i > 1 {
		targets[1], targets[i] = targets[i], targets[1]
	}
	var imported string
	for _, m := range targets {
		if !m.online || v.Provisional && m.candidate || !force && l.checked[m.id] && !l.retry[m.id] {
			continue
		}
		if !force && !v.Provisional && !l.retry[m.id] {
			watermark, err := s.db.SpaceNodeSync(ctx, slug, m.id)
			if err != nil {
				return err
			}
			if watermark == "" {
				continue
			}
		}
		err := s.deliver(ctx, l, slug, m, &imported)
		if errors.Is(err, db.ErrSpaceDocChanged) {
			return err
		}
		l.retry[m.id] = err != nil && l.manual[m.id] == ""
		if err != nil {
			s.log("space document: slug=%s machine_id=%s: %v", slug, m.id, err)
		}
	}
	return nil
}
