package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

var ErrPageSlotDenied = errors.New("no_grant: refresh permission denied")

// PageKeyFill gives the display components of a stored page view that have no key a key of their own and says what to
// do with the page routine's grant (grant: its slots while the page shows the view the owner kept, see keptViewGrant;
// nil otherwise). It returns the view to store, nil when it stays, and the grant's slots to store, nil when they
// stay. The assistant's views decide both (views.FillPageKeys); the store only holds the page and the grant locked
// while they do.
type PageKeyFill func(view, grant json.RawMessage) (json.RawMessage, json.RawMessage, error)

type pageSlotTxKey struct{}

func pageContentWriteTime(ctx context.Context, page *AssistantPageRow, at time.Time) time.Time {
	if ctx.Value(pageSlotTxKey{}) == nil {
		return at
	}
	now := time.Now().UTC().Add(time.Microsecond - time.Nanosecond).Truncate(time.Microsecond)
	for _, floor := range []time.Time{now, page.ContentAt, page.UpdatedAt} {
		if at.Before(floor) {
			at = floor
		}
	}
	return at
}

func (d *DB) WithAssistantPageReading(ctx context.Context, write func(context.Context) (*AssistantPageRow, error)) error {
	return d.pagesTx(ctx, false, func(tx pgx.Tx) error {
		locked := context.WithValue(ctx, pageSlotTxKey{}, tx)
		row, err := write(locked)
		if err != nil || row == nil || row.RefreshAskedAt == nil {
			return err
		}
		_, changed, err := d.ClearAssistantPageRefresh(locked, row.ID, row.ContentAt)
		if err == nil && changed {
			row.ClearedRefresh = row.RefreshMark()
			row.RefreshAskedAt, row.RefreshDevice, row.RefreshID = nil, "", ""
		}
		return err
	})
}

func (d *DB) WithAssistantPageSlots(ctx context.Context, pageID, routine string, use func(context.Context, *AssistantPageRow, json.RawMessage) error) error {
	if routine == "" || pageID == "" {
		return ErrPageSlotDenied
	}
	return d.pagesTx(ctx, false, func(tx pgx.Tx) error {
		page, err := scanAssistantPage(tx.QueryRow(ctx, `SELECT `+assistantPageColumns+`
			FROM assistant_pages WHERE id=$1 FOR UPDATE`, pageID), true)
		if errors.Is(err, ErrAssistantPageNotFound) {
			return ErrPageSlotDenied
		}
		if err != nil {
			return err
		}
		if page.Status != AssistantPageActive || page.Paused || page.RoutineID != routine {
			return ErrPageSlotDenied
		}
		slots, err := lockPageRoutineGrant(ctx, tx, page)
		if err != nil {
			return err
		}
		return use(context.WithValue(ctx, pageSlotTxKey{}, tx), page, slots)
	})
}

func lockPageRoutineGrant(ctx context.Context, tx pgx.Tx, page *AssistantPageRow) (json.RawMessage, error) {
	var slots json.RawMessage
	err := tx.QueryRow(ctx, `SELECT slots FROM assistant_page_grants
		WHERE page_id=$1 AND grantee_kind=$2 AND grantee_ref=$3 AND rights=$4 FOR UPDATE`,
		page.ID, AssistantPageGrantRoutine, page.RoutineID, AssistantPageRightData).Scan(&slots)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrPageSlotDenied
	}
	return slots, err
}

// FillAssistantPageKeys gives the stored view of page pageID its missing component keys (fill), with the page and its
// routine's grant locked, and stores the grant fill rewrites with them; rewrote says it did. A key is no content: the
// page's version and write counts stay, and the current version's history row takes the keys too, so restoring it
// keeps them. A missing or removed page is left alone; filling a page that has its keys changes nothing.
func (d *DB) FillAssistantPageKeys(ctx context.Context, pageID string, fill PageKeyFill) (rewrote bool, err error) {
	if pageID == "" || fill == nil {
		return false, nil
	}
	err = d.pagesTx(ctx, false, func(tx pgx.Tx) error {
		page, err := scanAssistantPage(tx.QueryRow(ctx, `SELECT `+assistantPageColumns+`
			FROM assistant_pages WHERE id=$1 FOR UPDATE`, pageID), true)
		if errors.Is(err, ErrAssistantPageNotFound) {
			return nil
		}
		if err != nil || page.Status == AssistantPageRemoved {
			return err
		}
		var grant json.RawMessage
		held := false
		if page.RoutineID != "" {
			err = tx.QueryRow(ctx, `SELECT slots FROM assistant_page_grants
				WHERE page_id=$1 AND grantee_kind=$2 AND grantee_ref=$3 AND rights=$4 FOR UPDATE`,
				page.ID, AssistantPageGrantRoutine, page.RoutineID, AssistantPageRightData).Scan(&grant)
			switch {
			case errors.Is(err, pgx.ErrNoRows):
			case err != nil:
				return err
			default:
				held = true
			}
		}
		if held && grant != nil {
			if grant, err = keptViewGrant(ctx, tx, page, grant); err != nil {
				return err
			}
		}
		rewritten, err := fillPageKeys(ctx, tx, page, grant, fill)
		if err != nil || !held || rewritten == nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE assistant_page_grants SET slots=$5
			WHERE page_id=$1 AND grantee_kind=$2 AND grantee_ref=$3 AND rights=$4`,
			page.ID, AssistantPageGrantRoutine, page.RoutineID, AssistantPageRightData, rewritten)
		rewrote = err == nil
		return err
	})
	return rewrote && err == nil, err
}

// keptViewGrant is grant, the routine's slots, while page still shows the view the owner kept: the page was kept and
// its current version's history row is dated no later than kept_at. Otherwise, or when that row is missing, it is nil.
// Keyless components added after Keep cannot be told from the kept ones, so a fill must not read a grant that names
// nothing as one for every field it keys now; the owner chooses again in the page's menu. Both times come from the
// callers' clocks (the write's and the Keep's), not from commit order; the check only guards pages kept without
// keys, before the hub keyed drafts, and errs toward leaving the grant empty.
func keptViewGrant(ctx context.Context, tx pgx.Tx, page *AssistantPageRow, grant json.RawMessage) (json.RawMessage, error) {
	if page.KeptAt == nil {
		return nil, nil
	}
	var written time.Time
	err := tx.QueryRow(ctx, `SELECT at FROM assistant_page_versions WHERE page_id=$1 AND version=$2`,
		page.ID, page.Version).Scan(&written)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, err
	case written.After(*page.KeptAt):
		return nil, nil
	}
	return grant, nil
}

// fillPageKeys stores the keys fill gives page's view (page.View is updated in place), in the page and in its current
// version's history row, and returns the grant fill rewrote, nil when it stays. Keys are only stored with the grant
// they belong to: no keys, no rewrite.
func fillPageKeys(ctx context.Context, tx pgx.Tx, page *AssistantPageRow, grant json.RawMessage, fill PageKeyFill) (json.RawMessage, error) {
	view, rewritten, err := fill(page.View, grant)
	if err != nil || view == nil {
		return nil, err
	}
	if checkAssistantPageView(view) != nil {
		return nil, nil // past the store's size with its keys: the page stays as it was, its components unkeyed
	}
	if _, err := tx.Exec(ctx, `UPDATE assistant_pages SET view=$2 WHERE id=$1`, page.ID, []byte(view)); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE assistant_page_versions SET view=$3 WHERE page_id=$1 AND version=$2`,
		page.ID, page.Version, []byte(view)); err != nil {
		return nil, err
	}
	page.View = view
	return rewritten, nil
}
