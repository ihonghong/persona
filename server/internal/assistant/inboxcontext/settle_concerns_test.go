package inboxcontext

import (
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func msg(id, sender, text, replyTo string, mine bool) SettleMessage {
	return NewSettleMessage(id, strings.TrimPrefix(id, "m"), "", sender, text, replyTo, "", mine)
}

func namesLex(text string) bool { return strings.Contains(strings.ToLower(text), "lex") }

// The recheck asks the model only when a later message concerns the owner: in a group a reply to the event, a message
// of whoever wrote it, the owner's own, a reply in a chain under the event or under the owner's message, or one naming
// the owner; in a direct chat any message; with others (no grouping model reads the group) any message, and any message
// newer than the last batch the grouping model read (readTo; N6). The group's own talk the model read asks nothing.
func TestSettleConcernsOwner(t *testing.T) {
	event := msg("m100", "Asker", "@Alex Example can you deploy?", "", false)
	cases := []struct {
		name          string
		group, others bool
		seen          string
		later         []SettleMessage
		want          bool
	}{
		{"group chatter", true, false, "", []SettleMessage{msg("m101", "Bob", "lunch at noon?", "", false)}, false},
		{"a reply to the event", true, false, "", []SettleMessage{msg("m101", "Bob", "I can take it", "m100", false)}, true},
		{"the event's writer follows up", true, false, "", []SettleMessage{msg("m101", "Asker", "never mind, done", "", false)}, true},
		{"the owner's own message", true, false, "", []SettleMessage{msg("m101", "Me", "on it", "", true)}, true},
		{"a message naming an alias", true, false, "", []SettleMessage{msg("m101", "Bob", "Lex is out today", "", false)}, true},
		{"a direct chat's message", false, false, "", []SettleMessage{msg("m101", "Bob", "ok", "", false)}, true},
		// H5: a reply to a reply the model already saw is still in the event's exchange.
		{"a chained reply after what the model saw", true, false, "101", []SettleMessage{
			msg("m101", "Bob", "I can help check", "m100", false),
			msg("m102", "Carol", "Already deployed and verified, all done", "m101", false),
		}, true},
		{"a reply to the owner's earlier message", true, false, "", []SettleMessage{
			msg("m099", "Me", "I will do it after lunch", "", true),
			msg("m101", "Carol", "thanks, no rush", "m099", false),
		}, true},
		// H5: when no grouping model reads the group, a third party closing the event unquoted is asked about.
		{"a third party closes it, no grouping model", true, true, "", []SettleMessage{msg("m101", "Dana", "already deployed, no need", "", false)}, true},
		{"a third party closes it, the grouping model reads it", true, false, "", []SettleMessage{msg("m101", "Dana", "already deployed, no need", "", false)}, false},
		{"only what the model saw", true, true, "101", []SettleMessage{msg("m101", "Dana", "ok", "", false)}, false},
		// N6: what came after the grouping model's last batch is not read by it, whatever it read before.
		{"a third party closes it after the model's last batch", true, false, "", []SettleMessage{msg("m101", "Dana", "already deployed, no need", "", false)}, true},
		{"chatter the model read", true, false, "", []SettleMessage{msg("m101", "Bob", "lunch at noon?", "", false)}, false},
	}
	readTo := map[string]string{ // the newest position the grouping model read (else every one)
		"a third party closes it after the model's last batch": "100", "chatter the model read": "101"}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msgs := append([]SettleMessage{event}, tc.later...)
			to := readTo[tc.name]
			read := func(pos string) bool { return to == "" || PositionAfter(to, pos) || pos == to }
			if tc.others {
				read = nil
			}
			if got := SettleConcernsOwner("m100", "(id=m100)", "100", "", "", tc.seen, tc.group, read, msgs, namesLex); got != tc.want {
				t.Fatalf("SettleConcernsOwner = %v, want %v", got, tc.want)
			}
		})
	}
}

// AddressesOwner reads the Lark plugin's notes: a reply to or in the topic of the owner's own message or to a reply
// chained under it, and the sender's "@ me" note, in the messages new since the last sort only (N2: lark-cli's ": ",
// a chain of replies, a message over several lines).
func TestAddressesOwner(t *testing.T) {
	ctx := "飞书群「Team」里的一件事：\n" +
		"[12-14 09:00] Alice：can someone look (id=om_1)\n" +
		"[12-14 09:01] 我：I will take the rollout (id=om_2, 回复 om_1)\n" +
		"[12-14 09:02] Bob：lunch? (id=om_3)\n"
	for fresh, want := range map[string]bool{
		"[12-14 09:03] Carol：done on my side (id=om_4, 回复 om_2)":                         true,
		"[12-14 09:03] Carol：following up (id=om_4, 回复 om_3, 话题 om_2)":                   true,
		"[12-14 09:03] Carol（@了我）：hi (id=om_4)":                                          true,
		"[12-14 09:03] Carol：replying to Alice (id=om_4, 回复 om_1)":                       false,
		"[12-14 09:03] Carol：plain chatter (id=om_4)":                                    false,
		"[2026-12-16T09:03:00Z] ReleaseBot（@了我）: please approve the deploy":              true,
		"[2026-12-16T09:03:00Z] ReleaseBot: the deploy is out, @了我 is not a sender note": false,
		// A bare ":" may be part of a sender's name: the note before the separator still counts.
		"[2026-12-16T09:03:00Z] CI:ReleaseBot（@了我）: please approve the deploy": true,
		"[12-14 09:03] SRE:OnCall（@了我）：please approve the deploy (id=om_4)":    true,
		"[12-14 09:03] Carol：ratio 1:2（@了我）：not a sender note (id=om_4)":       false,
		"": false,
	} {
		if got := AddressesOwner(ctx+fresh+"\n", fresh); got != want {
			t.Errorf("AddressesOwner(%q) = %v, want %v", fresh, got, want)
		}
	}
	if !AddressesOwner("我（10-30 07:58）：在吗 (id=a1)\n张三：回你 (id=a2, 回复 a1)\n", "张三：回你 (id=a2, 回复 a1)") {
		t.Error("the older owner-line form was not read")
	}
	chain := ctx + "[12-14 09:03] Carol：checking staging (id=om_4, 回复 om_2)\n"
	for _, tc := range []struct {
		name, context, fresh string
		want                 bool
	}{
		{"a reply to a reply to the owner", chain, "[12-14 09:04] Dana：staging passed, go ahead (id=om_5, 回复 om_4)", true},
		{"a reply to a reply to someone else", chain, "[12-14 09:04] Dana：sure (id=om_5, 回复 om_3)", false},
		{"a reply to the owner's message over two lines", "[12-14 09:01] 我：two things:\n1. rollout 2. rollback (id=om_2)\n",
			"[12-14 09:03] Carol：doing #2 now (id=om_3, 回复 om_2)", true},
		{"a new message over two lines that replies", ctx, "[12-14 09:04] Dana：see\nabove (id=om_5, 回复 om_2)", true},
		// The owner's message runs to its note, whatever its lines start with: a pasted log line, a forwarded message,
		// or the plugin's older form with no time in front.
		{"a reply to the owner's message with a pasted log line",
			"[12-14 09:01] 我：checking this prod alert:\n[2026-12-14T08:59:12Z] ERROR db pool exhausted (id=om_2)\n",
			"[12-14 09:03] Carol：please approve the failover now (id=om_3, 回复 om_2)", true},
		{"a reply to the owner's forwarded message",
			"[12-14 09:01] 我：forwarded from on-call:\n[12-14 08:55] AlertBot：DB latency > 2s (id=om_2)\n",
			"[12-14 09:03] Carol：please approve the failover now (id=om_3, 回复 om_2)", true},
		{"a reply to the owner's message over two lines in the older form", "我（10-30 07:58）：两件事：\n1. 发布 2. 回滚 (id=a1)\n",
			"张三：优先处理第2件，马上回滚 (id=a2, 回复 a1)", true},
		{"an @ after a message with no note", "[12-14 09:02] Bob：a message with no note\n", "[12-14 09:03] Carol（@了我）：hi (id=om_4)",
			true},
		{"a reply to the owner's message after one with no note",
			"[12-14 09:00] Bob：a message with no note\n[12-14 09:01] 我：on it (id=om_2)\n",
			"[12-14 09:03] Carol：thanks (id=om_3, 回复 om_2)", true},
		{"a reply to someone else's message with a pasted line",
			"[12-14 09:01] Bob：see this:\n[2026-12-14T08:59:12Z] ERROR db pool exhausted (id=om_2)\n",
			"[12-14 09:03] Carol：on it (id=om_3, 回复 om_2)", false},
	} {
		if got := AddressesOwner(tc.context+tc.fresh+"\n", tc.fresh); got != tc.want {
			t.Errorf("%s: AddressesOwner = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestKnownReadErrorAndToolUnsupported(t *testing.T) {
	if KnownReadError(assistantwire.ReadTimeout) != assistantwire.ReadTimeout || KnownReadError("brand_new") != assistantwire.ReadFailed {
		t.Fatal("KnownReadError")
	}
	if SettleToolUnsupported(nil) || !SettleToolUnsupported(errors.New("lark does not relate batches")) || SettleToolUnsupported(errors.New("timeout")) {
		t.Fatal("SettleToolUnsupported")
	}
}
