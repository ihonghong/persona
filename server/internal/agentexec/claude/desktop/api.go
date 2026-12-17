package desktop

import (
	"github.com/nwverse/persona/server/internal/proto"
)

// Exported entry points for the node kernel's catalog and session-list
// algorithms. The model types/fields are exported so the node package can
// alias them; the logic lives here.

// DataDirs reports the Claude Desktop data directories for goos/home.
func DataDirs(goos, home string) []string { return desktopDataDirs(goos, home) }

// ClaudeDataDirs reports the per-platform data directories.
func ClaudeDataDirs(home, platform, local, roaming string) []string {
	return claudeDesktopDataDirs(home, platform, local, roaming)
}

// IndexFiles lists each index leaf once for entries and deletion markers.
func IndexFiles(dirs []string) (entries, markers []string) { return desktopIndexFiles(dirs) }

// Sessions turns parsed entry files into desktop sessions.
func Sessions(read []DesktopEntryFile) []DesktopSession { return desktopSessions(read) }

// AssociationTranscripts returns the transcripts an entry association names.
func AssociationTranscripts(e ClaudeDesktopEntry) []string {
	return desktopAssociationTranscripts(e)
}

// PathInAny reports whether path is under any of dirs.
func PathInAny(path string, dirs []string) bool { return desktopPathInAny(path, dirs) }

// FilterDeletedMarkers separates the deleted-id set from surviving markers.
func FilterDeletedMarkers(markers []string) (map[string]bool, []string) {
	return filterDeletedMarkers(markers)
}

// ReadEntry reads one desktop entry JSON.
func ReadEntry(path string) ClaudeDesktopEntry { return readClaudeDesktopEntry(path) }

// MentionedIDs returns the ids an unreadable entry mentions.
func MentionedIDs(path string) []string { return mentionedIDs(path) }

// LocalID returns the local id from a local_<uuid> name.
func LocalID(id string) string { return localID(id) }

// WentOn reports whether any prior session is listed.
func WentOn(sessions []ClaudeDesktopNow, listed map[string]bool) bool {
	return wentOn(sessions, listed)
}

// FoldEarlier folds earlier transcripts into their current rows.
func FoldEarlier(list []proto.Session, earlier map[string][]ClaudeDesktopNow, before map[string][]string, keep map[string]bool) []proto.Session {
	return foldDesktopEarlier(list, earlier, before, keep)
}

// LinkSideSessions links side sessions under their parents.
func LinkSideSessions(list []proto.Session, parents map[string]string) {
	linkSideSessions(list, parents)
}

// PlaceClaudeDesktop assigns desktop sessions to their project spaces.
func PlaceClaudeDesktop(list []proto.Session, origins map[string]string, home string) {
	placeClaudeDesktop(list, origins, home, nil)
}

// PlaceClaudeDesktopWithResolver assigns desktop sessions to their project
// spaces, resolving each physical home through resolvePhysicalDir. The node
// kernel passes its TTL-guarded physicalDirs cache so repeated placement reuses
// it instead of a synchronous EvalSymlinks; nil uses the default resolver.
func PlaceClaudeDesktopWithResolver(list []proto.Session, origins map[string]string, home string, resolvePhysicalDir func(string) string) {
	placeClaudeDesktop(list, origins, home, resolvePhysicalDir)
}

// LoopsBack reports whether id's parent chain loops.
func LoopsBack(id string, parents map[string]string) bool { return loopsBack(id, parents) }

// ReadEnvironments reads the saved-environment mirror.
func ReadEnvironments(dataDir string) ([]ClaudeDesktopEnvironment, error) {
	return readClaudeDesktopEnvironments(dataDir)
}
