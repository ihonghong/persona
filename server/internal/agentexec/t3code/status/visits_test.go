package t3codestatus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// stateTables are the tables of T3 Code 0.1.11's state database a thread's read state is read from.
const stateTables = `CREATE TABLE orchestration_v2_projection_threads (
  thread_id TEXT PRIMARY KEY, project_id TEXT NOT NULL, title TEXT NOT NULL, default_provider TEXT NOT NULL,
  runtime_mode TEXT NOT NULL, interaction_mode TEXT NOT NULL, active_provider_thread_id TEXT, created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL, archived_at TEXT, deleted_at TEXT, payload_json TEXT NOT NULL, provider_instance_id TEXT);
CREATE TABLE orchestration_v2_projection_runs (
  run_id TEXT PRIMARY KEY, thread_id TEXT NOT NULL, ordinal INTEGER NOT NULL, provider TEXT NOT NULL,
  provider_thread_id TEXT, status TEXT NOT NULL, requested_at TEXT NOT NULL, completed_at TEXT,
  payload_json TEXT NOT NULL, provider_instance_id TEXT);`

// stateDB is a T3 Code state database with no thread, for a test: its path, and the tests skipped where there is no
// sqlite3 with -json (SQLite 3.33 or newer; macOS has one).
type stateDB struct {
	t      *testing.T
	sqlite string
	path   string
}

func newStateDB(t *testing.T) *stateDB {
	t.Helper()
	sqlite, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("no sqlite3 here (macOS has one): run these on a Mac")
	}
	if out, err := exec.Command(sqlite, "-json", ":memory:", "SELECT 1 AS n").CombinedOutput(); err != nil || !strings.Contains(string(out), `"n"`) {
		t.Skipf("sqlite3 at %s has no -json: %s", sqlite, strings.TrimSpace(string(out)))
	}
	db := &stateDB{t: t, sqlite: sqlite, path: filepath.Join(t.TempDir(), "statev2.sqlite")}
	db.write(stateTables)
	return db
}

func (db *stateDB) write(sql string) {
	db.t.Helper()
	if out, err := exec.Command(db.sqlite, "-cmd", ".timeout 5000", db.path, sql).CombinedOutput(); err != nil {
		db.t.Fatalf("sqlite3: %v: %s", err, out)
	}
}

// rows answers a query as the node does: read-only, the query on sqlite3's input, its JSON rows.
func (db *stateDB) rows(ctx context.Context, query string) (json.RawMessage, error) {
	cmd := exec.CommandContext(ctx, db.sqlite, "-readonly", "-bail", "-json", db.path)
	cmd.Stdin = strings.NewReader(query)
	out, err := cmd.Output()
	return bytes.TrimSpace(out), err
}

// text is s as an SQL string.
func text(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// threadAs adds thread id with the record payload (T3 Code's is the thread as JSON).
func (db *stateDB) threadAs(id, payload string) {
	db.t.Helper()
	db.write(fmt.Sprintf(`INSERT INTO orchestration_v2_projection_threads
  (thread_id, project_id, title, default_provider, runtime_mode, interaction_mode, created_at, updated_at, payload_json)
  VALUES (%s, 'proj-1', 'A thread', 'claudeAgent', 'full-access', 'default', '2026-12-04T08:00:00.000Z',
  '2026-12-04T08:00:00.000Z', %s);`, text(id), text(payload)))
}

// thread adds thread id, last visited at visited ("" when never: T3 Code writes null).
func (db *stateDB) thread(id, visited string) {
	db.t.Helper()
	var at any
	if visited != "" {
		at = visited
	}
	payload, _ := json.Marshal(map[string]any{"id": id, "title": "A thread", "lastVisitedAt": at})
	db.threadAs(id, string(payload))
}

// visit moves thread id's read watermark to at, as a T3 Code client that has the thread in view does.
func (db *stateDB) visit(id, at string) {
	db.t.Helper()
	db.write(fmt.Sprintf(`UPDATE orchestration_v2_projection_threads SET payload_json =
  json_set(payload_json, '$.lastVisitedAt', %s) WHERE thread_id = %s;`, text(at), text(id)))
}

// run adds run ordinal of thread id, ended at ended ("" while it runs), and returns the run's id.
func (db *stateDB) run(id string, ordinal int, ended string) string {
	db.t.Helper()
	run := fmt.Sprintf("run:thread:%s:ordinal:%d", id, ordinal)
	status, completed := "completed", text(ended)
	if ended == "" {
		status, completed = "running", "NULL"
	}
	db.write(fmt.Sprintf(`INSERT INTO orchestration_v2_projection_runs
  (run_id, thread_id, ordinal, provider, status, requested_at, completed_at, payload_json)
  VALUES (%s, %s, %d, 'claudeAgent', '%s', '2026-12-04T08:00:00.000Z', %s, '{}');`,
		text(run), text(id), ordinal, status, completed))
	return run
}

// end ends run at ended.
func (db *stateDB) end(run, ended string) {
	db.t.Helper()
	db.write(`UPDATE orchestration_v2_projection_runs SET status = 'completed', completed_at = ` + text(ended) +
		` WHERE run_id = ` + text(run) + `;`)
}

// Which runs were read in T3 Code, from its state database: a run whose thread was visited at or after it ended.
func TestRunsReadFromTheStateDatabase(t *testing.T) {
	db := newStateDB(t)
	const ended = "2026-12-04T10:00:00.000Z"
	thread := func(id, visited string) string {
		t.Helper()
		db.thread(id, visited)
		return db.run(id, 1, ended)
	}
	read := thread("thr-read", "2026-12-04T10:05:00.000Z")
	inView := thread("thr-in-view", ended) // in view as the run ended: T3 Code moves the watermark to that very time
	zone := thread("thr-zone", "2026-12-04T18:00:00+08:00")
	unread := thread("thr-unread", "2026-12-04T09:59:59.999Z")
	never := thread("thr-never", "")
	quoted := thread("thr-it's", "2026-12-04T10:05:00.000Z")

	// Read, then compacted while idle: the compaction is a run that ended after the watermark, and not the run T3 Code
	// lists as the thread's latest.
	compacted := thread("thr-compacted", "2026-12-04T10:05:00.000Z")
	compaction := db.run("thr-compacted", 2, "2026-12-04T11:00:00.000Z")

	// Visited while its run still ran.
	db.thread("thr-running", "2026-12-04T10:05:00.000Z")
	running := db.run("thr-running", 1, "")

	// Records that say nothing: their runs stay not read, and they are not the read's failure.
	db.threadAs("thr-no-field", `{"id":"thr-no-field"}`)
	noField := db.run("thr-no-field", 1, ended)
	db.threadAs("thr-not-json", `not json`)
	notJSON := db.run("thr-not-json", 1, ended)
	db.threadAs("thr-number", `{"lastVisitedAt":1796385900000}`)
	number := db.run("thr-number", 1, ended)
	badVisit := thread("thr-bad-visit", "later that day")
	db.thread("thr-bad-end", "2026-12-04T10:05:00.000Z")
	badEnd := db.run("thr-bad-end", 1, "soon")
	deleted := thread("thr-deleted", "2026-12-04T10:05:00.000Z")
	db.write(`UPDATE orchestration_v2_projection_threads SET deleted_at = '2026-12-04T12:00:00.000Z' WHERE thread_id = 'thr-deleted';`)

	ctx := context.Background()
	readOf := func(runs ...string) map[string]bool {
		t.Helper()
		got, err := visitsRead(ctx, visitsQueryOf(runs), db.rows)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	got := readOf(read, inView, zone, unread, never, quoted, compacted, compaction, running, noField, notJSON, number,
		badVisit, badEnd, deleted, "run:thread:thr-unknown:ordinal:1", "")
	want := []string{read, inView, zone, quoted, compacted}
	if len(got) != len(want) {
		t.Fatalf("read = %v, want %v", got, want)
	}
	for _, run := range want {
		if !got[run] {
			t.Fatalf("read = %v, want %v", got, want)
		}
	}
	// Only the runs asked about.
	if got := readOf(unread, never); len(got) != 0 {
		t.Fatalf("two unread runs: %v", got)
	}
	// As many runs as the bridge lists threads, ids as long as a delegated thread's: one read.
	many := []string{read}
	for i := range 300 {
		many = append(many, fmt.Sprintf("run:thread:thread%%3Adelegated-task%%3Acommand%%253Amcp%%253A%s%04d:ordinal:1", strings.Repeat("0a1b2c3d-", 20), i))
	}
	if got := readOf(many...); len(got) != 1 || !got[read] {
		t.Fatalf("%d runs: %v", len(many), got)
	}
}

func TestVisitsQueryAsksAboutRunIDsOnly(t *testing.T) {
	if q := visitsQueryOf(nil); q != "" {
		t.Fatalf("no run: %q", q)
	}
	if q := visitsQueryOf([]string{"", "run\n.shell true", "run\x00"}); q != "" {
		t.Fatalf("no run id T3 Code gives: %q", q)
	}
	q := visitsQueryOf([]string{"run:1", "", "run:it's", "run\n.shell true", "run:100%"})
	if !strings.Contains(q, `r.run_id IN ('run:1','run:it''s','run:100%') AND`) || strings.ContainsAny(q, "\n\x00") {
		t.Fatalf("query = %q", q)
	}
}

// When the read state is read again, and what a read that fails leaves.
func TestVisitsAreReadAgainWhenARunChangesOrAfterAWhile(t *testing.T) {
	db := newStateDB(t)
	db.thread("thr-1", "2026-12-04T10:05:00.000Z")
	r1 := db.run("thr-1", 1, "2026-12-04T10:00:00.000Z")
	db.thread("thr-2", "")
	r2 := db.run("thr-2", 1, "2026-12-04T10:00:00.000Z")

	var logs []string
	logf := func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	rows, reads := db.rows, 0
	counted := func(ctx context.Context, query string) (json.RawMessage, error) {
		reads++
		return rows(ctx, query)
	}
	var v Visits
	runs, statuses := []string{r1, r2, ""}, []string{"completed", "completed", "idle"} // the third has no run yet
	ctx := context.Background()
	want := func(step string, wantReads int, w ...bool) {
		t.Helper()
		v.Refresh(ctx, runs, statuses, counted, logf)
		for i, run := range runs {
			if got := v.Read(run); got != w[i] {
				t.Fatalf("%s: %q read = %v, want %v (logs %q)", step, run, got, w[i], logs)
			}
		}
		if reads != wantReads {
			t.Fatalf("%s: %d reads of the database, want %d", step, reads, wantReads)
		}
	}
	aWhile := func() { v.at = v.at.Add(-every) }
	want("first read", 1, true, false, false)

	// thr-2 is read in T3 Code, which changes nothing the list says: not read again at once…
	db.visit("thr-2", "2026-12-04T10:06:00.000Z")
	want("the same list", 1, true, false, false)
	// …and read again after a while.
	aWhile()
	want("a while later", 2, true, true, false)

	// A new run of thr-1: read again at once, and not read whether the run goes on or ended, until it is visited after.
	runs[0], statuses[0] = db.run("thr-1", 2, ""), "running"
	want("a new run", 3, false, true, false)
	db.end(runs[0], "2026-12-04T11:00:00.000Z")
	statuses[0] = "completed"
	want("the new run ended", 4, false, true, false)
	db.visit("thr-1", "2026-12-04T11:00:00.000Z")
	aWhile()
	want("in view as it ended", 5, true, true, false)

	// A list that names no run for a moment reads nothing and forgets nothing.
	v.Refresh(ctx, []string{""}, []string{"idle"}, counted, logf)
	want("the list is back", 5, true, true, false)

	// The database cannot be read: what was read stands for the runs it named, a newer run is not read, and it is said
	// once.
	rows = func(context.Context, string) (json.RawMessage, error) {
		return nil, errors.New("unable to open database file")
	}
	runs[1] = "run:thread:thr-2:ordinal:2"
	want("no database", 6, true, false, false)
	statuses[1] = "running"
	want("no database, again", 7, true, false, false)
	if len(logs) != 1 || !strings.Contains(logs[0], "read in T3 Code: unable to open database file") {
		t.Fatalf("logs = %q, want the failure once", logs)
	}
	// Read again once it can be, and a failure after that is said again.
	rows = db.rows
	db.run("thr-2", 2, "2026-12-04T12:00:00.000Z")
	db.visit("thr-2", "2026-12-04T12:30:00.000Z")
	statuses[1] = "completed"
	want("the database is back", 8, true, true, false)
	if v.failed != "" {
		t.Fatalf("failure kept after a read that worked: %q", v.failed)
	}

	// Another schema is a failure too: nothing read, said once.
	other := newStateDB(t)
	other.write(`DROP TABLE orchestration_v2_projection_runs;`)
	logs, v, rows = nil, Visits{}, other.rows
	want("another schema", 9, false, false, false)
	aWhile()
	want("another schema, again", 10, false, false, false)
	if len(logs) != 1 || !strings.Contains(logs[0], "no such table: orchestration_v2_projection_runs") {
		t.Fatalf("logs = %q, want the failure once, with what sqlite3 said", logs)
	}

	// Rows that are not JSON are a failure, not a panic; no rows at all are no run read.
	logs, v = nil, Visits{}
	rows = func(context.Context, string) (json.RawMessage, error) { return json.RawMessage("Error: locked"), nil }
	want("not JSON", 11, false, false, false)
	if len(logs) != 1 {
		t.Fatalf("logs = %q, want the failure once", logs)
	}
	rows = func(context.Context, string) (json.RawMessage, error) { return nil, nil }
	aWhile()
	want("no rows", 12, false, false, false)
	if v.failed != "" || time.Since(v.at) > time.Minute {
		t.Fatalf("after a read with no rows: failed %q, at %v", v.failed, v.at)
	}
}
