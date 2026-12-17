package collab

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// A closing summary is a separate, approved chair turn. A stopped or superseded table
// cannot start one, even if a follow-up arrives on its original Feishu thread.

// ErrNoChair is a summary asked of a run that has no chair to write it.
var ErrNoChair = errors.New("collab: the run has no chair")

// summaryWait bounds how long the chair may take over a summary.
const summaryWait = 10 * time.Minute

// PostChairSummary appends text as the chair's summary of runID, without changing the run.
func (e *Engine) PostChairSummary(ctx context.Context, groupID collabwire.GroupID, runID collabwire.GroupRunID, chairID collabwire.ParticipantID, text string) (collabwire.GroupMessage, error) {
	defer e.lock()()
	text = strings.TrimSpace(text)
	if text == "" {
		return collabwire.GroupMessage{}, fmt.Errorf("%w: empty summary", ErrInvalidInput)
	}
	g, ok, err := e.store.GetGroup(ctx, groupID)
	if err != nil {
		return collabwire.GroupMessage{}, err
	}
	if !ok {
		return collabwire.GroupMessage{}, fmt.Errorf("%w: group %s", ErrNotFound, groupID)
	}
	run, ok, err := e.store.GetRun(ctx, runID)
	if err != nil {
		return collabwire.GroupMessage{}, err
	}
	if !ok || run.GroupID != g.ID {
		return collabwire.GroupMessage{}, fmt.Errorf("%w: run %s", ErrNotFound, runID)
	}
	chair, isMember, err := e.store.GetMember(ctx, groupID, chairID)
	if err != nil {
		return collabwire.GroupMessage{}, err
	}
	if !isMember || chairID != run.Policy.ChairID {
		return collabwire.GroupMessage{}, fmt.Errorf("%w: %s in %s", ErrNotGroupMember, chairID, groupID)
	}
	now := e.now()
	stored, _, err := e.store.AppendMessage(ctx, collabwire.GroupMessage{
		ID:         collabwire.GroupMessageID(e.nextID("msg")),
		GroupID:    g.ID,
		RunID:      run.ID,
		Round:      run.CurrentRound,
		Epoch:      g.Epoch,
		Revision:   1,
		SenderID:   chair.ParticipantID,
		SenderName: chair.DisplayName,
		SenderKind: chair.Kind,
		Kind:       collabwire.GroupMessageKindChairSummary,
		Text:       text,
		CreatedAt:  now,
	})
	if err != nil {
		return collabwire.GroupMessage{}, err
	}
	e.emit(collabwire.CollabEvent{Kind: collabwire.CollabEventKindMessageAppended, GroupID: g.ID, RunID: run.ID,
		MessageID: stored.ID, Epoch: g.Epoch, At: now})
	return stored, nil
}

// SummaryRun is the roundtable a summary asked now is about: the group's latest one (active or not).
func (e *Engine) SummaryRun(ctx context.Context, groupID collabwire.GroupID) (collabwire.GroupRun, error) {
	runs, err := e.ListRuns(ctx, groupID)
	if err != nil {
		return collabwire.GroupRun{}, err
	}
	var latest *collabwire.GroupRun
	for i := range runs {
		if runs[i].Policy.Mode == collabwire.RunPolicyModeRoundtable && (latest == nil || !runs[i].StartedAt.Before(latest.StartedAt)) {
			latest = &runs[i]
		}
	}
	if latest == nil {
		return collabwire.GroupRun{}, fmt.Errorf("%w: no roundtable in group %s", ErrNotFound, groupID)
	}
	return *latest, nil
}

// Summarize has runID's chair write its closing summary, in the background; done (when not nil) is told how it
// ended. The caller has already stopped any turn in flight (the owner's takeover). language is the owner's
// language as a name (CollabChairSummary.Language).
func (x *Executor) Summarize(groupID collabwire.GroupID, runID collabwire.GroupRunID, language string, done func(error)) {
	x.mu.Lock()
	if x.closed {
		x.mu.Unlock()
		if done != nil {
			done(context.Canceled)
		}
		return
	}
	x.wg.Add(1)
	x.mu.Unlock()
	go func() {
		defer x.wg.Done()
		err := x.summarize(groupID, runID, language)
		if err != nil {
			x.logf("collab: summary of run %s: %v", runID, err)
		}
		if done != nil {
			done(err)
		}
	}()
}

func (x *Executor) summarize(groupID collabwire.GroupID, runID collabwire.GroupRunID, language string) (result error) {
	ctx, cancel := context.WithTimeout(x.ctx, summaryWait)
	defer cancel()
	e := x.engine
	run, err := e.GetRun(ctx, runID)
	if err != nil {
		return err
	}
	if run.GroupID != groupID || run.Policy.ChairID == "" {
		return ErrNoChair
	}
	g, err := e.GetGroup(ctx, groupID)
	if err != nil {
		return err
	}
	chair, ok, err := e.store.GetMember(ctx, groupID, run.Policy.ChairID)
	if err != nil {
		return err
	}
	if !ok || chair.Role != collabwire.GroupMemberRoleChair || !CanSpeakAtRoundtable(chair) {
		return ErrNoChair
	}
	permit, err := e.reserveChair(ctx, groupID, runID, chair.ParticipantID)
	if err != nil {
		return err
	}
	defer func() {
		if result == nil || x.ctx.Err() != nil {
			return
		}
		reason := collabwire.RunStopReasonDispatchFailed
		switch {
		case errors.Is(result, ErrDispatchDenied):
			reason = collabwire.RunStopReasonDispatchDenied
		case errors.Is(result, context.DeadlineExceeded):
			reason = collabwire.RunStopReasonTimeoutGuardrail
		case errors.Is(result, ErrGuardrailTripped):
			reason = collabwire.RunStopReasonCausalBudgetExhausted
		}
		x.abandon(permit, reason, "chair did not finish")
	}()
	budget, err := e.TurnBudgetFor(ctx, permit)
	if err != nil {
		return err
	}
	if !budget.Allowed {
		return ErrGuardrailTripped
	}
	turnCtx, stop := context.WithDeadline(ctx, budget.Deadline)
	defer stop()
	t := &inflightTurn{permit: permit, member: chair, cancel: stop}
	if !x.track(t) {
		return ErrStaleTurnPermit
	}
	defer x.untrack(t)
	members, err := e.ListMembers(turnCtx, groupID)
	if err != nil {
		return err
	}
	msgs, err := e.listRunMessagesLocked(turnCtx, groupID, runID)
	if err != nil {
		return err
	}
	prompt := renderChairSummaryPrompt(g, run, chair, members, permit, msgs, language)
	out, err := x.transport.DispatchTurn(turnCtx, collabwire.TurnDispatchRequest{Permit: permit, Member: chair, Prompt: prompt,
		Context: collabwire.TurnContextPack{Permit: permit, GroupName: g.Name, Topic: run.Topic, Agenda: run.Agenda}})
	if err != nil {
		return err
	}
	if err := turnCtx.Err(); err != nil {
		return err
	}
	text := strings.TrimSpace(out.Text)
	if text == "" {
		return fmt.Errorf("%w: the chair gave no summary", ErrInvalidInput)
	}
	tokens := out.Tokens
	if tokens <= 0 {
		tokens = EstimateTokens(prompt) + EstimateTokens(text)
	}
	return e.commitChair(turnCtx, permit, text, tokens)
}

// The summary is dispatched by Summarize, so notify observers without issuing a
// second ordinary statement. Persist the permit before asking for approval.
func (e *Engine) reserveChair(ctx context.Context, groupID collabwire.GroupID, runID collabwire.GroupRunID, chair collabwire.ParticipantID) (collabwire.TurnPermit, error) {
	defer e.lock()()
	var empty collabwire.TurnPermit
	g, err := e.GetGroup(ctx, groupID)
	if err != nil {
		return empty, err
	}
	run, err := e.GetRun(ctx, runID)
	if err != nil {
		return empty, err
	}
	if run.GroupID != g.ID || run.Epoch != g.Epoch || g.ActiveRunID != run.ID || run.Status != collabwire.GroupRunStatusRunning ||
		run.ActiveTurn != nil || run.Policy.ChairID != chair || run.RoundtablePhase != collabwire.RoundtablePhaseFeedbackWindow {
		return empty, ErrInvalidTransition
	}
	now := e.now()
	permit := e.issuePermitLocked(groupID, runID, run.Epoch, chair, run.CurrentRound, now, run.DeadlineAt)
	run.ActiveTurn = &permit
	run.UpdatedAt = now
	if err := e.store.PutRun(ctx, run); err != nil {
		return empty, err
	}
	e.emit(collabwire.CollabEvent{Kind: collabwire.CollabEventKindPhaseChanged, GroupID: groupID, RunID: runID, TurnID: permit.TurnID, Epoch: permit.Epoch, Detail: string(collabwire.RoundtablePhaseChairEval), At: now})
	return permit, nil
}

func (e *Engine) commitChair(ctx context.Context, permit collabwire.TurnPermit, text string, tokens int) error {
	defer e.lock()()
	return e.commitTurnChange(func() error {
		run, err := e.GetRun(ctx, permit.RunID)
		if err != nil {
			return err
		}
		if run.ActiveTurn == nil || !collabwire.PermitMatches(*run.ActiveTurn, permit) {
			return ErrStaleTurnPermit
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if over, err := e.chargeBudgetLocked(ctx, permit.GroupID, permit.RunID, tokens, e.now()); err != nil {
			return err
		} else if over {
			return ErrGuardrailTripped
		}
		_, err = e.chairEvaluateLocked(ctx, collabwire.ChairDecisionRequest{GroupID: permit.GroupID, RunID: permit.RunID, ChairID: permit.SpeakerID, Converged: true, Summary: text}, permit.TurnID)
		return err
	})
}

// renderChairSummaryPrompt is the chair's summary prompt over the group's messages since the roundtable started: its
// statements, the owner's words, the hand-offs the owner asked for after a takeover and earlier summaries; never relay
// drafts, system lines or replies that came back after a takeover.
func renderChairSummaryPrompt(g collabwire.Group, run collabwire.GroupRun, chair collabwire.GroupMember, members []collabwire.GroupMember,
	permit collabwire.TurnPermit, msgs []collabwire.GroupMessage, language string) string {
	names := map[collabwire.ParticipantID]string{}
	for _, m := range members {
		names[m.ParticipantID] = m.DisplayName
	}
	s := prompts.CollabChairSummary{GroupName: g.Name, Topic: run.Topic, ChairName: chair.DisplayName, RunID: string(run.ID),
		TurnID: string(permit.TurnID), Agenda: slices.Clone(run.Agenda), Language: language}
	for _, m := range msgs {
		if m.CreatedAt.Before(run.StartedAt) || m.ReturnedAfterTakeover {
			continue
		}
		switch m.Kind {
		case collabwire.GroupMessageKindStatement, collabwire.GroupMessageKindHandoff, collabwire.GroupMessageKindChairSummary:
		default:
			continue
		}
		sender := m.SenderName
		if sender == "" {
			sender = names[m.SenderID]
		}
		l := prompts.CollabTurnLine{ID: string(m.ID), Revision: max(1, m.Revision), RunID: string(m.RunID), Sender: sender, Text: m.Text}
		for _, a := range collabwire.ActiveAnnotationsForRevision(m) {
			by := names[a.ActorID]
			if by == "" {
				by = string(a.ActorID)
			}
			l.Notes = append(l.Notes, prompts.CollabTurnNote{ID: string(a.ID), Kind: string(a.Kind), By: by, Text: a.Text})
		}
		s.Messages = append(s.Messages, l)
	}
	return prompts.RenderCollabChairSummary(s)
}
