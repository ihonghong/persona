package urgentcall

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

// DefaultRealtimeFallbackMS is the budget for establishing a realtime duplex voice session
// after an outbound call is answered before falling back to walkie-talkie mode.
const DefaultRealtimeFallbackMS = 2000

const (
	openingMaxRunes = 240
	reasonMaxRunes  = 240
	bodyMaxRunes    = 600
)

var outboundURLRe = lazyre.New(`https?://\S+`)

// sanitizeSpoken removes raw links and collapses whitespace so spoken call openers
// and context packets stay concise and never read URLs aloud.
func sanitizeSpoken(s string, maxRunes int) string {
	cleaned := outboundURLRe.ReplaceAllString(s, "")
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	return textfmt.Cut(cleaned, maxRunes)
}

// StartOutboundCall is the reusable "outbound call into a realtime session with a context packet"
// entry point. Urgent rules, oncall escalations, and future post-hangup report callbacks all flow
// through this helper so every outbound call produces a normalized context packet, persists its
// call record, rings devices, and gives the answering client an immediate 1-2 sentence opener
// with a 2 s realtime-setup fallback target.
func (s *Component) StartOutboundCall(
	ctx context.Context,
	st CallStore,
	packet assistantwire.OutboundCallContextPacket,
	why, matter string,
	now time.Time,
) (db.UrgentCall, assistantwire.OutboundCallContextPacket, assistantwire.CallRingResult, error) {
	if packet.CallID == "" {
		packet.CallID = assistantwire.UrgentCallID("call_" + randomHex(8))
	}
	if packet.Kind == "" {
		packet.Kind = assistantwire.UrgentCallKindUrgent
	}
	if packet.Purpose == "" {
		packet.Purpose = assistantwire.OutboundPurposeUrgent
	}
	if packet.FallbackAfterMS <= 0 {
		packet.FallbackAfterMS = DefaultRealtimeFallbackMS
	}
	packet.Title = textfmt.Cut(strings.Join(strings.Fields(packet.Title), " "), TitleMax)
	packet.Reason = sanitizeSpoken(packet.Reason, reasonMaxRunes)
	packet.Body = sanitizeSpoken(packet.Body, bodyMaxRunes)
	if strings.TrimSpace(packet.OpeningLine) == "" {
		summary := packet.Reason
		if summary == "" {
			summary = packet.Body
		}
		packet.OpeningLine = s.defaultOpeningLine(ctx, packet.Title, summary, packet.Severity, "")
	} else {
		packet.OpeningLine = sanitizeSpoken(packet.OpeningLine, openingMaxRunes)
	}
	if packet.MachineID == "" || packet.ConversationID == "" {
		m, conv := s.host.MainConversation(ctx)
		if packet.MachineID == "" {
			packet.MachineID = wireids.MachineID(m)
		}
		if packet.ConversationID == "" {
			packet.ConversationID = wireids.ConversationID(conv)
		}
	}
	if why == "" {
		why = WhyRule
	}
	if matter == "" {
		matter = "outbound:" + packet.CallID.String()
	}

	c := db.UrgentCall{
		ID:            packet.CallID.String(),
		MachineID:     string(packet.MachineID),
		Conversation:  string(packet.ConversationID),
		Matter:        matter,
		Title:         packet.Title,
		Body:          packet.Body,
		Why:           why,
		RuleID:        packet.Rule,
		RuleText:      packet.RuleText,
		Happening:     packet.Reason,
		InteractionID: string(packet.InteractionID),
		State:         CallRinging,
		Attempt:       1,
		CreatedAt:     now,
	}
	s.saveContextPacket(ctx, packet)
	res, err := s.RingNew(ctx, st, &c, now)
	return c, packet, res, err
}

func (s *Component) defaultOpeningLine(ctx context.Context, title, summary string, sev connectorwire.OncallSeverity, chat string) string {
	l := s.host.Lang(ctx)
	sum := sanitizeSpoken(summary, 160)
	if sev.Known() && chat != "" {
		return sanitizeSpoken(i18n.T(l, "assistant-urgent_call.oncall_opening", i18n.Args{
			"severity": string(sev),
			"chat":     sanitizeSpoken(chat, 40),
			"summary":  sum,
		}), openingMaxRunes)
	}
	return sanitizeSpoken(i18n.T(l, "assistant-urgent_call.generic_opening", i18n.Args{
		"title":   sanitizeSpoken(title, 40),
		"summary": sum,
	}), openingMaxRunes)
}

func (s *Component) buildPacketForCall(
	ctx context.Context,
	c db.UrgentCall,
	purpose assistantwire.OutboundCallPurpose,
	sev connectorwire.OncallSeverity,
	sourceRef string,
) assistantwire.OutboundCallContextPacket {
	reason := c.Happening
	if reason == "" {
		reason = c.Body
	}
	kind := assistantwire.UrgentCallKindUrgent
	if c.Why == WhyReview {
		kind = assistantwire.UrgentCallKindReview
	}
	return assistantwire.OutboundCallContextPacket{
		CallID:          assistantwire.UrgentCallID(c.ID),
		Kind:            kind,
		Purpose:         purpose,
		Rule:            c.RuleID,
		RuleText:        c.RuleText,
		Title:           c.Title,
		OpeningLine:     s.defaultOpeningLine(ctx, c.Title, reason, sev, ""),
		Reason:          sanitizeSpoken(reason, reasonMaxRunes),
		Body:            sanitizeSpoken(c.Body, bodyMaxRunes),
		Severity:        sev,
		SourceRef:       sourceRef,
		ConversationID:  wireids.ConversationID(c.Conversation),
		MachineID:       wireids.MachineID(c.MachineID),
		InteractionID:   wireids.InteractionID(c.InteractionID),
		FallbackAfterMS: DefaultRealtimeFallbackMS,
	}
}
