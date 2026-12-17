package node

// OMP's stopped-session disk scan. The parsing, caching and bounded scan live in
// server/internal/agentexec/light (disk.go); this file keeps the node-owned cache field and the rules that need the
// live pane map (a file a live omp pane may still be writing is hidden).

import (
	"path/filepath"
	"time"

	light "github.com/nwverse/persona/server/internal/agentexec/light"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	ompDiskEvery = light.DiskEvery
	ompDiskDays  = light.DiskDays
	ompDiskMax   = light.DiskMax
	ompDiskHead  = light.DiskHead
)

// ompDiskTimeout is one scan's reading budget; a var for tests. It is applied to the node's scan store on each list.
var ompDiskTimeout = light.DefaultDiskTimeout

// ompDiskSession is one stopped session as its file tells it.
type ompDiskSession = light.DiskSession

// ompDiskState is the node's recent-scan cache (node.go holds one on Node).
type ompDiskState = light.DiskStore

// ompAgentDir is omp's agent directory.
func ompAgentDir(home string) string { return light.AgentDir(home) }

// omps is this node's scan state, made on first use (tests build Nodes by hand).
func (n *Node) omps() *ompDiskState {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.ompDisk == nil {
		n.ompDisk = light.NewDiskStore()
	}
	return n.ompDisk
}

// ompSessions returns the recent stopped sessions, newest first: cached for ompDiskEvery, and a scan that runs out of
// time keeps the last result.
func (n *Node) ompSessions() []ompDiskSession {
	d := n.omps()
	d.SetTimeout(ompDiskTimeout)
	dir := filepath.Join(ompAgentDir(n.home), "sessions")
	return d.Sessions(dir)
}

// ompDiskSession is the recent session id on disk, live or not.
func (n *Node) ompDiskSession(id string) (ompDiskSession, bool) {
	if id == "" {
		return ompDiskSession{}, false
	}
	for _, s := range n.ompSessions() {
		if s.ID == id {
			return s, true
		}
	}
	return ompDiskSession{}, false
}

// ompSession is the stopped session id, false when it is not one of the recent ones (a live session has a row of its
// own and is not listed from disk), or when a live family pane may be writing its file.
func (n *Node) ompSession(id string) (ompDiskSession, bool) {
	if _, live := n.agent(id); id == "" || live {
		return ompDiskSession{}, false
	}
	s, ok := n.ompDiskSession(id)
	if !ok || n.ompDiskWrittenByLivePane(s) {
		return ompDiskSession{}, false
	}
	return s, true
}

// ompDiskWrittenByLivePane: an omp pane the node knows only by its fallback id runs in the session's directory, so its
// file may be the one that omp is still writing (no extension, no herdr integration: nothing says which session).
// The session the pane last reported (before its id went missing again) is hidden; so is a file written since the
// pane was first seen; a pane from before this node started hides the directory's rows, and getting them back when
// the pane goes beats resuming into a second omp. Directories are compared as physical paths, so a pane opened
// through a symlink still matches the file's directory.
func (n *Node) ompDiskWrittenByLivePane(s ompDiskSession) bool {
	if s.Cwd == "" {
		return false
	}
	panes := n.ompFallbackPanes()
	if len(panes) == 0 {
		return false
	}
	cwd := realPath(filepath.Clean(s.Cwd))
	for _, p := range panes {
		if p.cwd == "" || realPath(filepath.Clean(p.cwd)) != cwd {
			continue
		}
		if s.ID == p.session || p.seen.IsZero() || !s.Modified.Before(p.seen.Add(-2*time.Second)) {
			return true
		}
	}
	return false
}

// ompOfflineRows are the stopped sessions no live row covers, as the list wants them.
func (n *Node) ompOfflineRows(seen map[string]bool) []proto.Session {
	var out []proto.Session
	for _, d := range n.ompSessions() {
		if seen[d.ID] || d.ID == "" || n.ompDiskWrittenByLivePane(d) {
			continue // a live row covers it, or a live pane may be writing it
		}
		s := proto.Session{
			SessionID: d.ID, Agent: ompAgent, Launcher: ompAgent, Status: proto.StatusOffline,
			Title: d.Title, Cwd: d.Cwd, UpdatedAt: d.Modified, Rev: d.Modified.UnixMilli(),
		}
		out = append(out, s)
	}
	return out
}

// readOmpSession reads the head for the session and its title.
func readOmpSession(path string) ompDiskSession { return light.ReadSession(path) }
