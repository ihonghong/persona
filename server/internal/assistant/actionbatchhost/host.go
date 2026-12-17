// Package actionbatchhost prepares one owner decision and delivers it only
// to the computer that inspected the requests for this conversation.
//
//persona:layer application
package actionbatchhost

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/actionbatch"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type announcer interface{ NodeAnnounced(string, string) bool }
type callNode func(context.Context, string, string, any, any) error
type ask func(context.Context, proto.Interaction) (proto.Resolution, error)

var unavailable = errors.New("exact batch approval unavailable; no messages sent. Use the ordinary per-command confirmation flow")

func (d *Deliveries) Propose(ctx context.Context, lang i18n.Lang, machine, session string, raw []byte, devices any, call callNode, wait ask) (string, error) {
	items, err := actionbatch.Parse(raw)
	if err != nil {
		return "", err
	}
	nodes, ok := devices.(announcer)
	if !ok || strings.TrimSpace(machine) == "" || strings.TrimSpace(session) == "" {
		return "", unavailable
	}
	now := time.Now().UTC()
	b := proto.ActionBatch{MachineID: wireids.MachineID(machine), SessionID: wireids.SessionID(session), InteractionID: wireids.InteractionID("external-" + rand.Text()), ExpiresAt: now.Add(actionbatch.Lifetime), Items: items}
	rpc := func(method string, result any) bool {
		if !nodes.NodeAnnounced(machine, nodeproto.ActionBatch) || ctx.Err() != nil || !time.Now().Before(b.ExpiresAt) {
			return false
		}
		bounded, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		return call(bounded, machine, method, b, result) == nil && bounded.Err() == nil
	}
	var meta []proto.ActionContext
	if !rpc(nodeproto.InspectBatch, &meta) || len(meta) != len(items) {
		return "", unavailable
	}
	summary, err := render(lang, b, meta)
	if err != nil {
		return "", err
	}
	never := false
	ix := proto.Interaction{ID: string(b.InteractionID), MachineID: machine, SessionID: session, CreatedAt: now, ExpiresAt: b.ExpiresAt,
		Kind: proto.IxPermission, ToolName: actionbatch.Tool, Summary: summary, OwnerProposal: true, Private: true,
		WriteOperation: true, OutwardWrite: true, DecisionClass: proto.DecisionOutward, AlwaysHonored: &never, NoHandBack: true}
	r, err := wait(ctx, ix)
	if err != nil {
		return "", err
	}
	if !explicit(r) {
		return "", errors.New("the owner did not approve this batch. Do not send or retry")
	}
	var installed bool
	if !rpc(nodeproto.ApproveBatch, &installed) || !installed {
		return "", unavailable
	}
	d.received(b)
	return "Approved once. No messages sent yet. Run each listed command separately with its exact account, target and JSON text body before " + b.ExpiresAt.Format(time.RFC3339) + ". Stop on any uncertain result.", nil
}

func render(lang i18n.Lang, b proto.ActionBatch, meta []proto.ActionContext) (string, error) {
	var out strings.Builder
	out.WriteString(i18n.T(lang, "assistant-action_batch.review", i18n.Args{"count": len(b.Items), "expiry": b.ExpiresAt.Format("2006-01-02 15:04:05 UTC")}))
	for i, a := range b.Items {
		adapter, _ := actionbatch.For(a.Connector)
		chat, reply, text, _ := adapter.Inspect(a)
		m := meta[i]
		if m.Chat != "" {
			chat = strconv.Quote(m.Chat) + " " + chat
		}
		fmt.Fprintf(&out, "\n\n%d. %s", i+1, i18n.T(lang, "assistant-action_batch.from", i18n.Args{"account": a.Account, "command": a.Command}))
		if chat != "" {
			out.WriteString("\n" + i18n.T(lang, "assistant-action_batch.to", i18n.Args{"chat": chat}))
		}
		if reply != "" {
			if m.Excerpt == "" {
				return "", errors.New("reply context unavailable; use the ordinary confirmation flow")
			}
			out.WriteString("\n" + i18n.T(lang, "assistant-action_batch.reply", i18n.Args{"message": reply, "sender": strconv.Quote(m.Sender), "excerpt": strconv.Quote(m.Excerpt)}))
		}
		// Quote draft data so a newline cannot start a forged recipient or another item.
		out.WriteString("\n" + i18n.T(lang, "assistant-action_batch.text", i18n.Args{"text": strconv.Quote(text)}))
	}
	if out.Len() > 12000 {
		return "", errors.New("batch too long to review in full; propose fewer messages")
	}
	return out.String(), nil
}

// Only the authenticated app resolution path can mark an affirmative
// answer. Channel replies, stored rules and ordinary decisions cannot.
type ownerRoute struct{}

func FromApp(ctx context.Context) context.Context { return context.WithValue(ctx, ownerRoute{}, true) }
func Permitted(ctx context.Context, ix proto.Interaction, r proto.Resolution) bool {
	return !ix.OwnerProposal || ix.ToolName != actionbatch.Tool || r.Allow == nil || !*r.Allow || ctx.Value(ownerRoute{}) == true && explicit(r)
}
func explicit(r proto.Resolution) bool {
	return r.UserAllowed() && !r.Always && r.AlwaysAllow == nil && !r.Pending && r.EditedText == "" && r.SelectedSender == "" && r.Action == "" && r.Approve == nil && len(r.Answers) == 0 && len(r.Values) == 0
}

// Tools lists the always-available proposal entry point. Capability checks
// belong to the selected machine, which is known only at call time.
func Tools() []string { return []string{actionbatch.Tool} }
