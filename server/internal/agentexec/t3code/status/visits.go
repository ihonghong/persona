package t3codestatus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// every is how often Visits reads the threads' read watermarks while their runs and statuses stay the same: with the
// bridge's poll, the longest a thread read in T3 Code stays Unread in Persona.
const every = 10 * time.Second

// visitsQuery is, of the runs %s (SQL strings) that ended, each one's end and its thread's read watermark, for
// threads that were visited. A thread whose record is not JSON is left out, not the read's failure.
const visitsQuery = `SELECT r.run_id AS runId, r.completed_at AS endedAt, ` +
	`json_extract(t.payload_json, '$.lastVisitedAt') AS visitedAt ` +
	`FROM orchestration_v2_projection_runs r JOIN orchestration_v2_projection_threads t ON t.thread_id = r.thread_id ` +
	`WHERE r.run_id IN (%s) AND r.completed_at IS NOT NULL AND t.deleted_at IS NULL AND ` +
	`CASE WHEN json_valid(t.payload_json) THEN json_type(t.payload_json, '$.lastVisitedAt') = 'text' ELSE 0 END;`

// Visits is which of the listed threads' latest runs were read in T3 Code, as its state database last said. Its zero
// value has read none. One goroutine uses it, the bridge's refresh.
type Visits struct {
	key    string          // the listed runs and their threads' statuses at the last read tried
	at     time.Time       // when that read was tried: the same list is read again only after every
	read   map[string]bool // the runs the last read that worked found read
	failed string          // the last read's failure, said once
}

// Read reports whether run, a thread's latest as listed, ended before or as its thread was last visited in T3 Code.
func (v *Visits) Read(run string) bool {
	return run != "" && v.read[run]
}

// Refresh reads from T3 Code's state database which of runs were read, when the list changed since the last read
// tried or every passed. runs are the listed threads' latest runs ("" for a thread that has none) and statuses their
// threads' statuses, in the same order. rows answers a read-only query of the database as sqlite3's JSON rows; the
// query is one line and goes to sqlite3 on its input, a list of run ids being long for an argument. A read that fails
// is said to logf once, keeps what the last one found, and is tried again on the next change or after every.
func (v *Visits) Refresh(ctx context.Context, runs, statuses []string,
	rows func(ctx context.Context, query string) (json.RawMessage, error), logf func(string, ...any)) {
	var key strings.Builder
	for i, run := range runs {
		if run != "" {
			key.WriteString(run + "\x1f" + statuses[i] + "\n")
		}
	}
	k, now := key.String(), time.Now()
	if k == "" || k == v.key && now.Sub(v.at) < every {
		return
	}
	query := visitsQueryOf(runs)
	if query == "" {
		return
	}
	v.key, v.at = k, now
	read, err := visitsRead(ctx, query, rows)
	if err != nil {
		if msg := said(err); msg != v.failed {
			v.failed = msg
			logf("t3code bridge: reading which threads were read in T3 Code: %s", msg)
		}
		return
	}
	v.read, v.failed = read, ""
}

// said is err as the log has it. sqlite3's exit names only its status, so the first line it wrote is added: which
// table another schema lacks, why the database could not be opened.
func said(err error) string {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if line, _, _ := strings.Cut(strings.TrimSpace(string(exit.Stderr)), "\n"); line != "" {
			return err.Error() + ": " + line
		}
	}
	return err.Error()
}

// visitsQueryOf is visitsQuery for runs, "" when it would ask about none. A run id with a control character is not
// one T3 Code gives and would not stay one line of SQL: it is left out.
func visitsQueryOf(runs []string) string {
	ids := make([]string, 0, len(runs))
	for _, id := range runs {
		if id == "" || strings.ContainsFunc(id, func(r rune) bool { return r < ' ' }) {
			continue
		}
		ids = append(ids, "'"+strings.ReplaceAll(id, "'", "''")+"'")
	}
	if len(ids) == 0 {
		return ""
	}
	return fmt.Sprintf(visitsQuery, strings.Join(ids, ","))
}

// visitsRead is the runs query's rows say were read: their thread visited at or after they ended, both being times.
func visitsRead(ctx context.Context, query string,
	rows func(context.Context, string) (json.RawMessage, error)) (map[string]bool, error) {
	raw, err := rows(ctx, query)
	if err != nil {
		return nil, err
	}
	var found []struct {
		RunID     string `json:"runId"`
		EndedAt   string `json:"endedAt"`
		VisitedAt string `json:"visitedAt"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &found); err != nil {
			return nil, err
		}
	}
	read := map[string]bool{}
	for _, r := range found {
		ended, err := time.Parse(time.RFC3339Nano, r.EndedAt)
		if err != nil {
			continue
		}
		visited, err := time.Parse(time.RFC3339Nano, r.VisitedAt)
		if err != nil {
			continue
		}
		if !visited.Before(ended) {
			read[r.RunID] = true
		}
	}
	return read, nil
}
