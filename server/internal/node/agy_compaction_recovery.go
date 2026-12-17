package node

import "strings"

type agyCompactionCursor struct {
	seen            map[string]struct{}
	lastInput       string
	explicitPending int // accepted commands whose checkpoints have not been observed yet
}

func localAgyCompactionRuntime(h *runtimeConn) bool {
	return h != nil && h.agent() == agyAgent && !h.isDaemon() && !h.remoteAgent()
}

func (n *Node) refreshAgyCompactions(id string, assistant bool, pass *codexListPass) {
	if n.state == nil {
		return
	}
	st, ok := n.state.get(id)
	if !ok || st.RemoteAgent || !(assistant || st.RuntimeAssistant || st.TaskExecution || st.IsMain) {
		return
	}
	if !localAgyCompactionRuntime(n.runtimes.ownerOf(id)) {
		return
	}
	// A list can be built while session.send is still acknowledging an input or /compact.
	// The send checks again under this lock, so a late list cannot undo its context bookkeeping.
	unlock, ok := n.execution().Writes().TryTake(id)
	if !ok {
		return
	}
	defer unlock()
	n.observeAgyCompactionsLockedIn(id, false, pass)
}

// observeAgyCompactionsLocked runs with the session's typing lock. The first readable transcript is a
// baseline after restart. A conversation just created by this node can start with an empty baseline.
func (n *Node) observeAgyCompactionsLocked(id string, startedNew bool) *agyCompactionCursor {
	return n.observeAgyCompactionsLockedIn(id, startedNew, nil)
}

func (n *Node) observeAgyCompactionsLockedIn(id string, startedNew bool, pass *codexListPass) *agyCompactionCursor {
	conversation, ok := strings.CutPrefix(id, agyAgent+"-")
	if !ok || !validID(conversation) {
		return nil
	}
	u, readable := n.agyTranscriptMeta(conversation)
	// Compaction bookkeeping needs an observation made under the typing lock. Later list readers can share it.
	pass.rememberAgyMeta(conversation, u, readable)
	n.mu.Lock()
	cursor := n.agyCompactions[id]
	known := cursor != nil
	if !known && (readable || startedNew) {
		cursor = &agyCompactionCursor{seen: make(map[string]struct{}, len(u.Checkpoints()))}
		if n.agyCompactions == nil {
			n.agyCompactions = make(map[string]*agyCompactionCursor)
		}
		n.agyCompactions[id] = cursor
	}
	n.mu.Unlock()
	if !readable {
		return cursor
	}
	var unmarkedBeforeNextInput int
	needsRecovery := false
	for _, checkpoint := range u.Checkpoints() {
		if _, seen := cursor.seen[checkpoint.Key()]; seen {
			continue
		}
		cursor.seen[checkpoint.Key()] = struct{}{}
		if checkpoint.AfterInput() == cursor.lastInput && cursor.explicitPending > 0 {
			if checkpoint.Explicit() {
				cursor.explicitPending--
			} else {
				unmarkedBeforeNextInput++
			}
		} else if !checkpoint.Explicit() {
			needsRecovery = true
		}
	}
	// If the export omits the /compact input, match one unmarked checkpoint to each accepted
	// command from the same turn, after accounting for the checkpoints with an explicit marker.
	needsRecovery = needsRecovery || unmarkedBeforeNextInput > cursor.explicitPending
	cursor.explicitPending = max(0, cursor.explicitPending-unmarkedBeforeNextInput)
	if u.LastInput() != cursor.lastInput {
		cursor.lastInput, cursor.explicitPending = u.LastInput(), 0
	}
	if known && needsRecovery {
		n.contextCompacted(id)
	}
	return cursor
}

func (n *Node) explicitRuntimeContextCompacted(id string, cursor *agyCompactionCursor) {
	if cursor != nil {
		cursor.explicitPending++
	}
	n.contextCompacted(id)
}
