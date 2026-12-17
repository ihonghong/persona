package larkcli

// Regression tests for Feishu structured oncall card extraction:
//   - Bot-only sender enforcement (never human users), explicit trusted-sender and optional trusted-chat whitelist,
//     candidate capture without granting trust, card-level addressing only (no @all, no peer-assigned cc,
//     no topic-inherited mention), header severity precedence, recovery/resolved filtering without false positives
//     on runbook prose, and deterministic severity parsing independent of Go map iteration order.

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/connectorwire"
	adapter "github.com/nwverse/persona/server/internal/modules/lark/larkcli"
)

type oncallRegressionStore struct {
	mu   sync.Mutex
	rows map[string]json.RawMessage
	fail bool
}

func (s *oncallRegressionStore) Setting(_ context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail && key == urgentCallSettingsKey {
		return false, errors.New("settings read failed")
	}
	raw, ok := s.rows[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (s *oncallRegressionStore) PutSetting(_ context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rows == nil {
		s.rows = map[string]json.RawMessage{}
	}
	s.rows[key] = raw
	return nil
}

func (s *oncallRegressionStore) trust(t *testing.T, senders, chats []string) {
	t.Helper()
	set := map[string]any{"enabled": true, "triggers": map[string]any{"oncall": map[string]any{
		"enabled": true, "trusted_senders": senders, "trusted_chats": chats,
	}}}
	if err := s.PutSetting(context.Background(), urgentCallSettingsKey, set); err != nil {
		t.Fatal(err)
	}
}

func buildTestOncallCard(t *testing.T, header string, elements ...any) string {
	t.Helper()
	card := map[string]any{"elements": elements}
	if header != "" {
		card["header"] = map[string]any{"title": map[string]any{"tag": "plain_text", "content": header}}
	}
	raw, err := json.Marshal(card)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func collectTestOncallThing(t *testing.T, st *oncallRegressionStore, search, history []adapter.Message) connectorwire.InboxThing {
	t.Helper()
	auth := adapter.AuthStatus{OpenID: "ou_example_owner", AppID: "cli_example_persona", UserName: "Example Owner"}
	c := addressedTestConnector(t, search, history)
	if st != nil {
		c.SetStateStore(st)
	}
	groups := c.groupMessages(search, auth, nil)
	if len(groups) == 0 {
		return connectorwire.InboxThing{}
	}
	return c.thingForGroup(context.Background(), groups[0], auth)
}

var (
	regAtOwner = map[string]any{"tag": "at", "user_id": "ou_example_owner"}
	regAtAll   = map[string]any{"tag": "at", "user_id": "all"}
)

func TestOncallUntrustedAndSpoofedCardsRejected(t *testing.T) {
	cases := []struct {
		name     string
		senderID string
		sender   string
		content  string
		mentions []adapter.Mention
	}{
		{
			name: "non-oncall bot with [P0] header and @owner", senderID: "cli_example_prank_bot", sender: "Lunch Bot",
			content: buildTestOncallCard(t, "[P0] Free pizza in the kitchen", map[string]any{"tag": "markdown", "content": "Come quickly"}, regAtOwner),
		},
		{
			name: "human user with labelled severity line and On-call: owner", senderID: "ou_example_stranger", sender: "Stranger",
			content: buildTestOncallCard(t, "Please look", map[string]any{"tag": "markdown", "content": "Severity: P1"},
				map[string]any{"tag": "plain_text", "text": "On-call:"}, map[string]any{"tag": "person", "user_id": "ou_example_owner"}),
		},
		{
			name: "oncall card for peer that cc's owner", senderID: "cli_example_monitor", sender: "Example Monitor",
			content: buildTestOncallCard(t, "[P0] Example service 5xx",
				map[string]any{"tag": "plain_text", "content": "On-call: Example Peer"},
				map[string]any{"tag": "markdown", "content": "cc"}, regAtOwner),
		},
		{
			name: "card with [P1] header and @all", senderID: "cli_example_any_bot", sender: "Any Bot",
			content:  buildTestOncallCard(t, "[P1] weekly report is late", map[string]any{"tag": "markdown", "content": "hello"}, regAtAll),
			mentions: []adapter.Mention{{ID: "all", Name: "all"}},
		},
		{
			name: "P2 card relabelled by escalation-policy line", senderID: "cli_example_monitor", sender: "Example Monitor",
			content: buildTestOncallCard(t, "[P2] Disk usage 80%", map[string]any{"tag": "markdown", "content": "Escalation policy:\nLevel: P0 when usage > 99%"}, regAtOwner),
		},
		{
			name: "resolved/recovered P0 notice", senderID: "cli_example_monitor", sender: "Example Monitor",
			content: buildTestOncallCard(t, "Resolved [P0] Example service 5xx", map[string]any{"tag": "markdown", "content": "Status: recovered"}, regAtOwner),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msg := addressedMessage("om_example_card", tc.senderID, tc.sender, tc.content, "", tc.mentions)
			thing := collectTestOncallThing(t, nil, []adapter.Message{msg}, []adapter.Message{msg})
			if thing.Oncall != nil {
				t.Errorf("untrusted/spoofed card produced signal: %+v", thing.Oncall)
			}
		})
	}

	t.Run("free text never produces an oncall signal", func(t *testing.T) {
		msg := addressedMessage("om_example_text", "ou_example_stranger", "Stranger", `{"text":"[P0] Severity: P0 @Example Owner"}`, "",
			[]adapter.Mention{{ID: "ou_example_owner", Name: "Example Owner"}})
		msg.MsgType = "text"
		if thing := collectTestOncallThing(t, nil, []adapter.Message{msg}, []adapter.Message{msg}); thing.Oncall != nil {
			t.Fatalf("free text produced signal: %+v", thing.Oncall)
		}
	})
}

func TestOncallCardRulesWithSendersTrusted(t *testing.T) {
	all := []string{"cli_example_oncall", "cli_example_other_bot", "ou_example_stranger"}
	for _, tc := range []struct {
		name, senderID, content, topic string
		mentions                       []adapter.Mention
		want                           string
	}{
		{
			name: "positive control: trusted bot, [P0] header, @owner on card", senderID: "cli_example_oncall",
			content: buildTestOncallCard(t, "[P0] Example service 5xx", map[string]any{"tag": "markdown", "content": "errors up"}, regAtOwner), want: "P0",
		},
		{
			name: "real P0 with runbook prose mentioning resolved still triggers", senderID: "cli_example_oncall",
			content: buildTestOncallCard(t, "[P0] Example service 5xx",
				map[string]any{"tag": "markdown", "content": "Runbook: if not resolved in 10 min, escalate to secondary"}, regAtOwner), want: "P0",
		},
		{
			name: "human open_id even if placed in whitelist", senderID: "ou_example_stranger",
			content: buildTestOncallCard(t, "[P0] Example service 5xx", map[string]any{"tag": "markdown", "content": "errors up"}, regAtOwner),
		},
		{
			name: "assigned to a peer, owner only cc'd", senderID: "cli_example_oncall",
			content: buildTestOncallCard(t, "[P0] Example service 5xx", map[string]any{"tag": "plain_text", "content": "On-call: Example Peer"},
				map[string]any{"tag": "markdown", "content": "cc"}, regAtOwner),
		},
		{
			name: "@all rejected", senderID: "cli_example_oncall", mentions: []adapter.Mention{{ID: "all", Name: "all"}},
			content: buildTestOncallCard(t, "[P1] Example latency", map[string]any{"tag": "markdown", "content": "hello"}, regAtAll),
		},
		{
			name: "[P2] header wins over body P0 line", senderID: "cli_example_oncall",
			content: buildTestOncallCard(t, "[P2] Disk 80%", map[string]any{"tag": "markdown", "content": "Severity: P0"}, regAtOwner),
		},
		{
			name: "[P3] header wins over body Priority P0", senderID: "cli_example_oncall",
			content: buildTestOncallCard(t, "【P3】Disk 80%", map[string]any{"tag": "markdown", "content": "Priority: P0"}, regAtOwner),
		},
		{
			name: "recovered notice in header ignored", senderID: "cli_example_oncall",
			content: buildTestOncallCard(t, "[P0] Example service 5xx recovered", map[string]any{"tag": "markdown", "content": "ok"}, regAtOwner),
		},
		{
			name: "resolved status line in body ignored", senderID: "cli_example_oncall",
			content: buildTestOncallCard(t, "[P0] Example service 5xx", map[string]any{"tag": "markdown", "content": "Status: resolved"}, regAtOwner),
		},
		{
			name: "no severity anywhere ignored", senderID: "cli_example_oncall",
			content: buildTestOncallCard(t, "Example service 5xx", map[string]any{"tag": "markdown", "content": "errors up"}, regAtOwner),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := &oncallRegressionStore{}
			st.trust(t, all, nil)
			msg := addressedMessage("om_reg_card", tc.senderID, "Example Oncall", tc.content, tc.topic, tc.mentions)
			thing := collectTestOncallThing(t, st, []adapter.Message{msg}, []adapter.Message{msg})
			got := ""
			if thing.Oncall != nil {
				got = string(thing.Oncall.Severity)
			}
			if got != tc.want {
				t.Errorf("signal %q, want %q (oncall=%+v)", got, tc.want, thing.Oncall)
			}
		})
	}

	t.Run("later trusted card in topic never inherits earlier @owner mention", func(t *testing.T) {
		st := &oncallRegressionStore{}
		st.trust(t, all, nil)
		first := addressedMessage("om_reg_1", "ou_example_peer", "Peer", `{"text":"@Example Owner fyi"}`, "omt_reg_topic",
			[]adapter.Mention{{ID: "ou_example_owner", Name: "Example Owner"}})
		first.MsgType, first.MessagePosition = "text", "10"
		later := addressedMessage("om_reg_2", "cli_example_other_bot", "Other Bot",
			buildTestOncallCard(t, "[P0] something else", map[string]any{"tag": "markdown", "content": "no mention"}), "omt_reg_topic", nil)
		later.MessagePosition = "11"
		if thing := collectTestOncallThing(t, st, []adapter.Message{first}, []adapter.Message{first, later}); thing.Oncall != nil {
			t.Errorf("topic-inherited mention produced %+v", thing.Oncall)
		}
	})
}

func TestOncallTrustedSourceWhitelist(t *testing.T) {
	card := buildTestOncallCard(t, "[P0] Example service 5xx", map[string]any{"tag": "markdown", "content": "errors up"}, regAtOwner)

	t.Run("look-alike bot offered only as candidate, never active signal", func(t *testing.T) {
		st := &oncallRegressionStore{}
		st.trust(t, []string{"cli_example_oncall"}, nil)
		msg := addressedMessage("om_reg_fake", "cli_example_lookalike", "Example Oncall", card, "", nil)
		thing := collectTestOncallThing(t, st, []adapter.Message{msg}, []adapter.Message{msg})
		if thing.Oncall != nil {
			t.Fatalf("look-alike bot produced a signal: %+v", thing.Oncall)
		}
		if thing.OncallCandidate == nil || thing.OncallCandidate.SenderApp != "cli_example_lookalike" {
			t.Fatalf("look-alike bot not offered as candidate by its own id: %+v", thing.OncallCandidate)
		}
	})
	t.Run("trusted bot in untrusted chat rejected", func(t *testing.T) {
		st := &oncallRegressionStore{}
		st.trust(t, []string{"cli_example_oncall"}, []string{"oc_example_oncall_room"})
		msg := addressedMessage("om_reg_chat", "cli_example_oncall", "Example Oncall", card, "", nil)
		if thing := collectTestOncallThing(t, st, []adapter.Message{msg}, []adapter.Message{msg}); thing.Oncall != nil {
			t.Fatalf("trusted bot in untrusted chat produced a signal: %+v", thing.Oncall)
		}
	})
	t.Run("entry removed in settings takes effect immediately", func(t *testing.T) {
		st := &oncallRegressionStore{}
		st.trust(t, []string{"cli_example_oncall"}, nil)
		msg := addressedMessage("om_reg_rm", "cli_example_oncall", "Example Oncall", card, "", nil)
		if thing := collectTestOncallThing(t, st, []adapter.Message{msg}, []adapter.Message{msg}); thing.Oncall == nil {
			t.Fatalf("trusted bot from stored settings produced no signal")
		}
		st.trust(t, nil, nil)
		if thing := collectTestOncallThing(t, st, []adapter.Message{msg}, []adapter.Message{msg}); thing.Oncall != nil {
			t.Fatalf("bot still trusted after whitelist emptied: %+v", thing.Oncall)
		}
	})
	t.Run("settings read failure fails closed", func(t *testing.T) {
		st := &oncallRegressionStore{fail: true}
		msg := addressedMessage("om_reg_err", "cli_example_oncall", "Example Oncall", card, "", nil)
		if thing := collectTestOncallThing(t, st, []adapter.Message{msg}, []adapter.Message{msg}); thing.Oncall != nil {
			t.Fatalf("failed settings read produced a signal: %+v", thing.Oncall)
		}
	})
}

func TestOncallCardSeverityDeterministic(t *testing.T) {
	var root any
	if err := json.Unmarshal([]byte(`{"elements":[{"tag":"div",
		"fields":[{"text":{"tag":"lark_md","content":"Severity: P2"}}],
		"extra":{"tag":"button","text":{"tag":"plain_text","content":"Severity: P0"}}}]}`), &root); err != nil {
		t.Fatal(err)
	}
	seen := map[connectorwire.OncallSeverity]int{}
	for range 200 {
		sev, _ := parseInteractiveCardOncall(root)
		seen[sev]++
	}
	if len(seen) > 1 {
		t.Errorf("the same card parsed to different severities across runs: %v", seen)
	}
}

func TestOncallConflictingBodySeveritiesFailSafe(t *testing.T) {
	for _, tc := range []struct {
		what, card string
		want       connectorwire.OncallSeverity
	}{
		{"P2 field and P0 button suppress alert", `{"elements":[{"tag":"div","fields":[{"text":{"tag":"lark_md","content":"Severity: P2"}}],"extra":{"tag":"button","text":{"tag":"plain_text","content":"Severity: P0"}}}]}`, ""},
		{"P2 then P0 in two fields suppress alert", `{"elements":[{"tag":"div","fields":[{"text":{"tag":"lark_md","content":"Severity: P2"}},{"text":{"tag":"lark_md","content":"Severity: P0"}}]}]}`, ""},
		{"P0 and P1 in body downgrade to P1", `{"elements":[{"tag":"div","fields":[{"text":{"tag":"lark_md","content":"Severity: P0"}},{"text":{"tag":"lark_md","content":"Priority: P1"}}]}]}`, connectorwire.OncallSeverityP1},
		{"negated 'not resolved' in P0 header still triggers P0", `{"header":{"title":{"tag":"plain_text","content":"[P0] Service still not resolved after 10 min"}},"elements":[]}`, connectorwire.OncallSeverityP0},
	} {
		t.Run(tc.what, func(t *testing.T) {
			var root any
			if err := json.Unmarshal([]byte(tc.card), &root); err != nil {
				t.Fatal(err)
			}
			if got, _ := parseInteractiveCardOncall(root); got != tc.want {
				t.Errorf("%s: parsed severity %q, want %q", tc.what, got, tc.want)
			}
		})
	}
}
