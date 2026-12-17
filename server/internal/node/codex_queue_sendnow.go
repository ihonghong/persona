package node

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type codexQueueListPage struct {
	Data       []codexqueue.Entry `json:"data"`
	NextCursor string             `json:"nextCursor"`
}

const codexQueueMaxPages = 32

// sendCodexQueuedNow delivers one queued Codex follow-up:
//   - While a turn runs, it steers the unique entry (`turn/steer`) and deletes it from the queue (#21867).
//   - When idle after an interrupted turn, Codex pauses queue auto-drain; `thread/queue/start` atomically
//     pops and starts the matched submission (#34268). After a normal completed turn it still refuses so
//     Persona never races Codex's own auto-drain.
func (n *Node) sendCodexQueuedNow(ctx context.Context, id string) error {
	unlock, err := n.inputTurn(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()

	c, t, err := n.codexOwnerCtx(ctx, id)
	if err != nil {
		if rpcCode(err) == codeRouteUnavailable {
			return err
		}
		return refusal("send_now_unsupported", "This Codex conversation has no shared app-server route Persona can send through.", nil)
	}
	if c == nil || c.wire == nil || t.id == "" {
		return refusal("send_now_unsupported", "This Codex conversation has no shared app-server route Persona can send through.", nil)
	}
	want := ""
	if cached, fresh := n.codexCachedQueue(t.id); fresh {
		if len(cached) > 0 {
			want = cached[0]
		}
	} else if row, ok := n.lastCodexRow(id); ok && len(row.Queued) > 0 {
		want = row.Queued[0]
	}
	turnID, interrupted := n.codexTurnStateForSendNow(ctx, c, t)
	if turnID == "" {
		if interrupted {
			return n.startPausedCodexQueued(ctx, id, c, t, want)
		}
		return refusal("send_now_unsupported", "The Codex turn just ended, so Send now cannot steer into it without starting a new turn.", nil)
	}

	entries, err := codexQueueListAll(ctx, c, t.id)
	if err != nil {
		return refusal("codex_read_only", "Persona could not read Codex's queue: "+err.Error(), nil)
	}
	if want == "" && len(entries) > 0 {
		want = entries[0].Text()
	}
	entry, perr := nodekit.PlanCodexQueuedNow(want, entries)
	if perr != nil {
		return refusal(perr.Code, perr.Message, nil)
	}

	if err := c.wire.call(ctx, "turn/steer", map[string]any{
		"threadId":       t.id,
		"expectedTurnId": turnID,
		"input":          codexdesktop.SteerInput(entry.Text()),
	}, nil); err != nil {
		return err
	}
	if cid := entry.ClientMsgID(); cid != "" {
		n.markCodexQueuedConsumed(id, cid)
	}

	if err := c.wire.call(ctx, "thread/queue/delete", map[string]any{
		"threadId":           t.id,
		"queuedSubmissionId": entry.ID(),
	}, nil); err != nil {
		return codexQueueRemovalUncertain(entry.ID(), err)
	}
	after, lerr := codexQueueListAll(ctx, c, t.id)
	if lerr != nil {
		return codexQueueRemovalUncertain(entry.ID(), lerr)
	}
	for _, e := range after {
		if e.ID() == entry.ID() {
			return codexQueueRemovalUncertain(entry.ID(), nil)
		}
	}
	afterTexts, _ := codexqueue.ExtractSnapshot(after)
	n.rememberCodexQueueTexts(t.id, afterTexts)
	n.notifyCodex()
	n.notifySessionsSoon()
	return nil
}

func (n *Node) startPausedCodexQueued(ctx context.Context, id string, c *codexRemote, t remoteThread, want string) error {
	entries, err := codexQueueListAll(ctx, c, t.id)
	if err != nil {
		return refusal("codex_read_only", "Persona could not read Codex's queue: "+err.Error(), nil)
	}
	if want == "" && len(entries) > 0 {
		want = entries[0].Text()
	}
	entry, perr := nodekit.PlanCodexQueuedStart(want, entries)
	if perr != nil {
		return refusal(perr.Code, perr.Message, nil)
	}
	var started struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	if err := c.wire.call(ctx, "thread/queue/start", map[string]any{
		"threadId":           t.id,
		"queuedSubmissionId": entry.ID(),
	}, &started); err != nil {
		var rejected *codexError
		if errors.As(err, &rejected) {
			return refusal("send_now_unsupported", rejected.Error(), nil)
		}
		return err
	}
	if cid := entry.ClientMsgID(); cid != "" {
		n.markCodexQueuedConsumed(id, cid)
	}
	c.mu.Lock()
	if live, ok := c.threads[t.id]; ok {
		live.interrupted = false
		live.externalTurn = false
		live.status = proto.StatusWorking
		if started.Turn.ID != "" {
			live.turn = started.Turn.ID
			live.personaTurn = started.Turn.ID
		}
		live.revision++
		c.threads[t.id] = live
	}
	c.mu.Unlock()
	after, lerr := codexQueueListAll(ctx, c, t.id)
	if lerr != nil {
		after = make([]codexqueue.Entry, 0, len(entries))
		for _, e := range entries {
			if e.ID() != entry.ID() {
				after = append(after, e)
			}
		}
	}
	afterTexts, _ := codexqueue.ExtractSnapshot(after)
	n.rememberCodexQueueTexts(t.id, afterTexts)
	n.notifyCodex()
	n.notifySessionsSoon()
	return nil
}

func (n *Node) codexTurnStateForSendNow(ctx context.Context, c *codexRemote, t remoteThread) (string, bool) {
	c.mu.Lock()
	status, turn, ended, interrupted := t.status, t.turn, t.ended, t.interrupted
	if live, ok := c.threads[t.id]; ok {
		status, turn, ended, interrupted = live.status, live.turn, live.ended, live.interrupted
	}
	c.mu.Unlock()
	if turn != "" && turn != ended && (status == proto.StatusWorking || status == proto.StatusBlocked || status == "") {
		return turn, false
	}
	if id, paused, ok := c.turnState(ctx, t.id); ok {
		if id != "" && id != ended {
			return id, false
		}
		return "", paused
	}
	return "", interrupted
}

func codexQueueList(ctx context.Context, c *codexRemote, threadID, cursor string) (codexQueueListPage, error) {
	params := map[string]any{"threadId": threadID}
	if cursor != "" {
		params["cursor"] = cursor
	}
	var page codexQueueListPage
	err := c.wire.call(ctx, "thread/queue/list", params, &page)
	return page, err
}

func codexQueueListAll(ctx context.Context, c *codexRemote, threadID string) ([]codexqueue.Entry, error) {
	var all []codexqueue.Entry
	cursor := ""
	for range codexQueueMaxPages {
		page, err := codexQueueList(ctx, c, threadID, cursor)
		if err != nil {
			return nil, err
		}
		all = append(all, page.Data...)
		if page.NextCursor == "" {
			return all, nil
		}
		cursor = page.NextCursor
	}
	return all, refusal("send_now_unrecognized", "Codex's queue has too many pages to check for a unique message.", nil)
}

func codexQueueRemovalUncertain(id string, cause error) error {
	msg := "the Codex message was sent into the running turn but could not be removed from its queue"
	if cause != nil {
		msg += ": " + cause.Error()
	}
	_ = id
	return &rpc.Error{Code: "send_now_in_doubt", Message: msg, Data: json.RawMessage(`{"delivered":"unknown"}`)}
}
