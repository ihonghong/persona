package node

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const globalStateSQLiteSchema = `CREATE TABLE settings (
	scope TEXT NOT NULL,
	key TEXT NOT NULL,
	value TEXT NOT NULL,
	PRIMARY KEY (scope, key)
) WITHOUT ROWID;`

func writeGlobalStateSQLite(t *testing.T, home string, global map[string]any) string {
	t.Helper()
	p := filepath.Join(home, ".codex-global-state.sqlite")
	var sql strings.Builder
	sql.WriteString("CREATE TABLE IF NOT EXISTS settings (scope TEXT NOT NULL, key TEXT NOT NULL, value TEXT NOT NULL, PRIMARY KEY (scope, key)) WITHOUT ROWID;\n")
	sql.WriteString("DELETE FROM settings WHERE scope = 'global';\n")
	for k, v := range global {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		qk := "'" + strings.ReplaceAll(k, "'", "''") + "'"
		qv := "'" + strings.ReplaceAll(string(b), "'", "''") + "'"
		sql.WriteString("INSERT OR REPLACE INTO settings (scope, key, value) VALUES ('global', " + qk + ", " + qv + ");\n")
	}
	cmd := exec.Command(sqlite3WithJSON(t), p)
	cmd.Stdin = strings.NewReader(sql.String())
	hideCodexSQLiteWindow(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sqlite3 global state: %v: %s", err, out)
	}
	return p
}

func TestCodexGlobalStateSQLiteOverridesStaleJSON(t *testing.T) {
	home := t.TempDir()
	const (
		threadAssigned    = "019a0000-0000-7000-8000-000000000101"
		threadProjectless = "019a0000-0000-7000-8000-000000000102"
		threadUnread      = "019a0000-0000-7000-8000-000000000103"
		threadCleared     = "019a0000-0000-7000-8000-000000000104"
		threadStaleOnly   = "019a0000-0000-7000-8000-000000000105"
	)

	// Stale JSON frozen before Codex Desktop moved global state into SQLite.
	projectState(t, home, map[string]any{
		"local-projects":             map[string]codexAppProject{"stale": newCodexAppProject("Stale JSON", nil)},
		"project-order":              []string{"stale"},
		"projectless-thread-ids":     []string{threadStaleOnly},
		"thread-project-assignments": map[string]any{threadAssigned: map[string]string{"projectId": "stale"}},
		"electron-thread-read-state-v1": map[string]any{
			"version": 1,
			"unreadByIdentity": map[string]any{
				"acct": map[string]any{"local:h": []string{threadStaleOnly}},
			},
		},
	})

	// Current SQLite global state with owner-scoped migration marker.
	ownerMigrationKey := "electron-owner-value:app-server-projects-migration-by-host:owner-hash"
	writeGlobalStateSQLite(t, home, map[string]any{
		"local-projects": map[string]codexAppProject{
			"legacy": newCodexAppProject("Old SQLite Name", []string{filepath.Join(home, "alpha")}),
			"second": newCodexAppProject("Beta", []string{filepath.Join(home, "beta")}),
		},
		"project-order":          []string{"second", "legacy"},
		"projectless-thread-ids": []string{threadProjectless},
		"thread-project-assignments": map[string]any{
			threadAssigned: map[string]string{"projectKind": "local", "projectId": "legacy"},
			threadCleared:  map[string]string{"projectKind": "local", "projectId": "legacy"},
		},
		"electron-thread-read-state-v1": map[string]any{
			"version": 1,
			"unreadByIdentity": map[string]any{
				"acct": map[string]any{
					"local:h":  []string{threadUnread},
					"remote:x": []string{threadAssigned},
				},
			},
		},
		"app-server-project-id-by-legacy-project-id-by-host": map[string]any{
			"local:" + home: map[string]string{"legacy": "native"},
		},
		ownerMigrationKey: map[string]any{
			"local:" + home: newCodexProjectMigration(true, true, nil),
		},
	})
	projectSQL(t, home, nativeProjectSchema+nativeProjectThreadSchema+
		`INSERT INTO projects VALUES ('native', 'Renamed Native', 0);`+
		`INSERT INTO threads VALUES ('`+threadCleared+`', NULL, 0);`)

	snap, err := codexDesktopProjectSnapshot(home)
	if err != nil {
		t.Fatal(err)
	}
	if _, hasStale := snap.Projects()["stale"]; hasStale {
		t.Fatalf("stale JSON project leaked into SQLite snapshot: %+v", snap.Projects())
	}
	if !reflect.DeepEqual(snap.Order(), []string{"legacy", "second"}) || snap.Projects()["legacy"].Name() != "Renamed Native" {
		t.Fatalf("projects/order = %+v, %v", snap.Projects(), snap.Order())
	}

	app := loadCodexAppState(home)
	if app == nil {
		t.Fatal("nil app state")
	}
	if app.assigned[threadAssigned] != "legacy" || !app.listed(threadAssigned) {
		t.Fatalf("assigned thread from sqlite = %q, listed=%v", app.assigned[threadAssigned], app.listed(threadAssigned))
	}
	if !app.inNoProject(threadProjectless) || !app.listed(threadProjectless) {
		t.Fatalf("projectless thread from sqlite missing: %+v", app.projectless)
	}
	if !app.unread[threadUnread] || app.unread[threadStaleOnly] || app.unread[threadAssigned] {
		t.Fatalf("unread threads = %+v", app.unread)
	}
	if app.listed(threadStaleOnly) {
		t.Fatal("stale JSON thread leaked when SQLite global state is present")
	}
	if app.assigned[threadCleared] != "" || !app.inNoProject(threadCleared) {
		t.Fatalf("owner-scoped migration marker did not clear unassigned thread: assigned=%q projectless=%v",
			app.assigned[threadCleared], app.inNoProject(threadCleared))
	}

	// Unchanged SQLite global state must not be re-read after the cache refresh window.
	expireProjectCatalog(home)
	again, err := codexDesktopProjectSnapshot(home)
	if err != nil || again.Revision() != snap.Revision() {
		t.Fatalf("unchanged sqlite global state re-read: rev %d -> %d, err=%v", snap.Revision(), again.Revision(), err)
	}

	// Updating SQLite global state refreshes immediately.
	const threadAdded = "019a0000-0000-7000-8000-000000000106"
	writeGlobalStateSQLite(t, home, map[string]any{
		"local-projects":         map[string]codexAppProject{"second": newCodexAppProject("Beta Updated", nil)},
		"projectless-thread-ids": []string{threadProjectless, threadAdded},
	})
	updatedSnap, err := codexDesktopProjectSnapshot(home)
	if err != nil || updatedSnap.Revision() == snap.Revision() {
		t.Fatalf("updated sqlite global state did not refresh: rev %d -> %d, err=%v", snap.Revision(), updatedSnap.Revision(), err)
	}
	updatedApp := loadCodexAppState(home)
	if updatedApp == nil || !updatedApp.listed(threadAdded) || updatedApp.projects["second"].Name() != "Beta Updated" {
		t.Fatalf("updated app state = %+v", updatedApp)
	}

	// Corrupting SQLite global state keeps the last good snapshot instead of silently reverting to stale JSON.
	cmd := exec.Command(sqlite3WithJSON(t), filepath.Join(home, ".codex-global-state.sqlite"),
		`UPDATE settings SET value = '{bad json' WHERE scope = 'global' AND key = 'local-projects';`)
	hideCodexSQLiteWindow(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("corrupt sqlite: %v: %s", err, out)
	}
	if kept, err := codexDesktopProjectSnapshot(home); err == nil || kept.Projects()["second"].Name() != "Beta Updated" {
		t.Fatalf("corrupt sqlite did not keep last snapshot: %+v, err=%v", kept, err)
	}
	if keptApp := loadCodexAppState(home); keptApp != updatedApp {
		t.Fatal("corrupt sqlite discarded cached app state")
	}
}

func TestCodexGlobalStateSQLiteWithoutJSONAndFallbacks(t *testing.T) {
	t.Run("sqlite only without json", func(t *testing.T) {
		home := t.TempDir()
		const sharedThread = "019a0000-0000-7000-8000-000000000201"
		writeGlobalStateSQLite(t, home, map[string]any{
			"local-projects":             map[string]codexAppProject{"p1": newCodexAppProject("SQLite Only", nil)},
			"thread-project-assignments": map[string]any{sharedThread: map[string]string{"projectKind": "local", "projectId": "p1"}},
		})
		rollout := filepath.Join(home, sharedThread+".jsonl")
		if err := os.WriteFile(rollout, []byte(`{"type":"session_meta","payload":{"originator":"persona","source":"vscode"}}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if !codexDesktopChat(codexSource{home: home, thread: sharedThread, path: rollout}) {
			t.Fatal("shared-stamp chat listed in .codex-global-state.sqlite was not recognized")
		}
	})

	t.Run("missing sqlite3 falls back to json and recovers", func(t *testing.T) {
		home := t.TempDir()
		projectState(t, home, map[string]any{
			"local-projects": map[string]codexAppProject{"json": newCodexAppProject("From JSON", nil)},
		})
		writeGlobalStateSQLite(t, home, map[string]any{
			"local-projects": map[string]codexAppProject{"sqlite": newCodexAppProject("From SQLite", nil)},
		})
		prevDirs, prevPath := codexSQLiteFallbackDirs, os.Getenv("PATH")
		codexSQLiteFallbackDirs = func() []string { return nil }
		t.Cleanup(func() { codexSQLiteFallbackDirs = prevDirs })
		t.Setenv("PATH", t.TempDir())

		fallback := loadCodexAppState(home)
		if fallback == nil || fallback.projects["json"].Name() != "From JSON" {
			t.Fatalf("fallback without sqlite3 = %+v", fallback)
		}

		codexSQLiteFallbackDirs = prevDirs
		t.Setenv("PATH", prevPath)
		expireProjectCatalog(home)
		recovered := loadCodexAppState(home)
		if recovered == nil || recovered.projects["sqlite"].Name() != "From SQLite" {
			t.Fatalf("did not recover to sqlite when sqlite3 returned: %+v", recovered)
		}
	})

	t.Run("sqlite without settings table falls back to json", func(t *testing.T) {
		home := t.TempDir()
		projectState(t, home, map[string]any{
			"local-projects": map[string]codexAppProject{"json": newCodexAppProject("From JSON", nil)},
		})
		cmd := exec.Command(sqlite3WithJSON(t), filepath.Join(home, ".codex-global-state.sqlite"), `CREATE TABLE unrelated (id INTEGER);`)
		hideCodexSQLiteWindow(cmd)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("sqlite3 unrelated: %v: %s", err, out)
		}
		app := loadCodexAppState(home)
		if app == nil || app.projects["json"].Name() != "From JSON" {
			t.Fatalf("missing settings table did not fall back to JSON: %+v", app)
		}
	})

	t.Run("wal mode without shm reads cleanly", func(t *testing.T) {
		home := t.TempDir()
		dbPath := writeGlobalStateSQLite(t, home, map[string]any{
			"local-projects": map[string]codexAppProject{"wal": newCodexAppProject("WAL Project", nil)},
		})
		cmd := exec.Command(sqlite3WithJSON(t), dbPath, `PRAGMA journal_mode=WAL;`)
		hideCodexSQLiteWindow(cmd)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("enable wal: %v: %s", err, out)
		}
		// Closing sqlite3 removes -wal and -shm while leaving the WAL header bytes in the main file.
		_ = os.Remove(dbPath + "-shm")
		_ = os.Remove(dbPath + "-wal")
		app := loadCodexAppState(home)
		if app == nil || app.projects["wal"].Name() != "WAL Project" {
			t.Fatalf("wal global state without shm = %+v", app)
		}
	})
}

func TestCodexDesktopChatRecognizesUnarchivedStateDBThreadWithRollout(t *testing.T) {
	home, _ := startFakeCodexBus(t, "")
	if err := os.Remove(filepath.Join(home, ".codex-global-state.json")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	const (
		activeDesktop    = "019a0000-0000-7000-8000-000000000301"
		activeWork       = "019a0000-0000-7000-8000-000000000302"
		archivedDesktop  = "019a0000-0000-7000-8000-000000000303"
		externalNoDBRow  = "019a0000-0000-7000-8000-000000000304"
		execRun          = "019a0000-0000-7000-8000-000000000305"
		subagentRun      = "019a0000-0000-7000-8000-000000000306"
		unlistedShared   = "019a0000-0000-7000-8000-000000000307"
		listedShared     = "019a0000-0000-7000-8000-000000000308"
		activeWithRollID = activeDesktop
	)

	cwd := t.TempDir()
	now := time.Now().Add(-time.Minute).Truncate(time.Millisecond)
	writeRollout := func(id, payload string) string {
		t.Helper()
		p := filepath.Join(home, id+".jsonl")
		if err := os.WriteFile(p, []byte(`{"type":"session_meta","payload":`+payload+"}\n"+
			`{"type":"event_msg","payload":{"type":"task_started"}}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	paths := map[string]string{
		activeDesktop:   writeRollout(activeDesktop, `{"id":"`+activeDesktop+`","cwd":"`+filepath.ToSlash(cwd)+`","originator":"Codex Desktop","source":"vscode","cli_version":"0.171.0-alpha.13.2"}`),
		activeWork:      writeRollout(activeWork, `{"id":"`+activeWork+`","cwd":"`+filepath.ToSlash(cwd)+`","originator":"codex_work_desktop","source":"vscode"}`),
		archivedDesktop: writeRollout(archivedDesktop, `{"id":"`+archivedDesktop+`","cwd":"`+filepath.ToSlash(cwd)+`","originator":"Codex Desktop","source":"vscode"}`),
		externalNoDBRow: writeRollout(externalNoDBRow, `{"id":"`+externalNoDBRow+`","cwd":"`+filepath.ToSlash(cwd)+`","originator":"Codex Desktop","source":"vscode"}`),
		execRun:         writeRollout(execRun, `{"id":"`+execRun+`","cwd":"`+filepath.ToSlash(cwd)+`","originator":"Codex Desktop","source":"exec"}`),
		subagentRun:     writeRollout(subagentRun, `{"id":"`+subagentRun+`","cwd":"`+filepath.ToSlash(cwd)+`","originator":"Codex Desktop","source":"vscode","thread_source":"subagent"}`),
		unlistedShared:  writeRollout(unlistedShared, `{"id":"`+unlistedShared+`","cwd":"`+filepath.ToSlash(cwd)+`","originator":"persona","source":"vscode"}`),
		listedShared:    writeRollout(listedShared, `{"id":"`+listedShared+`","cwd":"`+filepath.ToSlash(cwd)+`","originator":"persona","source":"vscode"}`),
	}

	// Global state is SQLite-only and lists only listedShared (not activeDesktop or activeWork).
	writeGlobalStateSQLite(t, home, map[string]any{
		"projectless-thread-ids": []string{listedShared},
	})
	projectSQL(t, home, codexAppSchema+
		codexAppRow(activeDesktop, paths[activeDesktop], cwd, "Resumed desktop chat", now, 0, "Codex Desktop")+
		codexAppRow(activeWork, paths[activeWork], cwd, "Work desktop chat", now, 0, "codex_work_desktop")+
		codexAppRow(archivedDesktop, paths[archivedDesktop], cwd, "Archived desktop chat", now, 1, "Codex Desktop")+
		codexAppRow(execRun, paths[execRun], cwd, "Exec run", now, 0, "Codex Desktop")+
		`UPDATE threads SET source = 'exec' WHERE id = '`+execRun+`';`+
		codexAppRow(subagentRun, paths[subagentRun], cwd, "Subagent", now, 0, "Codex Desktop")+
		codexAppRow(unlistedShared, paths[unlistedShared], cwd, "Unlisted shared", now, 0, "persona")+
		codexAppRow(listedShared, paths[listedShared], cwd, "Listed shared", now, 0, "persona"))
	codexAppDBs.Lock()
	clear(codexAppDBs.byHome)
	codexAppDBs.Unlock()

	for _, tc := range []struct {
		name, id string
		want     bool
	}{
		{"active Codex Desktop without thread_source", activeDesktop, true},
		{"active codex_work_desktop without thread_source", activeWork, true},
		{"archived Codex Desktop without thread_source", archivedDesktop, false},
		{"unlisted external process without state DB row", externalNoDBRow, false},
		{"exec run", execRun, false},
		{"subagent", subagentRun, false},
		{"unlisted shared stamp still needs sidebar", unlistedShared, false},
		{"listed shared stamp in sqlite", listedShared, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := codexDesktopChat(codexSource{home: home, thread: tc.id, path: paths[tc.id]})
			if got != tc.want {
				t.Fatalf("codexDesktopChat(%s) = %t, want %t", tc.id, got, tc.want)
			}
		})
	}

	// End-to-end session row check: active desktop chat with live app-server holder becomes writable Codex App row.
	n := remoteTestNode(t)
	n.home = filepath.Dir(home)
	n.configureCodex(proto.CodexConfig{})
	id := n.registerCodex(home, activeWithRollID, paths[activeWithRollID])
	n.codices.mu.Lock()
	if n.codices.liveRollouts == nil {
		n.codices.liveRollouts = map[string]string{}
	}
	n.codices.liveRollouts[id] = "app-server"
	n.codices.mu.Unlock()
	rows := rowsByThread(n.codexSessions(map[string]bool{}))
	row, ok := rows[activeWithRollID]
	if !ok {
		t.Fatalf("active desktop chat missing from codexSessions: %+v", rows)
	}
	if row.AgentName != "Codex App" || row.SpaceKind != "codex_app" || !row.Capabilities.Send || row.ReadOnlyReason != "" {
		t.Fatalf("active desktop chat misclassified as view-only: agent=%q space=%q send=%v reason=%q",
			row.AgentName, row.SpaceKind, row.Capabilities.Send, row.ReadOnlyReason)
	}
}
