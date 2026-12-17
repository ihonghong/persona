package urgentcall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/pushgrade"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Why a call rings (urgent_call's why).
const (
	urgentWhyOwner = "owner_asked" // the owner asked for a call about this matter
	WhyRule        = "rule"        // it matches a "what counts as urgent" rule
	WhyTest        = "test"        // Settings › Urgent calls › Test call
	// WhyReview is a review meeting's call (urgent_calls.why).
	WhyReview      = "review"
	WhyAppointment = "appointment"
)

// Why a call did not ring (the gates; docs/assistant/urgent-call.md "Hard gates"). The matter went out as a P0 push.
const (
	SkipOff              = "off"
	SkipNoQuote          = "no_quote"
	SkipNoRule           = "no_rule"
	SkipNoHappening      = "no_happening"
	SkipNoAction         = "no_action"
	SkipAlreadyCalled    = "already_called"
	SkipQuiet            = "quiet"
	SkipCap              = "cap"
	SkipSpacing          = "spacing"
	skipNoPhone          = "no_phone"
	SkipTriggerOff       = "trigger_off"
	SkipSeverityFiltered = "severity_filtered"
	SkipNotAddressed     = "not_addressed"
	SkipAlreadyHandled   = "already_handled"
	SkipAtComputer       = "at_computer"
	SkipInMeeting        = "in_meeting"
	SkipNoTrustedSource  = "no_trusted_source"
	SkipUntrustedSource  = "untrusted_source"
	SkipStale            = "stale"
)

// Limits of the gates.
const (
	TitleMax            = 30 // runes: what the lock screen shows
	urgentHappeningMin  = 8
	urgentHappeningMax  = 120
	QuoteMin            = 4
	QuoteWindow         = 7 * 24 * time.Hour
	QuoteTurns          = 50
	urgentSpacing       = 10 * time.Minute
	urgentRingTimeout   = 75 * time.Second // the phone reports a missed call after 45 s; this is for one that never reports
	urgentRingTTL       = 30               // seconds APNs keeps a ring
	urgentRemindFirst   = 10 * time.Minute // after two missed rings
	urgentRemindSecond  = 20 * time.Minute // after the first reminder: 30 minutes in all
	CallEvent           = "urgent_call"    // work event: a call rang (northstar/north_star.go)
	SkippedEvent        = "urgent_call_skipped"
	urgentReminderLimit = 2
)

// urgentAsk is urgent_call's arguments.
type urgentAsk struct {
	Title         string `json:"title"`
	Body          string `json:"body"`
	Why           string `json:"why"`
	OwnerQuote    string `json:"owner_quote"`
	Rule          string `json:"rule"`
	Happening     string `json:"happening"`
	InteractionID string `json:"interaction_id"`
	// matter is the matter's key kept from its own title when only its words, not its track, redacted it: redacted
	// titles all read alike and would make unrelated matters one (urgentMatter).
	matter string
}

// Tool is urgent_call: ring the owner's phone about a matter, when the gates let it; otherwise the matter
// goes out as a P0 push and the answer says why it did not ring.
func (s *Component) Tool(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	var a urgentAsk
	if err := json.Unmarshal(args, &a); err != nil {
		return "", errors.New("bad arguments")
	}
	a.Title = strings.Join(strings.Fields(a.Title), " ")
	a.Body = strings.TrimSpace(a.Body)
	a.Happening = strings.Join(strings.Fields(a.Happening), " ")
	a.InteractionID = strings.TrimSpace(a.InteractionID)
	if a.Title == "" {
		return "", errors.New("title is required")
	}
	if a.Why != urgentWhyOwner && a.Why != WhyRule {
		return "", errors.New(`why must be "owner_asked" or "rule"`)
	}
	if s.host.JustMeNow(machine, self) {
		return justMeNotice(s.host.Lang(ctx)), nil
	}
	// The lock screen hears there is news, not what it is, when what it would say is redacted (health.go).
	if space, _ := s.host.SelfSpace(ctx, self); s.host.ExitRedacts(ctx, a.Title+"\n"+a.Body, self, space) {
		if !s.host.TrackRedacts(ctx, space) {
			a.matter = urgentMatter(a)
		}
		a.Title, a.Body = s.host.RedactedNotice(ctx, s.host.Lang(ctx), space)
	}
	a.Title = textfmt.Cut(a.Title, TitleMax)
	st := s.CallStore()
	set, err := s.Settings(ctx)
	if st == nil || err != nil {
		return s.urgentFallback(ctx, machine, self, a, SkipOff, "")
	}
	now := time.Now()
	rule, reason, err := s.urgentGate(ctx, st, machine, self, a, set, now)
	if err != nil {
		return "", err
	}
	if reason != "" {
		return s.urgentFallback(ctx, machine, self, a, reason, rule.ID)
	}
	c := db.UrgentCall{ID: "call_" + randomHex(8), MachineID: machine, Conversation: self, Matter: urgentMatter(a),
		Title: a.Title, Body: a.Body, Why: a.Why, Happening: a.Happening, OwnerQuote: a.OwnerQuote, InteractionID: a.InteractionID,
		State: CallRinging, Attempt: 1, CreatedAt: now}
	if a.Why == WhyRule {
		c.RuleID, c.RuleText = rule.ID, RuleText(rule, s.Language(ctx))
	}
	packet := s.buildPacketForCall(ctx, c, assistantwire.OutboundPurposeUrgent, "", "")
	s.saveContextPacket(ctx, packet)
	res, err := s.RingNew(ctx, st, &c, now)
	if err != nil {
		return "", err
	}
	if res.Devices == 0 {
		// Nothing could ring: the call is failed and the matter goes as a P0 push now (ringNew recorded it).
		s.urgentPush(ctx, c, c.Title, c.Body)
		return fmt.Sprintf("Could not ring the owner's phone (%s); sent it as a P0 notification instead.", res.Reason), nil
	}
	return fmt.Sprintf("Ringing the owner's phone now (call %s). If they don't answer it rings once more in %d minutes, then "+
		"falls back to notifications; keep the card open. What they decide on the call comes back to this conversation.",
		c.ID, set.RetryMinutes), nil
}

// urgentMatter is what makes two calls the same matter: the card, else the title.
func urgentMatter(a urgentAsk) string {
	if a.InteractionID != "" {
		return "ix:" + a.InteractionID
	}
	if a.matter != "" {
		return a.matter
	}
	return "title:" + strings.ToLower(a.Title)
}

// urgentGate is why the matter may not ring ("" when it may) and the rule it matched (why rule).
func (s *Component) urgentGate(ctx context.Context, st CallStore, machine, self string, a urgentAsk, set CallSettings, now time.Time) (Rule, string, error) {
	var rule Rule
	if !set.Enabled {
		return rule, SkipOff, nil
	}
	switch a.Why {
	case urgentWhyOwner:
		said, err := s.ownerSaid(ctx, machine, self, a.OwnerQuote, now)
		if err != nil {
			return rule, "", err
		}
		if !said {
			return rule, SkipNoQuote, nil
		}
	case WhyRule:
		i := slices.IndexFunc(set.Rules, func(r Rule) bool { return r.ID == strings.TrimSpace(a.Rule) })
		if i < 0 || set.Rules[i].Disabled {
			return rule, SkipNoRule, nil
		}
		rule = set.Rules[i]
		if n := utf8.RuneCountInString(a.Happening); n < urgentHappeningMin || n > urgentHappeningMax {
			return rule, SkipNoHappening, nil
		}
	}
	if a.InteractionID != "" {
		if _, pending := s.host.PendingIx(a.InteractionID); !pending {
			return rule, SkipNoAction, nil
		}
	} else if a.Body == "" {
		return rule, SkipNoAction, nil
	}
	calls, err := st.UrgentCallsSince(ctx, s.startOfDay(ctx, now).Add(-24*time.Hour))
	if err != nil {
		return rule, "", err
	}
	matter := urgentMatter(a)
	for _, c := range calls {
		if c.Why != WhyTest && c.Matter == matter && c.State != CallFailed {
			return rule, SkipAlreadyCalled, nil
		}
	}
	if set.Quiet.InQuiet(now.In(s.host.Location(ctx))) {
		return rule, SkipQuiet, nil
	}
	today := s.startOfDay(ctx, now)
	var todays []db.UrgentCall
	for _, c := range calls {
		if !c.CreatedAt.Before(today) {
			todays = append(todays, c)
		}
	}
	if countedMatters(todays) >= set.DailyCap {
		return rule, SkipCap, nil
	}
	for _, c := range calls {
		if urgentCounted(c) && now.Sub(c.CreatedAt) < urgentSpacing {
			return rule, SkipSpacing, nil
		}
	}
	return rule, "", nil
}

// countedMatters counts urgent matters that rang. A retry is the same row, so it is never counted again.
func countedMatters(calls []db.UrgentCall) int {
	n := 0
	for _, c := range calls {
		if urgentCounted(c) {
			n++
		}
	}
	return n
}

func usesUrgentPolicy(why string) bool {
	return why != WhyTest && why != WhyReview && why != WhyAppointment
}

func urgentCounted(c db.UrgentCall) bool {
	return usesUrgentPolicy(c.Why) && c.State != CallFailed
}

// ownerSaid: quote appears word for word in a message the owner wrote in this conversation within the last week (not
// a forwarded message, an inbox item or a scheduled run's prompt: ItemSource names those).
func (c *Component) ownerSaid(ctx context.Context, machine, self, quote string, now time.Time) (bool, error) {
	quote = strings.Join(strings.Fields(quote), " ")
	if utf8.RuneCountInString(quote) < QuoteMin {
		return false, nil
	}
	var res struct {
		Items []proto.Item `json:"items"`
	}
	if err := c.host.Call(ctx, machine, assistantwire.DeviceSessionItems, map[string]any{"session_id": self, "turns": QuoteTurns}, &res); err != nil {
		return false, fmt.Errorf("reading the conversation to check owner_quote: %w", err)
	}
	return ownerWrote(res.Items, quote, now), nil
}

// ownerWrote is ownerSaid's check over a conversation's items.
func ownerWrote(items []proto.Item, quote string, now time.Time) bool {
	for _, it := range items {
		if it.Role != "user" || it.Kind != proto.KindText || it.From != "" || prompts.ItemSource(it) != nil {
			continue
		}
		if !it.TS.IsZero() && now.Sub(it.TS) > QuoteWindow {
			continue
		}
		if strings.Contains(strings.Join(strings.Fields(it.Text), " "), quote) {
			return true
		}
	}
	return false
}

// urgentFallback sends a matter that did not ring as a P0 push, notes why it did not (northstar/north_star.go excludes
// it) and tells the model.
func (c *Component) urgentFallback(ctx context.Context, machine, self string, a urgentAsk, reason, rule string) (string, error) {
	c.host.NorthStarNoted()
	c.host.WorkEvent(machine, self, SkippedEvent, map[string]any{"reason": reason, "rule": rule})
	body := a.Body
	if body == "" {
		body = a.Happening
	}
	res, err := c.host.PushResult(ctx, assistantwire.Notification{Subtitle: "Persona", DeviceID: machine, SessionID: self, Title: a.Title, Body: body,
		Asked: true, Level: assistantwire.LevelP0, RelatedKey: "urgent:" + urgentMatter(a)})
	if err != nil {
		return "", err
	}
	if pushgrade.SuppressesCopies(res) {
		c.host.Logf("assistant: urgent_call fallback suppressed (%s): no copy to the chat channels", res.Reason)
	} else {
		c.host.ChannelsCopied(machine, self, a.Title, body)
	}
	c.host.RecordNotify(ctx, machine, self, pushgrade.Missed(res))
	if pushgrade.SuppressesCopies(res) {
		return fmt.Sprintf("Did not ring the owner's phone (%s: %s). %s",
			reason, skipReasonText(reason), pushgrade.DevicesText(i18n.En, res)), nil
	}
	return fmt.Sprintf("Did not ring the owner's phone (%s: %s). Sent it as a P0 notification instead; don't send it again.",
		reason, skipReasonText(reason)), nil
}

// skipReasonText explains a gate to the model.
func skipReasonText(reason string) string {
	switch reason {
	case SkipOff:
		return "urgent calls are off"
	case SkipNoQuote:
		return "owner_quote is not the owner's own words in this conversation from the last 7 days"
	case SkipNoRule:
		return "rule is not one of the current rules"
	case SkipNoHappening:
		return "happening must say in 8 to 120 characters what is happening now"
	case SkipNoAction:
		return "nothing for the owner to do: the card is not pending, or there is no body"
	case SkipAlreadyCalled:
		return "this matter already rang"
	case SkipQuiet:
		return "inside the owner's quiet hours for calls"
	case SkipCap:
		return "the day's limit of calls is reached"
	case SkipSpacing:
		return "another matter rang less than 10 minutes ago"
	}
	return reason
}

// RingNew keeps c and rings it: the row first (so the phone can read it as soon as it rings), then call.ring. A ring
// no phone took leaves the row failed, so it is not counted; the caller pushes the matter instead.
func (s *Component) RingNew(ctx context.Context, st CallStore, c *db.UrgentCall, now time.Time) (assistantwire.CallRingResult, error) {
	prepareRing(c, now)
	if err := st.InsertUrgentCall(ctx, *c); err != nil {
		return assistantwire.CallRingResult{}, err
	}
	return s.RingAccepted(ctx, st, c), nil
}

func prepareRing(c *db.UrgentCall, now time.Time) {
	timeout := now.Add(urgentRingTimeout)
	c.RangAt, c.NextAt, c.Step = &now, &timeout, StepRingTimeout
}

func newMeetingCall(why, matter, title, topic string, now time.Time) db.UrgentCall {
	call := db.UrgentCall{ID: "call_" + randomHex(8), Matter: matter,
		Title: textfmt.Cut(strings.Join(strings.Fields(title), " "), TitleMax), Body: topic, Why: why,
		State: CallRinging, Attempt: 1, CreatedAt: now}
	prepareRing(&call, now)
	return call
}

func NewReviewCall(review assistantwire.WeeklyReviewID, title, topic string, now time.Time) db.UrgentCall {
	return newMeetingCall(WhyReview, ReviewMatterPrefix+string(review), title, topic, now)
}

func NewAppointmentCall(review assistantwire.WeeklyReviewID, title string, now time.Time) db.UrgentCall {
	return newMeetingCall(WhyReview, appointmentMatterPrefix+ReviewMatterPrefix+string(review), title, title, now)
}

func NewExtensionAppointmentCall(row db.TodoAppointment, now time.Time) db.UrgentCall {
	matter := appointmentMatterPrefix + string(row.Owner.Extension) + ":" + string(row.Binding)
	return newMeetingCall(WhyAppointment, matter, row.Title, row.Title, now)
}

func (s *Component) RingAccepted(ctx context.Context, st CallStore, c *db.UrgentCall) assistantwire.CallRingResult {
	res := s.ring(ctx, *c)
	s.host.NorthStarNoted()
	if res.Devices == 0 {
		c.State, c.NextAt, c.Step = CallFailed, nil, ""
		if ok, err := st.UpdateUrgentCall(ctx, *c); err == nil && ok {
			c.Version++
		}
		s.host.WorkEvent(c.MachineID, c.Conversation, SkippedEvent, map[string]any{"reason": skipNoPhone, "call": c.ID, "test": c.Why == WhyTest})
		return res
	}
	s.host.WorkEvent(c.MachineID, c.Conversation, CallEvent, map[string]any{"call": c.ID, "why": c.Why, "rule": c.RuleID, "test": c.Why == WhyTest})
	s.wakeUrgent()
	return res
}

// ring has the hub ring the owner's phones once for c, and the computers unless the owner turned that off. A ring that
// reached a device is told to the apps (urgent_call, state ringing): an open page that rings shows the call from it.
func (s *Component) ring(ctx context.Context, c db.UrgentCall) assistantwire.CallRingResult {
	r := s.host.Ringer()
	if r == nil {
		return assistantwire.CallRingResult{Reason: assistantwire.CallNoPhone}
	}
	set, _ := s.Settings(ctx)
	ring := assistantwire.CallRing{
		ID: assistantwire.UrgentCallID(c.ID), Title: c.Title,
		ConversationID: wireids.ConversationID(c.Conversation), Attempt: c.Attempt, TTL: urgentRingTTL,
		Computers: set.ringsComputers(),
	}
	if c.Why == WhyReview {
		ring.Kind = assistantwire.UrgentCallKindReview
	}
	res, err := r.CallRing(ctx, ring)
	if err != nil {
		s.host.Logf("assistant: urgent call %s: ring: %v", c.ID, err)
		return assistantwire.CallRingResult{Reason: assistantwire.CallRefused}
	}
	if res.Devices > 0 {
		s.urgentBroadcast(ctx, c)
	}
	return res
}

// urgentPush pushes a call's matter at P0 (a missed call, a declined one, a reminder, one that could not ring), to
// the phone and the Feishu bot and channels, opening the conversation.
func (s *Component) urgentPush(ctx context.Context, c db.UrgentCall, title, body string) {
	_, _ = s.host.PushResult(ctx, assistantwire.Notification{Subtitle: "Persona", DeviceID: c.MachineID, SessionID: c.Conversation, Title: title, Body: body,
		Level: assistantwire.LevelP0, RelatedKey: "urgent:" + c.ID + ":" + randomHex(2)})
	s.host.ChannelsPushed(c.MachineID, c.Conversation, title, body)
}

// missedText is the push after a call nobody answered.
func missedText(l i18n.Lang, c db.UrgentCall) (string, string) {
	body := c.Body
	if body == "" {
		body = c.Happening
	}
	return i18n.T(l, "assistant-urgent_call.missed_title", i18n.Args{"title": c.Title}), body
}
