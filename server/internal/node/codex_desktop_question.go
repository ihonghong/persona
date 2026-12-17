package node

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// A desktop transport receipt can mean only that the App queued the input. The
// reply to this exact question appearing in its own transcript confirms delivery.
func (n *Node) codexReplyDesktop(ctx context.Context, session string, card *codexCard, r proto.Resolution, canWait, allowNative bool) error {
	msg, err := codexReplyText(card, r)
	if err != nil {
		return err
	}
	src := *card.desktop
	row, knownRow := n.lastCodexRow(session)
	if !knownRow || !n.nativeQuestionVisible(row, n.ownPersonaOf) || row.IsSubagent || row.ParentThreadID != "" || row.Capabilities == nil || !row.Capabilities.AnswerQuestions {
		return refusal("codex_read_only", "This session cannot answer native questions.", nil)
	}
	c, owner, ownerErr := n.codexOwner(session)
	if c != nil && owner.parent != "" {
		return refusal("codex_read_only", "This question has no unambiguous writable owner.", nil)
	}
	if n.desktopQuestionUnavailable(session) {
		if canWait {
			return codexAnswerWaiting("The question source is temporarily unavailable.", "transcript_unavailable")
		}
		return refusal("codex_read_only", "This question has no unambiguous writable owner.", nil)
	}
	if n.codexBlocked(session) || ownerErr != nil && !errors.Is(ownerErr, errCodexNoOwner) {
		if canWait {
			return codexAnswerWaiting("The question has no unambiguous writable owner right now.", "protocol_unavailable")
		}
		return refusal("codex_read_only", "This question has no unambiguous writable owner.", nil)
	}
	if c == nil && (!codexDesktopChat(src) || !codexDesktopAvailable(src.home)) {
		if canWait {
			return codexAnswerWaiting("The Codex App is unavailable.", "protocol_unavailable")
		}
		return codexDesktopUnavailable(ctx)
	}
	path := src.path
	if path == "" {
		path = n.codexAppHistoryFile(src)
	}
	tail := n.cx.tail(session, path)
	if tail == nil {
		return codexAnswerWaiting("The conversation record is unavailable.", "transcript_unavailable")
	}

	// The session typing lock serializes receipt watchers. The desktop send lock
	// is needed only through submission, so other sends can proceed while we wait.
	tail.mu.Lock()
	readable := tail.read()
	open := hasCodexQuestion(tail.asks.Open(), card)
	tail.asks.ExpectReply(msg)
	tail.mu.Unlock()
	defer func() {
		tail.mu.Lock()
		tail.asks.ExpectReply("")
		tail.mu.Unlock()
	}()
	if !readable {
		return codexAnswerWaiting("The conversation record is unavailable.", "transcript_unavailable")
	}
	if !open {
		return refusal(screen.PromptChanged, "Codex is no longer waiting for this answer.", nil)
	}

	t := codexDesktopQueue.thread(src)
	// All transport retries of this occurrence carry the same client message ID.
	ctx = context.WithValue(ctx, sendTraceKey{}, fmt.Sprintf("%s-%d", card.ix.ID, card.ix.CreatedAt.UnixNano()))
	err = n.submitDesktopQuestion(ctx, session, t, card, msg, canWait, allowNative)
	if err != nil && !maybeDelivered(err) {
		return err
	}

	// This stays bounded even for older managers that give the node no deadline.
	wait, cancel := context.WithTimeout(ctx, codexConfirm)
	defer cancel()
	tick := time.NewTicker(codexPoll)
	defer tick.Stop()
	for {
		// Chats migrated out of the rollout are observed through the projected history.
		if src.path == "" {
			_ = n.refreshCodexAppHistory(session)
		}
		tail.mu.Lock()
		read := tail.read()
		seen := tail.asks.ReplySeen()
		stillOpen := hasCodexQuestion(tail.asks.Open(), card)
		tail.mu.Unlock()
		if read && seen {
			return nil
		}
		if read && !stillOpen {
			return refusal(proto.CodexAnswerGone, "This question closed without the selected answer.", nil)
		}
		select {
		case <-wait.Done():
			return uncertain(errors.New("Codex did not confirm the selected answer in this conversation."))
		case <-tick.C:
		}
	}
}

func (n *Node) submitDesktopQuestion(ctx context.Context, session string, t *codexDesktopThread, card *codexCard, msg string, canWait, allowNative bool) error {
	t.send.Lock()
	defer t.send.Unlock()
	src := *card.desktop
	working, mark := n.codexDesktopTurnState(ctx, src)
	// A follower start on a running turn may deliver twice. Only steer a pinned
	// live owner. Otherwise the manager retains the first answer until idle.
	var owner *codexRemote
	var turn string
	if allowNative {
		if c, thread, err := n.codexOwner(session); err == nil && c.wire != nil && thread.parent == "" {
			owner = c
			turn, _ = n.codexTurnStateForSendNow(ctx, c, thread)
		}
	}
	if len(t.held) != 0 || t.recentlyStarted(mark) || (working && turn == "") {
		if canWait {
			return codexAnswerWaiting("Waiting for the Codex App to receive this answer.", "native_unavailable")
		}
		return refusal("codex_busy", "Codex is still working. Wait for this turn to finish, then answer again.", nil)
	}
	// Re-read after acquiring the send lock and before writing. The owner might
	// have answered locally, or just some questions in a multi-question card.
	for _, current := range n.codexCardsNow(ctx, session) {
		if current.ix.ID != card.ix.ID || !current.ix.CreatedAt.Equal(card.ix.CreatedAt) {
			continue
		}
		if current.ix.QuestionSourceUnavailable || n.codexBlocked(session) {
			return codexAnswerWaiting("The writer changed.", "protocol_unavailable")
		}
		c, thread, routeErr := n.codexOwner(session)
		if routeErr != nil && !errors.Is(routeErr, errCodexNoOwner) || c != nil && thread.parent != "" || turn != "" && c != owner {
			return codexAnswerWaiting("The writer changed.", "protocol_unavailable")
		}
		method := "turn/steer"
		messageID, _ := ctx.Value(sendTraceKey{}).(string)
		params := map[string]any{"threadId": src.thread, "input": codexdesktop.SteerInput(msg), "clientUserMessageId": messageID}
		if turn != "" {
			params["expectedTurnId"] = turn
		} else if c != nil && allowNative {
			if c != owner || (thread.status != proto.StatusIdle && thread.status != proto.StatusDone) {
				return codexAnswerWaiting("Waiting for the current Codex turn.", "native_unavailable")
			}
			// Start on this same, verified idle owner. General chat sending may
			// switch to a follower or enqueue if the owner changes.
			method = "turn/start"
		} else {
			if !codexDesktopChat(src) || !codexDesktopAvailable(src.home) {
				return codexAnswerWaiting("No desktop writer is available.", "protocol_unavailable")
			}
			return t.start(ctx, n, []codexDesktopMessage{{text: msg}}, mark)
		}
		err := owner.wire.call(ctx, method, params, nil)
		if err != nil {
			var rejected *codexError
			if errors.As(err, &rejected) && (rejected.Code == -32601 || rejected.Code == -32602) {
				return codexAnswerWaiting("The active Codex turn declined the request.", "protocol_unavailable")
			}
			return uncertain(err)
		}
		return nil
	}
	return refusal(screen.PromptChanged, "Codex is no longer waiting for this answer.", nil)
}
