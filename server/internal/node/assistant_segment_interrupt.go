package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/steerrest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	segmentConfirmationTTL = 2 * time.Minute
	segmentInterruptWait   = 2 * time.Second
)

// segmentTurnRefusal is why a segment's turn cannot be interrupted now, a closed set with one constructor per value
// (docs/server/architecture.md "Closed sets and lifecycles"). It is comparable. The zero segmentTurnRefusal is
// segmentNoRefusal. Its code is the reason on the wire and the refusal's RPC error code.
type segmentTurnRefusal struct{ code string }

// segmentNoRefusal is a turn that can be interrupted now.
func segmentNoRefusal() segmentTurnRefusal { return segmentTurnRefusal{} }

// segmentTurnChanged is a turn other than the confirmed one, or none.
func segmentTurnChanged() segmentTurnRefusal { return segmentTurnRefusal{"segment_turn_changed"} }

// segmentTurnUnverified is a turn whose identity the node cannot confirm.
func segmentTurnUnverified() segmentTurnRefusal { return segmentTurnRefusal{"segment_turn_unverified"} }

// segmentConfirmExpired is a confirmation past its time.
func segmentConfirmExpired() segmentTurnRefusal {
	return segmentTurnRefusal{"segment_confirmation_expired"}
}

// segmentInteraction is a turn waiting on an interaction.
func segmentInteraction() segmentTurnRefusal {
	return segmentTurnRefusal{"segment_interaction_pending"}
}

// segmentBackground is a turn with background work still running.
func segmentBackground() segmentTurnRefusal { return segmentTurnRefusal{"segment_background_work"} }

// segmentBusy is a conversation busy with something else (typing, compaction, a held write).
func segmentBusy() segmentTurnRefusal { return segmentTurnRefusal{assistantwire.CodeConversationBusy} }

// segmentInterruptUnknown is an interrupt sent whose outcome the node could not confirm.
func segmentInterruptUnknown() segmentTurnRefusal {
	return segmentTurnRefusal{"segment_interrupt_unconfirmed"}
}

// refused reports whether r refuses the interrupt (any value but segmentNoRefusal).
func (r segmentTurnRefusal) refused() bool { return r != segmentNoRefusal() }

// MarshalJSON writes the reason as the wire's string.
func (r segmentTurnRefusal) MarshalJSON() ([]byte, error) { return json.Marshal(r.code) }

type segmentTurnState struct {
	Status    string             `json:"status"`
	TurnID    string             `json:"turn_id,omitempty"`
	ExpiresAt *time.Time         `json:"expires_at,omitempty"`
	Reason    segmentTurnRefusal `json:"reason,omitzero"`
}

func (n *Node) segmentHasInteraction(id string) bool {
	return n.hasPendingInteraction(id) || n.activeAsks.Active(id)
}

func runtimeRowSubagentRunning(row proto.Session) bool {
	return slices.ContainsFunc(row.Subagents, func(s proto.Subagent) bool { return s.Running })
}

func (n *Node) segmentTurn(id string) (*codexConn, segmentTurnState) {
	state := segmentTurnState{Status: proto.StatusUnknown, Reason: segmentTurnUnverified()}
	n.mu.Lock()
	p := n.processes.Session(id)
	recovering := n.recoveries[id] != nil
	n.mu.Unlock()
	var conn *codexConn
	switch {
	case p != nil && p.attributable():
		p.mu.Lock()
		state.Status = proto.StatusIdle
		if p.workingLocked() || recovering {
			state.Status = proto.StatusWorking
		}
		if p.agent == "codex" && p.cx != nil {
			c := p.cx
			c.mu.Lock()
			if p.id == id && c.threadID != "" && !c.closed {
				conn, state.TurnID = c, c.turnID
				switch {
				case len(c.asks) > 0:
					state.Status, state.Reason = proto.StatusBlocked, segmentInteraction()
				case p.compacting || p.manual || recovering || slices.ContainsFunc(p.written, p.holdsLocked):
					state.Reason = segmentBusy()
				case state.TurnID != "" && p.busy:
					state.Reason = segmentNoRefusal()
				case state.Status == proto.StatusIdle:
					state.Reason = segmentNoRefusal()
				}
			}
			c.mu.Unlock()
		} else {
			switch {
			case state.Status == proto.StatusWorking:
				state.Reason = segmentTurnUnverified()
			case p.compacting || p.manual || slices.ContainsFunc(p.written, p.holdsLocked):
				state.Reason = segmentBusy()
			default:
				state.Reason = segmentNoRefusal()
			}
		}
		p.mu.Unlock()
		if state.Status != proto.StatusBlocked && !state.Reason.refused() && !n.execution().Input().Idle(id, 0) {
			state.Reason = segmentBusy()
		}
	default:
		if runtime, _, _ := n.runtimes.belongs(id); runtime != nil {
			row, listed := runtime.row(id)
			switch {
			case row.Status == proto.StatusBlocked:
				state.Status, state.Reason = proto.StatusBlocked, segmentInteraction()
			case row.Status == proto.StatusWorking || recovering || n.runtimes.agyTurnActive(runtime, id):
				state.Status, state.Reason = proto.StatusWorking, segmentTurnUnverified()
			case row.Starting || len(row.Queued) > 0 || n.runtimes.activeCompaction(id) != nil || !n.execution().Input().Idle(id, 0):
				state.Status, state.Reason = cmp.Or(row.Status, proto.StatusUnknown), segmentBusy()
			case len(row.Background) > 0 || runtimeRowSubagentRunning(row):
				state.Status, state.Reason = cmp.Or(row.Status, proto.StatusIdle), segmentBackground()
			case listed && steerrest.AtRest(row.Status):
				if runtime.agent() == agyAgent {
					if _, _, held := n.agyOpenIn(id); held {
						break
					}
				}
				state.Status, state.Reason = row.Status, segmentNoRefusal()
			case listed && runtime.agent() == agyAgent && row.Status == proto.StatusUnknown:
				// The Antigravity companion always marks live companion turns as working, and leaves finished turns
				// unknown when summary metadata is behind or an idle ACP worker was reaped. With no active companion
				// work and no external terminal holding the conversation, the session is at rest.
				if _, _, held := n.agyOpenIn(id); !held {
					state.Status, state.Reason = proto.StatusIdle, segmentNoRefusal()
				}
			}
		} else {
			switch {
			case p != nil:
				// A local process still registered in the process directory but not attributable (e.g. exiting) fails closed.
			case recovering:
				state.Status, state.Reason = proto.StatusWorking, segmentTurnUnverified()
			case !n.execution().Input().Idle(id, 0):
				state.Status, state.Reason = proto.StatusWorking, segmentBusy()
			default:
				if !runtimeSessionID(id) {
					if _, ok := n.state.get(id); ok {
						state.Status, state.Reason = proto.StatusIdle, segmentNoRefusal()
					}
				}
			}
		}
	}
	if state.Status == proto.StatusBlocked || n.segmentHasInteraction(id) {
		state.Status, state.Reason = proto.StatusBlocked, segmentInteraction()
	}
	if state.Status == proto.StatusWorking && state.TurnID != "" && !state.Reason.refused() {
		expires := time.Now().UTC().Add(segmentConfirmationTTL)
		state.ExpiresAt = &expires
	}
	return conn, state
}

func (state segmentTurnState) refusal(ctx context.Context, code segmentTurnRefusal) error {
	state.Reason = code
	delivered := deliveredNone
	if code == segmentInterruptUnknown() {
		delivered = deliveredUnknown
	}
	data, _ := json.Marshal(struct {
		segmentTurnState
		Delivered string `json:"delivered"`
	}{state, delivered})
	key := code.code
	if code == segmentBusy() {
		key = "busy"
	}
	return &rpc.Error{Code: code.code, Message: i18n.T(i18n.From(ctx), "assistant-conversation_segments."+key), Data: data}
}

// Segment interruption is independent of session.interrupt. It cannot stop a process, cancel a scheduled follow-up,
// or clean a thread's terminals. Only a locally owned Codex thread currently exposes a native turn identity here.
func (n *Node) assistantSegmentTurn(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var req struct {
		SessionID      string    `json:"session_id"`
		ExpectedTurnID string    `json:"expected_turn_id"`
		ExpiresAt      time.Time `json:"expires_at"`
		Epoch          int64     `json:"segment_epoch"`
	}
	if json.Unmarshal(raw, &req) != nil || req.SessionID == "" {
		return nil, errors.New("a segment session ID is required")
	}
	id := req.SessionID
	if method == "assistant.segment.turn" {
		_, state := n.segmentTurn(id)
		return state, nil
	}
	if req.ExpectedTurnID == "" {
		return nil, errors.New("a confirmed turn ID is required")
	}
	busy := func() (any, error) {
		_, state := n.segmentTurn(id)
		return nil, state.refusal(ctx, segmentBusy())
	}
	unlock, ok := n.execution().Writes().TryTake(id)
	if !ok {
		return busy()
	}
	defer unlock()
	life, ok := n.assistantExec().Life().TryTake(id)
	if !ok {
		return busy()
	}
	defer life()
	if err := n.segmentEpochRefusal(ctx, id, req.Epoch, false); err != nil {
		return nil, err
	}
	if st, ok := n.state.get(id); ok && st.SegmentRetired {
		return nil, refusal("conversation_retired", i18n.T(i18n.From(ctx), "rpc-errors.conversation_retired"), nil)
	}
	validate := func(state segmentTurnState, conn *codexConn) error {
		now := time.Now()
		switch {
		case !now.Before(req.ExpiresAt) || req.ExpiresAt.After(now.Add(segmentConfirmationTTL)):
			return state.refusal(ctx, segmentConfirmExpired())
		case state.Reason.refused():
			return state.refusal(ctx, state.Reason)
		case !n.execution().Input().Idle(id, 0):
			return state.refusal(ctx, segmentBusy())
		case conn == nil:
			return state.refusal(ctx, segmentTurnUnverified())
		case state.Status != proto.StatusWorking || state.TurnID != req.ExpectedTurnID:
			return state.refusal(ctx, segmentTurnChanged())
		}
		return ctx.Err()
	}
	conn, state := n.segmentTurn(id)
	if err := validate(state, conn); err != nil {
		return nil, err
	}
	if err := n.checkLiveAssistantDir(conn.p); err != nil {
		return nil, err
	}
	if tasks, err := conn.readBackgroundTasks(ctx); err != nil || len(tasks) > 0 {
		_, current := n.segmentTurn(id)
		return nil, current.refusal(ctx, segmentBackground())
	}
	// Read status without fetching turns or history. The local tracker also covers calls routed via the hub.
	var native struct {
		Thread struct {
			ID     string
			Status remoteThreadStatus
		}
	}
	conn.mu.Lock()
	rawThreadID := conn.threadID
	conn.mu.Unlock()
	if err := conn.call(ctx, "thread/read", map[string]any{"threadId": rawThreadID, "includeTurns": false}, &native); err != nil || native.Thread.ID != rawThreadID || native.Thread.Status.Type == "" {
		_, current := n.segmentTurn(id)
		return nil, current.refusal(ctx, segmentTurnUnverified())
	}
	latest, current := n.segmentTurn(id)
	if native.Thread.Status.sessionStatus() == proto.StatusBlocked {
		current.Status, current.Reason = proto.StatusBlocked, segmentInteraction()
	}
	if err := validate(current, latest); err != nil {
		return nil, err
	}
	if latest != conn || native.Thread.Status.sessionStatus() != proto.StatusWorking {
		return nil, current.refusal(ctx, segmentTurnChanged())
	}
	if err := n.checkLiveAssistantDir(conn.p); err != nil {
		return nil, err
	}
	if err := conn.call(ctx, "turn/interrupt", map[string]string{"threadId": rawThreadID, "turnId": req.ExpectedTurnID}, nil); err != nil {
		_, current := n.segmentTurn(id)
		return nil, current.refusal(ctx, segmentInterruptUnknown())
	}
	return n.waitSegmentInterrupt(ctx, id, conn, req.ExpectedTurnID)
}

func (n *Node) waitSegmentInterrupt(ctx context.Context, id string, conn *codexConn, turnID string) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, segmentInterruptWait)
	defer cancel()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		latest, current := n.segmentTurn(id)
		if latest == conn && current.TurnID == "" && current.Status == proto.StatusIdle {
			return map[string]any{"settled": true, "status": current.Status}, nil
		}
		if latest != conn || current.TurnID != "" && current.TurnID != turnID {
			return nil, current.refusal(ctx, segmentInterruptUnknown())
		}
		select {
		case <-ctx.Done():
			return nil, current.refusal(ctx, segmentInterruptUnknown())
		case <-tick.C:
		}
	}
}
