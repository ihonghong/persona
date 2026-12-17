package light

// OMP's full on-disk catalog for sessions.history (issue #24036). The live list's scan in disk.go is deliberately
// bounded (DiskDays / DiskMax) because it runs on every list pass; the history window must see every stopped session
// whatever its age or count, and a session that aged out of the recent scan still has to answer session.items. This
// index globs the same sessions tree without the age/count cap and caches parsed heads by mtime/size exactly like the
// recent scan.
//
// Nothing of the conversation leaves this machine through the index: a row carries the title, the cwd and the time,
// no words; the transcript reader in transcript.go maps the file's entries only when an items call asks.

import (
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// FullEvery bounds how often the uncapped catalog is rescanned. History pages and old-session item reads share the
// cache; a changed file is picked up on the next scan after the TTL.
const FullEvery = 30 * time.Second

// FullIndex is the uncapped scan of one agent directory's sessions tree.
type fullIndex struct {
	mu      sync.Mutex
	Dir     string
	At      time.Time
	entries map[string]diskEntry // path -> cached head parse (same entry type as the recent scan)
	ByID    map[string]DiskSession
	Order   []DiskSession // newest first
	Now     func() time.Time
}

// NewFullIndex returns an empty uncapped catalog.
func NewFullIndex() *FullIndex { return &FullIndex{} }

func (d *FullIndex) clock() func() time.Time {
	if d.Now != nil {
		return d.Now
	}
	return time.Now
}

// Sessions returns every omp session file under dir, newest first, deduplicated by session id (the newest file wins
// when the same session is copied into two encoded-cwd directories). A scan error keeps the last catalog.
func (d *FullIndex) Sessions(dir string) []DiskSession {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.clock()
	if d.Dir == dir && now().Sub(d.At) < FullEvery {
		return d.Order
	}
	if d.Dir != dir {
		d.entries, d.ByID, d.Order = nil, nil, nil
	}
	if d.entries == nil {
		d.entries = map[string]diskEntry{}
	}
	files, err := filepath.Glob(filepath.Join(dir, "*", "*.jsonl"))
	if err != nil {
		return d.Order
	}
	type cand struct {
		path string
		mod  time.Time
		size int64
	}
	var cands []cand
	for _, p := range files {
		st, err := os.Stat(p)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		cands = append(cands, cand{p, st.ModTime(), st.Size()})
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].mod.After(cands[j].mod) })
	kept := make(map[string]diskEntry, len(cands))
	byID := make(map[string]DiskSession, len(cands))
	var order []DiskSession
	for _, c := range cands {
		var s DiskSession
		if e, ok := d.entries[c.path]; ok && e.mtime.Equal(c.mod) && e.size == c.size {
			s = e.s
		} else {
			s = ReadSession(c.path)
			s.Modified = c.mod
		}
		kept[c.path] = diskEntry{mtime: c.mod, size: c.size, s: s}
		if s.ID == "" {
			continue
		}
		if _, exists := byID[s.ID]; exists {
			continue // cands are newest first: the first file for an id is the newest
		}
		byID[s.ID] = s
		order = append(order, s)
	}
	d.entries, d.ByID, d.Order = kept, byID, order
	d.Dir, d.At = dir, now()
	return order
}

// Find returns the session with id in the catalog, if present.
func (d *FullIndex) Find(dir, id string) (DiskSession, bool) {
	for _, s := range d.Sessions(dir) {
		if s.ID == id {
			return s, true
		}
	}
	return DiskSession{}, false
}
