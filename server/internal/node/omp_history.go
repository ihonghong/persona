package node

// OMP's full on-disk catalog for sessions.history (#24036). The uncapped scan and cache live in
// server/internal/agentexec/light (history.go); this file keeps the Node-backed history projection, which applies the
// node's ownership, scope and blocked-session rules.

import (
	"path/filepath"

	light "github.com/nwverse/persona/server/internal/agentexec/light"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
)

const ompFullEvery = light.FullEvery

// ompFullIndex is the uncapped scan of one agent directory's sessions tree.
type ompFullIndex = light.FullIndex

// ompFull returns this node's full-catalog index, made on first use (tests build Nodes by hand).
func (n *Node) ompFull() *ompFullIndex {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.ompFullIndex == nil {
		n.ompFullIndex = light.NewFullIndex()
	}
	return n.ompFullIndex
}

// ompDiskAny resolves an omp session id to its file: the recent bounded scan first (its cache is warm on list
// passes), then the uncapped catalog for sessions older than the 7-day / 80-row live window.
func (n *Node) ompDiskAny(id string) (ompDiskSession, bool) {
	if id == "" {
		return ompDiskSession{}, false
	}
	if s, ok := n.ompDiskSession(id); ok {
		return s, true
	}
	dir := filepath.Join(ompAgentDir(n.home), "sessions")
	return n.ompFull().Find(dir, id)
}

// ompHistory lists every stopped omp session updated in the window, whatever its age or count. It is the uncapped
// counterpart of ompOfflineRows. runtimeIDs names session ids a connected omp-family runtime already serves through
// its own listHistory (the omp extension runs as runtime omp-<pid>); those rows are not duplicated here. A session
// a live omp pane may still be writing is left to the live row, exactly as the live list does.
func (n *Node) ompHistory(q historywire.Query, ownedOnly bool, runtimeIDs map[string]bool) []sessionhistory.Item[historywire.Row] {
	dir := filepath.Join(ompAgentDir(n.home), "sessions")
	keep := n.keptSessions()
	var out []sessionhistory.Item[historywire.Row]
	for _, d := range n.ompFull().Sessions(dir) {
		if d.ID == "" || runtimeIDs[d.ID] || n.ompDiskWrittenByLivePane(d) {
			continue
		}
		if ownedOnly && !n.state.ownsLaunch(d.ID) {
			continue
		}
		updated := d.Modified
		if !q.In(updated) {
			continue
		}
		if !n.sessionScopeAllows(d.Cwd) || n.restBlocked(d.ID, d.Cwd, keep) {
			continue
		}
		s := proto.Session{
			SessionID: d.ID, Agent: ompAgent, Launcher: ompAgent, Status: proto.StatusOffline,
			Title: d.Title, Cwd: d.Cwd, UpdatedAt: updated, Rev: updated.UnixMilli(),
			Capabilities: &proto.SessionCapabilities{Read: true},
		}
		var r historywire.Row
		r.Session = s
		r.Source = historySourceOmp
		r.ActiveAt = updated
		out = append(out, n.historyItem(r))
	}
	return sessionhistory.Sorted(out)
}
