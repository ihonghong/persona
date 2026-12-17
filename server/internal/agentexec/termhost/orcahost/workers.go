package orcahost

import (
	"strings"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
)

// Orca's workers are their coordinator's subagents (docs/integrations/orca.md "Mapping", #25242). A worker an Orca
// coordinator dispatched reports to that coordinator: nobody reads its turns in Persona. So it is listed as a child of
// the coordinator's session (is_subagent, parent_session_id), and the hierarchy rules do the rest: while it runs it
// folds into the coordinator's chat, the coordinator's row shows it working; its unseen result is not the
// coordinator's Unread and is never pushed; once its coordinator is not listed (closed, another computer's) it is an
// orphan subagent, which the Agents list leaves out. One waiting for the user stays a row (#4494).
//
// The node tells a worker by either sign:
//   - Orca names the coordinator's pane on the worker's worktree.ps row (parentPaneKey, host.Agent.ParentPaneID) while
//     it presents the dispatch: a terminal's pane, or an Orca chat's ("structured-agent-session-<id>:…");
//   - the worker's first prompt is Orca's dispatch preamble, which names the coordinator's Orca session id. It outlives
//     the dispatch: Orca stops naming the parent 30 minutes after a dispatch completed, and a closed worker is listed
//     from its transcript or runtime. The Antigravity runtime reads the preamble itself and lists such a conversation
//     is_subagent (integrations/antigravity).

const (
	// orcaWorkerPreamble opens the first prompt of every worker Orca's orchestration dispatches (Orca 1.4.x).
	orcaWorkerPreamble = "You are working inside Orca, a multi-agent IDE. You are a dispatched worker."
	// orcaCoordinatorLine names the coordinator's Orca session in the preamble.
	orcaCoordinatorLine = "Your coordinator's Orca session ID is: orca_session_id:"
	// orcaPreambleHead bounds where the preamble names the coordinator: its second line.
	orcaPreambleHead = 1024
	// orcaUserRequestTag wraps a prompt as Antigravity stores it ("<USER_REQUEST>\n<the prompt>…", #25337); the
	// preamble may follow it.
	orcaUserRequestTag = "<USER_REQUEST>"
)

// DispatchOf reads Orca's dispatch preamble off a session's first prompt: whether Orca dispatched the session as a
// worker, and the Orca session id of the coordinator it names ("" when it names none Orca would take).
func DispatchOf(first string) (coordinator string, ok bool) {
	first = strings.TrimLeft(first, " \t\r\n")
	if tagged, ok := strings.CutPrefix(first, orcaUserRequestTag); ok {
		first = strings.TrimLeft(tagged, " \t\r\n")
	}
	rest, ok := strings.CutPrefix(first, orcaWorkerPreamble)
	if !ok {
		return "", false
	}
	if len(rest) > orcaPreambleHead {
		rest = rest[:orcaPreambleHead]
	}
	if _, after, found := strings.Cut(rest, orcaCoordinatorLine); found {
		id, _, _ := strings.Cut(after, "\n")
		if id = strings.TrimSpace(id); orcaSessionIDRe.MatchString(id) {
			coordinator = id
		}
	}
	return coordinator, true
}

// LinkWorkers lists every Orca worker as its coordinator's child: is_subagent, and parent_session_id the session of
// the nearest listed pane above it, or of the Orca chat that dispatched it, when that is listed here. A worker whose
// coordinator is not listed is an orphan subagent. A worker that waits for the user (blocked) stays a row of its own
// while it does and names its coordinator in asking_parent_session_id instead (#4494). A row another link already
// placed (a parent session, a side's parent, a blocked child's asking parent) and an assistant conversation are left
// alone.
func LinkWorkers(list []proto.Session, agents map[string]host.Agent, chats map[string]string, dispatch func(*proto.Session) (string, bool)) {
	if len(list) == 0 {
		return
	}
	var parent map[string]string // pane → the Orca pane that dispatched it
	for _, a := range agents {
		if a.PaneID != "" && a.ParentPaneID != "" && host.ParsePane(a.ParentPaneID).Kind == host.Orca {
			if parent == nil {
				parent = map[string]string{}
			}
			parent[a.PaneID] = a.ParentPaneID
		}
	}
	if len(parent) == 0 && dispatch == nil {
		return
	}
	// The rows by id and by pane, made at the first worker: most lists have none, and the list is read every second.
	var listed map[string]bool
	var byPane map[string]int
	index := func() {
		if listed != nil {
			return
		}
		listed = make(map[string]bool, len(list))
		byPane = make(map[string]int, len(list))
		for i := range list {
			listed[list[i].SessionID] = true
			if p := list[i].PaneID; p != "" {
				if _, ok := byPane[p]; !ok {
					byPane[p] = i
				}
			}
		}
	}
	chat := func(orca string) string {
		if id := chats[orca]; id != "" && listed[id] {
			return id
		}
		return ""
	}
	for i := range list {
		s := &list[i]
		if s.Assistant || s.ParentSessionID != "" || s.ParentAgentID() != "" || s.AskingParentSessionID() != "" {
			continue
		}
		_, byOrca := parent[s.PaneID]
		byOrca = byOrca && s.PaneID != "" && !workerCycle(s.PaneID, parent)
		orca, dispatched := "", false
		if dispatch != nil {
			orca, dispatched = dispatch(s)
		}
		if !byOrca && !dispatched {
			continue
		}
		index()
		coordinator := ""
		if byOrca {
			seen := map[string]bool{s.PaneID: true}
			for p := parent[s.PaneID]; p != "" && !seen[p]; p = parent[p] {
				seen[p] = true
				if j, ok := byPane[p]; ok && j != i {
					coordinator = list[j].SessionID
					break
				}
				if chatID, ok := orcart.SessionOf(host.ParsePane(p).ID); ok {
					coordinator = chat(chatID) // an Orca chat dispatched it: no pane above it
					break
				}
			}
		}
		if coordinator == "" && orca != "" {
			coordinator = chat(orca)
		}
		if coordinator == s.SessionID {
			continue
		}
		s.SetAgentIntroduced(true)
		if s.Status == proto.StatusBlocked || s.PendingInteractions > 0 {
			s.IsSubagent = false
			if coordinator != "" {
				s.SetAskingParentSessionID(coordinator)
			}
			continue
		}
		s.IsSubagent = true
		s.ParentSessionID = coordinator
	}
}

func workerCycle(pane string, parent map[string]string) bool {
	seen := map[string]bool{}
	for next := parent[pane]; next != "" && !seen[next]; next = parent[next] {
		if next == pane {
			return true
		}
		seen[next] = true
	}
	return false
}
