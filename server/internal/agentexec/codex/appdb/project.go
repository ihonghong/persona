package appdb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/sqlitecli"
)

// CodexAppProject is one Codex Desktop project: its display name and the folder roots it owns.
// Fields are unexported: the package is a library record, and the JSON/DTO codec below keeps
// the on-disk shape while callers read through Name/RootPaths and build through NewCodexAppProject.
type CodexAppProject struct {
	name      string
	rootPaths []string
}

// NewCodexAppProject builds a project record.
func NewCodexAppProject(name string, rootPaths []string) CodexAppProject {
	return CodexAppProject{name: name, rootPaths: rootPaths}
}

// Name returns the project display name.
func (p CodexAppProject) Name() string { return p.name }

// RootPaths returns the folder roots this project owns.
func (p CodexAppProject) RootPaths() []string { return p.rootPaths }

// codexAppProjectWire is the persisted project shape.
type codexAppProjectWire struct {
	Name      string   `json:"name"`
	RootPaths []string `json:"rootPaths"`
}

// MarshalJSON preserves the historical {"name":...,"rootPaths":...} encoding.
func (p CodexAppProject) MarshalJSON() ([]byte, error) {
	return json.Marshal(codexAppProjectWire{Name: p.name, RootPaths: p.rootPaths})
}

// UnmarshalJSON decodes the persisted project record into private fields.
func (p *CodexAppProject) UnmarshalJSON(data []byte) error {
	var wire codexAppProjectWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	p.name, p.rootPaths = wire.Name, wire.RootPaths
	return nil
}

const (
	GlobalStateSQLiteName           = ".codex-global-state.sqlite"
	GlobalStateJSONName             = ".codex-global-state.json"
	GlobalStateOwnerMigrationPrefix = "electron-owner-value:app-server-projects-migration-by-host:"
)

// Program resolves the sqlite3 executable the readers run. The node package injects its
// test-overridable resolver so the moved readers keep the historical injection seam.
type Program func() (string, error)

// GlobalStateExists reports whether either global-state source file is present.
func GlobalStateExists(home string) bool {
	if _, err := os.Stat(filepath.Join(home, GlobalStateSQLiteName)); err == nil {
		return true
	}
	_, err := os.Stat(filepath.Join(home, GlobalStateJSONName))
	return err == nil
}

// Snapshot is the merged project/assignment catalog read from the global-state and native
// databases. Nothing writes to any source; a failed refresh preserves the last snapshot.
// Fields are unexported; callers read through the accessors. The node cache enriches the
// source stamp and revision through the setters.
type Snapshot struct {
	projects          map[string]CodexAppProject
	order             []string
	threadProjects    map[string]string // active native thread id -> canonical project id; empty means confirmed projectless
	nativeProjectIDs  map[string]string // native project id -> canonical project id
	legacyAssignments map[string]string // thread id -> project id from global state
	projectless       []string          // thread ids explicitly in projectless-thread-ids
	unread            []string          // local unread thread ids from electron-thread-read-state-v1
	stamp             string            // source stamp of the last complete successful refresh
	revision          uint64            // also changes when a previously unavailable reader becomes usable
}

// Projects returns the canonical project catalog.
func (s Snapshot) Projects() map[string]CodexAppProject { return s.projects }

// Order returns the canonical project ids in sidebar order.
func (s Snapshot) Order() []string { return s.order }

// ThreadProjects returns active thread -> canonical project id (empty id means projectless).
func (s Snapshot) ThreadProjects() map[string]string { return s.threadProjects }

// NativeProjectIDs returns native project id -> canonical project id.
func (s Snapshot) NativeProjectIDs() map[string]string { return s.nativeProjectIDs }

// LegacyAssignments returns thread -> project id from global state.
func (s Snapshot) LegacyAssignments() map[string]string { return s.legacyAssignments }

// Projectless returns the explicitly projectless thread ids.
func (s Snapshot) Projectless() []string { return s.projectless }

// Unread returns the local unread thread ids.
func (s Snapshot) Unread() []string { return s.unread }

// Stamp returns the source stamp of the last complete refresh.
func (s Snapshot) Stamp() string { return s.stamp }

// Revision returns the snapshot revision.
func (s Snapshot) Revision() uint64 { return s.revision }

// SetStamp records the cache-computed source stamp.
func (s *Snapshot) SetStamp(stamp string) { s.stamp = stamp }

// SetRevision records the cache revision.
func (s *Snapshot) SetRevision(revision uint64) { s.revision = revision }

// SetProjects replaces the project catalog (cache/test assembly).
func (s *Snapshot) SetProjects(projects map[string]CodexAppProject) { s.projects = projects }

// SetNativeProjectIDs replaces the native->canonical mapping (cache/test assembly).
func (s *Snapshot) SetNativeProjectIDs(ids map[string]string) { s.nativeProjectIDs = ids }

// GlobalState is the decoded global-state settings catalog. Fields are unexported and decoded
// field-by-field through DecodeGlobalStateEntry; the nested read-state wire field stays exported
// so encoding/json can populate the whole nested value.
type GlobalState struct {
	projects    map[string]CodexAppProject
	order       []string
	mapped      map[string]map[string]string
	migrations  []map[string]json.RawMessage
	assignments map[string]json.RawMessage
	projectless []string
	readState   struct {
		UnreadByIdentity map[string]map[string][]string `json:"unreadByIdentity"`
	}
}

// Migration is one app-server project migration marker. Its fields are unexported; the private
// wire DTO below preserves the JSON encoding exactly.
type Migration struct {
	threadAssignmentsMigrated     bool
	threadAssignmentsReadMigrated bool
	pendingThreadAssignmentIDs    []string
}

// NewMigration builds a migration marker.
func NewMigration(threadAssignmentsMigrated, threadAssignmentsReadMigrated bool, pendingThreadAssignmentIDs []string) Migration {
	return Migration{
		threadAssignmentsMigrated:     threadAssignmentsMigrated,
		threadAssignmentsReadMigrated: threadAssignmentsReadMigrated,
		pendingThreadAssignmentIDs:    pendingThreadAssignmentIDs,
	}
}

// ThreadAssignmentsMigrated reports whether thread assignments migrated.
func (m Migration) ThreadAssignmentsMigrated() bool { return m.threadAssignmentsMigrated }

// ThreadAssignmentsReadMigrated reports whether thread read state migrated.
func (m Migration) ThreadAssignmentsReadMigrated() bool {
	return m.threadAssignmentsReadMigrated
}

// PendingThreadAssignmentIDs returns the threads still awaiting assignment migration.
func (m Migration) PendingThreadAssignmentIDs() []string { return m.pendingThreadAssignmentIDs }

// migrationWire is the persisted migration marker shape.
type migrationWire struct {
	ThreadAssignmentsMigrated     bool     `json:"threadAssignmentsMigrated"`
	ThreadAssignmentsReadMigrated bool     `json:"threadAssignmentsReadMigrated"`
	PendingThreadAssignmentIDs    []string `json:"pendingThreadAssignmentIds"`
}

// MarshalJSON preserves the historical marker encoding.
func (m Migration) MarshalJSON() ([]byte, error) {
	return json.Marshal(migrationWire{
		ThreadAssignmentsMigrated:     m.threadAssignmentsMigrated,
		ThreadAssignmentsReadMigrated: m.threadAssignmentsReadMigrated,
		PendingThreadAssignmentIDs:    m.pendingThreadAssignmentIDs,
	})
}

// UnmarshalJSON decodes a migration marker into private fields.
func (m *Migration) UnmarshalJSON(data []byte) error {
	var wire migrationWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	m.threadAssignmentsMigrated = wire.ThreadAssignmentsMigrated
	m.threadAssignmentsReadMigrated = wire.ThreadAssignmentsReadMigrated
	m.pendingThreadAssignmentIDs = wire.PendingThreadAssignmentIDs
	return nil
}

// FolderKey normalizes a path for host/project identity comparison (Windows paths are
// case-insensitive), matching the node package's historical folderKey.
func FolderKey(p string) string {
	p = localpath.StripWinExtendedPath(p)
	if runtime.GOOS == "windows" {
		return strings.ToLower(p)
	}
	return p
}

// HomeMatches reports whether a "local:<home>" host identity names the same home as home.
func HomeMatches(host, home string) bool {
	mappedHome, ok := strings.CutPrefix(host, "local:")
	return ok && filepath.IsAbs(mappedHome) && FolderKey(filepath.Clean(mappedHome)) == FolderKey(filepath.Clean(home))
}

// DecodeGlobalStateEntry decodes one settings key/value pair into raw.
func DecodeGlobalStateEntry(raw *GlobalState, key string, value json.RawMessage) error {
	switch {
	case key == "local-projects":
		return json.Unmarshal(value, &raw.projects)
	case key == "project-order":
		return json.Unmarshal(value, &raw.order)
	case key == "app-server-project-id-by-legacy-project-id-by-host":
		return json.Unmarshal(value, &raw.mapped)
	case key == "app-server-projects-migration-by-host" || strings.HasPrefix(key, GlobalStateOwnerMigrationPrefix):
		var markers map[string]json.RawMessage
		if err := json.Unmarshal(value, &markers); err != nil {
			return err
		}
		if len(markers) > 0 {
			raw.migrations = append(raw.migrations, markers)
		}
		return nil
	case key == "thread-project-assignments":
		return json.Unmarshal(value, &raw.assignments)
	case key == "projectless-thread-ids":
		return json.Unmarshal(value, &raw.projectless)
	case key == "electron-thread-read-state-v1":
		return json.Unmarshal(value, &raw.readState)
	default:
		return nil
	}
}

// ReadGlobalStateSQLite reads the global-state settings table from the SQLite source.
func ReadGlobalStateSQLite(ctx context.Context, stateDB string, resolve Program) (GlobalState, bool, error) {
	if _, err := os.Stat(stateDB); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return GlobalState{}, false, nil
		}
		return GlobalState{}, false, fmt.Errorf("read Codex global state: %w", err)
	}
	sqlite, err := resolve()
	if errors.Is(err, exec.ErrNotFound) {
		return GlobalState{}, false, nil
	}
	if err != nil {
		return GlobalState{}, false, err
	}
	q := `SELECT key, value FROM settings WHERE scope = 'global' AND (` +
		`key IN ('local-projects', 'project-order', 'app-server-project-id-by-legacy-project-id-by-host', ` +
		`'app-server-projects-migration-by-host', 'thread-project-assignments', 'projectless-thread-ids', ` +
		`'electron-thread-read-state-v1') ` +
		`OR key LIKE '` + GlobalStateOwnerMigrationPrefix + `%') ORDER BY key`
	out, err := Query(ctx, sqlite, stateDB, q)
	if err != nil {
		// Distinguish an unrelated database without a settings table from a locked, malformed, or incompatible one.
		if colsOut, colErr := Query(ctx, sqlite, stateDB, `SELECT name FROM pragma_table_info('settings')`); colErr == nil {
			var cols []struct {
				Name string `json:"name"`
			}
			if len(bytes.TrimSpace(colsOut)) == 0 || (json.Unmarshal(colsOut, &cols) == nil && len(cols) == 0) {
				return GlobalState{}, false, nil
			}
		}
		return GlobalState{}, false, fmt.Errorf("read Codex global state: %w", err)
	}
	var rows []struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	}
	if len(bytes.TrimSpace(out)) != 0 {
		if err := json.Unmarshal(out, &rows); err != nil {
			return GlobalState{}, false, fmt.Errorf("decode Codex global state: %w", err)
		}
	}
	var raw GlobalState
	for _, row := range rows {
		if err := DecodeGlobalStateEntry(&raw, row.Key, json.RawMessage(row.Value)); err != nil {
			return GlobalState{}, false, fmt.Errorf("decode Codex global state %s: %w", row.Key, err)
		}
	}
	return raw, true, nil
}

// ReadGlobalStateJSON reads the global-state JSON source.
func ReadGlobalStateJSON(stateJSON string) (GlobalState, bool, error) {
	b, err := os.ReadFile(stateJSON)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return GlobalState{}, false, nil
		}
		return GlobalState{}, false, fmt.Errorf("read Codex project state: %w", err)
	}
	var entries map[string]json.RawMessage
	if err := json.Unmarshal(b, &entries); err != nil {
		return GlobalState{}, false, fmt.Errorf("read Codex project state: %w", err)
	}
	var raw GlobalState
	for _, key := range slices.Sorted(maps.Keys(entries)) {
		if err := DecodeGlobalStateEntry(&raw, key, entries[key]); err != nil {
			return GlobalState{}, false, fmt.Errorf("read Codex project state: %w", err)
		}
	}
	return raw, true, nil
}

// ReadDesktopSnapshot merges the global-state and native project sources into one snapshot.
func ReadDesktopSnapshot(ctx context.Context, home, stateDB, stateJSON, db string, resolve Program) (Snapshot, error) {
	raw, found, err := ReadGlobalStateSQLite(ctx, stateDB, resolve)
	if err != nil {
		return Snapshot{}, err
	}
	if !found {
		raw, found, err = ReadGlobalStateJSON(stateJSON)
		if err != nil {
			return Snapshot{}, err
		}
	}
	projects := maps.Clone(raw.projects)
	if projects == nil {
		projects = map[string]CodexAppProject{}
	}
	native, nativeOrder, supported, err := ReadNativeProjects(ctx, db, resolve)
	if err != nil {
		return Snapshot{}, err
	}
	if !found && !supported {
		return Snapshot{}, nil
	}
	var threads map[string]string
	if supported {
		threads, err = ReadNativeProjectThreads(ctx, db, resolve)
		if err != nil {
			return Snapshot{}, err
		}
	}

	// Host identities include the Codex home. Never borrow another local profile's or a remote host's mapping.
	legacyByNative := map[string]string{}
	for host, mapping := range raw.mapped {
		if !HomeMatches(host, home) {
			continue
		}
		for _, legacy := range slices.Sorted(maps.Keys(mapping)) {
			id := mapping[legacy]
			if id != "" && (legacyByNative[id] == "" || legacy < legacyByNative[id]) {
				legacyByNative[id] = legacy
			}
		}
	}
	order := make([]string, 0, len(projects)+len(native))
	seen := map[string]bool{}
	appendID := func(id string) {
		if _, ok := projects[id]; id != "" && ok && !seen[id] {
			seen[id] = true
			order = append(order, id)
		}
	}
	nativeIDs := map[string]string{}
	for _, id := range nativeOrder {
		key := id
		if legacy := legacyByNative[id]; legacy != "" {
			key = legacy
		}
		projects[key] = native[id]
		nativeIDs[id] = key
		// The app may have cached the native id already as well as its legacy id.
		if key != id {
			delete(projects, id)
		}
		appendID(key)
	}
	for _, id := range raw.order {
		appendID(id)
	}
	for _, id := range slices.Sorted(maps.Keys(projects)) {
		appendID(id)
	}
	// A null native project predates migration as well as representing explicit removal. Only completed local
	// membership migration can override the legacy record, and pending or previously unknown chats stay untouched.
	authoritative, foundMigration := false, false
	pending := map[string]bool{}
	for _, markers := range raw.migrations {
		for host, marker := range markers {
			if !HomeMatches(host, home) {
				continue
			}
			// Older clients used numeric markers, and unrelated hosts may still do so.
			// Only a complete, understood marker for this home can remove a legacy assignment.
			var migration Migration
			complete := json.Unmarshal(marker, &migration) == nil && migration.threadAssignmentsMigrated && migration.threadAssignmentsReadMigrated
			if !foundMigration {
				authoritative = complete
				foundMigration = true
			} else {
				authoritative = authoritative && complete
			}
			for _, thread := range migration.pendingThreadAssignmentIDs {
				pending[thread] = true
			}
		}
	}
	known := map[string]bool{}
	legacyAssignments := map[string]string{}
	for thread, entry := range raw.assignments {
		known[thread] = true
		var parsed struct {
			ProjectID string `json:"projectId"`
		}
		if json.Unmarshal(entry, &parsed) == nil {
			legacyAssignments[thread] = parsed.ProjectID
		}
	}
	for _, thread := range raw.projectless {
		known[thread] = true
	}
	var unread []string
	for _, hosts := range raw.readState.UnreadByIdentity {
		for host, ids := range hosts {
			if !strings.HasPrefix(host, "local:") {
				continue
			}
			unread = append(unread, ids...)
		}
	}
	slices.Sort(unread)
	unread = slices.Compact(unread)
	assigned := map[string]string{}
	for thread, id := range threads {
		if id == "" {
			if authoritative && known[thread] && !pending[thread] {
				assigned[thread] = ""
			}
		} else if key, ok := nativeIDs[id]; ok {
			assigned[thread] = key
		}
	}
	return Snapshot{
		projects:          projects,
		order:             order,
		threadProjects:    assigned,
		nativeProjectIDs:  nativeIDs,
		legacyAssignments: legacyAssignments,
		projectless:       raw.projectless,
		unread:            unread,
	}, nil
}

// ReadNativeProjects recognizes an older Codex database with no project tables as an absent source. A schema
// error in existing tables, a locked database, or malformed data remains an error, not an empty successful refresh.
func ReadNativeProjects(ctx context.Context, db string, resolve Program) (map[string]CodexAppProject, []string, bool, error) {
	if db == "" {
		return nil, nil, false, nil
	}
	sqlite, err := resolve()
	if errors.Is(err, exec.ErrNotFound) {
		return nil, nil, false, nil
	}
	if err != nil {
		return nil, nil, false, err
	}
	// Both root and path have shipped as the root column, and older catalogs have
	// no saved positions. Inspect capabilities before choosing the read query so
	// a missing source is distinct from a broken or temporarily unreadable one.
	out, err := Query(ctx, sqlite, db,
		`SELECT 'projects' AS tableName, name FROM pragma_table_info('projects') UNION ALL `+
			`SELECT 'project_roots' AS tableName, name FROM pragma_table_info('project_roots')`)
	if err != nil {
		return nil, nil, false, fmt.Errorf("read Codex project schema: %w", err)
	}
	var columns []struct {
		TableName string `json:"tableName"`
		Name      string `json:"name"`
	}
	if len(bytes.TrimSpace(out)) != 0 {
		if err := json.Unmarshal(out, &columns); err != nil {
			return nil, nil, false, fmt.Errorf("decode Codex project schema: %w", err)
		}
	}
	projectColumns, rootColumns := map[string]bool{}, map[string]bool{}
	for _, column := range columns {
		switch column.TableName {
		case "projects":
			projectColumns[column.Name] = true
		case "project_roots":
			rootColumns[column.Name] = true
		}
	}
	if len(projectColumns) == 0 {
		return nil, nil, false, nil
	}
	rootColumn := "path"
	if !rootColumns[rootColumn] {
		rootColumn = "root"
	}
	if !projectColumns["id"] || !projectColumns["name"] || !rootColumns["project_id"] || !rootColumns[rootColumn] {
		return nil, nil, false, errors.New("read Codex projects: unsupported project catalog schema")
	}
	orderBy := []string{}
	if projectColumns["position"] {
		orderBy = append(orderBy, "p.position")
	}
	orderBy = append(orderBy, "p.id")
	if rootColumns["position"] {
		orderBy = append(orderBy, "r.position")
	}
	orderBy = append(orderBy, "r."+rootColumn)
	q := `SELECT p.id, p.name, r.` + rootColumn + ` AS path FROM projects p LEFT JOIN project_roots r ON r.project_id = p.id ` +
		`ORDER BY ` + strings.Join(orderBy, ", ")
	out, err = Query(ctx, sqlite, db, q)
	if err != nil {
		return nil, nil, false, fmt.Errorf("read Codex projects: %w", err)
	}
	var rows []struct {
		ID   string  `json:"id"`
		Name string  `json:"name"`
		Path *string `json:"path"`
	}
	if len(bytes.TrimSpace(out)) != 0 {
		if err := json.Unmarshal(out, &rows); err != nil {
			return nil, nil, false, fmt.Errorf("decode Codex projects: %w", err)
		}
	}
	projects := map[string]CodexAppProject{}
	var order []string
	for _, row := range rows {
		if row.ID == "" {
			continue
		}
		p, known := projects[row.ID]
		if !known {
			p.name = row.Name
			order = append(order, row.ID)
		}
		if row.Path != nil && *row.Path != "" && !slices.Contains(p.rootPaths, *row.Path) {
			p.rootPaths = append(p.rootPaths, *row.Path)
		}
		projects[row.ID] = p
	}
	return projects, order, true, nil
}

// ReadNativeProjectThreads reads the native thread -> project assignment table.
func ReadNativeProjectThreads(ctx context.Context, db string, resolve Program) (map[string]string, error) {
	sqlite, err := resolve()
	if err != nil {
		return nil, err
	}
	out, err := Query(ctx, sqlite, db, `SELECT name FROM pragma_table_info('threads') WHERE name = 'project_id'`)
	if err != nil {
		return nil, fmt.Errorf("read Codex project assignment schema: %w", err)
	}
	var columns []struct {
		Name string `json:"name"`
	}
	if len(bytes.TrimSpace(out)) != 0 {
		if err := json.Unmarshal(out, &columns); err != nil {
			return nil, fmt.Errorf("decode Codex project assignment schema: %w", err)
		}
	}
	if len(columns) == 0 {
		return nil, nil
	}
	q := `SELECT id, COALESCE(project_id, '') AS project_id FROM threads WHERE archived = 0 ORDER BY id`
	out, err = Query(ctx, sqlite, db, q)
	if err != nil {
		return nil, fmt.Errorf("read Codex project assignments: %w", err)
	}
	var rows []struct {
		ID        string `json:"id"`
		ProjectID string `json:"project_id"`
	}
	if len(bytes.TrimSpace(out)) != 0 {
		if err := json.Unmarshal(out, &rows); err != nil {
			return nil, fmt.Errorf("decode Codex project assignments: %w", err)
		}
	}
	assigned := map[string]string{}
	for _, row := range rows {
		if row.ID != "" {
			assigned[row.ID] = row.ProjectID
		}
	}
	return assigned, nil
}

// Query runs one read-only sqlite3 JSON query against db and returns its JSON output.
func Query(ctx context.Context, sqlite, db, query string) ([]byte, error) {
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, sqlite, "-readonly", "-bail", "-json", "-cmd", ".timeout 2000", sqlitecli.Target(db), query)
	sqlitecli.HideWindow(cmd)
	return cmd.Output()
}
