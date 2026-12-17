package convswitch

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Intent authorizes one automatic switch from a specific route. Only the
// selected candidate is journaled, so a queued operation cannot retarget.
// Each policy supplies its own trigger evidence and recovery conditions.
type Intent struct {
	scope      assistantwire.SessionRef
	expected   models.ConversationExecution
	epoch      int64
	candidates []models.ConversationExecution
	createdAt  time.Time
	fallback   *ConversationSwitchFallback
	machine    *ConversationSwitchMachineFallback
	rotation   *ConversationSwitchAutoFresh
	firstTurn  bool
}

// LimitIntent confines the ordered alternatives to the original machine.
func LimitIntent(source ConversationSwitchItem, names []string, now time.Time, fb ConversationSwitchFallback) Intent {
	before := source.Before
	q := Intent{scope: source.operation().ref, expected: before, epoch: source.ExpectedEpoch,
		createdAt: now.UTC(), fallback: &fb, firstTurn: true}
	for _, name := range names {
		if name == before.Launcher {
			continue
		}
		target := models.ConversationExecution{Machine: before.Machine, Launcher: name, PermissionMode: cmp.Or(before.PermissionMode, "default")}
		if proto.IsAgyAccountLauncher(before.Launcher) && proto.IsAgyAccountLauncher(name) {
			target.Model = before.Model
		}
		q.candidates = append(q.candidates, target)
	}
	return q
}

// MachineIntent authorizes a handoff only to a listed backup. A candidate's
// launcher is resolved on its own computer, in the owner's preference order.
func MachineIntent(source ConversationSwitchItem, backups []string, now time.Time, outage ConversationSwitchMachineFallback) Intent {
	q := Intent{scope: source.operation().ref, expected: source.Before, epoch: source.ExpectedEpoch, createdAt: now.UTC(), machine: &outage}
	for _, name := range backups {
		if name != source.Before.Machine {
			q.candidates = append(q.candidates, models.ConversationExecution{Machine: name, PermissionMode: cmp.Or(source.Before.PermissionMode, "default")})
		}
	}
	return q
}

// FreshIntent keeps the exact execution and requires a new segment without synthetic input.
func FreshIntent(source ConversationSwitchItem, now time.Time, rotation ConversationSwitchAutoFresh) Intent {
	target := source.Before
	target.PermissionMode = cmp.Or(target.PermissionMode, "default")
	return Intent{scope: source.operation().ref, expected: source.Before, epoch: source.ExpectedEpoch,
		createdAt: now.UTC(), candidates: []models.ConversationExecution{target}, rotation: &rotation}
}

// SubmitIntent checks candidates in policy order outside the book transaction.
// Admission pins the operation and its before-image before any session mutation.
func (c *Component) SubmitIntent(ctx context.Context, state *ConversationSwitchState, q Intent, resolve func(*models.ConversationExecution) error) error {
	if Pending(*state, q.scope.MachineID, q.scope.SessionID) {
		return db.ErrConversationSwitchBusy
	}
	var skipped []string
	for _, target := range q.candidates {
		if q.rotation == nil {
			if err := resolve(&target); err != nil {
				skipped = append(skipped, cmp.Or(target.Launcher, target.Machine)+": "+err.Error())
				continue
			}
		}
		item := ConversationSwitchItem{Machine: q.scope.MachineID, ConversationID: q.scope.SessionID,
			ExpectedEpoch: q.epoch, Before: q.expected, Target: target, FreshSegment: q.rotation != nil, OperationID: randomHex(16), Outcome: Queued}
		b := ConversationSwitchBatch{ID: randomHex(16), CreatedAt: q.createdAt, Items: []ConversationSwitchItem{item}, FirstTurn: q.firstTurn, AutoFresh: q.rotation}
		if q.fallback != nil {
			fb := *q.fallback
			fb.ContinueID = "limit-fallback:" + b.ID
			b.Fallback = &fb
		}
		if q.machine != nil {
			mf := *q.machine
			mf.TargetMachine = target.Machine
			b.MachineFallback = &mf
		}
		if err := c.Submit(ctx, state, b); err != nil {
			return err
		}
		c.host.Logf("automatic switch %s: %s → %s", b.ID, item.Before.Launcher, target.Launcher)
		return c.Advance(ctx, state)
	}
	return fmt.Errorf("no eligible launcher (%s)", cmp.Or(strings.Join(skipped, "; "), "none listed but its own"))
}

// QueueLimitReturn stages both sides on the policy snapshot. progressEdit
// merges them with the successful forward step in one settings update.
func (state *ConversationSwitchState) QueueLimitReturn(forward *ConversationSwitchBatch, item ConversationSwitchItem, now time.Time) {
	item.OperationID, item.Outcome = randomHex(16), Queued
	back := ConversationSwitchBatch{ID: randomHex(16), RestoreOf: forward.ID, CreatedAt: now.UTC(), Items: []ConversationSwitchItem{item}, FirstTurn: true}
	forward.Fallback.Done, forward.Fallback.RestoreBatch = true, back.ID
	state.Batches = append(state.Batches, back)
}

// LimitFallbackRecheck: how long a restore waits again while its original launcher still shows a failure with no later
// reset known, or its plan could not be read.
const LimitFallbackRecheck = 15 * time.Minute

func (c *Component) AgyFallbackHandoffPending(ctx context.Context, machine, sid string, epoch int64) bool {
	state, _, err := c.Load(ctx)
	if err != nil {
		return false
	}
	for _, batch := range state.Batches {
		if batch.Fallback == nil || batch.Fallback.Done || batch.Fallback.Continued || len(batch.Items) != 1 {
			continue
		}
		item := batch.Items[0]
		if item.Machine == machine && item.ConversationID == sid && proto.IsAgyAccountLauncher(item.Before.Launcher) &&
			((item.Outcome == Queued || item.Outcome == Switching) && item.ExpectedEpoch == epoch ||
				(item.Outcome == Switching || item.Outcome == Switched) && item.EpochAfter() == epoch) {
			return true
		}
	}
	return false
}

func (state ConversationSwitchState) LimitFallbackBlocked(machine, sid string, now, failedAt time.Time) string {
	for _, batch := range state.Batches {
		if batch.Fallback == nil || len(batch.Items) != 1 || batch.Items[0].Machine != machine || batch.Items[0].ConversationID != sid {
			continue
		}
		refused := batch.Items[0].Outcome == Refused
		switch {
		case !batch.Fallback.Done && !refused:
			return "already on a backup launcher, or about to be"
		case refused && !failedAt.IsZero() && batch.Fallback.FailedTurnAt.Equal(failedAt):
			return "a backup launcher could not take this failed turn"
		case refused && now.Before(batch.Fallback.ResetsAt):
			return "a backup launcher could not take it for this limit: it waits for the reset"
		}
	}
	return ""
}

// ConversationSwitchFallback marks a backup launcher batch with one stopped conversation.
type ConversationSwitchFallback struct {
	// PickRevision is the one write this operation may make from its planned
	// choice. Zero is a legacy batch without proof of ownership.
	PickRevision int64 `json:"pick_revision,omitempty"`
	// ResetsAt is the quota reset reported by the stopped turn, or zero for a gateway failure.
	ResetsAt time.Time `json:"resets_at"`
	// RestoreAt is when to recheck the original launcher for a return.
	RestoreAt time.Time `json:"restore_at"`
	// FailedTurnAt fences a model-route or gateway fallback to its failed turn, including a refused switch or a queued replay.
	FailedTurnAt time.Time `json:"failed_turn_at,omitzero"`
	// ReturnRepeats counts quick recurrences after automatic returns.
	ReturnRepeats int `json:"return_repeats,omitempty"`
	// Continued stops further sends after actual or possible delivery, an earlier
	// input, or exhaustion of the confirmed non-delivery budget.
	ContinueID    string `json:"continue_id"`
	Continued     bool   `json:"continued,omitempty"`
	ContinueTries int    `json:"continue_tries,omitempty"`
	// RestoreBatch is the batch that restores this one, once made. Done: nothing more to do (restore made, nothing
	// moved, or nothing left to restore).
	RestoreBatch string `json:"restore_batch,omitempty"`
	Done         bool   `json:"done,omitempty"`
}

// ConversationSwitchMachineFallback marks a batch opened by automatic cross-machine failover.
type ConversationSwitchMachineFallback struct {
	SourceMachine string    `json:"source_machine"`
	OfflineSince  time.Time `json:"offline_since,omitzero"`
	History       string    `json:"history,omitempty"`
	TailSeq       int       `json:"tail_seq,omitempty"`
	TargetMachine string    `json:"target_machine"`
	Drained       bool      `json:"drained,omitempty"`
}

// ConversationSwitchAutoFresh marks a rotation initiated by idle policy or a failed compaction.
type ConversationSwitchAutoFresh struct {
	SourceSession string     `json:"source_session,omitempty"`
	Revision      int64      `json:"revision,omitempty"`
	ActivityAt    time.Time  `json:"activity_at,omitzero"`
	Compactions   int        `json:"compactions,omitempty"`
	Items         int        `json:"items,omitempty"`
	SettledAt     time.Time  `json:"settled_at,omitzero"`
	Reason        string     `json:"reason,omitempty"`
	Settled       bool       `json:"settled,omitempty"`
	CompactionAt  *time.Time `json:"compaction_at,omitempty"`
}

// A return must still own the successful forward choice, including when a
// later selection has exactly the same execution and epoch.
func (s SwitchSnapshot) ownsFallback(ctx context.Context, m SwitchModels, state *ConversationSwitchState, forwardID string) bool {
	b := state.batch(forwardID)
	if b == nil || b.Fallback == nil || len(b.Items) != 1 || b.Fallback.PickRevision == 0 {
		return false
	}
	item := b.Items[0]
	return item.Outcome == Switched && item.Phase == "accepted" && item.operation().ref == s.logical &&
		item.OperationID != "" && item.OperationID == s.pick.OperationID && item.Level == s.pick.Level &&
		item.EpochAfter() == s.epoch && s.pick.Epoch == s.epoch && s.pick.SegmentID == s.segment &&
		s.pick.Revision == b.Fallback.PickRevision && m.SameExecutionNow(ctx, s.execution, item.Target)
}

// limitFallbackPending: a fallback batch still has its continuation to hand over, which no item state shows.
func limitFallbackPending(state ConversationSwitchState) bool {
	for _, b := range state.Batches {
		if fb := b.Fallback; fb != nil && !fb.Done && !fb.Continued && len(b.Items) == 1 &&
			(b.Items[0].Outcome == Switching || b.Items[0].Outcome == Switched) {
			return true
		}
	}
	return false
}

// Deadline bounds admission even when a repeated return is backed off longer.
func (fb ConversationSwitchFallback) Deadline(created time.Time) time.Time {
	if !fb.FailedTurnAt.IsZero() {
		return created.Add(LimitFallbackRecheck).UTC()
	}
	return fb.ResetsAt
}

// limitFallbackDue is the earliest restore or queued-switch deadline, or zero when none waits.
func limitFallbackDue(state ConversationSwitchState) time.Time {
	var due time.Time
	for _, b := range state.Batches {
		fb := b.Fallback
		if fb == nil || fb.Done || len(b.Items) != 1 {
			continue
		}
		at := fb.RestoreAt
		if b.Items[0].Outcome == Queued {
			at = fb.Deadline(b.CreatedAt)
		}
		if due.IsZero() || at.Before(due) {
			due = at
		}
	}
	return due
}
