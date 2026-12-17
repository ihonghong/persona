package node

import (
	"context"
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/appdb"
)

// The Codex Desktop project/global-state persistence core lives in
// agentexec/codex/appdb (node-free). This file keeps the per-home refresh cache,
// the test-injectable sqlite3 resolver seam and the historical node identifiers
// as thin aliases/wrappers so the connection kernel and its integrated tests are
// unchanged (#33387, Wave 4 Track 4-Codex).

const (
	codexGlobalStateSQLiteName           = appdb.GlobalStateSQLiteName
	codexGlobalStateJSONName             = appdb.GlobalStateJSONName
	codexGlobalStateOwnerMigrationPrefix = appdb.GlobalStateOwnerMigrationPrefix
)

type (
	codexProjectSnapshot  = appdb.Snapshot
	codexGlobalState      = appdb.GlobalState
	codexProjectMigration = appdb.Migration
)

// newCodexAppProject builds a project record for the white-box fixtures that seed
// the global-state JSON/SQLite readers.
func newCodexAppProject(name string, roots []string) codexAppProject {
	return appdb.NewCodexAppProject(name, roots)
}

// newCodexProjectMigration builds a migration marker for the migration fixtures.
func newCodexProjectMigration(migrated, readMigrated bool, pending []string) codexProjectMigration {
	return appdb.NewMigration(migrated, readMigrated, pending)
}

// Projects move independently of thread assignments from the desktop state file into Codex's database. Both
// catalogs are needed during that migration, including projects with no chats. A mapped native row replaces its
// legacy row; native positions lead, followed by the still-unmigrated projects in their saved sidebar order.
func codexDesktopProjects(home string) (map[string]codexAppProject, []string, error) {
	snapshot, err := codexDesktopProjectSnapshot(home)
	return snapshot.Projects(), snapshot.Order(), err
}

func codexGlobalStateExists(home string) bool { return appdb.GlobalStateExists(home) }

func codexProjectHomeMatches(host, home string) bool { return appdb.HomeMatches(host, home) }

func readCodexGlobalStateSQLite(ctx context.Context, stateDB string) (codexGlobalState, bool, error) {
	return appdb.ReadGlobalStateSQLite(ctx, stateDB, codexSQLiteProgram)
}

func readCodexGlobalStateJSON(stateJSON string) (codexGlobalState, bool, error) {
	return appdb.ReadGlobalStateJSON(stateJSON)
}

func readCodexDesktopProjectSnapshot(home, stateDB, stateJSON, db string) (codexProjectSnapshot, error) {
	return appdb.ReadDesktopSnapshot(context.Background(), home, stateDB, stateJSON, db, codexSQLiteProgram)
}

func readCodexNativeProjects(ctx context.Context, db string) (map[string]codexAppProject, []string, bool, error) {
	return appdb.ReadNativeProjects(ctx, db, codexSQLiteProgram)
}

func readCodexNativeProjectThreads(ctx context.Context, db string) (map[string]string, error) {
	return appdb.ReadNativeProjectThreads(ctx, db, codexSQLiteProgram)
}

func codexProjectQuery(ctx context.Context, sqlite, db, query string) ([]byte, error) {
	return appdb.Query(ctx, sqlite, db, query)
}

type codexProjectCatalog struct {
	sync.Mutex
	at       time.Time
	stamp    string
	snapshot codexProjectSnapshot
	err      error
}

var codexProjectCatalogs = struct {
	sync.Mutex
	byHome map[string]*codexProjectCatalog
}{byHome: map[string]*codexProjectCatalog{}}

// Nothing writes to any source. A failed refresh preserves the entire last successful snapshot and its stamp.
//
// The sources are read again only when one of them changed (the SQLite or JSON global state file, the state database
// or their WALs, by size and time) or the sqlite3 that reads the databases did (installed, removed, another one on
// PATH), and a failed read is tried again after codexAppDBRefresh. Unchanged sources were read again every
// codexAppDBRefresh before #19124: four sqlite3 runs and the state file parsed every ~5 s on every Mac with the
// Codex App, though in practice the files go minutes without a change.
func codexDesktopProjectSnapshot(home string) (codexProjectSnapshot, error) {
	if !filepath.IsAbs(home) {
		return codexProjectSnapshot{}, nil
	}
	codexProjectCatalogs.Lock()
	c := codexProjectCatalogs.byHome[home]
	if c == nil {
		c = &codexProjectCatalog{}
		codexProjectCatalogs.byHome[home] = c
	}
	codexProjectCatalogs.Unlock()
	c.Lock()
	defer c.Unlock()

	stateDB := filepath.Join(home, codexGlobalStateSQLiteName)
	stateJSON := filepath.Join(home, codexGlobalStateJSONName)
	db := codexAppDBPath(home)
	stamp := fileStamp(stateDB) + fileStamp(stateDB+"-wal") + fileStamp(stateJSON) + db + fileStamp(db) + fileStamp(db+"-wal") + codexSQLiteStamp()
	if stamp == c.stamp && (c.err == nil || time.Since(c.at) < codexAppDBRefresh) {
		return c.snapshot, c.err
	}
	c.at, c.stamp = time.Now(), stamp
	snapshot, err := readCodexDesktopProjectSnapshot(home, stateDB, stateJSON, db)
	c.err = err
	if err == nil {
		snapshot.SetStamp(stamp)
		snapshot.SetRevision(c.snapshot.Revision() + 1)
		c.snapshot = snapshot
	}
	return c.snapshot, c.err
}
