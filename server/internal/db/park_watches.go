package db

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ParkWatchRow is a durable observation job bound to one parking round.
type ParkWatchRow struct {
	TodoID      string
	ParkAt      time.Time
	Machine     string
	Command     string
	Condition   json.RawMessage
	Observation json.RawMessage
	Until       time.Time
	NextAt      time.Time
	LeaseUntil  time.Time
	Stopped     bool
	WakeKey     string
}

// ParkWatchCondition is the requested observation; defaults are fixed on admission.
type ParkWatchCondition struct {
	Machine    string   `json:"machine"`
	Command    string   `json:"command"`
	Interval   int      `json:"interval_s,omitempty"`
	Timeout    int      `json:"timeout_s,omitempty"`
	Trigger    string   `json:"trigger"`
	ExitCode   int      `json:"exit_code,omitempty"`
	Match      string   `json:"match,omitempty"`
	MatchAny   []string `json:"match_any,omitempty"`
	MatchRegex string   `json:"match_regex,omitempty"`
	Risk       string   `json:"risk,omitempty"`
	// MaxWaitS is the outer stall bound for this watch, independent of the park Until.
	// 0 means the assistant setting default applies; -1 disables the max-wait guard for this watch.
	MaxWaitS int `json:"max_wait_s,omitempty"`
	// StallAfterS is how long one unchanged reading may repeat before an unchanged-reading stall wakes the supervisor.
	// 0 means the assistant setting default applies; -1 disables the no-change guard for this watch.
	StallAfterS int `json:"stall_after_s,omitempty"`
}

type ParkWatchObservation struct {
	Baseline        string                              `json:"baseline,omitempty"`
	CheckedAt       time.Time                           `json:"checked_at,omitzero"`
	Result          proto.RoutineCheckResult            `json:"result"`
	Failure         *assistantwire.TodoWaitWatchFailure `json:"failure,omitempty"`
	Failures        int                                 `json:"failures,omitempty"`
	FailureTold     bool                                `json:"failure_told,omitempty"`
	FailureTerminal bool                                `json:"failure_terminal,omitempty"`
	Hit             bool                                `json:"hit,omitempty"`
	// HitAt is when the latest observation first/last matched the trigger. Unlike CheckedAt it is stamped only on a
	// hit, so a later non-matching poll of the same row does not move the hit window. Rows written before it existed
	// fall back to CheckedAt when authorizing a wake.
	HitAt time.Time `json:"hit_at,omitzero"`
	// LastChangeAt is the latest successful observation whose OutputHash differed from the previous one.
	// The first successful observation stamps it; a repeated hash leaves it unchanged.
	LastChangeAt time.Time `json:"last_change_at,omitzero"`
}

// Older observations stored a string error. Only storage reads accept that shape;
// new writes and public projections always use the typed failure.
func (o *ParkWatchObservation) UnmarshalJSON(data []byte) error {
	type stored ParkWatchObservation
	var next stored
	legacy := struct {
		*stored
		LegacyError string `json:"error"`
	}{stored: &next}
	if err := json.Unmarshal(data, &legacy); err != nil {
		return err
	}
	if next.Failure == nil && legacy.LegacyError != "" {
		next.Failure = &assistantwire.TodoWaitWatchFailure{Code: assistantwire.TodoWaitWatchFailureCodeExecutionFailed, Message: legacy.LegacyError}
	}
	*o = ParkWatchObservation(next)
	return nil
}

func (o ParkWatchObservation) FailureMessage() string {
	if o.Failure == nil {
		return ""
	}
	return o.Failure.Message
}

// PutParkWatch never resets the results of an existing parking round.
func (d *DB) PutParkWatch(ctx context.Context, r ParkWatchRow) error {
	_, err := d.pool.Exec(ctx, `INSERT INTO park_watches
 (todo_id, park_at, machine, command, condition, until_at, next_at)
 VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT (todo_id,park_at) DO NOTHING`,
		r.TodoID, r.ParkAt, r.Machine, r.Command, r.Condition, r.Until, r.NextAt)
	return err
}

// ClaimParkWatches leases due work atomically, including jobs abandoned by a restart.
func (d *DB) ClaimParkWatches(ctx context.Context, now time.Time) ([]ParkWatchRow, error) {
	rows, err := d.pool.Query(ctx, `WITH due AS (
 SELECT todo_id,park_at FROM park_watches WHERE NOT stopped AND until_at > $1
 AND next_at <= $1 AND lease_until <= $1 ORDER BY next_at LIMIT 8 FOR UPDATE SKIP LOCKED
 ) UPDATE park_watches w SET lease_until = $1 + interval '3 minutes'
 FROM due WHERE w.todo_id=due.todo_id AND w.park_at=due.park_at
 RETURNING w.todo_id,w.park_at,w.machine,w.command,w.condition,w.observation,w.until_at,w.next_at,w.lease_until,w.stopped,w.wake_key`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ParkWatchRow
	for rows.Next() {
		var r ParkWatchRow
		if err := rows.Scan(&r.TodoID, &r.ParkAt, &r.Machine, &r.Command, &r.Condition, &r.Observation, &r.Until, &r.NextAt, &r.LeaseUntil, &r.Stopped, &r.WakeKey); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// FinishParkWatch rejects results from a retired lease or stopped job.
func (d *DB) FinishParkWatch(ctx context.Context, r ParkWatchRow) (bool, error) {
	tag, err := d.pool.Exec(ctx, `UPDATE park_watches SET observation=$4,next_at=$5,lease_until='epoch',wake_key=$6,stopped=$7
 WHERE todo_id=$1 AND park_at=$2 AND lease_until=$3 AND NOT stopped`, r.TodoID, r.ParkAt, r.LeaseUntil, r.Observation, r.NextAt, r.WakeKey, r.Stopped)
	return tag.RowsAffected() == 1, err
}

// RecentParkWatchHit reports whether session on machine is the origin conversation or a linked agent session of an
// open to-do whose parked command/condition watch raised a hit wake within maxAge of now. It is the server-authoritative
// evidence the decision-rights gate uses to recognize an owner-subscribed threshold/condition alert after the watch
// wake opened its review turn: the model cannot self-assert the subscription. A machine argument empty matches any
// machine.
//
// The authority is the hit episode, not the latest poll: a later reading can fall back below the threshold and flip
// observation.hit to false while the wake turn's notify_user is still in flight (the alert itself often reports the
// recovery). New rows stamp hit_at on every hit and retain it across later non-hit polls; rows written before hit_at
// existed only qualify while their last observation is itself a hit, timed at checked_at.
func (d *DB) RecentParkWatchHit(ctx context.Context, machine, session string, now time.Time, maxAge time.Duration) (bool, error) {
	if session == "" {
		return false, nil
	}
	episodeAt := `CASE
		WHEN jsonb_exists(pw.observation, 'hit_at') AND NULLIF(pw.observation->>'hit_at', '') IS NOT NULL
			THEN (pw.observation->>'hit_at')::timestamptz
		WHEN pw.observation->>'hit' = 'true'
			THEN (pw.observation->>'checked_at')::timestamptz
	END`
	var ok bool
	err := d.pool.QueryRow(ctx, `SELECT EXISTS(
		SELECT 1
		FROM park_watches pw
		JOIN todos t ON t.id = pw.todo_id
		WHERE t.done_at IS NULL
		  AND COALESCE(pw.wake_key, '') <> ''
		  AND `+episodeAt+` IS NOT NULL
		  AND `+episodeAt+` >= $1::timestamptz
		  AND `+episodeAt+` <= $2::timestamptz
		  AND ($3::text = '' OR pw.machine = $3)
		  AND (t.origin = $4::text
		       OR EXISTS (SELECT 1 FROM todo_agents ta
		                  WHERE ta.todo_id = t.id AND ta.session_id = $4))
	)`, now.Add(-maxAge), now, machine, session).Scan(&ok)
	if err != nil {
		return false, err
	}
	return ok, nil
}

// ParkWatchApproved binds an owner's approval to the exact bytes and machine.
func (d *DB) ParkWatchApproved(ctx context.Context, machine, command string) (bool, error) {
	var yes bool
	err := d.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM park_watch_approvals WHERE machine=$1 AND command=$2)`, machine, command).Scan(&yes)
	return yes, err
}

// ApproveParkWatch records only an affirmative owner decision.
func (d *DB) ApproveParkWatch(ctx context.Context, machine, command, interaction string, at time.Time) error {
	_, err := d.pool.Exec(ctx, `INSERT INTO park_watch_approvals(machine,command,interaction_id,approved_at) VALUES($1,$2,$3,$4)
 ON CONFLICT(machine,command) DO NOTHING`, machine, command, interaction, at)
	return err
}

// ControlParkWatch queues one check without stealing a live lease, or stops the exact round.
func (d *DB) ControlParkWatch(ctx context.Context, id string, parkAt time.Time, stop bool, now time.Time) (bool, error) {
	tag, err := d.pool.Exec(ctx, `UPDATE park_watches SET stopped=$3,next_at=$4
 WHERE todo_id=$1 AND park_at=$2 AND NOT stopped AND until_at>$4`, id, parkAt, stop, now)
	return tag.RowsAffected() == 1, err
}
