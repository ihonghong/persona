package cursor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	cursorACPSessionsDir = "acp-sessions"
	cursorACPMetaMax     = 16 << 10
	cursorACPLockName    = ".persona-acp.lock"
	cursorACPStateName   = ".persona-acp-state.json"
)

type cursorACPState struct {
	PermissionMode string `json:"permission_mode,omitempty"`
	Model          string `json:"model,omitempty"`
	Effort         string `json:"effort,omitempty"`
}

func readCursorACPState(dir string) cursorACPState {
	if strings.TrimSpace(dir) == "" {
		return cursorACPState{}
	}
	raw, err := os.ReadFile(filepath.Join(dir, cursorACPStateName))
	if err != nil || len(raw) == 0 || len(raw) > cursorACPMetaMax {
		return cursorACPState{}
	}
	var st cursorACPState
	if json.Unmarshal(raw, &st) != nil {
		return cursorACPState{}
	}
	if st.PermissionMode != "" {
		st.PermissionMode = normalizeCursorACPMode(st.PermissionMode)
		if !cursorACPPermissionModes.Has(st.PermissionMode) {
			st.PermissionMode = ""
		}
	}
	st.Model = strings.TrimSpace(st.Model)
	st.Effort = normalizeCursorACPEffort(st.Effort)
	return st
}

func writeCursorACPState(dir string, st cursorACPState) {
	if strings.TrimSpace(dir) == "" {
		return
	}
	if _, err := os.Stat(dir); err != nil {
		return
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return
	}
	tmp := filepath.Join(dir, cursorACPStateName+".tmp")
	dst := filepath.Join(dir, cursorACPStateName)
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
	}
}

type cursorACPDiskSession struct {
	ID       string // cursor-cli-<uuid>
	UUID     string // lowercase <uuid>
	Dir      string // <cursorRoot>/acp-sessions/<uuid>
	StoreDB  string // <Dir>/store.db
	Cwd      string
	Title    string
	Modified time.Time
}

type cursorACPMeta struct {
	SchemaVersion int    `json:"schemaVersion"`
	Cwd           string `json:"cwd"`
	Title         string `json:"title"`
}

func cursorACPSessionsRoot(home string) string {
	return filepath.Join(cursorRoot(home), cursorACPSessionsDir)
}

func scanCursorACPSessions(home string) []cursorACPDiskSession {
	root := cursorACPSessionsRoot(home)
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	out := make([]cursorACPDiskSession, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !cursorUUID.MatchString(name) {
			continue
		}
		dir := filepath.Join(root, name)
		rec, ok := readCursorACPDiskSession(dir, strings.ToLower(name))
		if !ok {
			continue
		}
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Modified.Equal(out[j].Modified) {
			return out[i].Modified.After(out[j].Modified)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func readCursorACPDiskSession(dir, uuid string) (cursorACPDiskSession, bool) {
	dbPath := filepath.Join(dir, "store.db")
	dbInfo, err := os.Stat(dbPath)
	if err != nil || dbInfo.IsDir() {
		return cursorACPDiskSession{}, false
	}
	metaPath := filepath.Join(dir, "meta.json")
	metaInfo, err := os.Stat(metaPath)
	if err != nil || metaInfo.IsDir() || metaInfo.Size() > cursorACPMetaMax {
		return cursorACPDiskSession{}, false
	}
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		return cursorACPDiskSession{}, false
	}
	var meta cursorACPMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return cursorACPDiskSession{}, false
	}
	cwd := strings.TrimSpace(meta.Cwd)
	if !filepath.IsAbs(cwd) {
		return cursorACPDiskSession{}, false
	}
	mod := dbInfo.ModTime()
	if metaInfo.ModTime().After(mod) {
		mod = metaInfo.ModTime()
	}
	if walInfo, err := os.Stat(dbPath + "-wal"); err == nil && !walInfo.IsDir() && walInfo.ModTime().After(mod) {
		mod = walInfo.ModTime()
	}
	return cursorACPDiskSession{
		ID:       cursorIDPrefix + uuid,
		UUID:     uuid,
		Dir:      dir,
		StoreDB:  dbPath,
		Cwd:      filepath.Clean(cwd),
		Title:    strings.TrimSpace(meta.Title),
		Modified: mod.UTC(),
	}, true
}

func cursorACPUUIDFromID(sessionID string) (string, bool) {
	rest, ok := strings.CutPrefix(sessionID, cursorIDPrefix)
	if !ok || !cursorUUID.MatchString(rest) {
		return "", false
	}
	return strings.ToLower(rest), true
}

var (
	cursorACPExternalOpenMu     sync.RWMutex
	cursorACPExternalOpenFn     = defaultCursorACPExternalOpen
	cursorACPExternalOpenCustom bool
)

func checkCursorACPExternalOpen(storeDB string, ownChildPID int) (int, bool) {
	cursorACPExternalOpenMu.RLock()
	fn := cursorACPExternalOpenFn
	cursorACPExternalOpenMu.RUnlock()
	return fn(storeDB, ownChildPID)
}

func checkCursorACPExternalOpenBatch(storeDBs []string) map[string]int {
	if len(storeDBs) == 0 {
		return nil
	}
	cursorACPExternalOpenMu.RLock()
	fn, custom := cursorACPExternalOpenFn, cursorACPExternalOpenCustom
	cursorACPExternalOpenMu.RUnlock()
	if !custom {
		return defaultCursorACPExternalOpenBatch(storeDBs)
	}
	out := make(map[string]int, len(storeDBs))
	for _, db := range storeDBs {
		if pid, open := fn(db, 0); open {
			out[filepath.Clean(db)] = pid
		}
	}
	return out
}

func setCursorACPExternalOpen(fn func(string, int) (int, bool)) func() {
	cursorACPExternalOpenMu.Lock()
	prev, prevCustom := cursorACPExternalOpenFn, cursorACPExternalOpenCustom
	cursorACPExternalOpenFn, cursorACPExternalOpenCustom = fn, true
	cursorACPExternalOpenMu.Unlock()
	return func() {
		cursorACPExternalOpenMu.Lock()
		cursorACPExternalOpenFn, cursorACPExternalOpenCustom = prev, prevCustom
		cursorACPExternalOpenMu.Unlock()
	}
}
