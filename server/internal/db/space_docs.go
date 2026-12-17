package db

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"

	"github.com/jackc/pgx/v5"
)

// SpaceDoc is one version of a space document. Revision zero denotes absence.
type SpaceDoc struct {
	Slug, Content, Digest, Epoch, Source, Machine string
	Revision                                      int64
	Provisional                                   bool
}

var ErrSpaceDocChanged = errors.New("space document changed")
var ErrSpaceDocProvisional = errors.New("space document awaiting import")

func spaceEpoch() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

const spaceColumns = `slug,content,digest,epoch,source_origin,imported_from_machine,revision,imported_at IS NULL`

func readDoc(row pgx.Row) (v SpaceDoc, err error) {
	err = row.Scan(&v.Slug, &v.Content, &v.Digest, &v.Epoch, &v.Source, &v.Machine, &v.Revision, &v.Provisional)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return
}

func (d *DB) SpaceDoc(ctx context.Context, slug string) (SpaceDoc, error) {
	return readDoc(d.pool.QueryRow(ctx, `SELECT `+spaceColumns+` FROM assistant_space_docs WHERE slug=$1`, slug))
}

func (d *DB) InitSpaceDoc(ctx context.Context, v SpaceDoc) (SpaceDoc, error) {
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return SpaceDoc{}, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `INSERT INTO assistant_space_docs(slug,content,digest,epoch,source_origin,imported_from_machine,imported_at)
 VALUES($1,$2,$3,$4,$5,$6,CASE WHEN $7 THEN NULL ELSE now() END) ON CONFLICT(slug) DO NOTHING`, v.Slug, v.Content, v.Digest, spaceEpoch(), v.Source, v.Machine, v.Provisional)
	if err != nil {
		return SpaceDoc{}, err
	}
	if tag.RowsAffected() == 1 && v.Machine != "" {
		if err = syncDoc(ctx, tx, v.Slug, v.Machine, v.Digest); err != nil {
			return SpaceDoc{}, err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return SpaceDoc{}, err
	}
	return d.SpaceDoc(ctx, v.Slug)
}

func archiveDoc(ctx context.Context, tx pgx.Tx, v SpaceDoc, actor string) error {
	_, err := tx.Exec(ctx, `INSERT INTO assistant_space_doc_history(slug,revision,content,digest,actor) VALUES($1,$2,$3,$4,$5)`, v.Slug, v.Revision, v.Content, v.Digest, actor)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `DELETE FROM assistant_space_doc_history WHERE slug=$1 AND id IN
 (SELECT id FROM assistant_space_doc_history WHERE slug=$1 ORDER BY revision DESC,id DESC OFFSET 20)`, v.Slug)
	return err
}

// ChangeSpaceDoc checks the observed version under the same lock as history and the sync watermark.
// A late copy after adoption is archived without replacing the document.
func (d *DB) ChangeSpaceDoc(ctx context.Context, base, next SpaceDoc, actor, machine string) (SpaceDoc, error) {
	return d.changeSpaceDoc(ctx, base, next, actor, machine, nil)
}

// MergeSpaceDoc records the original node copy together with the merged watermark.
// A restart before delivery must not mistake the original state for a rollback edit.
func (d *DB) MergeSpaceDoc(ctx context.Context, base, next, original SpaceDoc) (SpaceDoc, error) {
	return d.changeSpaceDoc(ctx, base, next, "reconcile", next.Machine, &original)
}

func (d *DB) changeSpaceDoc(ctx context.Context, base, next SpaceDoc, actor, machine string, original *SpaceDoc) (SpaceDoc, error) {
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return SpaceDoc{}, err
	}
	defer tx.Rollback(ctx)
	v, err := readDoc(tx.QueryRow(ctx, `SELECT `+spaceColumns+` FROM assistant_space_docs WHERE slug=$1 FOR UPDATE`, base.Slug))
	if err != nil {
		return v, err
	}
	if actor == "human" && v.Provisional {
		return v, ErrSpaceDocProvisional
	}
	if v.Revision == 0 || base.Digest != v.Digest || base.Revision > 0 && base.Revision != v.Revision || base.Epoch != v.Epoch || base.Provisional != v.Provisional {
		return v, ErrSpaceDocChanged
	}
	switch actor {
	case "snapshot":
		next.Slug, next.Revision = v.Slug, v.Revision
		err = archiveDoc(ctx, tx, next, "reconcile")
	case "adopt":
		if !v.Provisional {
			return v, nil
		}
		_, err = tx.Exec(ctx, `UPDATE assistant_space_docs SET imported_at=now(),updated_at=now() WHERE slug=$1`, v.Slug)
		v.Provisional = false
	case "state", "human", "reconcile":
		if next.Content == v.Content && next.Provisional == v.Provisional {
			return v, nil
		}
		if original != nil && original.Digest != next.Digest {
			original.Revision, original.Slug = v.Revision, v.Slug
			if err = archiveDoc(ctx, tx, *original, actor); err != nil {
				return v, err
			}
		}
		if err = archiveDoc(ctx, tx, v, actor); err != nil {
			return v, err
		}
		v, err = readDoc(tx.QueryRow(ctx, `UPDATE assistant_space_docs SET content=$2,digest=$3,revision=revision+1,source_origin=$4,
 imported_from_machine=$5,imported_at=CASE WHEN $6 THEN NULL ELSE coalesce(imported_at,now()) END,updated_at=now()
 WHERE slug=$1 RETURNING `+spaceColumns, v.Slug, next.Content, next.Digest, next.Source, next.Machine, next.Provisional))
	default:
		return v, errors.New("unknown document change")
	}
	if err != nil {
		return v, err
	}
	if machine != "" {
		if err = syncDoc(ctx, tx, v.Slug, machine, v.Digest); err != nil {
			return v, err
		}
	}
	return v, tx.Commit(ctx)
}

func syncDoc(ctx context.Context, tx pgx.Tx, slug, machine, digest string) error {
	_, err := tx.Exec(ctx, `INSERT INTO assistant_space_node_sync(slug,machine_id,digest) VALUES($1,$2,$3)
 ON CONFLICT(slug,machine_id) DO UPDATE SET digest=excluded.digest,synced_at=now()`, slug, machine, digest)
	return err
}

func (d *DB) MarkSpaceSynced(ctx context.Context, v SpaceDoc, machine string) error {
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var ok bool
	err = tx.QueryRow(ctx, `SELECT digest=$2 AND revision=$3 AND epoch=$4 FROM assistant_space_docs WHERE slug=$1 FOR UPDATE`, v.Slug, v.Digest, v.Revision, v.Epoch).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return ErrSpaceDocChanged
	}
	if err = syncDoc(ctx, tx, v.Slug, machine, v.Digest); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (d *DB) SpaceNodeSync(ctx context.Context, slug, machine string) (string, error) {
	var digest string
	err := d.pool.QueryRow(ctx, `SELECT digest FROM assistant_space_node_sync WHERE slug=$1 AND machine_id=$2`, slug, machine).Scan(&digest)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return digest, err
}

func (d *DB) SpaceDocHistory(ctx context.Context, slug string) ([]SpaceDoc, error) {
	rows, err := d.pool.Query(ctx, `SELECT content,digest,revision FROM assistant_space_doc_history WHERE slug=$1 ORDER BY revision DESC,id DESC`, slug)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (v SpaceDoc, err error) {
		err = row.Scan(&v.Content, &v.Digest, &v.Revision)
		return
	})
}

func (d *DB) ProvisionalSpaces(ctx context.Context) ([]string, error) {
	rows, err := d.pool.Query(ctx, `SELECT slug FROM assistant_space_docs WHERE imported_at IS NULL ORDER BY slug`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (d *DB) RotateSpaceEpoch(ctx context.Context, slug, epoch string) error {
	tag, err := d.pool.Exec(ctx, `UPDATE assistant_space_docs SET epoch=$3 WHERE slug=$1 AND epoch=$2`, slug, epoch, spaceEpoch())
	if err == nil && tag.RowsAffected() == 0 {
		return ErrSpaceDocChanged
	}
	return err
}
