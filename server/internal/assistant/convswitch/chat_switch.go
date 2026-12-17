package convswitch

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func chatOperationID(message string) string {
	message = strings.TrimSpace(message)
	if len(message) > 122 || strings.HasPrefix(message, "h_") {
		return fmt.Sprintf("fb_sw_h_%x", sha256.Sum256([]byte(message)))
	}
	return "fb_sw_" + message
}

func chatResult(item ConversationSwitchItem) assistantwire.ChatModelSwitchResult {
	switch item.Outcome {
	case Switched, Switching, Queued:
		return assistantwire.ChatModelSwitchResult{Outcome: assistantwire.ChatSwitchOutcome(item.Outcome)}
	default:
		return assistantwire.ChatModelSwitchResult{Outcome: assistantwire.ChatRefused, ReasonKey: "assistant-feishu_cards.model_refused"}
	}
}

// ChatSwitch journals a single operation before running it. A redelivery observes the original result,
// even after the conversation moves to another segment.
func (c *Component) ChatSwitch(ctx context.Context, q assistantwire.ChatModelSwitchReq) (assistantwire.ChatModelSwitchResult, error) {
	t := q.Target
	machine, sid := t.MachineID, t.SessionID
	refused := chatResult(ConversationSwitchItem{})
	unavailable := assistantwire.ChatModelSwitchResult{Outcome: assistantwire.ChatRefused, ReasonKey: "assistant-feishu_cards.model_unavailable"}
	switches := c.host.ConversationSwitch()
	if switches == nil || machine == "" || sid == "" || (t.Kind != assistantwire.ChatMain && t.Kind != assistantwire.ChatPersona) || strings.TrimSpace(string(q.MessageID)) == "" {
		return unavailable, nil
	}
	if q.Reset && (!proto.ExecutionSpec(q.Patch).IsZero() || q.ListedLauncher != "") {
		return refused, nil
	}
	ctx = models.WithLauncherPurpose(ctx, "assistant")
	op := chatOperationID(string(q.MessageID))
	state, err := c.Refresh(ctx)
	if err != nil {
		return refused, err
	}
	for _, batch := range state.Batches {
		for _, item := range batch.Items {
			if item.OperationID == op {
				if item.Machine != machine || item.ConversationID != sid {
					return refused, nil
				}
				return chatResult(item), nil
			}
		}
	}
	missing := false
	resolve := func(ctx context.Context, m, id string) (proto.Session, error) {
		row, found := c.host.Session(ctx, m, id)
		if !found || row.Archived || !row.Assistant || row.IsDeleted() || row.PaneID != "" {
			missing = true
			return proto.Session{}, i18n.Err("assistant-feishu_cards.model_unavailable")
		}
		row.MachineID = m
		return row, nil
	}
	item := c.planItem(ctx, state, switches, machine, sid, models.ConversationExecution{}, false, nil, resolve)
	if missing {
		return unavailable, nil
	}
	if item.Outcome == Refused {
		return chatResult(item), nil
	}
	item.Target = item.Before
	item.ResetPick = q.Reset
	item.ListedPick = q.ListedLauncher != ""
	if !q.Reset {
		var alternatives []proto.ExecutionSpec
		item.Target, alternatives, err = c.host.Models().ChatTargetExecution(ctx, q, item.Before)
		if err != nil {
			if reason, ok := err.(*i18n.Message); ok && strings.HasPrefix(reason.Key, "assistant-feishu_cards.model_") {
				refused.ReasonKey = reason.Key
			}
			refused.Alternatives = alternatives
			return refused, nil
		}
	}
	item.OperationID, item.Outcome = op, Queued
	batch := ConversationSwitchBatch{ID: randomHex(16), CreatedAt: time.Now().UTC(), Items: []ConversationSwitchItem{item}, FirstTurn: false}
	if err = c.Submit(ctx, &state, batch); err != nil {
		return refused, err
	}
	if err = c.Advance(ctx, &state); err != nil {
		return refused, err
	}
	c.host.LogicalChanged()
	c.host.HistoryWake()
	return chatResult(state.batch(batch.ID).Items[0]), nil
}
