package larkxdm

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/guestworkspace"
	"github.com/nwverse/persona/server/internal/rpc"
)

func parseConfig(raw json.RawMessage) config {
	var in struct {
		Enabled       bool          `json:"guest_dm_enabled"`
		Mode          string        `json:"guest_dm_mode"`
		Senders       []string      `json:"guest_dm_allowed_senders"`
		Chats         []string      `json:"guest_dm_allowed_chats"`
		Projects      []string      `json:"guest_dm_project_summaries"`
		Topics        []string      `json:"guest_dm_topic_summaries"`
		Memory        []string      `json:"guest_dm_memory_files"`
		MainSummaries []string      `json:"guest_dm_main_chat_summaries"`
		OwnerNote     string        `json:"guest_dm_owner_note"`
		VisitorRules  []visitorRule `json:"guest_dm_visitor_rules"`
		ReadOnlyTools bool          `json:"guest_dm_readonly_tools"`
		FullSession   bool          `json:"guest_dm_full_session"`
		Review        string        `json:"guest_dm_review"`
		ReviewError   string        `json:"guest_dm_on_review_error"`
		ReviewPrompt  string        `json:"guest_dm_review_prompt"`
		HoldNotice    string        `json:"guest_dm_hold_notice"`
		Hourly        int           `json:"guest_dm_per_sender_hourly"`
		Daily         int           `json:"guest_dm_per_sender_daily"`
		QuestionMax   int           `json:"guest_dm_question_max_chars"`
		AnswerMax     int           `json:"guest_dm_max_answer_chars"`
		IdleHours     int           `json:"guest_dm_conversation_idle_hours"`
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &in)
	}
	c := config{enabled: in.Enabled, mode: in.Mode, senders: map[string]bool{}, chats: map[string]bool{},
		projects: in.Projects, topics: in.Topics, memory: in.Memory, mainSummaries: in.MainSummaries,
		ownerNote: in.OwnerNote, visitorRules: normalizeVisitorRules(in.VisitorRules),
		readonlyTools: in.ReadOnlyTools, fullSession: in.FullSession,
		review: in.Review, reviewError: in.ReviewError, reviewPrompt: strings.TrimSpace(in.ReviewPrompt),
		holdNotice: strings.TrimSpace(in.HoldNotice), hourly: in.Hourly, daily: in.Daily,
		questionMax: in.QuestionMax, answerMax: in.AnswerMax, idleHours: in.IdleHours}
	for _, id := range in.Senders {
		if id = strings.TrimSpace(id); id != "" {
			c.senders[id] = true
		}
	}
	for _, id := range in.Chats {
		if id = strings.TrimSpace(id); id != "" {
			c.chats[id] = true
		}
	}
	if c.mode == "" {
		c.mode = modeOff
	}
	if c.review == "" {
		c.review = "model_and_rules"
	}
	if c.reviewError == "" {
		c.reviewError = "confirm"
	}
	if c.hourly <= 0 {
		c.hourly = defaultHourly
	}
	if c.daily <= 0 {
		c.daily = defaultDaily
	}
	if c.questionMax <= 0 {
		c.questionMax = questionMax
	}
	if c.answerMax <= 0 {
		c.answerMax = answerMax
	}
	if c.idleHours <= 0 {
		c.idleHours = defaultIdleHours
	}
	return c
}

// normalizeVisitorRules drops empty rules and trims the ids; malformed entries are ignored rather than widening access.
func normalizeVisitorRules(in []visitorRule) []visitorRule {
	out := make([]visitorRule, 0, len(in))
	for _, r := range in {
		r.Sender = strings.TrimSpace(r.Sender)
		r.Chat = strings.TrimSpace(r.Chat)
		r.Rules = strings.TrimSpace(r.Rules)
		if r.Sender == "" || r.Rules == "" {
			continue
		}
		out = append(out, r)
	}
	return out
}

// rulesFor returns the exact sender+chat rule, then a sender-wide rule (empty chat), then "".
func (c config) rulesFor(sender, chat string) string {
	for _, r := range c.visitorRules {
		if r.Sender == sender && r.Chat == chat {
			return r.Rules
		}
	}
	for _, r := range c.visitorRules {
		if r.Sender == sender && r.Chat == "" {
			return r.Rules
		}
	}
	return ""
}

func admission(c config, m message) string {
	if !c.enabled || c.mode == "" || c.mode == modeOff {
		return "off"
	}
	if c.mode != modeShadow && c.mode != modeConfirm && c.mode != modeAuto {
		return "bad_mode"
	}
	if m.Guest == nil || m.Owner == nil || *m.Owner || m.ChatKind != string(channel.ChatKindDirect) {
		return "not_guest_dm"
	}
	g := m.Guest
	if g.Version != guestVersion || g.Trigger != "agent" && g.Trigger != "mention" {
		return "bad_descriptor"
	}
	if m.ID == "" || g.RequestID != m.ID || g.ChatID != m.ChatID || m.ChatID == "" || g.SenderID == "" || g.SenderID == "me" {
		return "bad_identity"
	}
	if !c.senders[g.SenderID] || len(c.senders) == 0 {
		return "sender_not_allowed"
	}
	if len(c.chats) > 0 && !c.chats[m.ChatID] {
		return "chat_not_allowed"
	}
	if m.Context != "" || m.Quote != "" || m.Forward != "" || m.Thread != "" || m.Topic != "" ||
		len(m.Images) != 0 || len(m.Files) != 0 {
		return "unsupported_context"
	}
	question := strings.TrimSpace(m.Text)
	if question == "" || utf8.RuneCountInString(question) > c.questionMax {
		return "bad_question"
	}
	if c.reviewError != "confirm" && c.reviewError != "block" || c.review != "rules" && c.review != "model_and_rules" {
		return "bad_review_policy"
	}
	return ""
}

func (s *Service) init() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == nil {
		s.seen = map[string]time.Time{}
	}
	if s.hours == nil {
		s.hours = map[string][]time.Time{}
	}
	if s.days == nil {
		s.days = map[string][]time.Time{}
	}
	if s.running == nil {
		s.running = map[string]bool{}
	}
}

// Take reserves one request: "", duplicate, busy or rate_limited.
func (s *Service) Take(key, messageID string, now time.Time, hourly, daily int) string {
	s.init()
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, at := range s.seen {
		if now.Sub(at) > 24*time.Hour {
			delete(s.seen, id)
		}
	}
	if _, ok := s.seen[messageID]; ok {
		return "duplicate"
	}
	if s.running[key] {
		return "busy"
	}
	hour := s.hours[key]
	for len(hour) > 0 && now.Sub(hour[0]) >= time.Hour {
		hour = hour[1:]
	}
	day := s.days[key]
	for len(day) > 0 && now.Sub(day[0]) >= 24*time.Hour {
		day = day[1:]
	}
	if len(hour) >= hourly || len(day) >= daily {
		s.hours[key], s.days[key] = hour, day
		return "rate_limited"
	}
	s.seen[messageID] = now
	s.hours[key] = append(hour, now)
	s.days[key] = append(day, now)
	s.running[key] = true
	return ""
}

// Release forgets an assistant rejection so a retry of the same id is not a duplicate and the failed hand-over does
// not consume quota.
func (s *Service) Release(key, messageID string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen[messageID].Equal(at) {
		delete(s.seen, messageID)
	}
	s.hours[key] = dropTime(s.hours[key], at)
	s.days[key] = dropTime(s.days[key], at)
}

func dropTime(list []time.Time, at time.Time) []time.Time {
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].Equal(at) {
			return append(list[:i:i], list[i+1:]...)
		}
	}
	return list
}

// Done clears the in-flight reservation.
func (s *Service) Done(key string) {
	s.mu.Lock()
	delete(s.running, key)
	s.mu.Unlock()
}

// HourlyCount returns the current hour bucket length for focused integration assertions.
func (s *Service) HourlyCount(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.hours[key])
}

// Receive handles one plugin channel.receive only after the manager's own policy admits it. It never issues an owner
// action and never calls the ordinary channels.receive path.
func (s *Service) Receive(ctx context.Context, h Host, raw json.RawMessage) (bool, error) {
	var m message
	if err := json.Unmarshal(raw, &m); err != nil {
		return true, err
	}
	cfg := parseConfig(h.ConfigRaw())
	if why := admission(cfg, m); why != "" {
		if why != "off" && why != "sender_not_allowed" && why != "not_guest_dm" {
			h.Audit("refused", why, map[string]any{"chat_id": m.ChatID, "request_id": m.ID})
		}
		return true, nil
	}
	key := m.Guest.SenderID + "/" + m.ChatID
	now := time.Now().UTC()
	switch why := s.Take(key, m.ID, now, cfg.hourly, cfg.daily); why {
	case "":
	case "busy":
		h.Audit("refused", guestBusy, map[string]any{"chat_id": m.ChatID, "request_id": m.ID})
		return true, &rpc.Error{Code: assistantwire.CodeGuestBusy, Message: "another visitor request is being handed over"}
	default:
		h.Audit("refused", why, map[string]any{"chat_id": m.ChatID, "request_id": m.ID})
		return true, nil
	}
	expiresAt := time.Now().Add(30 * time.Minute)
	// Phase one stops injecting the hand-written project/topic summary lists: the read-only tool tier lets the
	// visitor query the live knowledge base. The old keys stay parsed for config compatibility but are not injected.
	visitorRules := cfg.rulesFor(m.Guest.SenderID, m.ChatID)
	turn := assistantwire.LarkxDMGuestTurn{
		RequestID: assistantwire.LarkxDMRequestID(m.ID), MessageID: assistantwire.LarkxDMRequestID(m.ID),
		ChatID: assistantwire.LarkxDMRequestChatID(m.ChatID), SenderID: assistantwire.LarkxDMSenderID(m.Guest.SenderID),
		Question: strings.TrimSpace(m.Text), Mode: cfg.mode,
		MemoryFiles: cfg.memory, MainSummaries: cfg.mainSummaries, OwnerNote: cfg.ownerNote,
		VisitorRules: visitorRules, ReadOnlyTools: cfg.readonlyTools, FullSession: cfg.fullSession,
		Review:        cfg.review,
		OnReviewError: cfg.reviewError, ReviewPrompt: cfg.reviewPrompt, HoldNotice: cfg.holdNotice,
		MaxAnswer: cfg.answerMax, IdleHours: cfg.idleHours, ExpiresAt: expiresAt,
	}
	// An exact-pair workspace grant upgrades the turn to the native research guest with bounded read tools.
	if wh, ok := h.(WorkspaceHost); ok {
		if revision, tools, autoSend, granted := s.WorkspaceBinding(ctx, wh, m.Guest.SenderID, m.ChatID, m.ID); granted {
			if turn.Mode != modeShadow {
				turn.Mode = modeConfirm
			}
			turn.WorkspaceRevision = revision
			turn.WorkspaceTools = tools
			turn.WorkspaceAutoSend = autoSend
			turn.ExpiresAt = time.Now().Add(guestworkspace.GuestDuration + 20*time.Second)
		}
	}
	h.Audit("triggered", "", map[string]any{
		"chat_id": m.ChatID, "sender_id": m.Guest.SenderID, "request_id": m.ID, "mode": cfg.mode,
	})
	err := h.CallAssistant(ctx, turn)
	s.Done(key)
	if err != nil {
		s.Release(key, m.ID, now)
		reason := "assistant_unavailable"
		var re *rpc.Error
		if errors.As(err, &re) && re.Code == assistantwire.CodeGuestBusy {
			reason = guestBusy
		}
		h.Audit("failed", reason, map[string]any{"request_id": m.ID})
	}
	return true, err
}

// Audit forwards assistant metadata with the fixed larkx_dm_ prefix. No question or draft is accepted.
func Audit(h Host, a assistantwire.LarkxDMGuestAudit) {
	if a.Action == "" || len(a.Action) > 40 {
		return
	}
	h.Audit(a.Action, a.Reason, map[string]any{"chat_id": a.ChatID, "sender_id": a.SenderID,
		"request_id": a.Request, "session_id": a.Session})
}
