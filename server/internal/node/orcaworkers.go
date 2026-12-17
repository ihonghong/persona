package node

import (
	"maps"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// orcaWorkerHeads remembers the sessions whose transcript opens with Orca's dispatch preamble, by session id. The
// canonical state and rules live in the orca execution package; this node value keeps the Node field and call sites
// stable and supplies the cached transcript fork reader.
type orcaWorkerHeads struct {
	heads orca.WorkerHeads
}

// note records session id's first prompt, its transcript at path, when it is a worker's.
func (h *orcaWorkerHeads) note(id, first, path string) {
	h.heads.Note(id, first, path, forkedFrom)
}

// of is the coordinator's Orca session id of session id, when note found it a worker.
func (h *orcaWorkerHeads) of(id string) (coordinator string, ok bool) {
	return h.heads.Of(id)
}

// orcaWorkerSigns is what tells linkOrcaWorkers which rows are Orca's workers, and whose.
type orcaWorkerSigns struct {
	// agents are the hosts' panes: an Orca worker's names its coordinator's pane (host.Agent.ParentPaneID).
	agents map[string]host.Agent
	// chats maps an Orca chat's session id to its Persona session id (the bridge's, Node.orcaChatSessions).
	chats map[string]string
	// dispatched reports a row whose first prompt is Orca's dispatch preamble, and the coordinator's Orca session id it
	// names; nil: none is.
	dispatched func(s *proto.Session) (coordinator string, ok bool)
}

func linkOrcaWorkers(list []proto.Session, signs orcaWorkerSigns) {
	orca.LinkWorkers(list, orca.NewWorkerSigns(signs.agents, signs.chats, signs.dispatched))
}

// setOrcaChats keeps the Orca chats the bridge lists (Orca session id → Persona session id) for the session list, and
// has the list pushed again when they changed: a worker an Orca chat dispatched folds under that chat's row.
func (rh *RuntimeHost) setOrcaChats(chats map[string]string) {
	if len(chats) == 0 {
		chats = nil
	}
	var next *map[string]string
	if chats != nil {
		next = &chats
	}
	if old := rh.orcaChats.Swap(next); old == next || old != nil && next != nil && maps.Equal(*old, *next) {
		return
	}
	if n := rh.current(); n != nil {
		n.notifySessionsSoon()
	}
}

// orcaChatSessions are the Orca chats the bridge lists now, Orca session id → Persona session id; nil without an Orca
// bridge. The map is never changed once published.
func (n *Node) orcaChatSessions() map[string]string {
	if n.runtimeHost == nil {
		return nil
	}
	if m := n.runtimeHost.orcaChats.Load(); m != nil {
		return *m
	}
	return nil
}

// orcaDispatchedRow reports a row whose agent was dispatched by Orca by its first prompt: a Claude or Codex transcript
// the node read (orcaWorkerHeads), or an Antigravity conversation its runtime lists is_subagent (the runtime reads the
// preamble; agyRuntime maps an agy pane's session to its runtime row's id).
func (n *Node) orcaDispatchedRow(s *proto.Session, agyRuntime map[string]string) (string, bool) {
	if coordinator, ok := n.orcaHeads.of(s.SessionID); ok {
		return coordinator, true
	}
	if s.Agent != agyAgent {
		return "", false
	}
	if s.IsSubagent && s.SourceInstanceID == agyRuntimeID {
		return "", true
	}
	if id := agyRuntime[s.SessionID]; id != "" {
		if row, _, ok := n.runtimes.agyPaneRuntimeRow(id); ok && row.IsSubagent {
			return "", true
		}
	}
	return "", false
}
