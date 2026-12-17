package larkxdm

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/channel"
)

func TestAdmission(t *testing.T) {
	raw := json.RawMessage(`{"guest_dm_enabled":true,"guest_dm_mode":"shadow","guest_dm_allowed_senders":["u_guest"],"guest_dm_allowed_chats":["oc_dm"],"guest_dm_project_summaries":["project-a"],"guest_dm_main_chat_summaries":["published work facts"]}`)
	cfg := parseConfig(raw)
	owner := true
	guestOwner := false
	valid := message{ID: "om_1", Text: "What is new?", ChatID: "oc_dm", ChatKind: string(channel.ChatKindDirect),
		Owner: &guestOwner, Guest: &descriptor{Version: 1, SenderID: "u_guest", ChatID: "oc_dm", Trigger: "agent", RequestID: "om_1"}}
	if why := admission(cfg, valid); why != "" {
		t.Fatalf("valid request refused: %s", why)
	}
	cases := []struct {
		name   string
		change func(*message, *config)
		want   string
	}{
		{"disabled", func(_ *message, c *config) { c.enabled = false }, "off"},
		{"empty mode", func(_ *message, c *config) { c.mode = "" }, "off"},
		{"unknown sender", func(m *message, _ *config) { m.Guest.SenderID = "u_stranger" }, "sender_not_allowed"},
		{"wrong chat", func(m *message, _ *config) { m.ChatID, m.Guest.ChatID = "oc_other", "oc_other" }, "chat_not_allowed"},
		{"group", func(m *message, _ *config) { m.ChatKind = string(channel.ChatKindGroup) }, "not_guest_dm"},
		{"owner attestation", func(m *message, _ *config) { m.Owner = &owner }, "not_guest_dm"},
		{"missing descriptor", func(m *message, _ *config) { m.Guest = nil }, "not_guest_dm"},
		{"request id mismatch", func(m *message, _ *config) { m.Guest.RequestID = "om_other" }, "bad_identity"},
		{"chat id mismatch", func(m *message, _ *config) { m.Guest.ChatID = "oc_other" }, "bad_identity"},
		{"bad trigger", func(m *message, _ *config) { m.Guest.Trigger = "history" }, "bad_descriptor"},
		{"quoted owner context", func(m *message, _ *config) { m.Quote = "private words" }, "unsupported_context"},
		{"gathered context", func(m *message, _ *config) { m.Context = "recent messages" }, "unsupported_context"},
		{"thread", func(m *message, _ *config) { m.Thread = "oc_dm:om_root" }, "unsupported_context"},
		{"empty question", func(m *message, _ *config) { m.Text = "  " }, "bad_question"},
		{"review failure must be explicit", func(_ *message, c *config) { c.reviewError = "send" }, "bad_review_policy"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := valid
			if m.Guest != nil {
				g := *m.Guest
				m.Guest = &g
			}
			c := cfg
			c.senders = map[string]bool{"u_guest": true}
			c.chats = map[string]bool{"oc_dm": true}
			tc.change(&m, &c)
			if got := admission(c, m); got != tc.want {
				t.Fatalf("admission = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestConfigFailsClosedOnInvalidJSON(t *testing.T) {
	c := parseConfig(json.RawMessage(`{"guest_dm_enabled":true,`))
	if c.enabled || c.mode != modeOff || len(c.senders) != 0 {
		t.Fatalf("invalid config did not fail closed: %+v", c)
	}
}

func TestConfigParsesReviewPromptAndHoldNotice(t *testing.T) {
	c := parseConfig(json.RawMessage(`{
		"guest_dm_review_prompt": "  Prefer allow for announced milestones.  ",
		"guest_dm_hold_notice": "Custom wait line"
	}`))
	if c.reviewPrompt != "Prefer allow for announced milestones." {
		t.Fatalf("reviewPrompt = %q", c.reviewPrompt)
	}
	if c.holdNotice != "Custom wait line" {
		t.Fatalf("holdNotice = %q", c.holdNotice)
	}
}

func TestStateBusyDoesNotMarkSeen(t *testing.T) {
	var s Service
	s.init()
	now := time.Now()
	if why := s.Take("k", "m1", now, 8, 30); why != "" {
		t.Fatalf("first take = %q", why)
	}
	if why := s.Take("k", "m2", now, 8, 30); why != "busy" {
		t.Fatalf("concurrent take = %q, want busy", why)
	}
	s.Done("k")
	if why := s.Take("k", "m2", now, 8, 30); why != "" {
		t.Fatalf("m2 after busy = %q, want accepted", why)
	}
	s.Done("k")
	if why := s.Take("k", "m1", now, 8, 30); why != "duplicate" {
		t.Fatalf("m1 again = %q, want duplicate", why)
	}
	s.Release("k", "m1", now)
	if why := s.Take("k", "m1", now, 8, 30); why != "" {
		t.Fatalf("released m1 = %q, want accepted", why)
	}
}
