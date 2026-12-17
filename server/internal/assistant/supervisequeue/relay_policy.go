package supervisequeue

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Relay failure classes returned by ClassifyRelayFailure.
const (
	FailureInDoubt = iota
	FailureNotNow
	FailureBusy
	FailureSetup
	FailureGone
	FailureLocal
	FailureRefused
)

// CodedCarrier is the root package's bus-wrapped coded error; the root
// implements RelayCode so code extraction can live in this leaf package.
type CodedCarrier interface{ RelayCode() string }

// ErrorCode returns err's node/hub code: a bus-wrapped coded error, else an
// rpc.Error; coded is false for a manager-local error with neither.
func ErrorCode(err error) (string, bool) {
	var ce CodedCarrier
	if errors.As(err, &ce) {
		return ce.RelayCode(), true
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code, true
	}
	return "", false
}

// IsConversationBusy reports whether err is the conversation-busy refusal that
// holds the whole conversation's queue rather than rotating around the gap.
func IsConversationBusy(err error) bool {
	code, _ := ErrorCode(err)
	return code == assistantwire.CodeConversationBusy
}

// IsSteerTimeout reports whether err is the unsettled-interrupt refusal.
func IsSteerTimeout(err error) bool {
	code, _ := ErrorCode(err)
	return code == CodeSteerTimeout
}

// Relay queue ranks returned by RelayRankIn / RelayRankInWith (lower goes first).
const (
	RankAnswer = iota
	RankDecision
	RankUrgentP0 // opt-in urgent p0 conversation_send (when Settings.UrgentRelay is enabled)
	RankUrgent   // opt-in urgent conversation_send (when Settings.UrgentRelay is enabled)
	RankReport
	RankHandover
	RankOther
)

func isExplicitInDoubtCode(code string) bool {
	return code == assistantwire.CodeAssistantInDoubt ||
		code == assistantwire.CodeChannelSendInDoubt ||
		code == "delivery_unknown"
}

// ReplyInDoubt reports whether a failed send may have landed without a clear answer.
func ReplyInDoubt(err error) bool {
	var re *rpc.Error
	if errors.As(err, &re) && isExplicitInDoubtCode(re.Code) {
		return true
	}
	if callerror.Delivered(err) == "none" {
		return false
	}
	return errors.Is(err, rpc.ErrDropped) || errors.Is(err, context.DeadlineExceeded) ||
		(re != nil && callerror.Delivered(err) == "unknown")
}

// RelayInDoubt reports whether a failed relay send may have landed in its destination conversation.
func RelayInDoubt(err error) bool {
	if errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrNotWritten) {
		return false
	}
	var re *rpc.Error
	return ReplyInDoubt(err) || errors.Is(err, rpc.ErrClosed) ||
		errors.As(err, &re) && retryableStartup(re.Code) && callerror.Delivered(err) == "yes"
}

// ClassifyRelayFailure classifies a non-nil relay send error into one of the Failure* classes.
func ClassifyRelayFailure(err error, code string, coded bool, switchingReason, machineOfflineCode, nodeClosedCode string) int {
	if RelayInDoubt(err) {
		return FailureInDoubt
	}
	if retryableStartup(code) {
		return FailureNotNow
	}
	if strings.Contains(err.Error(), "is gone") {
		return FailureGone
	}
	if errors.Is(err, apierr.ErrOffline) || errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrNotWritten) {
		return FailureNotNow
	}
	var re *rpc.Error
	if errors.As(err, &re) && re.Code == assistantwire.CodeConversationBusy {
		var status struct {
			Reason string `json:"reason"`
		}
		if json.Unmarshal(re.Data, &status) == nil && status.Reason == switchingReason {
			return FailureNotNow
		}
	}
	switch {
	case !coded:
		return FailureLocal
	case code == "not_found":
		return FailureGone
	case code == "" || code == "internal" || code == machineOfflineCode || code == devicewire.CodeNodeReconnecting || code == nodeClosedCode:
		return FailureNotNow
	case slices.Contains(RelayBusyCodes, code):
		return FailureBusy
	case slices.Contains(RelaySetupCodes, code) || ToolSetupCode(code):
		return FailureSetup
	}
	return FailureRefused
}

// SendNotTaken reports whether a failed relay send provably did not reach its conversation.
func SendNotTaken(err error, failure int, code, machineOfflineCode string) bool {
	unwritten := errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrNotWritten)
	if failure == FailureInDoubt {
		return unwritten
	}
	switch callerror.Delivered(err) {
	case "none":
		return true
	case "unknown", "yes":
		return false
	}
	switch failure {
	case FailureSetup, FailureGone:
		return true
	case FailureNotNow:
		return unwritten || errors.Is(err, apierr.ErrOffline) || code == machineOfflineCode || code == devicewire.CodeNodeReconnecting
	case FailureLocal:
		return unwritten || !errors.Is(err, context.Canceled)
	}
	return false
}

// RefusedBodyKey returns the i18n key for a permanent relay refusal notification body.
func RefusedBodyKey(tool, superviseTool, code string, runtimeRefusal bool) string {
	switch {
	case code == assistantwire.CodeSupervisionAccount:
		return "rpc-errors.assistant_supervision_account"
	case tool == superviseTool && runtimeRefusal:
		return "assistant-conversations.supervision_delivery_failed"
	case tool == superviseTool:
		return "assistant-conversations.supervision_delivery_refused"
	case runtimeRefusal:
		return "rpc-errors.assistant_supervision_runtime"
	}
	return "assistant-conversations.notice_delivery_refused"
}

// RelayMsgIDText derives the deterministic once_id for a relay delivery.
func RelayMsgIDText(to, from, tool, state string, at time.Time, text string) string {
	h := sha256.New()
	for _, part := range []string{to, from, tool, state, at.UTC().Format(time.RFC3339Nano), text} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return "relay-" + hex.EncodeToString(h.Sum(nil)[:12])
}

// DeliveryQueuedSince returns the earliest relevant timestamp for a queued delivery wait.
func DeliveryQueuedSince(triedAt, doubtedAt, queuedAt, at time.Time) time.Time {
	switch {
	case !triedAt.IsZero():
		return triedAt
	case !doubtedAt.IsZero():
		return doubtedAt
	case !queuedAt.IsZero():
		return queuedAt
	default:
		return at
	}
}

// DeliveryQueuedElapsed returns how long a queued delivery has waited since since.
func DeliveryQueuedElapsed(since, now time.Time, maxWait time.Duration) time.Duration {
	if since.IsZero() {
		return max(maxWait, 0)
	}
	if elapsed := now.Sub(since); elapsed > 0 {
		return elapsed
	}
	return 0
}

// DeliveryQueuedExpired reports whether a queued delivery wait exceeded maxWait.
func DeliveryQueuedExpired(since, now time.Time, maxWait time.Duration) bool {
	if maxWait <= 0 {
		return true
	}
	return since.IsZero() || now.Sub(since) >= maxWait
}

// DeliveryQueuedGap returns the bounded poll gap for a downstream queued delivery.
func DeliveryQueuedGap(elapsed, lookGap, maxWait time.Duration) time.Duration {
	gap := lookGap
	switch {
	case elapsed >= 5*time.Minute:
		gap = max(lookGap, time.Minute)
	case elapsed >= time.Minute:
		gap = max(lookGap, 30*time.Second)
	}
	if maxWait > 0 {
		if remaining := maxWait - elapsed; remaining > 0 && remaining < gap {
			gap = max(remaining, lookGap)
		}
	}
	return gap
}

// HoldForSession keeps supervision out of a stalled context and avoids continuing
// a request the runtime may still be holding. Recheck on the next session update.
func HoldForSession(row *proto.Session, supervision, continuation bool) bool {
	return supervision && row.TurnErrorCode == proto.TurnErrorContextStalled ||
		continuation && row.Status == proto.StatusBlocked
}

// DecisionWaiting reports whether a queued relay waits on a decision.
func DecisionWaiting(tool, state, askAnswerTool, superviseTool, noticeTool string, urgent, standalonePermission bool) bool {
	switch tool {
	case askAnswerTool:
		return true
	case superviseTool:
		return urgent
	case noticeTool:
		return state == "needs" || state == "interrupted" || state == "failed"
	}
	return standalonePermission
}

// RelayRankIn computes the queue rank of a relay message for a lead or non-lead conversation.
func RelayRankIn(tool, askAnswerTool, noticeTool, handover string, decisionWaiting, lead bool) int {
	return RelayRankInWith(tool, askAnswerTool, noticeTool, handover, decisionWaiting, lead, "", false)
}

// RelayRankInWith computes the queue rank of a relay message, placing opt-in urgent/p0
// conversation_send messages ahead of ordinary reports and normal conversation traffic when urgentRelay is on.
func RelayRankInWith(tool, askAnswerTool, noticeTool, handover string, decisionWaiting, lead bool, priority string, urgentRelay bool) int {
	switch {
	case tool == askAnswerTool:
		return RankAnswer
	case decisionWaiting:
		return RankDecision
	case urgentRelay && tool == "conversation_send" && priority == relaypriority.P0:
		return RankUrgentP0
	case urgentRelay && tool == "conversation_send" && priority == relaypriority.Urgent:
		return RankUrgent
	case tool == noticeTool:
		return RankReport
	case lead && handover != "":
		return RankHandover
	}
	return RankOther
}

// DecisionSince returns when a decision-waiting message began waiting.
func DecisionSince(decisionAt, queuedAt, at time.Time) time.Time {
	switch {
	case !decisionAt.IsZero():
		return decisionAt
	case !queuedAt.IsZero():
		return queuedAt
	}
	return at
}

// QueuedSince returns when a message entered the relay queue.
func QueuedSince(queuedAt, at time.Time) time.Time {
	if !queuedAt.IsZero() {
		return queuedAt
	}
	return at
}

// RunHold computes how long a scheduled run still waits while the owner is present.
func RunHold(spoke time.Time, hasSpoke bool, due, now time.Time, presentFor, decisionMax time.Duration) time.Duration {
	if !hasSpoke {
		return 0
	}
	until := spoke.Add(presentFor)
	if latest := due.Add(decisionMax); latest.Before(until) {
		until = latest
	}
	return max(until.Sub(now), 0)
}

// RelayHold computes the turn-gate / rate hold duration for a queued relay.
// expiredTurn is true when an active owner turn gate exceeded its safety cap and should be deleted.
func RelayHold(
	due, now time.Time,
	owner, turnActive, turnWorking, agyUnknown, failedStartWake, isExtEvent, hasSpoke bool,
	turnAt, spoke time.Time,
	turnStartWait, turnMax, presentFor time.Duration,
	decisionWaiting bool,
	decisionSince time.Time,
	decisionMax time.Duration,
	isSupervise bool,
	queuedSince time.Time,
	supervisionMax time.Duration,
) (wait time.Duration, expiredTurn bool) {
	return RelayHoldWith(
		due, now, owner, turnActive, turnWorking, agyUnknown, failedStartWake, isExtEvent, hasSpoke,
		turnAt, spoke, turnStartWait, turnMax, presentFor,
		decisionWaiting, decisionSince, decisionMax,
		isSupervise, queuedSince, supervisionMax, false, false,
	)
}

// RelayHoldWith computes the turn-gate / rate hold for a queued relay. All relay sources
// are eligible after the turn without waiting for owner silence. Existing urgent owner-turn
// protection remains in relaypriority; presence parameters remain for caller compatibility.
func RelayHoldWith(
	due, now time.Time,
	owner, turnActive, turnWorking, agyUnknown, failedStartWake, isExtEvent, hasSpoke bool,
	turnAt, spoke time.Time,
	turnStartWait, turnMax, presentFor time.Duration,
	decisionWaiting bool,
	decisionSince time.Time,
	decisionMax time.Duration,
	isSupervise bool,
	queuedSince time.Time,
	supervisionMax time.Duration,
	urgentSkips, hasOwnerQuote bool,
) (wait time.Duration, expiredTurn bool) {
	if w := due.Sub(now); !due.IsZero() && w > 0 {
		return w, false
	}
	if owner {
		return 0, false
	}
	if turnActive {
		limit := turnAt.Add(turnStartWait)
		if turnWorking {
			limit = turnAt.Add(turnMax)
		}
		if w := limit.Sub(now); w > 0 {
			if agyUnknown && failedStartWake {
				return 0, false
			}
			if urgentSkips && relaypriority.CanPreemptOwnerTurn(hasOwnerQuote) {
				return 0, false
			}
			return w, false
		}
		return 0, true
	}
	return 0, false
}

// RelayCandidate summarizes one queued message for priority/fairness selection in PickRelayIndex.
type RelayCandidate struct {
	hold        time.Duration
	stuck       bool
	owner       bool
	urgentConv  bool
	rank        int
	queuedSince time.Time
}

// NewRelayCandidate constructs a RelayCandidate for PickRelayIndex.
func NewRelayCandidate(hold time.Duration, stuck, owner, urgentConv bool, rank int, queuedSince time.Time) RelayCandidate {
	return RelayCandidate{
		hold: hold, stuck: stuck, owner: owner, urgentConv: urgentConv, rank: rank, queuedSince: queuedSince,
	}
}

// PickRelayIndex chooses the next eligible queued message index (-1 when all are held) and
// the shortest wait duration until a held message becomes eligible.
func PickRelayIndex(items []RelayCandidate, now time.Time, maxWait time.Duration, urgentRelay bool) (idx int, wait time.Duration) {
	idx = -1
	stuck := -1
	for j, m := range items {
		if m.hold > 0 {
			if wait == 0 || m.hold < wait {
				wait = m.hold
			}
			continue
		}
		if m.stuck && stuck < 0 && (m.queuedSince.IsZero() || now.Sub(m.queuedSince) < maxWait) {
			stuck = j
			continue
		}
		if idx < 0 {
			idx = j
			continue
		}
		picked := items[idx]
		if m.owner != picked.owner {
			if m.owner {
				idx = j
			}
			continue
		}
		if urgentRelay {
			if m.urgentConv != picked.urgentConv {
				if m.urgentConv {
					idx = j
				}
				continue
			}
			if m.urgentConv && m.rank != picked.rank {
				if m.rank < picked.rank {
					idx = j
				}
				continue
			}
		}
		aged := !m.queuedSince.IsZero() && now.Sub(m.queuedSince) >= maxWait
		pickedAged := !picked.queuedSince.IsZero() && now.Sub(picked.queuedSince) >= maxWait
		if aged && (!pickedAged || m.queuedSince.Before(picked.queuedSince)) ||
			!aged && !pickedAged && m.rank < picked.rank {
			idx = j
		}
	}
	if idx < 0 {
		idx = stuck
	}
	if idx >= 0 {
		wait = 0
	}
	return idx, wait
}

// RenderRelayQueueTimeout renders the one-shot localized queue-wait timeout reminder for a queued conversation_send.
func RenderRelayQueueTimeout(
	lang i18n.Lang, promptLang string, loc *time.Location,
	to, name, excerpt string, queuedAt time.Time, waited time.Duration,
	running, starting, ownerTurn, ownerPres, rateLimit, offline bool, pos, total int, attemptWait string,
) string {
	reason := relaypriority.DescribeRelayWait(lang, running, starting, ownerTurn, ownerPres, rateLimit, offline, pos, total)
	if attemptWait != "" {
		reason = i18n.T(lang, attemptWait)
	}
	return prompts.RenderRelayQueueTimeout(prompts.RelayQueueTimeout{
		Language: promptLang, To: to, ToTitle: name,
		At: queuedAt.In(loc).Format("15:04"), Waited: relaypriority.FormatWait(waited, lang),
		Reason: reason, Excerpt: excerpt,
	})
}

// MsgBackoff returns how long a queued relay still waits under setup backoff or per-message retry backoff.
func MsgBackoff(setupWait, retryGap, perMsgBackoff time.Duration, isStuck bool, stuckFailedAt, msgFailedAt, now time.Time) time.Duration {
	if retryGap <= 0 {
		return 0
	}
	if setupWait > 0 {
		return setupWait
	}
	want := max(retryGap, perMsgBackoff)
	if isStuck && !stuckFailedAt.IsZero() {
		return max(want-now.Sub(stuckFailedAt), 0)
	}
	if !msgFailedAt.IsZero() {
		return max(want-now.Sub(msgFailedAt), 0)
	}
	return 0
}

// CountRelayTurns counts direction reversals between forward and backward sends after since, including a new forward send at now.
func CountRelayTurns(forward, backward []time.Time, since, now time.Time) int {
	type sent struct {
		at   time.Time
		back bool
	}
	all := make([]sent, 0, len(forward)+len(backward)+1)
	for _, t := range forward {
		if t.After(since) {
			all = append(all, sent{t, false})
		}
	}
	for _, t := range backward {
		if t.After(since) {
			all = append(all, sent{t, true})
		}
	}
	slices.SortStableFunc(all, func(x, y sent) int { return x.at.Compare(y.at) })
	all = append(all, sent{now, false})
	turns := 0
	for i := 1; i < len(all); i++ {
		if all[i].back != all[i-1].back {
			turns++
		}
	}
	return turns
}

// RelayMessageSource derives the proto.MessageSource label for a queued or direct relay message. ownerQuoted marks
// the relays that carry the owner's own words: only a conversation_send / conversation_new whose quote the hub
// verified against a message in the sending conversation, so it is read only where that source is built. Every other
// source quoted nobody and leaves that flag false. An owner card answer is a notice with owner-visible provenance.
func RelayMessageSource(
	tool, from, fromTitle, state, approvalResultFrom, approvalMarker string,
	superviseTool, noticeTool, askAnswerTool, extensionEventTool, externalQuietTool string,
	noticeTools []string,
	standalonePermission, ownerAnswer, injectedNil, ownerQuoted bool,
) *proto.MessageSource {
	if standalonePermission {
		return &proto.MessageSource{Kind: proto.SourceSupervision}
	}
	switch tool {
	case "conversation_send", "conversation_new":
		return &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: from, Title: fromTitle, OwnerQuoted: ownerQuoted}
	case superviseTool:
		return &proto.MessageSource{Kind: proto.SourceSupervision}
	case noticeTool:
		return &proto.MessageSource{Kind: proto.SourceNotice, Title: cmp.Or(strings.TrimSpace(fromTitle), "Persona")}
	case askAnswerTool:
		if ownerAnswer {
			return &proto.MessageSource{Kind: proto.SourceNotice, Title: "Persona", OwnerSubscribed: true}
		}
		if approvalMarker == "" && !strings.HasPrefix(from, approvalResultFrom) && injectedNil {
			return &proto.MessageSource{Kind: proto.SourceNotice, Title: "Persona"}
		}
	case extensionEventTool:
		return &proto.MessageSource{Kind: proto.SourceExtension, Title: fromTitle}
	case externalQuietTool:
		if state == "extension" || strings.HasPrefix(from, "external:ext:") {
			return &proto.MessageSource{Kind: proto.SourceExtension, Title: fromTitle}
		}
		return &proto.MessageSource{Kind: proto.SourceNotice, Title: fromTitle}
	default:
		if slices.Contains(noticeTools, tool) {
			return &proto.MessageSource{Kind: proto.SourceNotice, Title: "Persona"}
		}
	}
	return nil
}

// LegacyTodoIDs extracts task IDs from FindAllStringSubmatch output on a pre-signals legacy supervision message.
func LegacyTodoIDs(matches [][]string) []string {
	if len(matches) == 0 {
		return nil
	}
	ids := make([]string, 0, len(matches))
	for _, m := range matches {
		if len(m) > 1 && m[1] != "" {
			ids = append(ids, m[1])
		}
	}
	return ids
}

// PruneSentWindow removes expired timestamps from sent older than keep relative to now.
func PruneSentWindow(sent map[[2]string][]time.Time, now time.Time, keep time.Duration) {
	for k, ts := range sent {
		kept := ts[:0]
		for _, t := range ts {
			if now.Sub(t) < keep {
				kept = append(kept, t)
			}
		}
		if len(kept) == 0 {
			delete(sent, k)
		} else {
			sent[k] = kept
		}
	}
}

// CollectSentWindow gathers sends by from within window for the pair (from, to) and all non-exempt targets.
func CollectSentWindow(sent map[[2]string][]time.Time, from, to string, now time.Time, window time.Duration, fromMain bool, leaders []string) (pairTs, fromTs []time.Time) {
	for k, ts := range sent {
		if k[0] != from {
			continue
		}
		for _, t := range ts {
			if now.Sub(t) >= window {
				continue
			}
			if !fromMain || !slices.Contains(leaders, k[1]) {
				fromTs = append(fromTs, t)
			}
			if k[1] == to {
				pairTs = append(pairTs, t)
			}
		}
	}
	return pairTs, fromTs
}

// RelayRateDue returns when the rate window has room again (zero if immediately eligible) along with the limiting count, limit, and description.
func RelayRateDue(pairTs, fromTs []time.Time, window time.Duration, pairMax, fromMax int, exemptFrom bool) (due time.Time, count, limit int, what string) {
	over := func(ts []time.Time, lim int) time.Time {
		if len(ts) < lim {
			return time.Time{}
		}
		slices.SortFunc(ts, time.Time.Compare)
		return ts[len(ts)-lim].Add(window)
	}
	due, count, limit, what = over(pairTs, pairMax), len(pairTs), pairMax, "messages to that conversation"
	if !exemptFrom {
		if d := over(fromTs, fromMax); d.After(due) {
			due, count, limit, what = d, len(fromTs), fromMax, "messages to other conversations"
		}
	}
	return due, count, limit, what
}

// RenderSuperviseDigest renders a sorted, coalesced supervision entry list with all kind-derived header flags populated.
func RenderSuperviseDigest(
	level string,
	entries []prompts.SuperviseEntry,
	leader, background, promptContextDedup, fresh, side, escalated, asked, quietMode bool,
	askMinutes int,
	sigEscalated, sigLeaderStuck, sigOverdue, sigParkedDue, sigParkDecided,
	sigRecheck, sigUndecidable, sigOwnerCannot, sigCardlessWait, sigInbox string,
) string {
	return prompts.RenderSupervise(prompts.Supervise{
		Level: level, Entries: entries, Leader: leader, Background: background,
		PromptContextDedup: promptContextDedup, Fresh: fresh, Side: side, Escalated: escalated,
		BackgroundEscalated: slices.ContainsFunc(entries, func(e prompts.SuperviseEntry) bool { return e.Kind == sigEscalated && e.Background }),
		LeaderStuck:         slices.ContainsFunc(entries, func(e prompts.SuperviseEntry) bool { return e.Kind == sigLeaderStuck }),
		Overdue:             slices.ContainsFunc(entries, func(e prompts.SuperviseEntry) bool { return e.Kind == sigOverdue }),
		ParkedDue:           slices.ContainsFunc(entries, func(e prompts.SuperviseEntry) bool { return e.Kind == sigParkedDue }),
		ParkDecided:         slices.ContainsFunc(entries, func(e prompts.SuperviseEntry) bool { return e.Kind == sigParkDecided }),
		Decisions: slices.ContainsFunc(entries, func(e prompts.SuperviseEntry) bool {
			return e.Kind == sigRecheck || e.Kind == sigUndecidable || e.Kind == sigOwnerCannot || e.Kind == sigCardlessWait
		}),
		Inbox:       slices.ContainsFunc(entries, func(e prompts.SuperviseEntry) bool { return e.Kind == sigInbox }),
		Asked:       asked,
		AskMinutes:  askMinutes,
		PushGrading: asked && quietMode,
	})
}

// SetNested stores (*m)[outer][inner] = v, initializing both map levels on demand.
func SetNested[V any](m *map[string]map[string]V, outer, inner string, v V) {
	if *m == nil {
		*m = map[string]map[string]V{}
	}
	per := (*m)[outer]
	if per == nil {
		per = map[string]V{}
		(*m)[outer] = per
	}
	per[inner] = v
}

// DeleteNested deletes m[outer][inner] and prunes m[outer] if it becomes empty.
func DeleteNested[V any](m map[string]map[string]V, outer, inner string) {
	if per := m[outer]; per != nil {
		delete(per, inner)
		if len(per) == 0 {
			delete(m, outer)
		}
	}
}

// MissingSupervisors distinguishes an absent conversation from a failed inventory read.
// A logical conversation may move between its home and its current execution node.
func MissingSupervisors(ctx context.Context, primary string, machines, ids []string, sessions func(context.Context, string) ([]proto.Session, error), canonical func(string) string, resolve func(string) (string, string)) ([]proto.Session, map[string]bool) {
	list, err := sessions(ctx, primary)
	if err != nil {
		return nil, nil
	}
	listed := map[string]bool{}
	for _, row := range list {
		listed[row.SessionID] = row.Status != proto.StatusOffline
	}
	homes := map[string][2]string{}
	for _, id := range ids {
		if _, ok := homes[id]; ok {
			continue
		}
		home, execution := resolve(id)
		homes[id] = [2]string{canonical(home), canonical(execution)}
		machines = append(machines, home)
		if home != execution {
			machines = append(machines, execution)
		}
	}
	seen := map[string]bool{canonical(primary): true}
	unknown := map[string]bool{}
	for _, mid := range machines {
		key := canonical(mid)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		rows, err := sessions(ctx, mid)
		if err != nil {
			unknown[key] = !errors.Is(err, apierr.ErrOffline)
			continue
		}
		for _, row := range rows {
			listed[row.SessionID] = listed[row.SessionID] || row.Status != proto.StatusOffline
		}
	}
	missing := map[string]bool{}
	for id, pair := range homes {
		missing[id] = !listed[id] && !unknown[pair[0]] && !unknown[pair[1]]
	}
	return list, missing
}
