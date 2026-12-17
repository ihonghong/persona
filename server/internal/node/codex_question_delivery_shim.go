package node

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

// deliverCodexQuestion runs with the session's typing lock. Only a preflight
// refusal can be retried. After submitting, wait for this reply in the rollout.
func (n *Node) deliverCodexQuestion(ctx context.Context, session string, card *codexCard, r proto.Resolution, allowNative bool) error {
	msg, err := codexReplyText(card, r)
	if err != nil {
		return err
	}
	a, live := n.agent(session)
	if !live {
		return refusal(proto.CodexAnswerGone, "The Agent has ended.", nil)
	}
	joined := n.codexJoined(session)
	var s screen.CodexScreen
	if !joined {
		s, err = n.codexScreen(ctx, card.pane)
		if err != nil {
			return err
		}
	}
	busy := a.AgentStatus == proto.StatusWorking
	if joined {
		busy, _ = n.compactBusy(session)
	}
	tail := n.cx.tail(session, n.codexPath(session))
	if tail == nil {
		return refusal(proto.CodexAnswerGone, "The question's conversation record is no longer available.", nil)
	}
	tail.mu.Lock()
	read := tail.read()
	open := hasCodexQuestion(tail.asks.Open(), card)
	working := tail.asks.TurnWorking()
	openCount := len(tail.asks.Open())
	protocol := allowNative && joined
	native := protocol || (allowNative && !s.Compacting && (busy || s.Working || working) && openCount == 1 && (s.AsyncReady || s.View == screen.CodexAsyncPane))
	interrupt := r.Action == "interrupt_and_deliver"
	if read && open && (!working || native || interrupt) {
		tail.asks.ExpectReply(msg)
	}
	tail.mu.Unlock()
	if !read {
		return codexAnswerWaiting("The conversation record is temporarily unavailable.", "transcript_unavailable")
	}
	if !open {
		return refusal(proto.CodexAnswerGone, "The question is no longer open.", nil)
	}
	defer func() {
		tail.mu.Lock()
		tail.asks.ExpectReply("")
		tail.mu.Unlock()
	}()
	if interrupt {
		if err := n.interruptCodexAnswer(ctx, session, card.pane, joined); err != nil {
			return err
		}
		busy, working, native = false, false, false
		if !joined {
			s, err = n.codexScreen(ctx, card.pane)
			if err != nil {
				return interruptedCodexAnswerUnconfirmed()
			}
		}
	}
	if working && !native {
		reason := "native_unavailable"
		switch {
		case !allowNative:
			reason = "older_peer"
		case s.Compacting:
			reason = "compacting"
		case openCount != 1:
			reason = "multiple_questions"
		case s.Draft != "":
			reason = "draft"
		}
		return codexAnswerWaiting("Safe in-turn delivery is unavailable.", reason)
	}
	if !native {
		if busy || s.Working || s.Compacting || s.View == screen.CodexApproval || s.View == screen.CodexQuestion {
			if interrupt {
				return interruptedCodexAnswerUnconfirmed()
			}
			return codexAnswerWaiting("The native question is not available while the Agent is busy.", "native_unavailable")
		}
		if !joined {
			if err := n.codexReady(ctx, card.pane, true); err != nil {
				if interrupt {
					return interruptedCodexAnswerUnconfirmed()
				}
				return err
			}
		}
	}
	if interrupt {
		if seen, err := awaitInterruptedQuestion(ctx, tail, *card.ask); err != nil || seen {
			return err
		}
	}
	// An owner may have changed the directory rules while this answer was
	// waiting for the terminal or for an interrupted turn to finish.
	row, known := n.nativeQuestionRow(ctx, session)
	if !known || row.PaneID != card.pane || !n.nativeQuestionVisible(row, n.ownPersonaOf) {
		if interrupt {
			return interruptedCodexAnswerUnconfirmed()
		}
		return refusal(proto.CodexAnswerGone, "This session is no longer available.", nil)
	}
	if protocol {
		err = n.sendCodexInterjection(ctx, session, msg)
	} else if native {
		err = n.deliverNativeCodexQuestion(ctx, card, r)
	} else if joined {
		err = n.sendCodex(ctx, session, msg, nil)
	} else {
		err = n.codexType(ctx, card.pane, msg, codexBoxShows)
	}
	if err != nil {
		if interrupt {
			return interruptedCodexAnswerUnconfirmed()
		}
		var re *rpc.Error
		if protocol && errors.As(err, &re) && re.Code == "codex_refused" {
			return codexAnswerWaiting("This Codex does not support in-turn answers.", "protocol_unsupported")
		}
		if protocol && errors.As(err, &re) && (re.Code == "codex_busy" || re.Code == "codex_read_only") {
			return codexAnswerWaiting("The Codex connection is not ready for in-turn answers.", "protocol_unavailable")
		}
		return err
	}

	tick := time.NewTicker(codexPoll)
	defer tick.Stop()
	for {
		tail.mu.Lock()
		read := tail.read()
		seen := tail.asks.ReplySeen()
		open := hasCodexQuestion(tail.asks.Open(), card)
		tail.mu.Unlock()
		if read && seen {
			return nil
		}
		if read && !open && !interrupt {
			return refusal(proto.CodexAnswerGone, "The question closed before Codex confirmed the answer.", nil)
		}
		if _, live := n.agent(session); !live {
			return refusal(proto.CodexAnswerGone, "The Agent ended before confirming the answer.", nil)
		}
		select {
		case <-ctx.Done():
			return refusal(proto.AnswerUnconfirmed, "Codex did not confirm delivery. Check the conversation before answering again.", nil)
		case <-tick.C:
		}
	}
}

func codexAnswerWaiting(message, reason string) error {
	return codexask.AnswerWaiting(message, reason)
}

func interruptedCodexAnswerUnconfirmed() error {
	return codexask.InterruptedAnswerUnconfirmed()
}

// The turn status and its rollout may arrive in either order. Recheck the
// original indices before sending anything into the newly idle session.
func awaitInterruptedQuestion(ctx context.Context, tail *codexTail, original transcript.CodexAsk) (alreadyAnswered bool, err error) {
	for {
		tail.mu.Lock()
		read := tail.read()
		seen := tail.asks.ReplySeen()
		eligible := tail.asks.CanAnswerAfterInterrupt(original)
		working := tail.asks.TurnWorking()
		tail.mu.Unlock()
		switch {
		case read && seen:
			return true, nil
		case read && !eligible:
			return false, interruptedCodexAnswerUnconfirmed()
		case read && !working:
			return false, nil
		}
		if codexPause(ctx) != nil {
			return false, interruptedCodexAnswerUnconfirmed()
		}
	}
}

// The queued delivery worker is the only caller: the first answer stays owned
// by it while an explicit owner action interrupts, settles and sends that answer.
func (n *Node) interruptCodexAnswer(ctx context.Context, session, pane string, joined bool) error {
	if joined {
		c, t, err := n.codexOwnerCtx(ctx, session)
		if err != nil {
			return err
		}
		if t.turn == "" {
			t.turn = c.activeTurn(ctx, t.id)
		}
		if t.turn != "" {
			if err := c.wire.call(ctx, "turn/interrupt", map[string]any{"threadId": t.id, "turnId": t.turn}, nil); err != nil {
				return refusal(proto.AnswerUnconfirmed, "The interrupt was not confirmed. Check the Agent before trying again.", nil)
			}
		}
	} else {
		s, err := n.codexScreen(ctx, pane)
		if err != nil {
			return err
		}
		if s.Draft != "" {
			return refusal(screen.InputDraft, codexDraftMessage(s.Draft), nil)
		}
		if s.View == screen.CodexAsyncPane || s.View == screen.CodexTranscript {
			if err := n.codexReady(ctx, pane, true); err != nil {
				return err
			}
		}
		if err := n.sendKeys(ctx, pane, "esc"); err != nil {
			return refusal(proto.AnswerUnconfirmed, "The interrupt was not confirmed. Check the Agent before trying again.", nil)
		}
	}
	for {
		busy := false
		if joined {
			busy, _ = n.compactBusy(session)
		} else {
			s, err := n.codexScreen(ctx, pane)
			if err != nil {
				return err
			}
			busy = s.Working || s.Compacting
			if a, live := n.agent(session); live && a.AgentStatus == proto.StatusWorking {
				busy = true
			}
			if tail := n.cx.tail(session, n.codexPath(session)); tail != nil {
				tail.mu.Lock()
				if !tail.read() || tail.asks.TurnWorking() {
					busy = true
				}
				tail.mu.Unlock()
			}
		}
		if !busy {
			return nil
		}
		if err := codexPause(ctx); err != nil {
			return refusal(proto.AnswerUnconfirmed, "The Agent has not confirmed that its turn stopped.", nil)
		}
	}
}

func hasCodexQuestion(open []transcript.CodexAsk, card *codexCard) bool {
	occurrences := make([]codexask.QuestionOccurrence, len(open))
	for i, ask := range open {
		occurrences[i] = codexask.QuestionOccurrence{CallID: ask.CallID, At: ask.At}
	}
	return codexask.HasQuestion(occurrences, card.ask.CallID, card.ask.At)
}

// deliverNativeCodexQuestion never types an answer into the main composer. Safe
// preflight failures may retry; after Enter any failure is delivery-uncertain.
func (n *Node) deliverNativeCodexQuestion(ctx context.Context, card *codexCard, r proto.Resolution) error {
	if len(card.ask.Questions) != 1 {
		return codexAnswerWaiting("The native question layout is not supported.", "native_layout")
	}
	s, err := n.codexScreen(ctx, card.pane)
	if err != nil {
		return codexAnswerWaiting("The native question is unavailable.", "native_unavailable")
	}
	if s.View == screen.CodexComposer && s.AsyncReady && s.Draft == "" {
		if err := n.sendKeys(ctx, card.pane, "shift+left"); err != nil {
			return err
		}
		if err := codexPause(ctx); err != nil {
			return err
		}
		s, err = n.codexScreen(ctx, card.pane)
	}
	q := card.ask.Questions[0]
	// The native picker renders inline code in the question. Keep its original
	// wording in the reply and compare all option labels in their original order.
	displayed := textfmt.InlineCodeParagraph(q.Question)
	matchesQuestion := func(o *screen.CodexQuestionDialog) bool {
		return o != nil && (sameText(o.Question, q.Question) || sameText(o.Question, displayed))
	}
	o := s.Question
	if err != nil || s.View != screen.CodexAsyncPane || !matchesQuestion(o) || len(o.Options) != len(q.Options)+1 {
		return codexAnswerWaiting("The native question could not be identified safely.", "native_unavailable")
	}
	for i, opt := range q.Options {
		if !sameText(o.Options[i].Label, opt.Label) {
			return codexAnswerWaiting("The native options changed.", "native_changed")
		}
	}
	if o.Options[len(o.Options)-1].Label != "Other" {
		return codexAnswerWaiting("The native answer editor already has a draft.", "draft")
	}
	answer := strings.TrimSpace(r.Answers[q.Question])
	target := matchOption(o.Options[:len(q.Options)], answer)
	custom := target == nil
	if custom {
		last := &o.Options[len(o.Options)-1]
		target = last
	}
	if o.Selected() == nil {
		return codexAnswerWaiting("The native answer editor is not supported.", "native_layout")
	}
	for step := 0; step < len(o.Options); step++ {
		// Re-read before every key: another local user can move the cursor.
		s, err = n.codexScreen(ctx, card.pane)
		if err != nil || s.View != screen.CodexAsyncPane || !matchesQuestion(s.Question) || s.Question.Selected() == nil {
			return codexAnswerWaiting("The native question changed before submission.", "native_changed")
		}
		selected := s.Question.Selected()
		if selected.Key == target.Key && sameText(selected.Label, target.Label) {
			if custom {
				if err := n.sendText(ctx, card.pane, pasteStart+inertControls(answer)+pasteEnd); err != nil {
					return refusal(proto.AnswerUnconfirmed, "The native answer editor write was not confirmed.", nil)
				}
				if err := codexPause(ctx); err != nil {
					return refusal(proto.AnswerUnconfirmed, "The native answer editor write was not confirmed.", nil)
				}
				s, err = n.codexScreen(ctx, card.pane)
				if err != nil || s.View != screen.CodexAsyncPane || !matchesQuestion(s.Question) || s.Question.Selected() == nil || s.Question.Selected().Key != target.Key || !sameText(s.Question.Selected().Label, inertControls(answer)) {
					return refusal(proto.AnswerUnconfirmed, "The native answer editor did not show the exact answer.", nil)
				}
			}
			if err := n.sendKeys(ctx, card.pane, "enter"); err != nil {
				return refusal(proto.AnswerUnconfirmed, "Native answer submission was not confirmed.", nil)
			}
			return nil
		}
		key := "down"
		if atoiKey(selected.Key) > atoiKey(target.Key) {
			key = "up"
		}
		if err := n.sendKeys(ctx, card.pane, key); err != nil {
			return err
		}
		if err := codexPause(ctx); err != nil {
			return err
		}
	}
	return codexAnswerWaiting("The native choice could not be selected safely.", "native_changed")
}

func codexPause(ctx context.Context) error {
	timer := time.NewTimer(codexStep)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
