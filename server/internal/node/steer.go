package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/steerrest"
	"github.com/nwverse/persona/server/internal/proto"
)

// steerBlocked covers local asks that have not reached the hub yet, and the
// manager's pending cards that a runtime's working row may not show.
func (n *Node) steerBlocked(id string) bool {
	if n.hasPendingInteraction(id) || n.waitsForInput(id) || n.unrecordedSwitch(id) != nil {
		return true
	}
	if n.state != nil {
		st, _ := n.state.get(id)
		if st.PendingSwitch != nil || st.Compaction.Running() {
			return true
		}
	}
	return n.runtimes != nil && n.runtimes.compacting(id)
}

// One interrupt, then wait for positive evidence of settlement. Only the
// caller sends the message, through its ordinary send and receipt path.
func interruptForSteer(ctx context.Context, interrupt func(context.Context) (bool, error), settled func(context.Context) bool) error {
	ok, err := steerrest.WaitInterrupt(ctx, interrupt, settled)
	if err != nil {
		return refusal("steer_interrupt_failed", i18n.T(i18n.From(ctx), "rpc-errors.steer_interrupt_failed"), nil)
	}
	if !ok {
		return refusal("steer_timeout", i18n.T(i18n.From(ctx), "rpc-errors.steer_timeout"), nil)
	}
	return nil
}

// steerRuntime returns whether the send should carry native steer. A runtime
// with no native steer must acknowledge an interrupt or publish a settled row.
func (n *Node) steerRuntime(ctx context.Context, h *runtimeConn, id string, assistant bool) (bool, error) {
	row, _ := h.row(id)
	if row.BlocksSteer() || n.steerBlocked(id) {
		return false, nil
	}
	agy := h.agent() == agyAgent
	if row.Status != proto.StatusWorking {
		// The Assistant companion owns the active prompt. Its row may still
		// describe the previous reply when it receives the follow-up.
		return assistant && agy, nil
	}
	h.mu.Lock()
	caps := h.hello.Caps
	h.mu.Unlock()
	if agy || caps.Steer {
		return true, nil
	}
	if !caps.Interrupt {
		return false, refusal("steer_interrupt_failed", i18n.T(i18n.From(ctx), "rpc-errors.steer_interrupt_failed"), nil)
	}
	return false, interruptForSteer(ctx, func(ctx context.Context) (bool, error) {
		return n.interruptRuntimeTurn(ctx, h, id, false)
	}, func(context.Context) bool {
		current, ok := h.row(id)
		return ok && steerrest.AtRest(current.Status)
	})
}

// steerPane runs under the send's input lock. Escape may put the old
// prompt back into Claude's input box, so check it again before sending.
func (n *Node) steerPane(ctx context.Context, id, pane, kind string) error {
	a, live := n.agent(id)
	if !live || a.AgentStatus != proto.StatusWorking || n.steerBlocked(id) || n.pluginCompactionLive(id, time.Now()) != nil {
		return nil
	}
	if kind == agyAgent || kind == cursorAgent {
		// These pane routes normally rely on the host's prompt check.
		// Check before pressing Escape as well.
		if err := n.checkPaneFor(ctx, pane, kind, sendOpts{readBox: true}); err != nil {
			return err
		}
	}
	err := interruptForSteer(ctx, func(ctx context.Context) (bool, error) {
		return false, n.sendKeys(ctx, pane, "esc")
	}, func(ctx context.Context) bool {
		cur, err := n.paneAgent(ctx, pane)
		return err == nil && cur != nil && steerrest.AtRest(n.liveStatus(id, *cur, time.Now()))
	})
	if err != nil {
		return err
	}
	return n.checkPaneFor(ctx, pane, kind, sendOpts{readBox: true})
}

func (n *Node) steerOutside(ctx context.Context, id string) error {
	c, ok := n.outsideClaude(id)
	if !ok || c.Status != "busy" || n.steerBlocked(id) {
		return nil
	}
	return interruptForSteer(ctx, func(ctx context.Context) (bool, error) {
		if pane := outsidePane(c); pane != "" {
			if err := n.checkPaneFor(ctx, pane, "claude", sendOpts{readBox: true}); err != nil {
				return false, err
			}
			return false, n.sendKeys(ctx, pane, "esc")
		}
		_, err := n.interruptOutside(ctx, id)
		return false, err
	}, func(context.Context) bool {
		cur, ok := n.outsideClaude(id)
		return ok && claudeBgStatus[cur.Status] == proto.StatusIdle
	})
}
