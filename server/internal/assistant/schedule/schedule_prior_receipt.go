package schedule

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedulewatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Limit the reconnect sweep separately from the retained run history.
// Each conversation uses a single TaskStateTurns read under a shared deadline.
const receiptSessionsPerConnect = 8

// receiptItemID preserves first-segment IDs and rejects malformed or nested scopes.
func receiptItemID(id string) (segment, source string, ok bool) {
	if !strings.HasPrefix(id, "segment:") {
		return "", id, id != ""
	}
	segment, source, ok = proto.ParseSegmentItemID(id)
	return segment, source, ok && !strings.HasPrefix(source, "segment:")
}

// Projection scopes the opener reference but leaves the native reply parent
// untouched. Check the scope of all three items before comparing physical IDs.
func nativeReceiptEnd(ask, answer, end proto.Item) bool {
	d := end.TurnDuration
	if d == nil || (d.UserItemID != "" && d.UserItemID != ask.ID) {
		return false
	}
	segment, _, inputOK := receiptItemID(ask.ID)
	replySegment, reply, replyOK := receiptItemID(answer.ID)
	endSegment, _, endOK := receiptItemID(end.ID)
	if !inputOK || !replyOK || !endOK || segment != replySegment || segment != endSegment {
		return false
	}
	line, _, _ := strings.Cut(reply, "#")
	switch d.Source {
	case "claude_turn_duration":
		return d.ParentUUID != "" && d.ParentUUID == line
	case "agy_turn_end":
		return d.UserItemID != "" && d.ParentUUID != "" && d.ParentUUID == line
	}
	return d.UserItemID != "" && d.ParentUUID == ""
}

// receiptTurn requires the injected run identity and a matching native end.
// A newer input owns the current session row.
func receiptTurn(items []proto.Item, r ScheduleRun) (turn []proto.Item, current bool) {
	start := -1
	for i := range items {
		it := &items[i]
		if it.Role != "user" || it.Kind != proto.KindText {
			continue
		}
		// ItemSource also recognizes an older node's leading provenance block.
		if source := prompts.ItemSource(*it); source == nil || source.ScheduleRunID != r.ID {
			continue
		}
		if start >= 0 || it.ID == "" || strings.TrimSpace(it.Text) == "" || it.TS.Before(r.At) || runInput(items[i:i+1]) != r.ID {
			return nil, false
		}
		start = i
	}
	if start < 0 {
		return nil, false
	}
	items = items[start:]
	next := slices.IndexFunc(items[1:], func(it proto.Item) bool {
		return it.Role == "user" && !it.Queued && (it.Kind == proto.KindText || it.Kind == proto.KindImage && !schedulewatch.IsToolResultMedia(it))
	})
	current = next < 0
	turn = items
	if !current {
		turn = items[:next+1]
	}
	// A checkpoint may follow the end. Keep the actual tail for stillEnded,
	// which has to compare the last visible item when this is the current run.
	proof := turn
	for len(proof) > 0 {
		it := &proof[len(proof)-1]
		if it.Role != "system" || it.Wake || it.Injected != nil || !schedulewatch.IsCompactionNotice(*it) ||
			strings.HasPrefix(it.Text, transcript.APIErrorPrefix) {
			break
		}
		proof = proof[:len(proof)-1]
	}
	if len(proof) < 3 {
		return nil, false
	}
	ask, answer, end := proof[0], proof[len(proof)-2], proof[len(proof)-1]
	if end.Kind != "turn_duration" || !nativeReceiptEnd(ask, answer, end) || end.TS.Before(ask.TS) ||
		(!answer.TS.IsZero() && (answer.TS.Before(ask.TS) || answer.TS.After(end.TS))) ||
		answer.Role != "assistant" || answer.Kind != proto.KindText || answer.Narration || strings.TrimSpace(answer.Text) == "" || transcript.ReplyPlaceholder(answer.Text) {
		return nil, false
	}
	for _, it := range proof[1 : len(proof)-1] {
		if it.Kind == "turn_duration" || it.Wake || it.Injected != nil || it.Kind == proto.KindNotice && strings.HasPrefix(it.Text, transcript.APIErrorPrefix) {
			return nil, false
		}
	}
	if runInput(turn) != r.ID || !closedRun(proto.Session{}, turn) {
		return nil, false
	}
	return turn, current
}

func recentReceipt(r ScheduleRun, now time.Time) bool {
	return r.Phase == assistantwire.ScheduleUnconfirmed && r.ID != "" && r.RefID != "" && r.MachineID != "" && r.SessionID != "" &&
		!r.DeliveryUnknown && !r.Retried && !r.At.IsZero() && !r.At.After(now) && now.Sub(r.At) <= doneKeep
}

// reconcileReceiptHistory makes at most one bounded history read for a conversation.
// No session input, notification, grants or task state drafts are replayed.
func (c *Component) reconcileReceiptHistory(ctx context.Context, runs []ScheduleRun, latest string, reconnect bool) {
	now := c.scheduleNow()
	var items []proto.Item
	for _, r := range runs {
		if !recentReceipt(r, now) || r.ID == latest {
			continue
		}
		if items == nil {
			var ok bool
			items, ok = c.taskStateItems(ctx, r.MachineID, r.SessionID)
			if !ok || len(items) == 0 {
				return
			}
		}
		turn, current := receiptTurn(items, r)
		if len(turn) == 0 || (current && !reconnect) {
			continue
		}
		text := turnAPIError(turn)
		if current {
			// A reconnect can miss the entire working-to-idle edge. Apply the
			// same live checks as ReconcileRun for a current result.
			s, ok := c.ownSession(ctx, r.MachineID, r.SessionID)
			if !ok || (s.Status != proto.StatusDone && s.Status != proto.StatusIdle) || !closedRun(s, turn) || !c.stillEnded(ctx, r.MachineID, r.SessionID, turn) {
				continue
			}
			if s.TurnError != "" {
				text = s.TurnError
			}
		}
		original := r
		if text == "" && !c.recoveredRunSuccess(ctx, r, turn) {
			continue
		}
		r.Phase = assistantwire.ScheduleSucceeded
		status := RunOK
		if text != "" {
			r.Phase = assistantwire.ScheduleFailed
			text = textfmt.Clip(textfmt.OneLine(text), 300)
			status = RunFailed
		}
		if r.Of.IsZero() {
			r.Of = r.At
		}
		if _, err := c.updateRunResult(ctx, r, status, text, false, &original, true); err != nil {
			c.host.Logf("save prior scheduled receipt %s: %v", r.ID, err)
		}
	}
}

// ReconcileMachineRuns handles a completion first observable after reconnect,
// including a manager restart with no working-to-idle edge. Keep this off the
// session-list consumer and read only recent, already dispatched conversations.
func (c *Component) ReconcileMachineRuns(ctx context.Context, machine string) {
	if machine == "" || ctx.Err() != nil || !c.host.StoreInstalled() || c.store() == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if c.host.Hello(ctx).Assistant.Standby || !c.currentWriter() {
		return
	}
	now := c.scheduleNow()
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return
	}
	var sessions []string
	pending := make(map[string][]ScheduleRun)
	for _, r := range sc.Runs {
		if r.MachineID != machine || !recentReceipt(r, now) {
			continue
		}
		if _, ok := pending[r.SessionID]; !ok {
			if len(sessions) >= receiptSessionsPerConnect {
				continue
			}
			sessions = append(sessions, r.SessionID)
		}
		pending[r.SessionID] = append(pending[r.SessionID], r)
	}
	sc.Mu.Unlock()
	for _, sid := range sessions {
		if ctx.Err() != nil || !c.currentWriter() {
			return
		}
		c.reconcileReceiptHistory(ctx, pending[sid], "", true)
	}
}
