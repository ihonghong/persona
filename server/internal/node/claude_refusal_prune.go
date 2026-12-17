package node

import (
	"os"

	"github.com/nwverse/persona/server/internal/agentexec/claude"
)

func hasTrailingClaudeRefusalFile(path string) bool {
	return claude.HasTrailingClaudeRefusalFile(path)
}

func pruneClaudeRefusalFile(path string) (pruned bool, hasCleanTurns bool, err error) {
	return claude.PruneClaudeRefusalFile(path)
}

// transcriptHasTrailingClaudeRefusal reports whether conversation id's transcript ends on a terminal synthetic refusal.
func (n *Node) transcriptHasTrailingClaudeRefusal(id string) bool {
	if id == "" {
		return false
	}
	path := n.transcriptPath(id)
	if path == "" {
		return false
	}
	return hasTrailingClaudeRefusalFile(path)
}

// healClaudeRefusalTranscript prunes a trailing refused turn from conversation id's transcript before it is resumed.
// A process already warm holds the refused turn in its own context, so the caller stops it; this only cuts the file.
// A conversation whose only turn was refused loses its file: the caller, which starts it again under its id, notes
// that start (startsBegun) and takes the note back when it fails, so a read meanwhile is an empty page (#11450).
func (n *Node) healClaudeRefusalTranscript(id string) (pruned bool, hasCleanTurns bool) {
	if id == "" {
		return false, true
	}
	path := n.transcriptPath(id)
	if path == "" {
		return false, true
	}
	if _, _, ok := n.claudeOpenElsewhere(id); ok {
		return false, true // the CLI that has it open writes the same file
	}
	pruned, hasCleanTurns, err := pruneClaudeRefusalFile(path)
	if err != nil {
		n.logf("claude %s: could not prune a refused turn from the transcript: %v", short(id), err)
		return false, hasCleanTurns
	}
	if !pruned {
		return false, hasCleanTurns
	}
	n.mu.Lock()
	delete(n.metas, path)
	if !hasCleanTurns { // the file is gone: no path to resume or list
		delete(n.paths, id)
		delete(n.pathsAt, id)
	}
	n.mu.Unlock()
	forgetOfflineScan()
	n.logf("claude %s: pruned trailing synthetic refusal turn from transcript before resume", short(id))
	return true, hasCleanTurns
}

const refusalBackupSuffix = claude.RefusalBackupSuffix

func backupRefusalFile(f *os.File, path string) error {
	return claude.BackupRefusalFile(f, path)
}
