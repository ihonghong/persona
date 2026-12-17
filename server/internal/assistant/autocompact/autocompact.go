package autocompact

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Automatic idle compaction of tracked conversations, as the manager runs it: the
// input and turn ends it notes, when it tries, what holds a conversation back (its session row, queued relays, a
// meeting turn, a pending question or interaction) and the node calls it makes. The policy, the transcript-load
// evaluation and the per-session state live in internal/assistant/maincompact; the root's main_auto_compact.go reads
// the settings for it (Host.Settings).

// bookHost is maincompact's Host over the component: what the book asks while it tries a compaction.
type bookHost struct {
	c *Component
}

var _ maincompact.Host = bookHost{}

func (h bookHost) ReadSession(ctx context.Context, ref maincompact.Ref) (proto.Session, bool) {
	return h.c.host.ReadSession(ctx, ref.Machine(), ref.Session())
}

func (h bookHost) SessionIdle(ref maincompact.Ref, sess proto.Session, policy maincompact.Policy, ignoreQueuedRelays bool) bool {
	return h.c.mainAutoCompactSessionIdle(ref.Machine(), sess, policy, ignoreQueuedRelays)
}

func (h bookHost) ProbeItems(ctx context.Context, ref maincompact.Ref, limit int) ([]proto.Item, error) {
	return probeItems(ctx, ref, limit, h.c.host.Call)
}

func probeItems(ctx context.Context, ref maincompact.Ref, limit int, call func(context.Context, string, string, any, any) error) ([]proto.Item, error) {
	pctx, cancel := context.WithTimeout(ctx, maincompact.DefaultProbeTimeout)
	defer cancel()
	var res struct {
		Items []proto.Item `json:"items"`
	}
	params := map[string]any{"session_id": ref.Session(), "limit": limit, "lazy_images": true}
	if err := call(pctx, ref.Machine(), assistantwire.DeviceSessionItems, params, &res); err != nil {
		return nil, err
	}
	return res.Items, nil
}

func (h bookHost) Compact(ctx context.Context, ref maincompact.Ref) error {
	return h.c.host.Call(ctx, ref.Machine(), assistantwire.DeviceAssistantCompact, map[string]any{"session_id": ref.Session(), "compact_origin": "auto"}, nil)
}

func (h bookHost) Logf(format string, args ...any) {
	h.c.host.Logf(format, args...)
}

// NoteInput records that new input was accepted for (machine, sid) so a settled idle check
// racing an in-flight user or relayed send does not interrupt it.
func (c *Component) NoteInput(machine, sid string) {
	if machine == "" || sid == "" {
		return
	}
	if c.host.Settings(context.Background()).role(machine, sid) == "" {
		return
	}
	c.book.NoteInput(maincompact.NewRef(machine, sid))
}

// NoteTurnEnded records that a tracked conversation's turn finished so settled and delayed-export
// idle checks know when the turn ended.
func (c *Component) NoteTurnEnded(ctx context.Context, machine, sid string) {
	if c.host.Settings(ctx).role(machine, sid) == "" {
		return
	}
	c.book.NoteTurnEnded(maincompact.NewRef(machine, sid))
}

// ObserveSessions observes machine's session list for the tracked conversations sids on it
// (the root's mainAutoCompactSessions names them): tracking compaction completions, native context drops, and delayed
// token/rev exports arriving shortly after a turn ends.
func (c *Component) ObserveSessions(ctx context.Context, machine string, sids []string, list []proto.Session) {
	// Resolve the whole catalog in one inventory pass. Preserve the book's first match.
	rows := make(map[string]int, len(list))
	for i := len(list) - 1; i >= 0; i-- {
		rows[list[i].SessionID] = i
	}
	for _, sid := range sids {
		i, found := rows[sid]
		if !found {
			continue
		}
		compactionFinished, scheduleDelayed := c.book.ObserveSessions(maincompact.NewRef(machine, sid), list[i:i+1])
		if compactionFinished {
			c.host.SchedulePendingSupervision()
		}
		if h, ok := c.host.(auditHost); ok {
			ref := maincompact.NewRef(machine, sid)
			if since, ready := c.book.TakeAudit(ref); ready {
				go c.audit(context.WithoutCancel(ctx), ref, h, since)
			}
		}
		if scheduleDelayed {
			c.Schedule(context.WithoutCancel(ctx), c.mainAutoCompactDelayedSettled, machine, sid)
		}
	}
}

// Schedule schedules settled for machine's session sid. With assistant.main_auto_compact_turn_end
// off (the default), it matches the root's afterSettle exactly. When enabled, it caps the wait at turnEndDelay so an
// over-threshold main conversation compacts shortly after turn end instead of waiting a full DoneDelayMS window.
func (c *Component) Schedule(ctx context.Context, settled func(context.Context, string, string), machine, sid string) {
	c.book.Schedule(c.host.SettleDelay(ctx), c.host.Settings(ctx).policy.TurnEnd(), func() {
		settled(ctx, machine, sid)
	})
}

func (c *Component) mainAutoCompactDelayedSettled(ctx context.Context, machine, sid string) {
	c.book.ClearDelayedScheduled(maincompact.NewRef(machine, sid))
	c.TurnSettled(ctx, machine, sid)
}

// BeforeRelay is the root's maybeCompactMainBeforeRelay for a preemptible relay to machine's session sid: whether
// the relay should wait behind automatic compaction when assistant.main_auto_compact_turn_end is enabled. It returns
// the fallback retry delay, whether the caller should hold delivery while compaction runs, and whether compaction is
// tracked in-flight on the manager (so a fast completion racing queue unlock can trigger an immediate re-drain).
func (c *Component) BeforeRelay(ctx context.Context, machine, sid string) (time.Duration, bool, bool) {
	v := c.host.Settings(ctx)
	if !v.policy.TurnEnd() || !v.policy.Enabled() || v.role(machine, sid) == "" {
		return 0, false, false
	}
	hold, tracked := c.tryMainAutoCompact(ctx, machine, sid, true)
	if !hold {
		return 0, false, false
	}
	return c.book.RelayWait(), true, tracked
}

// TurnSettled evaluates whether a tracked conversation
// exceeds compaction thresholds and, if so, silently invokes assistant.compact on its node.
func (c *Component) TurnSettled(ctx context.Context, machine, sid string) {
	_, _ = c.tryMainAutoCompact(ctx, machine, sid, false)
}

func (c *Component) tryMainAutoCompact(ctx context.Context, machine, sid string, ignoreQueuedRelays bool) (hold, tracked bool) {
	v := c.host.Settings(ctx)
	role := v.role(machine, sid)
	if !v.policy.Enabled() || role == "" {
		return false, false
	}
	policy := v.policy
	if role != "main" {
		policy = policy.WithTag(role)
	}
	return c.book.TryCompact(ctx, bookHost{c: c}, maincompact.NewRef(machine, sid), policy, ignoreQueuedRelays)
}

func (c *Component) mainAutoCompactSessionIdle(machine string, sess proto.Session, policy maincompact.Policy, ignoreQueuedRelays bool) bool {
	if !maincompact.SessionRowIdle(sess, c.host.BackgroundRunning(sess)) {
		return false
	}
	if !ignoreQueuedRelays {
		if policy.TurnEnd() {
			if c.host.HasNonPreemptibleQueuedRelay(sess.SessionID) {
				return false
			}
		} else if c.host.QueuedFor(sess.SessionID) > 0 {
			return false
		}
	}
	return !c.host.MeetingTurnNow(machine, sess.SessionID) && !c.HasPendingInteraction(machine, sess.SessionID)
}

// HasPendingInteraction is whether a question or a fleet interaction from machine's session sid, or folded under it,
// waits for an answer.
func (c *Component) HasPendingInteraction(machine, sid string) bool {
	matches := func(ix proto.Interaction) bool {
		if ix.SessionID == sid && (ix.MachineID == "" || ix.MachineID == machine) {
			return true
		}
		foldedMachine := ix.FoldedUnderMachineID
		if foldedMachine == "" {
			foldedMachine = ix.MachineID
		}
		return ix.FoldedUnder == sid && (foldedMachine == "" || foldedMachine == machine)
	}
	for _, ix := range c.host.PendingQuestions() {
		if matches(ix) {
			return true
		}
	}
	if c.host.FleetOn() {
		for _, ix := range c.host.PendingInteractions() {
			if matches(ix) {
				return true
			}
		}
	}
	return false
}
