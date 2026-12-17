package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/goalpause"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Goal parking used to infer waiting from rollout reports and poll the manager every few seconds.
// A failed terminal command was not remembered, so an unchanged active goal was retyped on every
// pass. This file is the event-driven replacement: the manager names the wait generation, and the
// node attempts that transition once. Only a pause this node owns is resumed, except by a live hub
// wake, which resumes every pause its ledger does not record as the owner's own (goalpause, #33849).

const codexGoalSyncTimeout = 30 * time.Second

// Codex 0.172 added status-only /goal pause and /goal resume to the TUI.
var codexGoalPauseMinVersion = [3]int{0, 172, 0}

// codexGoalPauseOwnership is the durable ledger needed after a node restart (goalpause). It stores no goal text.
// Offset/Digest identify the exact rollout update that proved the guard's pause. Released says the guard holds no
// pause on this goal, so a pause found now is the owner's own; an older node reads that as "not the guard's pause".
type codexGoalPauseOwnership struct {
	Turn       string `json:"turn,omitempty"`
	Offset     int64  `json:"offset,omitempty"`
	Digest     string `json:"digest,omitempty"`
	Generation string `json:"generation,omitempty"`
	Released   bool   `json:"released,omitempty"`
}

type codexGoalSyncState struct {
	// attempted is the last wait generation tried, with its desired direction. A failure stays
	// recorded until a new generation or an explicit reconnect reconciliation.
	attempted    string
	attemptWait  bool
	pauseOwned   bool
	lastFailure  string
	lastCode     assistantwire.GoalSyncErrorCode
	failureSent  bool
	reconciledAt time.Time
}

type codexGoalSyncBook struct {
	mu       sync.Mutex
	sessions map[string]*codexGoalSyncState
}

func (b *codexGoalSyncBook) get(id string) codexGoalSyncState {
	b.mu.Lock()
	defer b.mu.Unlock()
	return *b.stateLocked(id)
}

func (b *codexGoalSyncBook) stateLocked(id string) *codexGoalSyncState {
	if b.sessions == nil {
		b.sessions = map[string]*codexGoalSyncState{}
	}
	s := b.sessions[id]
	if s == nil {
		s = &codexGoalSyncState{}
		b.sessions[id] = s
	}
	return s
}

func (b *codexGoalSyncBook) update(id string, change func(*codexGoalSyncState)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	change(b.stateLocked(id))
}

func (n *Node) codexGoalSync(ctx context.Context, p assistantwire.GoalSyncParams) (assistantwire.GoalSyncReply, error) {
	id := p.SessionID.String()
	if id == "" {
		return assistantwire.GoalSyncReply{}, errors.New("session_id is required")
	}
	ctx, cancel := context.WithTimeout(ctx, codexGoalSyncTimeout)
	defer cancel()

	state := n.goalSync.get(id)
	saved, _ := n.state.get(id)
	stored := cmp.Or(saved.CodexGoalPause, &codexGoalPauseOwnership{})
	ledger := goalpause.LedgerOf(stored.Generation != "" || stored.Digest != "", stored.Released)
	generation := p.Generation
	if generation == "" {
		// An older manager or a reconnect asks for a state comparison, not a retry of a known failure.
		generation = fmt.Sprintf("reconcile:%t:%d", p.Waiting, time.Now().UnixMilli())
	}
	if !p.Reconcile && !p.Retry && !p.Live && state.attempted == generation && state.attemptWait == p.Waiting {
		return goalSyncReply(state), nil
	}

	action, status, err := n.syncCodexGoal(ctx, id, p.Waiting, goalpause.Resumable(ledger, state.pauseOwned, p.Live))
	if err == nil && p.WakeCheck && !p.Waiting {
		err = n.checkCodexGoalWakeInput(ctx, id)
	}
	next, changed := goalpause.Next(ledger, action, status)
	now := time.Now()
	n.goalSync.update(id, func(s *codexGoalSyncState) {
		s.attempted, s.attemptWait = generation, p.Waiting
		s.reconciledAt = now
		if err != nil {
			s.lastFailure = err.Error()
			s.lastCode = codexGoalErrorCode(err)
			return
		}
		s.lastFailure = ""
		s.lastCode = ""
		s.failureSent = false
		if changed {
			s.pauseOwned = next == goalpause.Guard
		}
	})
	if err == nil && changed {
		record := codexGoalPauseOwnership{Released: next == goalpause.Released}
		if next == goalpause.Guard {
			record.Generation = generation
			if latest, readErr := latestCodexGoalUpdate(n.codexPath(id), 0); readErr == nil {
				record.Digest = latest.digest
			}
		}
		n.saveCodexGoalPauseOwnership(id, record)
	}
	if err != nil {
		code := codexGoalErrorCode(err)
		n.logf("session %s: Codex goal sync (%s) failed once for generation %s: %v", id, goalDirection(p.Waiting), generation, err)
		return assistantwire.GoalSyncReply{
			Action: assistantwire.GoalSyncFailed,
			Error:  assistantwire.GoalSyncError(err.Error()),
			Code:   code,
			Goal:   assistantwire.ParseGoalSyncStatus(status),
		}, nil
	}
	if action == assistantwire.GoalSyncPaused || action == assistantwire.GoalSyncResumed {
		n.logf("session %s: Codex goal %sd for task wait generation %s (live wake=%v)", id, action, generation, p.Live)
	}
	return assistantwire.GoalSyncReply{Action: action, Goal: assistantwire.ParseGoalSyncStatus(status)}, nil
}

// checkCodexGoalWakeInput distinguishes "no goal needs resuming" from "the terminal cannot accept a wake". It never
// answers a trust, hooks, permission or usage dialog; the existing send policy owns those decisions.
func (n *Node) checkCodexGoalWakeInput(ctx context.Context, id string) error {
	if _, _, err := n.codexOwnerCtx(ctx, id); err == nil {
		return nil // app-server delivery does not type into the terminal
	} else if !errors.Is(err, errCodexNoOwner) && !errors.Is(err, errCodexMultipleOwners) {
		return err
	}
	pane := n.paneOf(id)
	if pane == "" {
		return nil // engine/screenless sessions use their own send path
	}
	unlock, ok := n.execution().Writes().TryTake(id)
	if !ok {
		return errors.New("another message is being typed; wake delivery was not confirmed")
	}
	defer unlock()
	return n.checkPane(ctx, pane, "codex", "")
}

func goalDirection(waiting bool) string {
	if waiting {
		return "pause"
	}
	return "resume"
}

// codexGoalErrorCode classifies a goal-sync failure into a stable wire code. Terminal classes
// (the terminal is gone, the thread/goal no longer exists) are safe to suppress durably: retrying
// them after a manager restart can never succeed until the session is reopened. Everything else
// (busy writer, dialog, timeout, transport) stays transient.
func codexGoalErrorCode(err error) assistantwire.GoalSyncErrorCode {
	if err == nil {
		return ""
	}
	if errors.Is(err, errTerminalFinished) {
		return assistantwire.GoalSyncErrorTerminalFinished
	}
	var rpcErr *rpc.Error
	if errors.As(err, &rpcErr) {
		var data struct {
			Reason string `json:"reason"`
		}
		if rpcErr.Data != nil {
			_ = json.Unmarshal(rpcErr.Data, &data)
		}
		if data.Reason == "terminal_finished" {
			return assistantwire.GoalSyncErrorTerminalFinished
		}
	}
	var codexErr *codexError
	if errors.As(err, &codexErr) {
		if code := goalpause.TextCode(strings.ToLower(codexErr.Message)); code != "" {
			return code
		}
	}
	return goalpause.TextCode(strings.ToLower(err.Error()))
}

func goalSyncReply(s codexGoalSyncState) assistantwire.GoalSyncReply {
	if s.lastFailure != "" {
		return assistantwire.GoalSyncReply{
			Action: assistantwire.GoalSyncFailed,
			Error:  assistantwire.GoalSyncError(s.lastFailure),
			Code:   s.lastCode,
		}
	}
	if s.pauseOwned {
		return assistantwire.GoalSyncReply{Action: assistantwire.GoalSyncPaused}
	}
	return assistantwire.GoalSyncReply{Action: assistantwire.GoalSyncUnchanged}
}

// saveCodexGoalPauseOwnership stores the ledger. A release is stored too, never cleared to nothing: it is what
// tells a later pause as the owner's, and an empty record would let an older stored pause win the state merge.
func (n *Node) saveCodexGoalPauseOwnership(id string, next codexGoalPauseOwnership) {
	n.state.updateOrCreate(id, sessionState{Launcher: "codex"}, func(st *sessionState) bool {
		st.CodexGoalPause = &next
		return true
	})
}

// syncCodexGoal reads the goal before mutating it. It deliberately returns unchanged for a missing goal and for
// every status this sync may not touch. status is the goal's live status afterwards, as read when nothing changed.
func (n *Node) syncCodexGoal(ctx context.Context, id string, waiting, resumable bool) (action, status string, err error) {
	if c, t, err := n.codexOwnerCtx(ctx, id); err == nil {
		return n.syncCodexGoalRPC(ctx, c, t.id, waiting, resumable)
	} else if !errors.Is(err, errCodexNoOwner) && !errors.Is(err, errCodexMultipleOwners) {
		return "", "", err
	}
	path := n.codexPath(id)
	if path == "" {
		return assistantwire.GoalSyncUnchanged, "", nil
	}
	latest, err := latestCodexGoalUpdate(path, 0)
	if err != nil {
		return "", "", err
	}
	action, err = n.syncCodexGoalTerminal(ctx, id, path, latest.status, waiting, resumable)
	return action, goalpause.After(action, latest.status), err
}

type codexGoalGetResponse struct {
	Goal *struct {
		Status string `json:"status"`
	} `json:"goal"`
}

func (n *Node) syncCodexGoalRPC(ctx context.Context, c *codexRemote, thread string, waiting, resumable bool) (string, string, error) {
	var got codexGoalGetResponse
	if err := c.wire.call(ctx, "thread/goal/get", map[string]any{"threadId": thread}, &got); err != nil {
		return "", "", err
	}
	status := ""
	if got.Goal != nil {
		status = goalpause.NormalizeStatus(got.Goal.Status)
	}
	action, ok := goalpause.Transition(status, waiting, resumable)
	if !ok {
		return assistantwire.GoalSyncUnchanged, status, nil
	}
	params := map[string]any{"threadId": thread, "status": proto.GoalPaused}
	if action == "resume" {
		params["status"] = proto.GoalActive
	}
	// Status-only mutation: objective and budget are absent so Codex preserves them.
	if err := c.wire.call(ctx, "thread/goal/set", params, nil); err != nil {
		return "", status, err
	}
	if action == "resume" {
		// A set answer is not enough when a terminal/dialog race or a stale app-server state prevented the transition.
		var confirmed codexGoalGetResponse
		if err := c.wire.call(ctx, "thread/goal/get", map[string]any{"threadId": thread}, &confirmed); err != nil {
			return "", status, fmt.Errorf("resume was sent but its active state could not be confirmed: %w", err)
		}
		if confirmed.Goal == nil || goalpause.NormalizeStatus(confirmed.Goal.Status) != proto.GoalActive {
			return "", status, errors.New("resume was not confirmed: the Codex goal is not active")
		}
		return assistantwire.GoalSyncResumed, proto.GoalActive, nil
	}
	return assistantwire.GoalSyncPaused, proto.GoalPaused, nil
}

func (n *Node) syncCodexGoalTerminal(ctx context.Context, id, path, status string, waiting, resumable bool) (string, error) {
	action, ok := goalpause.Transition(status, waiting, resumable)
	if !ok {
		return assistantwire.GoalSyncUnchanged, nil
	}
	pane := n.paneOf(id)
	if pane == "" {
		return assistantwire.GoalSyncUnchanged, nil
	}
	if v := codexRolloutVersion(path); !versionAtLeast(v, codexGoalPauseMinVersion) {
		return assistantwire.GoalSyncUnchanged, nil
	}
	cmd := "/goal " + action
	want := proto.GoalPaused
	result := assistantwire.GoalSyncPaused
	if action == "resume" {
		want, result = proto.GoalActive, assistantwire.GoalSyncResumed
	}
	if _, err := n.typeCodexGoalCommand(ctx, id, pane, path, cmd, want); err != nil {
		return "", err
	}
	return result, nil
}

// typeCodexGoalCommand is the terminal fallback for a Codex session with no app-server owner. It is
// called at most once per wait generation now, unlike the old list-driven guard.
func (n *Node) typeCodexGoalCommand(ctx context.Context, id, pane, path, cmd, status string) (codexGoalPauseOwnership, error) {
	if host.ParsePane(pane).Kind == host.Botmux {
		return codexGoalPauseOwnership{}, errors.New("the terminal cannot be read or typed into")
	}
	unlock, ok := n.execution().Writes().TryTake(id)
	if !ok {
		return codexGoalPauseOwnership{}, errors.New("another message is being typed")
	}
	defer unlock()
	if err := n.checkPane(ctx, pane, "codex", ""); err != nil {
		return codexGoalPauseOwnership{}, err
	}
	before, err := os.Stat(path)
	if err != nil {
		return codexGoalPauseOwnership{}, err
	}
	typedAt := time.Now()
	if err := n.prompt(ctx, pane, cmd); err != nil {
		return codexGoalPauseOwnership{}, err
	}
	wait, cancel := context.WithTimeout(ctx, codexConfirm)
	defer cancel()
	tick := time.NewTicker(codexStep)
	defer tick.Stop()
	for {
		update, err := latestCodexGoalUpdate(path, before.Size())
		if err == nil && update.status == status && update.updatedAt >= typedAt.Add(-time.Second).Unix() {
			n.execution().Input().Typed(pane, cmd)
			return codexGoalPauseOwnership{Offset: before.Size(), Digest: update.digest}, nil
		}
		if wait.Err() != nil {
			return codexGoalPauseOwnership{}, uncertain(wait.Err())
		}
		select {
		case <-wait.Done():
		case <-tick.C:
		}
	}
}

func init() {
	nodeRPC(methodName(assistantwire.NodeGoalSync), (*Node).codexGoalSync)
}
