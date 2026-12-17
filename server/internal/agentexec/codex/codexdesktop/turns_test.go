package codexdesktop

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseTurnBoundary(t *testing.T) {
	for _, tc := range []struct {
		name string
		line string
		want int
	}{
		{"task_started", `{"type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}`, TurnStarted},
		{"task_complete", `{"type":"event_msg","payload":{"type":"task_complete","turn_id":"t1"}}`, TurnCompleted},
		{"turn_aborted_with_reason", `{"type":"event_msg","payload":{"type":"turn_aborted","turn_id":"t1","reason":"interrupted"}}`, TurnInterrupted},
		{"turn_aborted_bare", `{"type":"event_msg","payload":{"type":"turn_aborted"}}`, TurnInterrupted},
		{"non_boundary_event", `{"type":"event_msg","payload":{"type":"user_message","message":"task_started"}}`, TurnNone},
		{"response_item_mention", `{"type":"response_item","payload":{"type":"message","text":"turn_aborted"}}`, TurnNone},
		{"invalid_json", `{"type":"event_msg","payload":{"type":"turn_aborted"`, TurnNone},
	} {
		if got := ParseTurnBoundary([]byte(tc.line)); got != tc.want {
			t.Errorf("%s: ParseTurnBoundary = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestReadBoundedTurnLine(t *testing.T) {
	input := "short\n" + strings.Repeat("x", 64) + "\nfinal"
	r := bufio.NewReaderSize(strings.NewReader(input), 16)
	var buf []byte

	line, n, skipped, eof, err := ReadBoundedTurnLine(r, 32, &buf)
	if err != nil || skipped || eof || string(line) != "short\n" || n != 6 {
		t.Fatalf("line 1 = (%q, %d, %v, %v, %v)", line, n, skipped, eof, err)
	}
	line, n, skipped, eof, err = ReadBoundedTurnLine(r, 32, &buf)
	if err != nil || !skipped || eof || line != nil || n != 65 {
		t.Fatalf("line 2 = (%q, %d, %v, %v, %v)", line, n, skipped, eof, err)
	}
	line, n, skipped, eof, err = ReadBoundedTurnLine(r, 32, &buf)
	if err != nil || skipped || !eof || string(line) != "final" || n != 5 {
		t.Fatalf("line 3 = (%q, %d, %v, %v, %v)", line, n, skipped, eof, err)
	}
}

func TestScanRolloutTurnLifecycle(t *testing.T) {
	backScan := func(r io.ReaderAt, lo, hi int64, _ int, fn func([]byte) bool) int64 {
		data := make([]byte, hi-lo)
		n, _ := r.ReadAt(data, lo)
		data = data[:n]
		end := bytes.LastIndexByte(data, '\n')
		if end < 0 {
			return lo
		}
		lines := bytes.Split(data[:end], []byte{'\n'})
		for i := len(lines) - 1; i >= 0; i-- {
			if !fn(lines[i]) {
				break
			}
		}
		return lo + int64(end+1)
	}
	p := filepath.Join(t.TempDir(), "rollout.jsonl")
	appendLine := func(s string) {
		t.Helper()
		f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(s); err != nil {
			t.Fatal(err)
		}
		f.Close()
	}

	var (
		have       bool
		cSize      int64
		cMtime     time.Time
		cStatus    string
		cInterrupt bool
		cOff       int64
	)
	scan := func() (string, bool) {
		st, interrupted, off, size, mtime, store := ScanRolloutTurn(
			p, have, cSize, cMtime, cStatus, cInterrupt, cOff,
			"working", "done", "unknown", 1<<20, 64<<20, backScan, nil,
		)
		if store {
			have, cSize, cMtime, cStatus, cInterrupt, cOff = true, size, mtime, st, interrupted, off
		}
		return st, interrupted
	}

	appendLine(`{"type":"event_msg","payload":{"type":"task_started"}}` + "\n")
	if st, intr := scan(); st != "working" || intr {
		t.Fatalf("after start = (%q, %v), want (working, false)", st, intr)
	}
	// Cache hit with no file changes returns the same state without rescanning.
	if st, intr := scan(); st != "working" || intr {
		t.Fatalf("cached start = (%q, %v), want (working, false)", st, intr)
	}
	// Incremental append of turn_aborted marks the thread interrupted.
	appendLine(`{"type":"event_msg","payload":{"type":"turn_aborted","reason":"interrupted"}}` + "\n")
	if st, intr := scan(); st != "done" || !intr {
		t.Fatalf("after abort = (%q, %v), want (done, true)", st, intr)
	}
	// Partial line does not drop interrupted state.
	appendLine(`{"type":"event_msg","payload":{"type":"task_star`)
	if st, intr := scan(); st != "done" || !intr {
		t.Fatalf("partial start = (%q, %v), want (done, true)", st, intr)
	}
	// Finishing the new task_started clears interrupted and returns working.
	appendLine("ted\"}}\n")
	if st, intr := scan(); st != "working" || intr {
		t.Fatalf("after resumed start = (%q, %v), want (working, false)", st, intr)
	}
	// Completing normally keeps interrupted false even after a large payload beyond the tail.
	work := `{"type":"response_item","payload":{"text":"` + strings.Repeat("x", 300<<10) + `"}}` + "\n"
	appendLine(work + `{"type":"event_msg","payload":{"type":"task_complete"}}` + "\n" + work)
	if st, intr := scan(); st != "done" || intr {
		t.Fatalf("after complete = (%q, %v), want (done, false)", st, intr)
	}
	// Truncating/rewriting the rollout resets incremental state and rescans from scratch.
	if err := os.WriteFile(p, []byte(`{"type":"event_msg","payload":{"type":"task_started"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, intr := scan(); st != "working" || intr {
		t.Fatalf("after truncate = (%q, %v), want (working, false)", st, intr)
	}
}

func TestScanRolloutTurnZstOverlongLineAndTotalCap(t *testing.T) {
	const maxLine = 4 << 10
	dir := t.TempDir()
	openPlain := func(f *os.File) (io.Reader, func(), error) { return f, func() {}, nil }
	bigBlob := `{"type":"response_item","payload":{"blob":"` + strings.Repeat("a", maxLine+1024) + `"}}` + "\n"

	doneZst := filepath.Join(dir, "rollout-overlong-done.jsonl.zst")
	bodyDone := `{"type":"event_msg","payload":{"type":"task_started"}}` + "\n" + bigBlob + `{"type":"event_msg","payload":{"type":"task_complete"}}` + "\n"
	if err := os.WriteFile(doneZst, []byte(bodyDone), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, intr, _, _, _, store := ScanRolloutTurn(doneZst, false, 0, time.Time{}, "", false, 0, "working", "done", "unknown", maxLine, 1<<20, nil, openPlain); st != "done" || intr || !store {
		t.Fatalf("overlong line then task_complete = (%q, %v, store=%v)", st, intr, store)
	}

	abortZst := filepath.Join(dir, "rollout-overlong-abort.jsonl.zst")
	bodyAbort := bigBlob + `{"type":"event_msg","payload":{"type":"turn_aborted"}}` + "\n"
	if err := os.WriteFile(abortZst, []byte(bodyAbort), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, intr, _, _, _, store := ScanRolloutTurn(abortZst, false, 0, time.Time{}, "", false, 0, "working", "done", "unknown", maxLine, 1<<20, nil, openPlain); st != "done" || !intr || !store {
		t.Fatalf("overlong line then turn_aborted = (%q, %v, store=%v)", st, intr, store)
	}

	// Decompressed stream exceeding maxZst must return and cache unknown rather than a partial working state.
	var bomb strings.Builder
	bomb.WriteString(`{"type":"event_msg","payload":{"type":"task_started"}}` + "\n")
	filler := `{"type":"response_item","payload":{"text":"` + strings.Repeat("x", 1024) + `"}}` + "\n"
	for bomb.Len() < 32<<10 {
		bomb.WriteString(filler)
	}
	bomb.WriteString(`{"type":"event_msg","payload":{"type":"task_complete"}}` + "\n")
	bombZst := filepath.Join(dir, "rollout-zst-bomb.jsonl.zst")
	if err := os.WriteFile(bombZst, []byte(bomb.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, intr, _, _, _, store := ScanRolloutTurn(bombZst, false, 0, time.Time{}, "", false, 0, "working", "done", "unknown", maxLine, 8<<10, nil, openPlain); st != "unknown" || intr || !store {
		t.Fatalf("zst cap exceeded = (%q, %v, store=%v), want (unknown, false, true)", st, intr, store)
	}
}

func TestHistoryThreadKeyAndPickLatestHistoryDB(t *testing.T) {
	base := "019d0000-0000-7000-8000-000000000001"
	leaf := "019d0000-0000-7000-8000-000000000002"
	for _, tc := range []struct {
		rollout string
		want    string
	}{
		{"", base},
		{"/tmp/rollout-2026-" + base + ".jsonl", base},
		{"/tmp/rollout-2026-" + base + ".jsonl.zst", base},
		{"/tmp/rollout-2026-" + base + "_" + leaf + ".jsonl", leaf},
		{"/tmp/rollout-2026-" + base + "_" + leaf + ".jsonl.zst", leaf},
	} {
		if got := HistoryThreadKey(base, filepath.FromSlash(tc.rollout)); got != tc.want {
			t.Errorf("HistoryThreadKey(%q) = %q, want %q", tc.rollout, got, tc.want)
		}
	}

	home := filepath.FromSlash("/tmp/codex")
	names := []string{"state_5.sqlite", "thread_history_2.sqlite", "thread_history_10.sqlite", "thread_history_bad.sqlite", "thread_history_10.sqlite-wal"}
	if got, want := PickLatestHistoryDB(home, names), filepath.Join(home, "thread_history_10.sqlite"); got != want {
		t.Fatalf("PickLatestHistoryDB = %q, want %q", got, want)
	}
	if got := PickLatestHistoryDB(home, []string{"state_5.sqlite"}); got != "" {
		t.Fatalf("PickLatestHistoryDB without history db = %q, want empty", got)
	}
}

func TestLastTurnCache(t *testing.T) {
	cache := NewLastTurnCache()
	calls := 0
	query := func(raw string, fail bool) func(any) error {
		return func(into any) error {
			calls++
			if fail {
				return errors.New("busy")
			}
			return json.Unmarshal([]byte(raw), into)
		}
	}

	got, err := cache.Read("/home/a", "stamp-1", time.Minute, query(`[{"thread_id":"t1","status":"interrupted"},{"thread_id":"t2","status":"completed"}]`, false))
	if err != nil || calls != 1 || got["t1"] != "interrupted" || got["t2"] != "completed" {
		t.Fatalf("first read = (%v, %v), calls=%d", got, err, calls)
	}
	if cached := cache.Cached("/home/a"); cached["t1"] != "interrupted" {
		t.Fatalf("Cached = %v, want interrupted", cached)
	}
	// Same stamp hits cache without calling query.
	got, err = cache.Read("/home/a", "stamp-1", time.Minute, query(`[]`, false))
	if err != nil || calls != 1 || got["t1"] != "interrupted" {
		t.Fatalf("cached read = (%v, %v), calls=%d", got, err, calls)
	}
	// Changed stamp refreshes immediately.
	got, err = cache.Read("/home/a", "stamp-2", time.Minute, query(`[{"thread_id":"t1","status":"inProgress"}]`, false))
	if err != nil || calls != 2 || got["t1"] != "inProgress" {
		t.Fatalf("refreshed read = (%v, %v), calls=%d", got, err, calls)
	}
	// Transient error is backed off within retryTTL for the same stamp.
	if _, err = cache.Read("/home/a", "stamp-3", time.Minute, query("", true)); err == nil || calls != 3 {
		t.Fatalf("error read = %v, calls=%d", err, calls)
	}
	if _, err = cache.Read("/home/a", "stamp-3", time.Minute, query(`[]`, false)); err == nil || calls != 3 {
		t.Fatalf("cached error read = %v, calls=%d", err, calls)
	}
	// Delete clears entry so next read queries again.
	cache.Delete("/home/a")
	if cached := cache.Cached("/home/a"); cached != nil {
		t.Fatalf("Cached after delete = %v, want nil", cached)
	}
	got, err = cache.Read("/home/a", "stamp-3", time.Minute, query(`[{"thread_id":"t1","status":"completed"}]`, false))
	if err != nil || calls != 4 || got["t1"] != "completed" {
		t.Fatalf("post-delete read = (%v, %v), calls=%d", got, err, calls)
	}

	// ReadHome resolves the latest database file and reuses the stamp cache.
	home := t.TempDir()
	db1 := filepath.Join(home, "thread_history_1.sqlite")
	db2 := filepath.Join(home, "thread_history_2.sqlite")
	for _, p := range []string{db1, db2} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	homeCalls := 0
	var seenDB string
	homeQuery := func(_ context.Context, db, q string, into any) error {
		homeCalls++
		seenDB = db
		if q != LatestTurnStatusQuery {
			t.Fatalf("unexpected query: %s", q)
		}
		return json.Unmarshal([]byte(`[{"thread_id":"t9","status":"interrupted"}]`), into)
	}
	rows := cache.ReadHome(home, []string{"thread_history_1.sqlite", "thread_history_2.sqlite"}, true, filepath.Glob, "sql;", time.Minute, homeQuery)
	if homeCalls != 1 || seenDB != db2 || rows["t9"] != "interrupted" {
		t.Fatalf("ReadHome = %v, calls=%d db=%q", rows, homeCalls, seenDB)
	}
	rows = cache.ReadHome(home, nil, false, filepath.Glob, "sql;", time.Minute, homeQuery)
	if homeCalls != 1 || rows["t9"] != "interrupted" {
		t.Fatalf("cached ReadHome = %v, calls=%d", rows, homeCalls)
	}
}
