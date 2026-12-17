package node

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/machineops/local/filescan"
)

// fs.find: every file under a directory, as paths relative to it, for the web client's ⌘K file search (docs/web/web.md
// "Command palette"). The client matches them itself; this only lists. In a git repository the list is what git tracks plus
// what it does not ignore, so node_modules and build output are not in it; elsewhere it is a bounded breadth-first
// walk. Both go through the path guard of fs.list: the directory is resolved with realPath, no name that is off limits
// is listed, and the walk never follows a link.
//
// The listing engine lives in machineops/local/filescan; this file keeps the node path resolution, guard, result cache
// and RPC shape.

const (
	// maxFindFiles caps one listing; a bigger tree comes back truncated (walk: the shallowest files first).
	maxFindFiles = filescan.MaxFiles
	// findWalkBudget bounds the walk of a directory that is not a repository.
	findWalkBudget = filescan.WalkBudget
	// findGitBudget bounds git ls-files.
	findGitBudget = filescan.GitBudget
	// findCacheMax is how many directories' lists are kept.
	findCacheMax = 16
)

// findTTL is how long a directory's list is reused: the palette is opened again and again while someone works.
var findTTL = 10 * time.Second

// FindResult is the list fs.find returns on the wire. The listing engine lives in
// machineops/local/filescan and returns an encapsulated result; this is the JSON shape.
type FindResult struct {
	Cwd       string   `json:"cwd"`
	Files     []string `json:"files"`
	Truncated bool     `json:"truncated"`
	Source    string   `json:"source"` // "git" or "walk"
}

type findEntry struct {
	done chan struct{}
	at   time.Time
	res  *FindResult
	err  error
}

var finds = struct {
	mu sync.Mutex
	m  map[string]*findEntry
}{m: map[string]*findEntry{}}

func (n *Node) findScanner() *filescan.Scanner {
	return filescan.NewScanner(n.home, n.offLimitsResolved)
}

func (n *Node) findFiles(ctx context.Context, dir string, limit int) (*FindResult, error) {
	if limit <= 0 || limit > maxFindFiles {
		limit = maxFindFiles
	}
	if strings.TrimSpace(dir) == "" {
		return nil, fmt.Errorf("empty path")
	}
	if dir == "~" || strings.HasPrefix(dir, "~/") {
		dir = filepath.Join(n.home, strings.TrimPrefix(dir, "~"))
	}
	asked := filepath.Clean(dir)
	real, err := n.realPath(absPath(asked))
	if err != nil {
		return nil, readMissing(explainDenied(asked, n.home, err))
	}
	st, err := os.Stat(real)
	if err != nil {
		return nil, readMissing(explainDenied(asked, n.home, err))
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("not a directory: %s", asked)
	}

	key := fmt.Sprintf("%s\x00%d", real, limit)
	finds.mu.Lock()
	e := finds.m[key]
	if e != nil && e.res != nil && time.Since(e.at) > findTTL {
		delete(finds.m, key)
		e = nil
	}
	if e == nil {
		e = &findEntry{done: make(chan struct{})}
		finds.m[key] = e
		evictFinds(key)
		go func() {
			// Not tied to the first caller's request: others may be waiting on this list.
			lctx, cancel := context.WithTimeout(context.Background(), findGitBudget+findWalkBudget)
			defer cancel()
			res, err := n.listFiles(lctx, real, limit)
			finds.mu.Lock()
			e.res, e.err, e.at = res, err, time.Now()
			if err != nil && finds.m[key] == e {
				delete(finds.m, key) // a failure is not kept
			}
			finds.mu.Unlock()
			close(e.done)
		}()
	}
	finds.mu.Unlock()

	select {
	case <-e.done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if e.err != nil {
		return nil, e.err
	}
	out := *e.res
	out.Cwd = asked
	out.Files = slices.Clone(e.res.Files) // the list is shared with later callers
	return &out, nil
}

// evictFinds drops the oldest lists beyond findCacheMax (finds.mu held); keep is the one just added.
func evictFinds(keep string) {
	for len(finds.m) > findCacheMax {
		oldest, oldestAt := "", time.Time{}
		for k, e := range finds.m {
			if k == keep || e.res == nil {
				continue
			}
			if oldest == "" || e.at.Before(oldestAt) {
				oldest, oldestAt = k, e.at
			}
		}
		if oldest == "" {
			return
		}
		delete(finds.m, oldest)
	}
}

func (n *Node) listFiles(ctx context.Context, real string, limit int) (*FindResult, error) {
	r := n.findScanner().List(ctx, real, limit)
	return &FindResult{Files: r.Files(), Truncated: r.Truncated(), Source: r.Source()}, nil
}
