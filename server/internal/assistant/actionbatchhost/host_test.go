package actionbatchhost

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/actionbatch"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

const drafts = `{"items":[
 {"connector":"lark","command":"ex","account":"1","path":"/conversations/alpha/messages","text":"First $5"},
 {"connector":"lark","command":"ex","account":"2","path":"/messages/parent/replies","text":"Second\nall of it"}]}`

type computer struct{ online bool }

func (c *computer) NodeAnnounced(machine, capability string) bool {
	return c.online && machine == "m" && capability == nodeproto.ActionBatch
}

func TestOneCardInEachLanguage(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		var card proto.Interaction
		var calls []string
		var frozen proto.ActionBatch
		call := func(ctx context.Context, machine, method string, args, result any) error {
			b := args.(proto.ActionBatch)
			if machine != "m" || b.MachineID != "m" || b.SessionID != "s" || len(b.Items) != 2 {
				t.Fatal(b)
			}
			calls = append(calls, method)
			switch method {
			case nodeproto.InspectBatch:
				frozen = b
				*result.(*[]proto.ActionContext) = []proto.ActionContext{{Chat: "Group"}, {Chat: "Other", Sender: "Member", Excerpt: "Original"}}
			case nodeproto.ApproveBatch:
				if card.ID == "" || string(b.InteractionID) != card.ID || frozen.InteractionID != b.InteractionID || !card.ExpiresAt.Equal(b.ExpiresAt) {
					t.Fatal("wrong card")
				}
				*result.(*bool) = true
			default:
				t.Fatal(method)
			}
			return nil
		}
		wait := func(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
			if card.ID != "" || ix.Kind != proto.IxPermission || !ix.OwnerProposal || !ix.OutwardWrite || ix.AlwaysHonored == nil || *ix.AlwaysHonored || !ix.Private || len(ix.FamilyKeys)+len(ix.AlwaysKeys) != 0 || ix.ExpiresAt.Sub(ix.CreatedAt) != 10*time.Minute {
				t.Fatal(ix)
			}
			card = ix
			for _, v := range []string{"alpha", "parent", "1", "2", "Group", "Member", "Original", "First $5", `Second\nall of it`, ix.ExpiresAt.Format("15:04:05 UTC")} {
				if !strings.Contains(ix.Summary, v) {
					t.Fatalf("missing %q: %s", v, ix.Summary)
				}
			}
			yes := true
			r := proto.Resolution{Allow: &yes}
			if Permitted(ctx, ix, r) || !Permitted(FromApp(ctx), ix, r) {
				t.Fatal("untrusted answer")
			}
			return r, nil
		}
		var d Deliveries
		message, err := d.Propose(t.Context(), lang, "m", "s", []byte(drafts), &computer{true}, call, wait)
		if !d.Confirmed("m", []byte(`"`+card.ID+`"`)) || d.Confirmed("other", []byte(`"`+card.ID+`"`)) {
			t.Fatal("delivery not scoped to machine")
		}
		if err != nil || len(calls) != 2 || calls[1] != nodeproto.ApproveBatch || strings.Contains(message, card.ID) {
			t.Fatal(message, err, calls)
		}
	}
}

func TestNoGrantOnUntrustedAnswerOrUnavailableNode(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		name          string
		answer        proto.Resolution
		cards, pushes int
	}{
		{"old node", proto.Resolution{Allow: &yes}, 0, 0},
		{"inspection failed", proto.Resolution{Allow: &yes}, 0, 0},
		{"missing reply", proto.Resolution{Allow: &yes}, 0, 0},
		{"disconnect", proto.Resolution{Allow: &yes}, 1, 0},
		{"RPC failed", proto.Resolution{Allow: &yes}, 1, 1},
		{"empty acknowledgement", proto.Resolution{Allow: &yes}, 1, 1},
		{"denied", proto.Resolution{Allow: &no}, 1, 0},
		{"ordinary answer", proto.Resolution{Answers: map[string]string{"choice": "Send"}}, 1, 0},
		{"assistant", proto.Resolution{Allow: &yes, AnsweredBy: proto.AnsweredByAssistant}, 1, 0},
		{"late", proto.Resolution{Allow: &yes, Late: true}, 1, 0},
		{"always", proto.Resolution{Allow: &yes, Always: true}, 1, 0},
		{"edited", proto.Resolution{Allow: &yes, EditedText: "change"}, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &computer{tc.name != "old node"}
			cards, pushes := 0, 0
			call := func(ctx context.Context, machine, method string, args, result any) error {
				if method == nodeproto.InspectBatch {
					if tc.name == "inspection failed" {
						return errors.New("deny")
					}
					meta := []proto.ActionContext{{}, {Chat: "room", Excerpt: "Original"}}
					if tc.name == "missing reply" {
						meta[1] = proto.ActionContext{}
					}
					*result.(*[]proto.ActionContext) = meta
					return nil
				}
				pushes++
				if tc.name == "RPC failed" {
					return errors.New("disconnected")
				}
				return nil
			}
			wait := func(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
				cards++
				if tc.name == "disconnect" {
					c.online = false
				}
				return tc.answer, nil
			}
			if _, err := new(Deliveries).Propose(t.Context(), i18n.En, "m", "s", []byte(drafts), c, call, wait); err == nil || cards != tc.cards || pushes != tc.pushes {
				t.Fatal(err, cards, pushes)
			}
		})
	}
}

func TestNoTruncatedReview(t *testing.T) {
	var b proto.ActionBatch
	for i := range actionbatch.MaxItems {
		b.Items = append(b.Items, proto.ExternalAction{Connector: "lark", Command: "ex", Method: "POST", Path: "/conversations/alpha/messages", Account: "1", Body: `{"text":"` + strings.Repeat("draft", 500) + string(rune('a'+i)) + `"}`})
	}
	if _, err := render(i18n.En, b, make([]proto.ActionContext, len(b.Items))); err == nil {
		t.Fatal("oversized batch")
	}
}
