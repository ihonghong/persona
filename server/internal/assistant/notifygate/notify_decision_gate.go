package notifygate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/notifylog"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/trackdispatch"
	"github.com/nwverse/persona/server/internal/assistant/urgentcall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Server-side decision-rights gate for notify_user and phone_notify when push grading is off (default):
// only owner decisions (the root's card_layers.go 1-6, ask_user, needs_user, escalated cards), owner-subscribed
// alerts/reminders (category 7: owner-created scheduled/watch tasks and one-time owner_quote verified
// against the owner's actual words in the conversation), and uncapped P0 may ring the phone.
// Everything else is suppressed from ringing and recorded in assistant.notifications with its held reason.

// Decision is the gate's verdict on one notify_user or phone_notify call: its class, the card source the notice
// carries, its level after the track's push_cap, why it is held (empty when it may ring), the owner quote to use up
// once it went out, and whether the phone shows it hushed. Decay carries optional ignore-history advice or the audit
// of an applied downgrade; its JSON exclusion keeps the established decision representation byte-for-byte stable.
type Decision struct {
	GateClass       assistantwire.PushGateClass
	CardSource      string
	CappedLevel     string
	HeldReason      string
	ConsumeQuoteKey string
	Hush            bool
	Decay           *assistantwire.AttentionDecayPolicyResult `json:"-"`
}

// IsInternalScheduleCaller reports whether session is an internal non-owner conversation (Inbox AI twin or
// dedicated background supervisor) whose scheduled tasks must not be treated as owner-subscribed reminders.
func (c *Component) IsInternalScheduleCaller(ctx context.Context, machine, session string) bool {
	if session == "" {
		return false
	}
	if inbox, known := c.host.InboxOrigin(ctx, machine, session); known && inbox {
		return true
	}
	main, supervisor := c.host.MainAndSupervisor(ctx)
	return supervisor != "" && session == supervisor && session != main
}

// ownerSubscribedScheduledTask reports whether (machine, session) is currently executing an owner-subscribed
// scheduled or watch task: either the task's own conversation (RunSessionID / OriginTask) or an active
// scheduled round in a source conversation (liveRound or a recent un-ended same-chat ScheduleRun).
func (c *Component) ownerSubscribedScheduledTask(ctx context.Context, machine, session string, now time.Time) (schedule.Task, bool) {
	if session == "" {
		return schedule.Task{}, false
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	// Check live round first (does not require holding sc.mu across helpers).
	round, hasLiveRound := c.host.Schedule().LiveRound(machine, session, now)
	originTaskID := c.host.TaskOrigin(machine, session)

	sc, err := c.host.Schedule().LockedSchedule(ctx)
	if err != nil {
		return schedule.Task{}, false
	}
	defer sc.Mu.Unlock()

	// 1. Dedicated task conversation (RunSessionID).
	for _, t := range sc.Tasks {
		if t.RunSessionID == session && (machine == "" || t.RunMachineID == "" || t.RunMachineID == machine) {
			return t, t.OwnerSubscribed()
		}
	}
	// 2. Active scheduled round currently running in this conversation (same-chat follow-up or watch).
	if hasLiveRound {
		if i := sc.IndexLocked(round.Task); i >= 0 {
			t := sc.Tasks[i]
			return t, t.OwnerSubscribed()
		}
	}
	// 3. FreshEachRun or rotated conversation whose recorded origin is OriginTask.
	if originTaskID != "" {
		if i := sc.IndexLocked(originTaskID); i >= 0 {
			t := sc.Tasks[i]
			return t, t.OwnerSubscribed()
		}
	}
	// 4. Post-restart fallback for a same-chat follow-up whose liveRound was cleared before turn end.
	endedAt := sc.EndedRounds[schedule.RoundKey(machine, session)]
	var bestRun schedule.ScheduleRun
	var bestTask schedule.Task
	foundRun := false
	for _, run := range sc.Runs {
		if !notifylog.RunEligible(run) || run.At.IsZero() || !notifylog.RunMatchesSession(run, machine, session) {
			continue
		}
		if !endedAt.IsZero() && !run.At.After(endedAt) {
			continue
		}
		delta := now.Sub(run.At)
		if delta < -c.runLead || delta > schedule.RunWatchTimeout {
			continue
		}
		idx := sc.IndexLocked(run.RefID)
		if idx < 0 {
			continue
		}
		t := sc.Tasks[idx]
		if t.SessionID != session || t.RunSessionID != "" {
			continue
		}
		if !foundRun || run.At.After(bestRun.At) {
			bestRun, bestTask, foundRun = run, t, true
		}
	}
	if foundRun {
		return bestTask, bestTask.OwnerSubscribed()
	}
	return schedule.Task{}, false
}

// cappedNotifyLevel applies a track's push_cap (track_attention.go) to a notify_user or phone_notify level.
func (c *Component) cappedNotifyLevel(ctx context.Context, session, rawLevel string) string {
	if session == "" || !c.AnyTrackCapped(ctx) {
		return rawLevel
	}
	return trackdispatch.CappedLevel(assistantwire.NotifyPush, rawLevel, c.trackPushCap(ctx, session))
}

func ownerQuoteToken(machine, session string, it proto.Item, norm string, zeroOcc int) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%d\x00%d\x00%d\x00%s", machine, session, it.Seq, it.TS.UTC().UnixNano(), zeroOcc, norm)
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// verifyOwnerNotifyQuote checks quote verbatim against the owner's own recent messages in (machine, session)
// (excluding forwarded messages, scheduled prompts, and relays via ItemSource == nil && From == "") and ensures
// each owner request authorizes at most one notification.
func (c *Component) verifyOwnerNotifyQuote(ctx context.Context, machine, session, quote string, now time.Time) (token, heldReason string) {
	quote = strings.Join(strings.Fields(quote), " ")
	if utf8.RuneCountInString(quote) < urgentcall.QuoteMin {
		return "", assistantwire.PushHeldDecisionGateQuoteUnverified
	}
	if machine == "" || session == "" {
		return "", assistantwire.PushHeldDecisionGateQuoteUnverified
	}
	var res struct {
		Items []proto.Item `json:"items"`
	}
	if err := c.host.Call(ctx, machine, assistantwire.DeviceSessionItems, map[string]any{"session_id": session, "turns": urgentcall.QuoteTurns}, &res); err != nil {
		c.host.Logf("assistant: verify notify owner_quote (%s/%s): %v", machine, textfmt.Short(session), err)
		return "", assistantwire.PushHeldDecisionGateQuoteUnverified
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	// Precompute zero-seq/zero-ts occurrence index for test fixtures that omit both fields.
	zeroOcc := make([]int, len(res.Items))
	seenNorm := map[string]int{}
	for i, it := range res.Items {
		if it.Role != "user" || it.Kind != proto.KindText || it.From != "" || prompts.ItemSource(it) != nil {
			continue
		}
		if it.Seq == 0 && it.TS.IsZero() {
			norm := strings.Join(strings.Fields(it.Text), " ")
			seenNorm[norm]++
			zeroOcc[i] = seenNorm[norm]
		}
	}
	matchedUsed := false
	for i := len(res.Items) - 1; i >= 0; i-- {
		it := res.Items[i]
		if it.Role != "user" || it.Kind != proto.KindText || it.From != "" || prompts.ItemSource(it) != nil {
			continue
		}
		if !it.TS.IsZero() && now.Sub(it.TS) > urgentcall.QuoteWindow {
			continue
		}
		norm := strings.Join(strings.Fields(it.Text), " ")
		if !strings.Contains(norm, quote) {
			continue
		}
		tok := ownerQuoteToken(machine, session, it, norm, zeroOcc[i])
		if c.host.QuoteConsumed(ctx, tok, now) {
			matchedUsed = true
			continue
		}
		return tok, ""
	}
	if matchedUsed {
		return "", assistantwire.PushHeldDecisionGateQuoteUsed
	}
	return "", assistantwire.PushHeldDecisionGateQuoteUnverified
}

// Classify computes the server-authoritative decision-rights gate class for notify_user and phone_notify.
// It applies track push_cap first and never trusts model self-report for owner-subscribed or decision claims.
func (c *Component) Classify(ctx context.Context, machine, session, rawLevel, ownerQuote, defaultSource string, now time.Time) Decision {
	capped := c.cappedNotifyLevel(ctx, session, rawLevel)
	// A track explicitly capped at P2 (silent background) never rings under the default gate either.
	if capped == assistantwire.LevelP2 {
		return Decision{
			GateClass:   assistantwire.PushGateSilent,
			CardSource:  defaultSource,
			CappedLevel: capped,
			HeldReason:  assistantwire.PushHeldDecisionGate,
		}
	}
	// 1. Server-verified owner-subscribed scheduled or watch task (category 7): a schedule task/run, an external
	// watch wake, or a real hit of a parked command/condition watch on the to-do this conversation belongs to.
	if _, ok := c.ownerSubscribedScheduledTask(ctx, machine, session, now); ok ||
		c.host.OwnerSubscribedExternalWatch(ctx, machine, session, now) ||
		c.ownerSubscribedParkWatch(ctx, machine, session, now) {
		return Decision{
			GateClass:   assistantwire.PushGateSubscribed,
			CardSource:  c.scheduledCard,
			CappedLevel: capped,
		}
	}
	// 2. Server-verified one-time owner request in the conversation ("tell me when X is ready", category 7).
	quoteRejectReason := ""
	if strings.TrimSpace(ownerQuote) != "" {
		token, reject := c.verifyOwnerNotifyQuote(ctx, machine, session, ownerQuote, now)
		if reject == "" && token != "" {
			return Decision{
				GateClass:       assistantwire.PushGateSubscribed,
				CardSource:      c.ownerAskedCard,
				CappedLevel:     capped,
				ConsumeQuoteKey: token,
			}
		}
		quoteRejectReason = reject
	}
	// 3. Explicit P0 urgency after track push_cap.
	if capped == assistantwire.LevelP0 {
		return Decision{
			GateClass:   assistantwire.PushGateUrgent,
			CardSource:  defaultSource,
			CappedLevel: capped,
		}
	}
	reason := assistantwire.PushHeldDecisionGate
	if quoteRejectReason != "" {
		reason = quoteRejectReason
	}
	return Decision{
		GateClass:   assistantwire.PushGateSilent,
		CardSource:  defaultSource,
		CappedLevel: capped,
		HeldReason:  reason,
	}
}

// EvaluatePhoneNotify applies the same push_cap, decision-rights gate, effective
// push-grading configuration, and attention-mode verdict to phone_notify as notify_user.
func (c *Component) EvaluatePhoneNotify(ctx context.Context, machine, session, space, rawLevel, ownerQuote string, now time.Time) (allow bool, heldReason string, decision Decision) {
	decision = c.Classify(ctx, machine, session, rawLevel, ownerQuote, "phone_notify", now)
	hello := c.host.Hello(ctx)
	attn := c.host.AttentionNow(ctx)
	if !hello.QuietPush && !attn.Active() {
		if decision.GateClass == assistantwire.PushGateSilent {
			return c.applyAttentionDecay(ctx, rawLevel, now, false, decision.HeldReason, decision)
		}
		return c.applyAttentionDecay(ctx, rawLevel, now, true, "", decision)
	}

	cfg := assistantwire.DefaultPushGradingEffective()
	baseCfg := assistantwire.DefaultPushGradingEffective()
	if hello.PushGrading != nil {
		cfg, baseCfg = hello.PushGrading.Effective, hello.PushGrading.Base
	} else {
		// An older hub sends only QuietPush. Keep its legacy behavior with the built-in defaults.
		cfg.Enabled, baseCfg.Enabled = hello.QuietPush, hello.QuietPush
	}
	result := assistantwire.DecidePhoneNotify(assistantwire.PhoneNotifyDecisionInput{
		Effective: cfg, Base: baseCfg, Attention: attn,
		GateClass: decision.GateClass, CappedLevel: decision.CappedLevel, HeldReason: decision.HeldReason,
		Track: space, MachineID: wireids.MachineID(machine), SessionID: wireids.SessionID(session), IsMain: c.host.IsMain(ctx, session),
	})
	decision.CappedLevel, decision.Hush = result.Level, result.Hush
	return c.applyAttentionDecay(ctx, rawLevel, now, result.Allow, result.HeldReason, decision)
}

// HeldText is what a phone_notify the gate held answers the model, in language l, for the held reason: the phone
// showed nothing, and why.
func HeldText(l i18n.Lang, reason string) string {
	switch reason {
	case assistantwire.PushHeldDecisionGate:
		return i18n.T(l, "assistant-notify.phone_notify_decision_gate")
	case assistantwire.PushHeldDecisionGateQuoteUnverified:
		return i18n.T(l, "assistant-notify.phone_notify_quote_unverified")
	case assistantwire.PushHeldDecisionGateQuoteUsed:
		return i18n.T(l, "assistant-notify.phone_notify_quote_used")
	default:
		return i18n.T(l, "assistant-notify.phone_notify_ln_held")
	}
}

type phoneNotifyPropSchema struct {
	Type        string   `json:"type"`
	Enum        []string `json:"enum,omitempty"`
	Description string   `json:"description,omitempty"`
}

// AugmentPhoneNotifyTools adds the server-evaluated gate arguments (push_level, owner_quote) to the phone-advertised
// phone_notify schema so strict MCP tool callers can supply them; the root's fleet_tools.go strips caller-supplied
// gate fields before calling AppPhone and restores hush only from the server verdict.
func AugmentPhoneNotifyTools(tools []proto.Tool) []proto.Tool {
	if len(tools) == 0 {
		return tools
	}
	var out []proto.Tool
	for i, tl := range tools {
		if tl.Name != "phone_notify" || len(tl.InputSchema) == 0 {
			continue
		}
		var schema map[string]any
		if err := json.Unmarshal(tl.InputSchema, &schema); err != nil {
			continue
		}
		props, ok := schema["properties"].(map[string]any)
		if !ok {
			continue
		}
		changed := false
		if _, exists := props["push_level"]; !exists {
			props["push_level"] = phoneNotifyPropSchema{
				Type:        "string",
				Enum:        []string{assistantwire.LevelP0, assistantwire.LevelP1},
				Description: "Omit for default (rings if subscribed/quoted; else held). P1: hold under grading. P0: urgent (subject to track push_cap).",
			}
			changed = true
		}
		if _, exists := props["owner_quote"]; !exists {
			props["owner_quote"] = phoneNotifyPropSchema{
				Type:        "string",
				Description: "Verbatim snippet from the user's recent message in this chat asking to be notified once when something finishes.",
			}
			changed = true
		}
		if !changed {
			continue
		}
		raw, err := json.Marshal(schema)
		if err != nil {
			continue
		}
		if out == nil {
			out = slices.Clone(tools)
		}
		out[i].InputSchema = raw
	}
	if out == nil {
		return tools
	}
	return out
}
