package desktop

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// ClaudeDesktopSeen is what the index says of a session: when it was last
// brought into view and when a turn of it last began or ended (ms, 0 unknown).
type ClaudeDesktopSeen struct {
	Focused, TurnEdge int64
}

// validID reports whether id is a valid Persona/Claude session identifier.
func validID(id string) bool { return nodeclient.ValidSessionID(id) }

// projectSpace prefixes the space id the catalog uses for a repository root.
const projectSpace = "codex-project:"

// pathWithin reports whether dir is root or below it.
func pathWithin(dir, root string) bool { return localpath.Within(dir, root) }

// physicalDirs is the default physical-directory resolver: it resolves a
// directory's physical path via the shared helper. The node kernel injects its
// TTL-guarded physicalDirs cache at the PlaceClaudeDesktop call site instead,
// so repeated project placement reuses the cache rather than issuing a
// synchronous EvalSymlinks on a mount that may be stalled. The desktop package
// must not import node, hence the resolver arrives as a function adapter.
var physicalDirs = struct {
	lookup func(string) string
}{
	lookup: func(dir string) string {
		return localpath.ResolveExisting(dir, filepath.EvalSymlinks)
	},
}

// folderKey normalizes a path for map keys (Windows prefix/case handling).
func folderKey(p string) string {
	p = localpath.StripWinExtendedPath(p)
	if runtime.GOOS == "windows" {
		return strings.ToLower(p)
	}
	return p
}

// codexHomeTag is the short stable tag for a home directory (sha256 prefix).
func codexHomeTag(home string) string {
	sum := sha256.Sum256([]byte(home))
	return hex.EncodeToString(sum[:6])
}

// claudeDesktopEnvironmentID builds the qualified saved-environment id.
func claudeDesktopEnvironmentID(profile, account, id string) string {
	return "claude-environment:" + codexHomeTag(folderKey(filepath.Clean(profile))+"\x00"+account) + ":" + id
}
