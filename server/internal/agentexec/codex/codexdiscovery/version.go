package codexdiscovery

import (
	"context"
	"os"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexmodel"
)

// VersionRunner runs `<exe> --version` and returns its raw output. The node
// supplies the timeout-bounded process runner so its test seams stay in the
// node package (#33387).
type VersionRunner func(ctx context.Context, exe string) ([]byte, error)

type versionEntry struct {
	info    os.FileInfo
	mod     time.Time
	size    int64
	version string
	read    bool
	retryAt time.Time
}

// VersionCache caches `<exe> --version` by executable path and modification
// time (plus size and file identity) so a machine with multiple Codex binaries
// does not thrash a single slot or re-run `--version` on every refresh.
type VersionCache struct {
	mu     sync.Mutex
	byPath map[string]versionEntry
	flight singleflight.Group
}

// NewVersionCache returns an empty version cache.
func NewVersionCache() *VersionCache {
	return &VersionCache{byPath: map[string]versionEntry{}}
}

// Reset drops every cached entry. It exists for tests that isolate the cache
// between cases.
func (c *VersionCache) Reset() {
	c.mu.Lock()
	c.byPath = map[string]versionEntry{}
	c.mu.Unlock()
}

// Version returns the version reported by `<exe> --version`, cached by
// executable path and modification time (along with size and file identity so
// in-place writes, atomic replacements, and repointed symlinks all invalidate).
// Returns "" when exe cannot be stated, fails to run, times out, or outputs no
// version. retry is how long a failed lookup is not retried for.
func (c *VersionCache) Version(ctx context.Context, exe string, run VersionRunner, retry time.Duration) string {
	if exe == "" || ctx.Err() != nil {
		return ""
	}
	st, err := os.Stat(exe)
	if err != nil || !st.Mode().IsRegular() {
		return ""
	}
	now := time.Now()
	c.mu.Lock()
	cached, ok := c.byPath[exe]
	c.mu.Unlock()
	if ok && os.SameFile(cached.info, st) && cached.mod.Equal(st.ModTime()) && cached.size == st.Size() {
		if cached.read {
			return cached.version
		}
		if now.Before(cached.retryAt) {
			return ""
		}
	}
	key := exe + "\x00" + strconv.FormatInt(st.ModTime().UnixNano(), 10) + "\x00" + strconv.FormatInt(st.Size(), 10)
	v, _, _ := c.flight.Do(key, func() (any, error) {
		out, runErr := run(ctx, exe)
		if runErr != nil && ctx.Err() != nil {
			return "", nil // caller cancelled: keep nothing so a healthy caller can read it
		}
		var version string
		if runErr == nil {
			version = codexmodel.ParseVersion(string(out))
		}
		entry := versionEntry{info: st, mod: st.ModTime(), size: st.Size(), version: version, read: version != ""}
		if !entry.read {
			entry.retryAt = time.Now().Add(retry)
		}
		c.mu.Lock()
		if len(c.byPath) >= 256 {
			c.byPath = map[string]versionEntry{}
		}
		c.byPath[exe] = entry
		c.mu.Unlock()
		return version, nil
	})
	s, _ := v.(string)
	return s
}

// BinaryVersions is the process-wide cache shared by the terminal-route Codex
// version lookup.
var BinaryVersions = NewVersionCache()

// ResetBinaryVersionCache clears the process-wide cache for tests.
func ResetBinaryVersionCache() { BinaryVersions.Reset() }
