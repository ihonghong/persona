package relaypriority

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardreceipt"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

type a2aTurnView struct {
	echo, current, closed, interrupted, failed bool
	reply, end                                 string
}

func a2aItemPrefix(id string) string {
	if i := strings.LastIndexByte(id, '#'); i > 0 {
		return id[:i]
	}
	return ""
}

func isA2AUserInput(item proto.Item) bool {
	return item.Role == "user" && item.Kind != proto.KindToolResult && item.ToolUseID == ""
}

func sameA2AInputPart(opening, cur proto.Item) bool {
	if !isA2AUserInput(cur) || cur.Queued != opening.Queued || cur.Wake || cur.Injected != nil {
		return false
	}
	op, cp := a2aItemPrefix(opening.ID), a2aItemPrefix(cur.ID)
	if opening.Seq > 0 || cur.Seq > 0 {
		if opening.Seq <= 0 || cur.Seq != opening.Seq {
			return false
		}
		if op != "" && cp != "" && op != cp {
			return false
		}
	} else if op == "" || op != cp || opening.ID == cur.ID {
		return false
	}
	if cur.ClientMsgID != "" {
		return cur.ClientMsgID == opening.ClientMsgID
	}
	if cur.Kind != proto.KindImage || prompts.RelayMessageID(cur.Text) != "" {
		return false
	}
	curSrc := prompts.ItemSource(cur)
	if curSrc == nil {
		return true
	}
	openingSrc := prompts.ItemSource(opening)
	return openingSrc != nil && *curSrc == *openingSrc
}

// a2aTurn binds only the exchange after the exact input. A completed older exchange can be recovered after restart
// if the transcript closed that turn.
func a2aInputStart(items []proto.Item, id string) int {
	start := -1
	for i, item := range items {
		user := isA2AUserInput(item)
		if user || item.Wake || item.Injected != nil {
			if user && (item.ClientMsgID == id || prompts.RelayMessageID(item.Text) == id) {
				start = i
			}
		}
	}
	return start
}

// A delegated answer is a tool-side notice in the open turn. If it
// arrived after the native close, preserve that close and ignore any later
// acknowledgement. Other notices and real user messages remain boundaries.
func a2aBoundary(items []proto.Item, i int, episode bool) bool {
	item := items[i]
	if cardreceipt.IsAttribution(item) {
		// Late receipts are distinguishable only when the engine emits a native turn end or interruption.
		key, _ := transcript.LastTurnEnd(items[:i])
		return key != ""
	}
	return isA2AUserInput(item) || !episode && (item.Wake || item.Injected != nil)
}

func a2aEnd(items []proto.Item, start int, episode bool) int {
	i := start + 1
	for i < len(items) && sameA2AInputPart(items[start], items[i]) {
		i++
	}
	for ; i < len(items); i++ {
		if a2aBoundary(items, i, episode) {
			return i
		}
	}
	return len(items)
}

func a2aTurn(items []proto.Item, id string) a2aTurnView {
	start := a2aInputStart(items, id)
	if start < 0 {
		return a2aTurnView{}
	}
	end := a2aEnd(items, start, false)
	return a2aReadTurn(items[start:end], end == len(items))
}

// a2aEpisodeCurrent reports whether the task input remains the latest owner-authored episode. Tool results and
// system Wake notices do not start a new owner episode, so an agent can raise a second permission after a background
// update. A delegated receipt stays in the open episode. A new user request ends it.
func a2aEpisodeCurrent(items []proto.Item, id string) bool {
	start := a2aInputStart(items, id)
	return start >= 0 && a2aEnd(items, start, true) == len(items)
}

func a2aReadTurn(items []proto.Item, current bool) a2aTurnView {
	end, _ := transcript.LastTurnEnd(items)
	out := a2aTurnView{echo: true, current: current, closed: end != "", end: end}
	for _, item := range items {
		if item.Role == "assistant" && item.Kind == proto.KindText && !item.Narration && item.Text != "" {
			if item.IsError {
				out.failed = true
				continue
			}
			out.failed = false
			out.reply = ReplyText(item.Text)
		}
		if out.closed && item.ID == end && item.Kind == proto.KindNotice && item.Text == transcript.InterruptedNotice {
			out.interrupted = true
		}
	}
	return out
}

// TurnEcho reports whether the exact delivered input is present in the transcript.
func TurnEcho(items []proto.Item, id string) bool { return a2aTurn(items, id).echo }

// TurnAnswer returns a closed/current answer turn unless the user interrupted it.
func TurnAnswer(items []proto.Item, id string) (string, bool) {
	turn := a2aTurn(items, id)
	if !turn.echo || turn.interrupted || !turn.current && !turn.closed {
		return "", false
	}
	return turn.reply, true
}

// AuthCardIDs links pending cards to tool calls from the task's own turn. Cards without a matching ToolUseID stay
// unscoped rather than risking attribution of an unrelated conversation card's result to this task.
func AuthCardIDs(items []proto.Item, inputID string, cards []proto.Interaction) []string {
	start := a2aInputStart(items, inputID)
	if start < 0 {
		return nil
	}
	end := a2aEnd(items, start, false)
	tools := make(map[string]bool)
	for _, item := range items[start:end] {
		if item.ToolUseID != "" {
			tools[item.ToolUseID] = true
		}
	}
	var ids []string
	for _, card := range cards {
		if card.ToolUseID != "" && tools[card.ToolUseID] {
			ids = append(ids, card.ID)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// ShouldCaptureAuthCards permits ID capture only on entry into auth, plus one legacy backfill for an auth task that
// has not captured yet. Later unrelated turns must not expand the set.
func ShouldCaptureAuthCards(previous, next string, captured bool) bool {
	return next == "auth_required" && previous != "auth_required" || previous == "auth_required" && !captured
}

// AuthCardsPending reports whether one of the task's recorded cards is still listed as pending.
func AuthCardsPending(ids []string, cards []proto.Interaction) bool {
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	for _, card := range cards {
		if wanted[card.ID] {
			return true
		}
	}
	return false
}

func approvalContinuation(items []proto.Item, inputID string, ids []string) (a2aTurnView, string, bool) {
	if len(ids) == 0 {
		return a2aTurnView{}, "", false
	}
	start := a2aInputStart(items, inputID)
	begin := start + 1
	if start < 0 {
		// The four-exchange page may have dropped the original input during a long approval wait. Recorded IDs are
		// already task-scoped, so their result remains identifiable anywhere in the page.
		begin = 0
	}
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	found, state := -1, ""
	for i := begin; i < len(items); i++ {
		if !isA2AUserInput(items[i]) {
			continue
		}
		id, approvalState := prompts.ApprovalResultIdentity(items[i].Text)
		if id != "" && wanted[id] {
			found, state = i, approvalState
			break
		}
	}
	if found < 0 {
		return a2aTurnView{}, "", false
	}
	approvalID := items[found].ID
	segmentStart := found
	interveningInput := false
	for i := found + 1; i < len(items); i++ {
		item := items[i]
		if a2aBoundary(items, i, false) {
			interveningInput = true
		}
		end := item.Kind == "turn_duration" || item.Kind == proto.KindNotice && item.Text == transcript.InterruptedNotice
		if !end {
			continue
		}
		uid := ""
		if item.TurnDuration != nil {
			uid = item.TurnDuration.UserItemID
		}
		if uid != "" {
			// Native turn association is authoritative even when an owner message was absorbed mid-turn. A different
			// user item's close belongs to an unrelated turn and must not supply this task's result.
			if approvalID != "" && uid == approvalID {
				return a2aReadTurn(items[segmentStart:i+1], i == len(items)-1), state, true
			}
			segmentStart, interveningInput = i+1, false
			continue
		}
		if !interveningInput {
			// Older runtimes without UserItemID remain usable only until another input boundary makes attribution ambiguous.
			return a2aReadTurn(items[segmentStart:i+1], i == len(items)-1), state, true
		}
		segmentStart, interveningInput = i+1, false
	}
	// An unrelated later turn may have closed, but no evidence ties its answer to the approval result.
	return a2aTurnView{echo: true, current: true}, state, true
}

func approvalFailure(state string) (string, bool) {
	switch state {
	case "approval_denied":
		return "The approval needed for this task was denied; no fresh approved result was produced.", true
	case "approval_expired", "approval_cancelled", "approval_stale", "approval_replaced", "approval_dismissed",
		"approval_invalidated", "approval_question_invalidated":
		return "The approval needed for this task ended without an approved continuation.", true
	case "approval_failed":
		return "The approval ended with an uncertain execution outcome; inspect the target session before retrying.", true
	case "approval_consumed":
		return "The approval's one-time continuation was already consumed; inspect the target session for its outcome.", true
	default:
		return "", false
	}
}

// ObserveTask decides the next A2A working/auth state from the target's current turn. The stale fingerprint and
// clear-at timestamp persist across manager restarts. An empty state means no status event; persist says the auth
// metadata changed and must be saved even though no event is appended.
func ObserveTask(taskState, taskID, inputID string, items []proto.Item, sess proto.Session,
	attempted time.Time, eventLimit bool, storedStale string, storedClearAt time.Time,
	trackedPending bool, interactionIDs []string, confirmFor time.Duration,
) (state, text, stale string, clearAt time.Time, persist bool) {
	stale, clearAt = storedStale, storedClearAt
	captured := len(interactionIDs) > 0
	original := a2aTurn(items, inputID)
	// Session-scope pending is trusted across system Wake splits inside the same owner episode;
	// a later user line, including an injected follow-up (a2aEpisodeCurrent false), must not be absorbed.
	episodeCurrent := a2aEpisodeCurrent(items, inputID)
	approvalTurn, approvalState, hasApproval := approvalContinuation(items, inputID, interactionIDs)
	if hasApproval {
		if failure, failed := approvalFailure(approvalState); failed {
			return "failed", failure, "", time.Time{}, false
		}
	}
	turn := original
	if hasApproval {
		turn = approvalTurn
	}
	sessionPending := PendingInteraction(sess.Status, sess.State, sess.PendingInteractions)
	pending := (original.current && sessionPending) || trackedPending
	if !pending && !original.closed && episodeCurrent && sessionPending {
		// A system Wake notice can split the strict turn view while the same open owner turn is still
		// running (e.g. a second permission after the first was approved). Tool results also remain in
		// the episode; any later user line ends it. A closed segment is a later episode.
		pending = true
	}
	if pending && taskState == "auth_required" {
		key := AuthStaleKey(turn.end, turn.reply)
		if key == stale && clearAt.IsZero() {
			return "", "", stale, clearAt, false
		}
		// Track a turn that closes after the card appears without emitting another auth event.
		stale, clearAt = key, time.Time{}
		return "", "", stale, clearAt, true
	}
	if pending {
		stale, clearAt = AuthStaleKey(turn.end, turn.reply), time.Time{}
	}
	staleReply := AuthStaleReply(stale, taskID, turn.end, turn.reply)
	pageWait := captured && !turn.echo && !hasApproval
	if !pending && (staleReply || hasApproval && turn.reply == "" || pageWait) && A2AIdle(sess) && clearAt.IsZero() {
		// Measure resume grace from the first idle observation after the card clears or its result arrives, not from
		// its creation: an approval may have waited for hours before the owner answered it.
		clearAt = time.Now().UTC()
		return "", "", stale, clearAt, true
	}
	staleHold := staleReply && !clearAt.IsZero() && time.Since(clearAt) <= confirmFor
	idle := A2AIdle(sess)
	switch {
	case !pending && !hasApproval && turn.echo && !turn.closed && (!turn.current || turn.reply == "" || turn.failed) &&
		idle && time.Since(attempted) > confirmFor:
		state, text = "failed", "Persona could not find the receiving session's finished task turn."
	case !captured && !turn.echo && idle && time.Since(attempted) > confirmFor:
		state, text = "failed", "Persona could not find the receiving session's finished task turn."
	case captured && !turn.echo && idle:
		if time.Since(clearAt) > confirmFor {
			state, text = "failed", "Persona could not find the recorded approval result or a finished task turn."
		} else {
			return "", "", stale, clearAt, false
		}
	case !turn.echo:
		return "", "", stale, clearAt, false
	case eventLimit:
		state, text = "failed", "This task reached its event limit."
	case turn.interrupted:
		state, text = "failed", "The receiving session was interrupted."
	case turn.failed && turn.closed && (!turn.current || idle):
		state, text = "failed", "The receiving session reported an execution failure."
	case pending:
		state, text = "auth_required", "The receiving session is waiting for an interaction in Persona."
	case taskState == "auth_required" && sess.Status == proto.StatusWorking:
		clearAt = time.Time{}
		state, text = "working", "The receiving session resumed work."
	case turn.closed && !turn.current && turn.reply != "" && !staleReply:
		state, text = FinalReply(taskID, turn.reply)
	case !turn.current && (!staleReply || !idle || staleHold):
		// A newer turn is not attributable here; wait while active or within resume grace, then fail explicitly.
		return "", "", stale, clearAt, false
	case !turn.current && staleReply:
		state, text = "failed", "The approval interaction ended without a fresh result for this task's original turn."
	case sess.Status == proto.StatusInterrupted:
		state, text = "failed", "The receiving session was interrupted."
	case sess.Status == proto.StatusOffline && A2AStopped(sess):
		state, text = "failed", "The receiving session stopped before finishing the task."
	case idle && sess.FailureReason != "":
		state, text = "failed", "The receiving session reported an execution failure."
	case idle && turn.reply != "" && !staleReply:
		state, text = FinalReply(taskID, turn.reply)
	case hasApproval && idle && !turn.closed:
		if time.Since(clearAt) > confirmFor {
			state, text = "failed", "Persona could not attribute a finished turn to the approval result; inspect the target session."
		} else {
			return "", "", stale, clearAt, false
		}
	case staleReply && !idle:
		return "", "", stale, clearAt, false
	case staleHold:
		return "", "", stale, clearAt, false
	case staleReply:
		state, text = "failed", "The approval interaction ended before the task produced a new turn."
	case idle && turn.closed:
		state, text = "failed", "The receiving session ended its turn without a result."
	default:
		return "", "", stale, clearAt, false
	}
	if state != "working" && state != "auth_required" {
		stale, clearAt = "", time.Time{}
	}
	return state, text, stale, clearAt, false
}
