package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

type ApplyPagePatch func(view, watch json.RawMessage) (updated, reading json.RawMessage, err error)

type pagePatch struct {
	apply        ApplyPagePatch
	reading      json.RawMessage
	alert        string
	key, request []byte
	replayed     bool
}

func (database *DB) PatchAssistantPage(ctx context.Context, update AssistantPageUpdate, apply ApplyPagePatch, alert string, key, request []byte) (*AssistantPageRow, bool, error) {
	if update.By.Kind != AssistantPageByAgent && update.By.Kind != AssistantPageByRoutine ||
		len(update.Watch) > 0 || update.ClearWatch || update.Title != "" || update.Icon != "" ||
		apply == nil || len(update.View) != 0 || utf8.RuneCountInString(alert) > AssistantPageAlertTextMost ||
		utf8.RuneCountInString(update.By.Note) > AssistantPageNoteMost || len(key) > 0 && (len(key) != 32 || len(request) != 32) {
		return nil, false, errors.New("invalid page patch")
	}
	patch := pagePatch{apply: apply, alert: alert, key: key, request: request}
	row, err := database.updateAssistantPage(ctx, update, &patch)
	return row, patch.replayed, err
}

func (patch *pagePatch) check(ctx context.Context, tx pgx.Tx, page *AssistantPageRow) (*AssistantPageRow, error) {
	if err := page.kept(); err != nil {
		return nil, err
	}
	if page.Paused {
		return nil, ErrAssistantPagePaused
	}
	if len(patch.key) > 0 {
		row := &AssistantPageRow{ID: page.ID}
		var digest []byte
		err := tx.QueryRow(ctx, `SELECT request_hash, version, content_at FROM assistant_page_patch_receipts WHERE page_id=$1 AND key_hash=$2`, page.ID, patch.key).Scan(&digest, &row.Version, &row.ContentAt)
		if err == nil {
			if !bytes.Equal(digest, patch.request) {
				return nil, errors.New("idempotency_key already used for another patch")
			}
			patch.replayed = true
			return row, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
	}
	return nil, nil
}

func (patch *pagePatch) prepare(page *AssistantPageRow, update *AssistantPageUpdate) error {
	view, reading, err := patch.apply(page.View, page.Watch)
	if err != nil {
		return err
	}
	if len(view) == 0 && len(reading) == 0 {
		return errors.New("patch requires at least one of reading or items")
	}
	if len(view) > 0 {
		if err := checkAssistantPageView(view); err != nil {
			return err
		}
	}
	if len(reading) > 0 {
		if len(page.Watch) == 0 {
			return errors.New("page has no watch")
		}
		if err := checkAssistantPageReading(reading); err != nil {
			return err
		}
	}
	update.View, patch.reading = view, reading
	return nil
}

func (patch *pagePatch) finish(ctx context.Context, tx pgx.Tx, page *AssistantPageRow, writer AssistantPageWriter) error {
	if len(patch.reading) > 0 {
		err := insertPageReading(ctx, tx, NewAssistantPageReading{PageID: page.ID, Reading: patch.reading, AlertText: patch.alert, Note: writer.Note, ByKind: writer.Kind, ByMachine: writer.Machine, BySession: writer.Session, ByRunID: writer.RunID, At: page.ContentAt})
		if err != nil {
			return err
		}
	}
	if len(patch.key) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO assistant_page_patch_receipts (page_id,key_hash,request_hash,version,content_at) VALUES ($1,$2,$3,$4,$5)`, page.ID, patch.key, patch.request, page.Version, page.ContentAt)
	return err
}
