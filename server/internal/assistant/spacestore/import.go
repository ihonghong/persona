package spacestore

import (
	"context"
	"errors"

	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	doc "github.com/nwverse/persona/server/internal/spacedoc/spacedocadapt"
)

var errUnavailable = i18n.Err("assistant-health.space_md_unavailable")

func (s *Store) InitNew(ctx context.Context, slug, initial string) error {
	l := s.lane(slug)
	l.serial.Lock()
	defer l.serial.Unlock()
	_, err := s.db.InitSpaceDoc(ctx, db.SpaceDoc{Slug: slug, Content: initial, Digest: doc.Read(initial).Digest, Source: "template"})
	if err == nil {
		s.Signal(slug, true)
	}
	return err
}

func (s *Store) ensure(ctx context.Context, slug string) (db.SpaceDoc, string, error) {
	dir := s.fleet.Directory(ctx, slug)
	if dir == "" {
		return db.SpaceDoc{}, w.SpaceMDMissing, nil
	}
	v, err := s.db.SpaceDoc(ctx, slug)
	if err != nil || v.Revision > 0 && !v.Provisional {
		return v, "", err
	}
	l := s.lane(slug)
	l.serial.Lock()
	defer l.serial.Unlock()
	for attempt := 0; attempt < 2; attempt++ {
		v, err = s.db.SpaceDoc(ctx, slug)
		if err != nil || v.Revision > 0 && !v.Provisional {
			return v, "", err
		}
		targets, err := s.targets(ctx, slug)
		if err != nil {
			return v, "", err
		}
		next, why, err := s.probe(ctx, v, slug, targets)
		if errors.Is(err, db.ErrSpaceDocChanged) {
			v = next
			continue
		}
		if err == nil && why == "" && !next.Provisional && (v.Provisional || next.Machine == "") {
			s.Signal(slug, true)
		}
		return next, why, err
	}
	return v, w.SpaceMDStale, nil
}

// probe runs under the lane lock. Only positive missing replies count as absence.
func (s *Store) probe(ctx context.Context, v db.SpaceDoc, slug string, targets []target) (db.SpaceDoc, string, error) {
	dir := s.fleet.Directory(ctx, slug)
	initial := s.fleet.Template(ctx, slug)
	if dir == "" {
		return v, w.SpaceMDMissing, nil
	}
	next := db.SpaceDoc{Slug: slug, Content: initial, Source: "template"}
	var original db.SpaceDoc
	// Probe original computers first, regardless of catalog order. A session
	// host may have seeded a template before a rename or language change.
	// Its bytes alone cannot establish ownership while an original is pending.
	var originals, others []target
	for _, m := range targets {
		if !m.candidate {
			continue
		}
		if m.primary || s.fleet.Original(ctx, m.id) {
			originals = append(originals, m)
		} else {
			others = append(others, m)
		}
	}
	pending := false
	for i, m := range append(originals, others...) {
		if i == len(originals) && pending {
			break
		}
		if !m.online {
			pending = true
			continue
		}
		cur, err := s.get(ctx, m.id, slug)
		if err != nil {
			pending = true
			continue
		}
		switch cur.Refused {
		case w.SpaceMDMissing:
			continue
		case w.SpaceMDTooLarge:
			return v, cur.Refused, nil
		case "":
		default:
			pending = true
			continue
		}
		parsed := doc.Read(cur.Content)
		if !parsed.Valid {
			return v, w.SpaceMDTooLarge, nil
		}
		if cur.Digest != parsed.Digest {
			pending = true
			continue
		}
		if cur.Content == initial {
			continue
		}
		if v.Provisional {
			// A previously unrelated computer can become a candidate during import.
			// Its own temporary copy is not evidence about the original computer.
			watermark, err := s.db.SpaceNodeSync(ctx, slug, m.id)
			if err != nil {
				return v, "", err
			}
			if cur.Digest == watermark {
				continue
			}
		}
		original.Content, original.Digest = cur.Content, cur.Digest
		next.Content, next.Source, next.Machine = cur.Content, "imported_node", m.id
		if v.Provisional && v.Source == "state_update" {
			merged := doc.MergeHumanAndState(cur.Content, v.Content)
			if merged.Refused != "" {
				return v, merged.Refused, nil
			}
			next.Content = merged.Content
		}
		break
	}
	next.Digest = doc.Read(next.Content).Digest
	if next.Machine == "" {
		next.Provisional = pending
	}
	var err error
	switch {
	case v.Revision == 0:
		v, err = s.db.InitSpaceDoc(ctx, next)
	case next.Provisional:
		return v, "", nil
	case next.Machine == "":
		v, err = s.db.ChangeSpaceDoc(ctx, v, v, "adopt", "")
	default:
		// Preserve the node input as a known digest if the state merge changed it.
		v, err = s.db.MergeSpaceDoc(ctx, v, next, original)
	}
	return v, "", err
}
