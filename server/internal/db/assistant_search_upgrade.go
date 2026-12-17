package db

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// A NOT VALID check leaves historical roles readable but rejects even a
// checksum-only UPDATE of those rows. The frozen migration precedes every
// possible forward repair. Try it unchanged inside a savepoint. Only the
// specific role failure needs a compatible backfill in the same outer
// transaction as the migration ledger entry (#33772).
func upgradeSearchFingerprints(ctx context.Context, tx pgx.Tx, script string) error {
	err := pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
		_, err := sp.Exec(ctx, script)
		return err
	})
	if err == nil {
		return nil
	}
	var violation *pgconn.PgError
	if !errors.As(err, &violation) || violation.Code != "23514" || violation.TableName != "assistant_search_items" ||
		violation.ConstraintName != "assistant_search_items_role_check" {
		return err
	}
	// The original file has a schema section followed by one final DO
	// block. Reuse that exact schema, including the staging tables.
	schema, block, ok := strings.Cut(script, "\nDO $$")
	body, tail, end := strings.Cut(block, "$$;")
	if !ok || !end || strings.TrimSpace(tail) != "" || !strings.HasSuffix(strings.TrimSpace(body), "END") {
		return err
	}
	if _, err := tx.Exec(ctx, schema); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, compatibleSearchBackfill)
	return err
}

// Only the two roles accepted by the index participate in its hash chain.
// Leave all other rows and the write constraint intact. The order and digest
// format agree with SearchRowChecksum and SearchPrefixHash.
const compatibleSearchBackfill = `
DO $$
DECLARE
    row_data record;
    prev_machine text;
    prev_session text;
    prev_hash text;
BEGIN
    FOR row_data IN
        SELECT machine_id, session_id, seq, item_id,
               encode(sha256(convert_to(concat_ws(chr(31), seq, item_id, role, body, folded), 'UTF8')), 'hex') AS fingerprint
          FROM assistant_search_items
         WHERE role IN ('user', 'assistant')
         ORDER BY machine_id, session_id, seq, item_id
    LOOP
        IF prev_machine IS DISTINCT FROM row_data.machine_id OR prev_session IS DISTINCT FROM row_data.session_id THEN
            prev_hash := '';
            prev_machine := row_data.machine_id;
            prev_session := row_data.session_id;
        END IF;
        prev_hash := encode(sha256(convert_to(prev_hash || chr(31) || row_data.fingerprint, 'UTF8')), 'hex');
        UPDATE assistant_search_items
           SET checksum = row_data.fingerprint, prefix_hash = prev_hash
         WHERE machine_id = row_data.machine_id AND session_id = row_data.session_id
           AND seq = row_data.seq AND item_id = row_data.item_id;
    END LOOP;
    UPDATE assistant_search_cursors c
       SET prefix_hash = COALESCE((
           SELECT i.prefix_hash FROM assistant_search_items i
            WHERE i.machine_id = c.machine_id AND i.session_id = c.session_id AND i.seq <= c.after_seq AND i.role IN ('user', 'assistant')
            ORDER BY i.seq DESC, i.item_id DESC LIMIT 1
       ), '');
END
$$;`
