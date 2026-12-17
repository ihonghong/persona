package codexdesktop

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/sqlitecli"
)

func TestLatestDatabaseTakesTheNewest(t *testing.T) {
	home := t.TempDir()
	for _, name := range []string{"thread_history_1.sqlite", "thread_history_3.sqlite", "thread_history_x.sqlite", "state_5.sqlite"} {
		os.WriteFile(filepath.Join(home, name), nil, 0o600)
	}
	if got := LatestDatabase(home, "thread_history_", filepath.Glob); !strings.HasSuffix(got, "thread_history_3.sqlite") {
		t.Fatalf("db = %s", got)
	}
}

func TestHistoryReplyKeepsUpdatingPastThePreviewBudget(t *testing.T) {
	sqlite, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("sqlite3 is unavailable")
	}
	db := filepath.Join(t.TempDir(), "history.sqlite")
	const thread = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	write := func(sql string) {
		t.Helper()
		if out, err := exec.Command(sqlite, db, sql).CombinedOutput(); err != nil {
			t.Fatalf("sqlite3: %v: %s", err, out)
		}
	}
	write(`
		CREATE TABLE thread_turns(thread_id TEXT, turn_id TEXT, status TEXT, rollout_ordinal INTEGER);
		CREATE TABLE thread_items(thread_id TEXT, turn_id TEXT, item_type TEXT, item_json TEXT, rollout_ordinal INTEGER, created_at_ms INTEGER);
		INSERT INTO thread_turns VALUES ('` + thread + `', 'turn', 'inProgress', 0);
		INSERT INTO thread_items VALUES ('` + thread + `', 'turn', 'agentMessage',
			json_object('text', replace(printf('%0270000d', 0), '0', '字') || 'first'), 0, 60000);`)
	read := func(ctx context.Context, db, query string, rows any) error {
		return sqlitecli.ReadJSON(ctx, sqlite, db, nil, rows, query)
	}
	now := time.UnixMilli(61000)
	var reply HistoryReply
	check := func(ending string) {
		t.Helper()
		text, changed := reply.Poll(t.Context(), db, thread, now, true, read)
		if !changed || !utf8.ValidString(text) || !strings.HasPrefix(text, "…字") || !strings.HasSuffix(text, ending) || utf8.RuneCountInString(text) != 1+(256<<10) {
			t.Fatalf("preview did not publish a bounded UTF-8 suffix ending in %q (changed=%t, bytes=%d)", ending, changed, len(text))
		}
	}
	check("first")
	write(`UPDATE thread_items SET item_json = json_object('text', json_extract(item_json, '$.text') || '更新');`)
	check("first更新")
	stale := now.Add(6 * time.Minute)
	var reopened HistoryReply
	if text, changed := reopened.Poll(t.Context(), db, thread, stale, true, read); !changed || text != "" {
		t.Fatal("opening a watch revived a stale turn")
	}
	if text, changed := reply.Poll(t.Context(), db, thread, stale, true, read); !changed || text != "" {
		t.Fatal("a quiet turn never cleared its preview")
	}
	write(`UPDATE thread_items SET item_json = json_object('text', json_extract(item_json, '$.text') || ' again');`)
	now = stale.Add(time.Second)
	check("first更新 again")
	if text, changed := reply.Poll(t.Context(), db, "", now, false, read); !changed || text != "" {
		t.Fatal("an unverified continuation did not clear the previous preview")
	}
}
