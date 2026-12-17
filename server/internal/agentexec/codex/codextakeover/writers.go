package codextakeover

import (
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdiscovery"
)

// Blocked reasons CorrelateWriters can return; the node maps them to localized
// takeover refusals. Empty means a writer list (possibly empty) is valid.
const (
	BlockedUnsupported = "unsupported" // a shared/stdio app-server owns the thread: never stop it
	BlockedUnavailable = "unavailable" // the process start mark cannot be read
	BlockedBusy        = "writer_busy" // more than one candidate writer
)

// CorrelateWriters matches scanned Codex processes against the rollout files
// they have open, keeping only the ones whose open rollout belongs to
// (home, thread). A shared/stdio app-server endpoint is a hard "unsupported":
// it may own many other threads and must never be stopped.
//
// The path/thread/start-mark reads are injected because they live in the node
// and its process-info leaf. It returns the blocked reason (one of the
// Blocked* constants) instead of an error so the node owns localization.
func CorrelateWriters(procs []codexdiscovery.Process, openRollouts map[int][]string, home, thread string,
	pathWithin func(path, root string) bool, threadID func(home, path string) string,
	startMark func(pid int) string) ([]Writer, string) {
	var writers []Writer
	for _, p := range procs {
		for _, path := range openRollouts[p.PID] {
			if !pathWithin(path, home) || threadID(home, path) != thread {
				continue
			}
			// A shared/stdio app-server may own many other threads. Never stop it.
			if p.Endpoint != "" {
				return nil, BlockedUnsupported
			}
			mark := startMark(p.PID)
			if mark == "" {
				return nil, BlockedUnavailable
			}
			writers = append(writers, NewWriter(p.PID, mark))
			break
		}
	}
	if len(writers) > 1 {
		return nil, BlockedBusy
	}
	return writers, ""
}
