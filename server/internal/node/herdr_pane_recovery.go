package node

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// #19711: a classic herdr server can stay alive (its socket answers) while its pane/layout state is stale — herdr
// answers pane_not_found for panes the node still tracks and, in the reported recurrence, even for the fresh pane a
// start just created and typed into. Until the owner restarts herdr by hand every new Agent start on that computer
// fails with a raw "run launcher: pane_not_found" and the node's inventory keeps the ghost panes.
//
// The start wrapper below gives that state one bounded, model-free self-recovery:
//  1. a strict fresh inventory snapshot resyncs the node's layout/agent rows with what herdr actually has (the same
//     proof the stop/retire path uses in confirmHerdrPaneGone);
//  2. the classic herdr server is recycled once (server.stop + the existing startHerdr readiness path), serialized
//     by herdrStarter.mu and rate-limited so concurrent failing starts share one recycle instead of storming;
//  3. the whole start runs again into a fresh tab.
//
// Anything that is not a classic-herdr pane_not_found (other engines, named sessions' clients, pane_send_failed,
// context cancellation) is returned unchanged. A secret-ticket start is never retried here: its ticket is reserved
// once and consumed by the first attempt's launch, so a second start would fail the ticket guard; the caller gets
// the original error and approves a fresh ticket. If recovery itself fails, the start is refused with a localized
// engine_missing/herdr_degraded message that tells the owner to restart herdr on the computer.

// herdrRecycleCooldown bounds how often the node recycles the same herdr server for pane_not_found recovery. The
// first recycle is immediate; a concurrent or repeated failure inside the window assumes a recycle already happened
// and lets the start retry against the recovered server.
var herdrRecycleCooldown = 30 * time.Second

// herdrPaneNotFound reports whether a start/terminal error is herdr's pane_not_found code, unwrapping the
// "run launcher:" / host.Mark / rpc.Error layers the start path wraps it in.
func herdrPaneNotFound(err error) bool {
	return herdr.IsPaneNotFound(err)
}

// herdrClassicStartHost resolves the host a start in ctx would use and confirms it is the classic herdr host (not
// herdr-core, Orca or a runtime). The recovery only recycles the classic default server.
func (n *Node) herdrClassicStartHost(ctx context.Context) (*herdrHost, bool) {
	launch, err := n.launcherFor(n.startKind(ctx))
	if err != nil {
		return nil, false
	}
	h, ok := launch.(*herdrHost)
	if !ok || h.Client() == nil {
		return nil, false
	}
	return h, true
}

// recoverHerdrStartPane performs the resync + one serialized server recycle after a pane_not_found start failure.
// It returns nil when the start may be retried (recycle done, or a cooldown recycle already in flight/done); a
// non-nil error means recovery could not recycle the server and the caller should surface the actionable refusal.
func (n *Node) recoverHerdrStartPane(ctx context.Context, h *herdrHost) error {
	// Bounded, detached from the caller's cancellation: a hub that gave up waiting must not leave the node's
	// herdr half-recycled (same WithoutCancel pattern as closeNewTab/abandonStart cleanup).
	rcctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()

	// 1. Resync the node's own inventory from a guaranteed-fresh snapshot. This drops ghost pane rows and is the
	// same strict proof the retire path uses; a failure here is logged but does not block the recycle, which is the
	// actual fix for a server whose layout state is inconsistent.
	if err := n.refreshHostForPaneStrict(rcctx, h, ""); err != nil {
		n.logf("herdr pane recovery: strict inventory refresh failed: %v", err)
	}

	// 2. One rate-limited, serialized recycle of the classic server.
	n.hstart.mu.Lock()
	if flight := n.hstart.recycle; flight != nil {
		n.hstart.mu.Unlock()
		n.logf("herdr pane recovery: a recycle is already in flight; waiting for it before retrying the start")
		select {
		case <-flight.done:
			return flight.err
		case <-rcctx.Done():
			return rcctx.Err()
		}
	}
	if !n.hstart.lastRecycle.IsZero() && time.Since(n.hstart.lastRecycle) < herdrRecycleCooldown {
		n.hstart.mu.Unlock()
		n.logf("herdr pane recovery: a recycle happened within %s; waiting for the server and retrying the start", herdrRecycleCooldown)
		// A recent recovery already recycled the server; wait briefly for its socket to answer before retrying.
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			if herdrAlive(rcctx, h.Client().Socket) {
				return nil
			}
			select {
			case <-rcctx.Done():
				return rcctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
		}
		return errors.New("herdr pane recovery: recycled server did not answer within 15s")
	}
	flight := &herdrRecycleFlight{done: make(chan struct{})}
	n.hstart.recycle = flight
	n.hstart.mu.Unlock()

	recycleErr := errors.New("herdr pane recovery aborted")
	defer func() {
		flight.err = recycleErr
		n.hstart.mu.Lock()
		if recycleErr == nil {
			n.hstart.lastRecycle = time.Now().UTC()
		}
		if n.hstart.recycle == flight {
			n.hstart.recycle = nil
		}
		n.hstart.mu.Unlock()
		close(flight.done)
	}()

	if err := h.Client().ServerStop(rcctx); err != nil {
		recycleErr = fmt.Errorf("stop the degraded herdr server: %w", err)
		return recycleErr
	}
	n.logf("herdr pane recovery: stopped the degraded server on %s for #19711; restarting it", h.Client().Socket)
	if err := n.startHerdr(rcctx, h, "pane_not_found start recovery (#19711)"); err != nil {
		recycleErr = fmt.Errorf("restart herdr after pane_not_found: %w", err)
		return recycleErr
	}
	// Resync again against the restarted server: herdr restores its panes on restart, and the node's cached layout
	// must reflect that before the retry opens its fresh tab. Best effort — the retry addresses the new pane directly.
	if err := n.refreshHostForPaneStrict(rcctx, h, ""); err != nil {
		n.logf("herdr pane recovery: post-restart inventory refresh failed: %v", err)
	}
	n.logf("herdr pane recovery: herdr server is back on %s; the start will be retried", h.Client().Socket)
	recycleErr = nil
	return nil
}

// herdrDegradedRefusal builds the owner-facing, localized refusal for a herdr start that could not be recovered.
// The raw cause (and the recovery error) stay in data.detail for the hub's details/logs; the message names herdr and
// the one action that always clears the degraded state: restart herdr on the computer.
func herdrDegradedRefusal(ctx context.Context, cause error, recoveryErr error) error {
	detail := cause.Error()
	if recoveryErr != nil {
		detail += "; recovery: " + recoveryErr.Error()
	}
	return refusal(engineMissing,
		i18n.T(i18n.From(ctx), "rpc-errors.engine_herdr_degraded", i18n.Args{"engine": proto.EngineNames[proto.EngineHerdr]}),
		map[string]any{
			"engine": proto.EngineHerdr,
			"reason": "herdr_degraded",
			"detail": detail,
		})
}

// startWithHerdrRecovery wraps the single start implementation with the #19711 one-shot herdr pane_not_found
// recovery. All entry points (RPC session.start, async starts, engine switches, launcher refresh) call n.start, so
// the retry covers Claude, Codex, work-agent and other-agent starts alike.
func (n *Node) start(ctx context.Context, cwd, launcher, prompt, resume, workspaceID, mode, effort, tabName, newID, agentType string, options ...modelExecution) (*proto.Session, error) {
	s, err := n.startOnce(ctx, cwd, launcher, prompt, resume, workspaceID, mode, effort, tabName, newID, agentType, options...)
	if err == nil || !herdrPaneNotFound(err) {
		return s, err
	}
	// A secret ticket is single-use and reserved inside the first attempt; retrying would fail the ticket guard.
	if executionOption(options).SecretTicket != "" {
		return s, err
	}
	// A qualified workspace ("@<named-session>:…") routes the failing pane to a named herdr server, not the
	// default one this recovery recycles; recycling the default server would disrupt the user's main working set
	// without fixing the named session. Leave such starts on the existing error path.
	if session, _ := herdr.SplitID(workspaceID); session != "" {
		return s, err
	}
	h, ok := n.herdrClassicStartHost(ctx)
	if !ok {
		// The pane_not_found came from a non-classic host (herdr-core/Orca/...): no classic-server recycle applies.
		return s, err
	}
	// With herdr_autostart off the owner runs herdr themselves and the node must never stop/restart their server
	// (documented contract: "herdr stays down after `herdr server stop`", node does not restart it; ARK r1 P2 on
	// #19991). Do not recycle; return the actionable degraded refusal so the owner restarts herdr manually.
	if n.hstart.off.Load() {
		n.logf("start %s: herdr pane_not_found but herdr_autostart is off; leaving the owner-managed server untouched", newID)
		return nil, herdrDegradedRefusal(ctx, err, errors.New("herdr automatic start is disabled; restart herdr on this computer manually"))
	}
	n.logf("start %s: herdr pane_not_found on the start path; attempting one resync+recycle recovery (#19711)", newID)
	if rerr := n.recoverHerdrStartPane(ctx, h); rerr != nil {
		n.logf("herdr pane recovery failed: %v (start error: %v)", rerr, err)
		return nil, herdrDegradedRefusal(ctx, err, rerr)
	}
	return n.startOnce(ctx, cwd, launcher, prompt, resume, workspaceID, mode, effort, tabName, newID, agentType, options...)
}
