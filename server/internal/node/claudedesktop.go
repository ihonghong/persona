package node

import (
	"github.com/nwverse/persona/server/internal/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/proto"
)

// The Claude Desktop catalog parser, session folding/linking and project
// placement live in the execution-domain package agentexec/claude/desktop.
// This file keeps the node call sites and white-box tests stable through thin
// aliases and wrappers; the node owns the attend/unread store and the home
// path.
type (
	claudeDesktopIndex       = desktop.ClaudeDesktopIndex
	claudeDesktopAbout       = desktop.ClaudeDesktopAbout
	claudeDesktopNow         = desktop.ClaudeDesktopNow
	claudeDesktopEntry       = desktop.ClaudeDesktopEntry
	claudeDesktopFile        = desktop.ClaudeDesktopFile
	claudeDesktopAssociation = desktop.ClaudeDesktopAssociation
	claudeDesktopEnvironment = desktop.ClaudeDesktopEnvironment
	desktopEntryFile         = desktop.DesktopEntryFile
	desktopSession           = desktop.DesktopSession
	claudeDesktopSeen        = desktop.ClaudeDesktopSeen
)

// desktopFolds is the node-side fold input read by the forbidden sessions.go
// kernel path. It keeps the lowercase field names that file references; the
// wrapper converts to the desktop package's exported DesktopFolds.
type desktopFolds struct {
	earlier map[string][]claudeDesktopNow
	before  map[string][]string
}

// claudeDesktopDirs and claudeDesktopOpens stay node-owned so the white-box
// tests can redirect the index directories and model either platform; the
// default implementations live in the desktop package.
var claudeDesktopDirs = desktop.DefaultDirs
var claudeDesktopOpens = desktop.OpensOnThisPlatform()

const (
	maxDesktopOffline                = desktop.MaxOffline
	maxDesktopFolded                 = desktop.MaxFolded
	maxClaudeDesktopEnvironmentBytes = desktop.MaxEnvironmentBytes
	maxDesktopAssociationTranscripts = desktop.MaxAssociationTranscripts
)

// claudeDesktopFiles is the process-local parsed-index cache/association store.
var claudeDesktopFiles = desktop.Files

func readClaudeDesktopIndex(home string) claudeDesktopIndex {
	return desktop.ReadIndexDirs(claudeDesktopDirs(home))
}

func claudeDesktopDataDirs(home, platform, local, roaming string) []string {
	return desktop.ClaudeDataDirs(home, platform, local, roaming)
}

func desktopDataDirs(goos, home string) []string { return desktop.DataDirs(goos, home) }

func desktopIndexFiles(dirs []string) (entries, markers []string) {
	return desktop.IndexFiles(dirs)
}

func desktopSessions(read []desktopEntryFile) []desktopSession { return desktop.Sessions(read) }

func desktopAssociationTranscripts(e claudeDesktopEntry) []string {
	return desktop.AssociationTranscripts(e)
}

func desktopPathInAny(path string, dirs []string) bool { return desktop.PathInAny(path, dirs) }

func filterDeletedMarkers(markers []string) (map[string]bool, []string) {
	return desktop.FilterDeletedMarkers(markers)
}

func readClaudeDesktopEntry(path string) claudeDesktopEntry { return desktop.ReadEntry(path) }

func mentionedIDs(path string) []string { return desktop.MentionedIDs(path) }

func localID(id string) string { return desktop.LocalID(id) }

func wentOn(sessions []claudeDesktopNow, listed map[string]bool) bool {
	return desktop.WentOn(sessions, listed)
}

func foldDesktopEarlier(list []proto.Session, f desktopFolds, keep map[string]bool) []proto.Session {
	return desktop.FoldEarlier(list, f.earlier, f.before, keep)
}

func linkSideSessions(list []proto.Session, parents map[string]string) {
	desktop.LinkSideSessions(list, parents)
}

func placeClaudeDesktop(list []proto.Session, origins map[string]string, home string) {
	desktop.PlaceClaudeDesktopWithResolver(list, origins, home, func(dir string) string { return physicalDirs.lookup(dir).root })
}

func loopsBack(id string, parents map[string]string) bool { return desktop.LoopsBack(id, parents) }

func readClaudeDesktopEnvironments(dataDir string) ([]claudeDesktopEnvironment, error) {
	return desktop.ReadEnvironments(dataDir)
}

const maxDesktopAssociations = desktop.MaxAssociations
