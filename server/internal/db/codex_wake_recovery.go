package db

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// CodexWakeRecovery is the persisted form of one bounded resume episode.
type CodexWakeRecovery = assistantwire.CodexWakeRecovery

const codexWakeRecoveryColumns = `machine_id, session_id, generation, attempts, done, last_error, alerted, next_attempt_at, updated_at`

// GetCodexWakeRecovery returns the session's current episode, if any.
func (d *DB) GetCodexWakeRecovery(ctx context.Context, machineID, sessionID string) (CodexWakeRecovery, bool, error) {
	var row CodexWakeRecovery
	err := d.pool.QueryRow(ctx, `SELECT `+codexWakeRecoveryColumns+` FROM codex_wake_recovery
		WHERE machine_id=$1 AND session_id=$2`, machineID, sessionID).Scan(
		&row.MachineID, &row.SessionID, &row.Generation, &row.Attempts, &row.Done,
		&row.LastError, &row.Alerted, &row.NextAttemptAt, &row.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return CodexWakeRecovery{}, false, nil
	}
	return row, err == nil, err
}

// PutCodexWakeRecovery persists the latest attempt or terminal result for the current episode.
func (d *DB) PutCodexWakeRecovery(ctx context.Context, row CodexWakeRecovery) error {
	if row.UpdatedAt.IsZero() {
		row.UpdatedAt = time.Now().UTC()
	}
	if row.NextAttemptAt.IsZero() {
		row.NextAttemptAt = row.UpdatedAt
	}
	_, err := d.pool.Exec(ctx, `INSERT INTO codex_wake_recovery
	 (machine_id,session_id,generation,attempts,done,last_error,alerted,next_attempt_at,updated_at)
	 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
	 ON CONFLICT (machine_id,session_id) DO UPDATE SET
	  generation=EXCLUDED.generation, attempts=EXCLUDED.attempts, done=EXCLUDED.done,
	  last_error=EXCLUDED.last_error, alerted=EXCLUDED.alerted,
	  next_attempt_at=EXCLUDED.next_attempt_at, updated_at=EXCLUDED.updated_at`,
		row.MachineID, row.SessionID, row.Generation, row.Attempts, row.Done,
		row.LastError, row.Alerted, row.NextAttemptAt, row.UpdatedAt)
	return err
}

// DueCodexWakeRecoveries returns unfinished episodes whose next persisted attempt is due.
func (d *DB) DueCodexWakeRecoveries(ctx context.Context, now time.Time, limit int) ([]CodexWakeRecovery, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := d.pool.Query(ctx, `SELECT `+codexWakeRecoveryColumns+` FROM codex_wake_recovery
		WHERE NOT done AND attempts > 0 AND next_attempt_at <= $1
		ORDER BY next_attempt_at, machine_id, session_id LIMIT $2`, now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CodexWakeRecovery
	for rows.Next() {
		var row CodexWakeRecovery
		if err := rows.Scan(&row.MachineID, &row.SessionID, &row.Generation, &row.Attempts, &row.Done,
			&row.LastError, &row.Alerted, &row.NextAttemptAt, &row.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// GetCodexWakeFence returns the session's stored wake fence: the bare wait generation a confirmed resume consumed
// and when it lapses. An empty generation is no fence.
func (d *DB) GetCodexWakeFence(ctx context.Context, machineID, sessionID string) (string, time.Time, error) {
	var generation string
	var expires time.Time
	err := d.pool.QueryRow(ctx, `SELECT fence_generation, fence_expires_at FROM codex_wake_recovery
		WHERE machine_id=$1 AND session_id=$2`, machineID, sessionID).Scan(&generation, &expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", time.Time{}, nil
	}
	return generation, expires, err
}

// SetCodexWakeFence stores the session's wake fence, or clears it when generation is empty. The fence has its own
// columns, so the recovery episode's writes (PutCodexWakeRecovery, an older manager's included) leave it alone. A
// fence armed with no episode row yet starts a finished one for its wake, which no recovery scan picks up.
func (d *DB) SetCodexWakeFence(ctx context.Context, machineID, sessionID, generation string, expires time.Time) error {
	if generation == "" {
		_, err := d.pool.Exec(ctx, `UPDATE codex_wake_recovery SET fence_generation='', fence_expires_at='epoch'
			WHERE machine_id=$1 AND session_id=$2 AND fence_generation<>''`, machineID, sessionID)
		return err
	}
	_, err := d.pool.Exec(ctx, `INSERT INTO codex_wake_recovery
		 (machine_id,session_id,generation,done,alerted,fence_generation,fence_expires_at)
		 VALUES ($1,$2,'wake:'||$3::text,true,true,$3::text,$4)
		 ON CONFLICT (machine_id,session_id) DO UPDATE SET
		  fence_generation=EXCLUDED.fence_generation, fence_expires_at=EXCLUDED.fence_expires_at`,
		machineID, sessionID, generation, expires)
	return err
}
