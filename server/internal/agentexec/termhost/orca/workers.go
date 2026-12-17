package orca

import (
	"sync"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// MaxWorkerHeads bounds WorkerHeads.
const MaxWorkerHeads = 4096

// workerHead is what a worker's transcript says: the coordinator's Orca session id ("" when the preamble names none),
// and whether it is a copy of a worker's history (a fork the user branched off a worker, which is the user's own
// conversation and no worker).
type workerHead struct {
	coordinator string
	fork        bool
}

// WorkerHeads remembers the sessions whose transcript opens with Orca's dispatch preamble, by session id. A first
// prompt never changes, so an entry stays; the map is cleared past MaxWorkerHeads.
type WorkerHeads struct {
	mu  sync.Mutex
	ids map[string]workerHead
}

// ForkInfo reads the fork origin of a transcript path: parent session id and whether the first record is whole. The
// node supplies its cached transcript reader.
type ForkInfo func(path string) (parent string, whole bool)

// Note records session id's first prompt, its transcript at path, when it is a worker's.
func (h *WorkerHeads) Note(id, first, path string, fork ForkInfo) {
	coordinator, ok := orcahost.DispatchOf(first)
	if !ok || id == "" {
		return
	}
	h.mu.Lock()
	_, known := h.ids[id]
	h.mu.Unlock()
	if known {
		return
	}
	head := workerHead{coordinator: coordinator}
	if path != "" && fork != nil {
		parent, whole := fork(path)
		if !whole {
			return // its first record is still being written: the next list notes it
		}
		head.fork = parent != ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ids == nil || len(h.ids) >= MaxWorkerHeads {
		h.ids = map[string]workerHead{}
	}
	h.ids[id] = head
}

// Of is the coordinator's Orca session id of session id, when Note found it a worker.
func (h *WorkerHeads) Of(id string) (coordinator string, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	head, ok := h.ids[id]
	return head.coordinator, ok && !head.fork
}

// WorkerSigns is what tells LinkWorkers which rows are Orca's workers, and whose. Its fields stay unexported; build
// it with NewWorkerSigns.
type WorkerSigns struct {
	// agents are the hosts' panes: an Orca worker's names its coordinator's pane (host.Agent.ParentPaneID).
	agents map[string]host.Agent
	// chats maps an Orca chat's session id to its Persona session id (the bridge's).
	chats map[string]string
	// dispatched reports a row whose first prompt is Orca's dispatch preamble, and the coordinator's Orca session id
	// it names; nil: none is.
	dispatched func(s *proto.Session) (coordinator string, ok bool)
}

// NewWorkerSigns builds the worker-linking signs.
func NewWorkerSigns(agents map[string]host.Agent, chats map[string]string,
	dispatched func(s *proto.Session) (string, bool)) WorkerSigns {
	return WorkerSigns{agents: agents, chats: chats, dispatched: dispatched}
}

// LinkWorkers folds worker rows under their coordinator chat.
func LinkWorkers(list []proto.Session, signs WorkerSigns) {
	orcahost.LinkWorkers(list, signs.agents, signs.chats, signs.dispatched)
}
