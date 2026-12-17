package spacestore

import (
	"context"
	"errors"
	"fmt"

	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	doc "github.com/nwverse/persona/server/internal/spacedoc/spacedocadapt"
)

func (s *Store) current(ctx context.Context, v db.SpaceDoc) error {
	latest, err := s.db.SpaceDoc(ctx, v.Slug)
	if err != nil {
		return err
	}
	if latest.Revision != v.Revision || latest.Epoch != v.Epoch || latest.Provisional != v.Provisional {
		return db.ErrSpaceDocChanged
	}
	return nil
}

func (s *Store) deliver(ctx context.Context, l *lane, slug string, m target, imported *string) error {
	for attempt := 0; attempt < 2; attempt++ {
		v, err := s.db.SpaceDoc(ctx, slug)
		if err != nil || v.Revision == 0 || v.Provisional && m.candidate {
			return err
		}
		if l.manual[m.id] == v.Digest {
			return nil
		}
		delete(l.manual, m.id)
		cur, err := s.get(ctx, m.id, slug)
		if err != nil {
			return err
		}
		if cur.Refused == w.SpaceMDMissing {
			if !m.primary || v.Provisional {
				return nil
			}
			if err = s.prepare(ctx, m.id, slug); err != nil {
				return err
			}
			cur, err = s.get(ctx, m.id, slug)
			if err != nil {
				return err
			}
			// A newly created template cannot contain a rollback edit.
			l.checked[m.id] = true
		}
		if cur.Refused != "" {
			return fmt.Errorf("read refused: %s", cur.Refused)
		}
		if parsed := doc.Read(cur.Content); !parsed.Valid || cur.Digest != parsed.Digest {
			return errors.New("invalid node document")
		}
		if !v.Provisional && !l.checked[m.id] {
			watermark, err := s.db.SpaceNodeSync(ctx, slug, m.id)
			if err != nil {
				return err
			}
			before := v.Revision
			v, err = s.reconcile(ctx, l, v, m, cur, watermark, imported)
			if err != nil {
				return err
			}
			if before != v.Revision {
				s.Signal(slug, true)
			}
		}
		l.checked[m.id] = true
		why, err := s.write(ctx, l, v, m.id, cur)
		if err != nil {
			return err
		}
		switch why {
		case "":
			if err = s.db.MarkSpaceSynced(ctx, v, m.id); err != nil {
				return err
			}
			delete(l.intermediate, m.id)
			delete(l.manual, m.id)
			return s.prepare(ctx, m.id, slug)
		case w.SpaceMDStale:
			continue
		case w.SpaceMDNoState, w.SpaceMDManaged:
			l.manual[m.id] = v.Digest
			return fmt.Errorf("needs_manual_or_projection code=%s", why)
		default:
			return fmt.Errorf("write refused: %s", why)
		}
	}
	return errors.New("stale after retry")
}

func (s *Store) write(ctx context.Context, l *lane, v db.SpaceDoc, id string, cur w.SpaceMD) (string, error) {
	if cur.Digest == v.Digest {
		return "", nil
	}
	if doc.Managed(cur.Content) != doc.Managed(v.Content) {

		mid, err := s.call(ctx, id, v, w.SpaceMDCall{Op: w.SpaceMDPutState, State: doc.Read(v.Content).State})
		if err != nil || mid.Refused != "" {
			return mid.Refused, err
		}
		if mid.Digest == "" {
			return "", errUnavailable
		}
		l.intermediate[id] = mid.Digest
		cur = mid
	}
	if cur.Digest == v.Digest {
		return "", nil
	}

	out, err := s.call(ctx, id, v, w.SpaceMDCall{Op: w.SpaceMDPutHuman, Content: v.Content, BaseDigest: cur.Digest})
	if err == nil && out.Refused == "" && out.Digest != v.Digest {
		return "", errors.New("unexpected write digest")
	}
	return out.Refused, err
}
