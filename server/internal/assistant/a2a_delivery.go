package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/a2ahop"
	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const a2aConfirmFor = 10 * time.Minute

func a2aDeliveryMethod(method string) bool {
	return method == "session.a2a.send" || method == "session.a2a.wake"
}

func (s *Service) a2aLoop(ctx context.Context) {
	ctx = db.Background(ctx) // the manager's own work: the background pool (#18578)
	backoff := relaypriority.NewIdleBackoff(time.Second, 15*time.Second)
	for backoff.Wait(ctx, s.a2aWake) {
		active := false
		if cfg := s.a2aConfig(ctx); cfg.Machines == nil || len(cfg.Machines) > 0 {
			if st, err := s.a2aStore(); err == nil {
				if rows, err := st.A2AClaim(ctx, 12); err != nil {
					s.logf("A2A delivery: %v", err)
				} else if active = len(rows) > 0; active {
					var workers sync.WaitGroup
					for _, r := range rows {
						workers.Go(func() {
							ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
							defer cancel()
							t, err := decodeA2A(&r, nil)
							if err == nil {
								err = s.a2aProcess(ctx, st, cfg, t)
							}
							if err != nil && !errors.Is(err, errA2AConflict) && ctx.Err() == nil {
								s.logf("A2A %s: %v", r.ID, err)
							}
						})
					}
					workers.Wait()
				}
			}
		}
		backoff.Next(active)
	}
}

func (s *Service) a2aSignal() {
	select {
	case s.a2aWake <- struct{}{}:
	default:
	}
}

// Idle notifications shorten only the queued request's check lease. The
// delivery worker still uses the revision fence and the node's idle guard.
func (s *Service) a2aRecipientIdle(ctx context.Context, ref a2aRef) {
	st, err := s.a2aStore()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := st.A2AReady(ctx, ref.Machine, ref.Session); err != nil {
		s.logf("A2A idle delivery: %v", err)
	}
	s.a2aSignal()
}

func a2aDeliveryID(task string, seq int) string {
	return fmt.Sprintf("%s%s-%d", proto.A2ADeliveryPrefix, task, seq)
}

func (s *Service) a2aItems(ctx context.Context, ref a2aRef) ([]proto.Item, error) {
	var res struct{ Items []proto.Item }
	err := s.call(ctx, ref.Machine, DeviceSessionItems, map[string]any{"session_id": ref.Session, "turns": 4, "lazy_images": true}, &res)
	return res.Items, err
}

// A queued request needs a live permit, including after worker restart.
// Fail only its task record. Never stop the receiving session.
func (s *Service) collabLease(ctx context.Context, t *a2aTask) bool {
	return !a2ahop.GroupOwner(t.Owner) || len(t.Events) > 0 && t.Events[0].ID == t.Request &&
		t.source() == (a2aRef{}) && t.Launch == nil && !t.Interrupt && !t.OwnerAuthorized &&
		s.a2aWakes.groups.Live(ctx, t.Owner, t.ID, t.Request, t.target(), t.Events[0].Text)
}

func (s *Service) a2aProcess(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, t *a2aTask) error {
	if !relaypriority.A2ATerminal(t.State) && !s.collabLease(ctx, t) {
		t.fail("The collaboration turn is no longer authorized.", false)
		return s.a2aSave(ctx, st, t)
	}
	if t.SourceSession != "" && !s.a2aTaskEndpointAllowed(ctx, cfg, t.source(), t) {
		if !relaypriority.A2ATerminal(t.State) && s.a2aEndpointClosed(ctx, cfg, t.source()) {
			t.fail("The sending session was closed.", false)
			return s.a2aSave(ctx, st, t)
		}
		return nil
	}
	if !s.a2aTaskEndpointAllowed(ctx, cfg, t.target(), t) {
		if !t.TargetClosed && s.a2aEndpointClosed(ctx, cfg, t.target()) {
			t.TargetClosed = true
			if !relaypriority.A2ATerminal(t.State) {
				t.fail("The receiving session was closed.", true)
			}
			return s.a2aSave(ctx, st, t)
		}
		if !t.TargetClosed || !s.a2aMachineAllowed(ctx, cfg, t.TargetMachine) {
			return nil
		}
	}
	if t.State == a2aQueued {
		return s.a2aProcessQueued(ctx, st, cfg, t)
	}
	// If A2A subagent launches were disabled while a launch was still queued (never sent to a node),
	// fail it explicitly even before the target computer comes back online. Already-attempted launches
	// keep reconciling normally, and ordinary peer messages or dispatches are unaffected.
	if t.Launch != nil && t.Launch.Pending && !t.Launch.Dispatch && !relaypriority.A2ATerminal(t.State) &&
		len(t.Events) > 0 && t.Events[0].Delivery == a2aQueued && !cfg.LaunchAllowed() {
		t.fail("Starting new A2A subagent sessions is disabled by configuration.", true)
		s.forgetA2ASubagent(t.ID)
		return s.a2aSave(ctx, st, t)
	}
	offline := s.a2aTargetMachineOffline(ctx, t.target())
	if !relaypriority.A2ATerminal(t.State) && offline != t.Disconnected {
		t.Disconnected = offline
		if len(t.Events) < a2aMaxEvents/4 {
			e := a2aEvent{ID: randomHex(16), Kind: "connection", Text: "The receiving computer reconnected."}
			if offline {
				e.Text = "The receiving computer disconnected. The task will be checked when it returns."
			}
			t.append(e)
		}
		if err := s.a2aSave(ctx, st, t); err != nil {
			return err
		}
	}
	if !offline && t.Launch != nil && t.Launch.Pending && !relaypriority.A2ATerminal(t.State) {
		return s.a2aLaunch(ctx, st, t)
	}
	for i, e := range t.Events {
		if !a2aActiveDelivery(e) {
			continue
		}
		// Start the bounded delivery wait only when the task is active, not
		// while it is behind another task in the recipient's FIFO.
		if e.Kind == "message" && e.Delivery == a2aQueued && e.WaitingSince.IsZero() {
			t.Events[i].WaitingSince = time.Now().UTC()
			if err := s.a2aSave(ctx, st, t); err != nil {
				return err
			}
		}
		to, from := t.target(), t.source()
		if offline && e.Kind == "message" {
			if e.Delivery == a2aQueued {
				if _, err := s.a2aSetWaitingReason(ctx, st, t, i, a2aComputerOfflineWaitingReason); err != nil {
					return err
				}
			}
			if changed, err := s.a2aCheckQueueAlert(ctx, st, cfg, t, false); changed || err != nil {
				return err
			}
			if changed, err := s.a2aExpireDelivery(ctx, st, t, i); changed || err != nil {
				return err
			}
			_, err := s.a2aDeliverPendingAlert(ctx, st, cfg, t)
			return err
		}
		if !offline && e.Kind == "message" && e.Delivery == a2aQueued && e.DeliveryReason == a2aComputerOfflineWaitingReason {
			if _, err := s.a2aSetWaitingReason(ctx, st, t, i, ""); err != nil {
				return err
			}
		}
		if e.Kind != "message" {
			to, from = from, to
		}
		changed, err := s.a2aDeliver(ctx, st, cfg, t, i, to, from)
		if err != nil || changed {
			return err
		}
		if e.Kind == "message" {
			_, err := s.a2aDeliverPendingAlert(ctx, st, cfg, t)
			return err
		}
	}
	if relaypriority.A2ATerminal(t.State) {
		if !slices.ContainsFunc(t.Events, a2aActiveDelivery) {
			return s.a2aSave(ctx, st, t)
		}
		return nil
	}
	if t.State == a2aInput && t.SourceSession != "" {
		return s.a2aObserveAnswer(ctx, st, t)
	}
	if offline {
		return nil
	}
	return s.a2aObserve(ctx, st, t)
}

func (s *Service) a2aEndpointClosed(ctx context.Context, cfg assistantwire.A2AConfig, ref a2aRef) bool {
	if !s.a2aMachineAllowed(ctx, cfg, ref.Machine) {
		return false
	}
	if _, deleted, _ := s.deletedConversation(ctx, ref.Machine, ref.Session); deleted {
		return true
	}
	if row, ok, _ := s.archivedRow(ctx, ref.Machine, ref.Session); ok && row.Archived {
		return true
	}
	row, ok, err := s.sessionNow(ctx, ref.Machine, ref.Session)
	return err == nil && ok && (row.Archived || row.IsDeleted() || row.HiddenByDirectory() || s.hiddenByDirectory(ref.Machine, row))
}

func (s *Service) a2aExpireDelivery(ctx context.Context, st a2aStore, t *a2aTask, i int) (bool, error) {
	e := &t.Events[i]
	since := e.Attempted
	if e.Delivery == a2aQueued {
		if e.Kind != "message" {
			return false, nil
		}
		since = e.WaitingSince
	}
	if since.IsZero() || time.Since(since) < a2aConfirmFor {
		return false, nil
	}
	if e.Kind == "message" && !relaypriority.A2ATerminal(t.State) {
		reason := "Persona could not confirm delivery of the request."
		if e.Delivery == a2aQueued {
			reason = "The request could not be delivered within ten minutes of becoming active. " + a2aWaitingReason(*e)
		}
		t.fail(reason, true)
	} else {
		e.Delivery = a2aExpired
	}
	keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	return true, s.a2aSave(keep, st, t)
}

func (t *a2aTask) fail(message string, wake bool) {
	for i := range t.Events {
		switch t.Events[i].Delivery {
		case a2aQueued:
			t.Events[i].Delivery = a2aDiscarded
		case a2aSending, a2aUncertain:
			t.Events[i].Delivery = a2aExpired
		}
	}
	if t.Launch != nil {
		t.Launch.Pending = false
	}
	e := a2aEvent{ID: randomHex(16), Kind: "status", State: a2aFailed, Text: message}
	if wake {
		e = a2aReturn(t, e)
	}
	t.append(e)
}

// A text-only parent can answer the latest question in the turn that received
// it. The event ID makes recovery idempotent across Manager restarts.
func (s *Service) a2aObserveAnswer(ctx context.Context, st a2aStore, t *a2aTask) error {
	idx := len(t.Events) - 1
	for idx >= 0 && t.Events[idx].State != a2aInput {
		idx--
	}
	if idx < 0 || t.Events[idx].Delivery != a2aDelivered {
		return nil
	}
	sess, ok, err := s.sessionNow(ctx, t.SourceMachine, t.SourceSession)
	if err != nil || !ok || !a2aIdle(sess) {
		return nil
	}
	if sp := runSpace(sess); sp != "" && s.trackPolicy(ctx, sp).ConfirmOutbound {
		// A space whose hand-offs are confirmed answers with a2a_send and its task_id (a2aConfirm), never by this
		// unconfirmed pick-up of its reply.
		return nil
	}
	question := t.Events[idx]
	items, err := s.a2aItems(ctx, t.source())
	if err != nil {
		return nil
	}
	answerText, ok := relaypriority.TurnAnswer(items, a2aDeliveryID(t.ID, question.Seq))
	if !ok {
		return nil
	}
	answer, ok := relaypriority.ReplyBody(answerText, "A2A "+t.ID+" answer")
	if !ok || s.a2aCanSendMessage(ctx, t.source(), t.target(), answer) != nil {
		return nil
	}
	changed, err := a2aContinue(t, fmt.Sprintf("persona-answer-%d", question.Seq), answer)
	if err != nil || !changed {
		return err
	}
	return s.a2aSave(ctx, st, t)
}

func (t *a2aTask) discardStaleQueueAlert() {
	if t.QueueAlertSeq <= 0 {
		return
	}
	if idx := a2aEventIndex(t, t.QueueAlertSeq); idx >= 0 && t.Events[idx].Delivery == a2aQueued {
		t.Events[idx].Delivery = a2aDiscarded
	}
}

func (s *Service) a2aDeliverPendingAlert(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, t *a2aTask) (bool, error) {
	idx := a2aEventIndex(t, t.QueueAlertSeq)
	if idx < 0 || !a2aActiveDelivery(t.Events[idx]) || t.SourceSession == "" {
		return false, nil
	}
	return s.a2aDeliver(ctx, st, cfg, t, idx, t.source(), t.target())
}

func (s *Service) a2aCheckQueueAlert(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, t *a2aTask, queuedBehindTask bool) (bool, error) {
	threshold := cfg.QueueAlertAfter()
	if threshold <= 0 || t.QueueAlerted || !t.Wake || t.SourceSession == "" || relaypriority.A2ATerminal(t.State) {
		return false, nil
	}
	idx := -1
	for i := len(t.Events) - 1; i >= 0; i-- {
		if t.Events[i].Kind == "message" {
			idx = i
			break
		}
	}
	if idx < 0 || t.Events[idx].Delivery != a2aQueued {
		return false, nil
	}
	msgEv := t.Events[idx]
	now := s.a2aWakes.clock()
	if !relaypriority.A2AAlertDue(t.Wake, t.SourceSession, t.QueueAlerted, msgEv.At, now, threshold) {
		return false, nil
	}
	label := t.TargetMachine + "/" + t.TargetSession
	if row, ok := s.a2aSessionRow(ctx, t.target()); ok && strings.TrimSpace(row.Title) != "" {
		label = strings.TrimSpace(row.Title) + " (" + label + ")"
	}
	text := relaypriority.FormatA2AQueueAlert(s.lang(ctx), t.ID, label, now.Sub(msgEv.At), msgEv.DeliveryReason, queuedBehindTask)
	t.QueueAlerted = true
	t.append(a2aEvent{ID: "persona-queue-alert-" + t.ID, Kind: "progress", Text: text, Delivery: a2aQueued})
	t.QueueAlertSeq = t.Events[len(t.Events)-1].Seq
	if err := s.a2aSave(ctx, st, t); err != nil {
		return false, err
	}
	s.a2aSignal()
	return true, nil
}

func (s *Service) a2aProcessQueued(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, t *a2aTask) error {
	if changed, err := s.a2aDeliverPendingAlert(ctx, st, cfg, t); changed || err != nil {
		return err
	}
	if alerted, err := s.a2aCheckQueueAlert(ctx, st, cfg, t, true); alerted || err != nil {
		return err
	}
	if !cfg.UrgentInterruptEnabled() || !t.Interrupt || !relaypriority.IsUrgent(t.Priority, t.OwnerAuthorized) || !t.PreemptedAt.IsZero() {
		return nil
	}
	if s.a2aTargetMachineOffline(ctx, t.target()) {
		return nil
	}
	sess, ok, err := s.sessionNow(ctx, t.TargetMachine, t.TargetSession)
	if err != nil || !ok {
		return nil
	}
	sess = s.a2aDecorated(sess)
	rows, err := st.A2AList(ctx, "", t.TargetMachine, t.TargetSession, "", a2aWorking, "", true, nil, 5)
	if err != nil {
		return err
	}
	canPreempt := false
	for _, row := range rows {
		if row.ID == t.ID || row.State != a2aWorking {
			continue
		}
		if other, decErr := decodeA2A(&row, nil); decErr == nil && other != nil && !relaypriority.IsUrgent(other.Priority, other.OwnerAuthorized) {
			canPreempt = true
			break
		}
	}
	if !canPreempt {
		return nil
	}
	if sess.Assistant && s.a2aOwnerTurnActive(t.TargetSession, s.a2aWakes.clock()) && !relaypriority.OwnerTurnPreemptAllowed(relaypriority.BoolPtrOn(s.settings(ctx).RelayNoInterruptOwnerTurn), true, t.OwnerAuthorized) {
		return nil
	}
	if err := s.call(ctx, t.TargetMachine, "session.interrupt", map[string]any{"session_id": t.TargetSession}, nil); err != nil {
		return err
	}
	t.PreemptedAt = s.a2aWakes.clock().UTC()
	if len(t.Events) > 0 && t.Events[0].Kind == "message" {
		t.Events[0].DeliveryReason = a2aTurnInterruptedWaitingReason
	}
	if err := s.a2aSave(ctx, st, t); err != nil {
		return err
	}
	s.a2aSignal()
	return nil
}

func (s *Service) a2aDeliver(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, t *a2aTask, i int, to, from a2aRef) (bool, error) {
	e := &t.Events[i]
	id := a2aDeliveryID(t.ID, e.Seq)
	// Seq gate (C): defer a queued event while an earlier same-task event is queued/sending, keeping receipts ordered.
	// Exempt the one-shot sender-side queue-wait alert, which intentionally fires while the original message is still queued.
	if e.Delivery == a2aQueued && e.Seq != t.QueueAlertSeq && a2aEarlierDeliveryPending(t, i) {
		return false, nil
	}
	if e.Delivery != a2aQueued {
		if items, err := s.a2aItems(ctx, to); err == nil && relaypriority.TurnEcho(items, id) {
			return true, s.a2aReceipt(ctx, st, t.ID, e.Seq, a2aDelivered)
		}
		var status proto.SessionEchoStatus
		if err := s.call(ctx, to.Machine, proto.MethodSessionEchoStatus, map[string]string{"session_id": to.Session, "client_msg_id": id}, &status); err == nil {
			if status.State == proto.EchoSeen {
				return true, s.a2aReceipt(ctx, st, t.ID, e.Seq, a2aDelivered)
			}
		}
		if changed, err := s.a2aExpireDelivery(ctx, st, t, i); changed || err != nil {
			return changed, err
		}
		if e.Delivery == a2aSending && !s.a2aWakes.isInFlight(to) && time.Since(e.Attempted) > 15*time.Second {
			return true, s.a2aReceipt(ctx, st, t.ID, e.Seq, a2aUncertain)
		}
		return false, nil
	}
	deferOrExpire := func() (bool, error) {
		if e.Kind == "message" && e.Delivery == a2aQueued {
			if alerted, alertErr := s.a2aCheckQueueAlert(ctx, st, cfg, t, false); alerted || alertErr != nil {
				return alerted, alertErr
			}
		}
		return s.a2aExpireDelivery(ctx, st, t, i)
	}
	sess, ok, err := s.sessionNow(ctx, to.Machine, to.Session)
	if err == nil && ok && e.Kind != "message" && relaypriority.ClearUnlistedWait(&e.WaitingSince) {
		return true, s.a2aSave(ctx, st, t)
	}
	if err != nil || !ok {
		if errors.Is(err, apierr.ErrOffline) {
			if _, setErr := s.a2aSetWaitingReason(ctx, st, t, i, a2aComputerOfflineWaitingReason); setErr != nil {
				return false, setErr
			}
		} else if err == nil && !ok && e.Kind != "message" && s.probeUnlistedSession(ctx, to.Machine, to.Session, false).absent {
			started, expired := relaypriority.NoteUnlistedWait(&e.WaitingSince, time.Now(), a2aConfirmFor)
			if expired {
				e.Delivery = a2aExpired
			}
			if started || expired {
				return true, s.a2aSave(ctx, st, t)
			}
		}
		return deferOrExpire()
	}
	sess = s.a2aDecorated(sess) // the node's row: the hub's Assistant flag, which a2aTaskSendable and a2aResumeAllowed read
	now := s.a2aWakes.clock()
	urgent := relaypriority.IsUrgent(t.Priority, t.OwnerAuthorized)
	allowBusy, canInterrupt := relaypriority.A2ABusyEligible(e.Kind == "message", cfg.PriorityQueueEnabled(), cfg.UrgentInterruptEnabled(), t.Interrupt, urgent, sess.Assistant, sess.Agent, sess.Status, sess.Starting)
	if sess.Assistant && s.a2aOwnerTurnActive(to.Session, now) && !(canInterrupt && relaypriority.OwnerTurnPreemptAllowed(relaypriority.BoolPtrOn(s.settings(ctx).RelayNoInterruptOwnerTurn), true, t.OwnerAuthorized)) {
		s.a2aHoldInTurn(ctx, t, i, to, from, sess) // the parent sees a child's report at its next tool call (a2a_inturn.go)
		if _, err := s.a2aSetWaitingReason(ctx, st, t, i, a2aOwnerTurnWaitingReason); err != nil {
			return false, err
		}
		return deferOrExpire()
	}
	allowSubagent := t.Launch != nil && t.target() == to
	assistantWake := a2aAssistantWakeAllowed(sess, t, to)
	resume := !assistantWake && e.Kind != "message" && a2aResumeAllowed(sess, allowSubagent)
	if !assistantWake && !resume && (!a2aTaskSendable(sess, t, to) || (!a2aIdle(sess) && !allowBusy)) {
		s.a2aHoldInTurn(ctx, t, i, to, from, sess)
		if reason := a2aCannotDeliverReason(sess, e.Kind == "message"); reason != "" {
			if _, err := s.a2aSetWaitingReason(ctx, st, t, i, reason); err != nil {
				return false, err
			}
		} else if a2aIsManagedWaitingReason(e.DeliveryReason) && e.DeliveryReason != "" {
			if _, err := s.a2aSetWaitingReason(ctx, st, t, i, ""); err != nil {
				return false, err
			}
		}
		return deferOrExpire()
	}
	if device, remote := strings.CutPrefix(t.Owner, "device:"); remote && e.Kind == "message" {
		revoked, err := s.hub.CredentialRevoked(ctx, device)
		if err != nil {
			return false, err
		}
		if revoked {
			e.Delivery = a2aDiscarded
			t.append(a2aEvent{ID: randomHex(16), Kind: "status", State: a2aCanceled})
			return true, s.a2aSave(ctx, st, t)
		}
	}
	execMachine := s.logicalExecutionMachine(ctx, to.Machine, to.Session)
	body, err := s.budgetA2AReceipt(ctx, t, e, to, from)
	if err != nil {
		return false, err
	}
	event := *e
	event.Text = body
	text := a2aPrompt(t, &event, from, string(s.lang(ctx)), s.a2aSessionExecutable(ctx, execMachine, sess))
	if assistantWake {
		senderKey := a2aWakeSenderKey(t, e.Kind == "message")
		proceed, waitReason := s.a2aWakes.begin(to, senderKey, now)
		if !proceed {
			s.a2aHoldInTurn(ctx, t, i, to, from, sess) // it goes with the wake in flight's next one, or a tool call (M3)
			if waitReason != "" {
				if _, err := s.a2aSetWaitingReason(ctx, st, t, i, waitReason); err != nil {
					return false, err
				}
			}
			return deferOrExpire()
		}
		_, params := relaypriority.A2AParams(to.Session, text, id, t.messageSource(from), true, true)
		s.putConversationCategories(ctx, to.Machine, to.Session, params)
		if err := s.a2aAssistantWakeModel(ctx, to.Machine, to.Session, params); err != nil {
			s.a2aWakes.finish(to, senderKey, now, true, a2aWakeModelWaitingReason)
			if _, setErr := s.a2aSetWaitingReason(ctx, st, t, i, a2aWakeModelWaitingReason); setErr != nil {
				return false, setErr
			}
			return deferOrExpire()
		}
		e.Delivery, e.Attempted, e.DeliveryReason = a2aSending, time.Now().UTC(), ""
		if err := s.a2aSave(ctx, st, t); err != nil {
			s.a2aWakes.abort(to, senderKey, now)
			return false, err
		}
		var more string
		var wakeClaim wakeInTurnClaim
		if !a2ahop.GroupOwner(t.Owner) {
			more, wakeClaim = s.takeInTurnForWake(ctx, st, to.Session)
		}
		if more != "" {
			params["text"] = text + "\n\n" + more // M3: what else is kept for it goes in this one wake
		}
		taskID, seq, wakeAt := t.ID, e.Seq, now
		go func() {
			wakeCtx, cancel := context.WithTimeout(s.runCtx(), agentStartTimeout)
			defer cancel()
			if !s.collabLease(wakeCtx, t) {
				s.a2aWakes.abort(to, senderKey, now)
				s.a2aSignal()
				return
			}
			receipt, reason, noDelivery, sendErr := s.a2aSendNodeWithOutcome(wakeCtx, st, taskID, seq, to, "session.a2a.send", params, true)
			if !wakeClaim.empty() {
				keep, keepCancel := context.WithTimeout(context.WithoutCancel(wakeCtx), 3*time.Second)
				s.finishWakeInTurn(keep, st, wakeClaim, receipt, reason, noDelivery)
				s.signalInTurn(keep, to.Machine, to.Session)
				keepCancel()
			}
			s.a2aWakes.finish(to, senderKey, wakeAt, noDelivery, reason)
			if sendErr != nil {
				s.logf("A2A wake assistant %s: %v", taskID, sendErr)
			}
			s.a2aSignal()
		}()
		return true, nil
	}
	e.Delivery, e.Attempted = a2aSending, time.Now().UTC()
	if a2aIsManagedWaitingReason(e.DeliveryReason) {
		e.DeliveryReason = ""
	}
	if err := s.a2aSave(ctx, st, t); err != nil {
		return false, err
	}
	method, params := relaypriority.A2AParams(to.Session, text, id, t.messageSource(from), resume, sess.Capabilities != nil && sess.Capabilities.A2AWakeOnSend)
	if e.Kind == "message" && urgent && (cfg.PriorityQueueEnabled() || cfg.UrgentInterruptEnabled()) {
		params["a2a_priority"] = cmp.Or(t.Priority, relaypriority.Urgent)
	}
	if canInterrupt && sess.Assistant && s.a2aOwnerTurnActive(to.Session, s.a2aWakes.clock()) && !relaypriority.OwnerTurnPreemptAllowed(relaypriority.BoolPtrOn(s.settings(ctx).RelayNoInterruptOwnerTurn), true, t.OwnerAuthorized) {
		canInterrupt = false
	}
	if canInterrupt {
		params["a2a_interrupt"] = true
		params["interject_background"] = true
	}
	if method == "session.a2a.wake" {
		taskID, seq := t.ID, e.Seq
		go func() {
			ctx, cancel := context.WithTimeout(s.runCtx(), agentStartTimeout)
			defer cancel()
			if err := s.a2aSendNode(ctx, st, taskID, seq, to, method, params); err != nil {
				s.logf("A2A wake %s: %v", taskID, err)
			}
			s.a2aSignal()
		}()
		return true, nil
	}
	if !s.collabLease(ctx, t) {
		t.fail("The collaboration turn is no longer authorized.", false)
		return true, s.a2aSave(ctx, st, t)
	}
	return true, s.a2aSendNode(ctx, st, t.ID, e.Seq, to, method, params)
}

func a2aResumeAllowed(sess proto.Session, allowSubagent bool) bool {
	return relaypriority.A2AResumeAllowed(sess, allowSubagent)
}

func (s *Service) a2aSendNode(ctx context.Context, st a2aStore, taskID string, seq int, to a2aRef, method string, params map[string]any) error {
	_, _, _, err := s.a2aSendNodeWithOutcome(ctx, st, taskID, seq, to, method, params, false)
	return err
}

func (s *Service) a2aSendNodeWithOutcome(ctx context.Context, st a2aStore, taskID string, seq int, to a2aRef, method string, params map[string]any, assistantWake bool) (receipt, reason string, noDelivery bool, err error) {
	var out relaypriority.A2AReply
	callErr := s.call(ctx, to.Machine, method, params, &out)
	receipt, reason = out.Receipt(method, to.Session, callErr, assistantWake)
	if assistantWake && reason == relaypriority.NodeBusyWaitingReason && s.a2aOwnerTurnActive(to.Session, s.a2aWakes.clock()) {
		reason = a2aOwnerTurnWaitingReason
	}
	keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	return receipt, reason, receipt == a2aQueued, s.a2aReceipt(keep, st, taskID, seq, receipt, reason)
}

func a2aMessageSource(from a2aRef) *proto.MessageSource {
	return relaypriority.A2AMessageSource(from.Machine, from.Session)
}

func (t *a2aTask) messageSource(from a2aRef) *proto.MessageSource {
	if a2ahop.GroupOwner(t.Owner) {
		return a2ahop.GroupSource(t.Owner)
	}
	return a2aMessageSource(from)
}

func a2aPrompt(t *a2aTask, e *a2aEvent, from a2aRef, language, executable string) string {
	source := t.messageSource(from)
	state := e.State
	if state == "" {
		state = t.State
	}
	urgent := e.Kind == "message" && relaypriority.IsUrgent(t.Priority, t.OwnerAuthorized) && (t.PriorityQueue || t.UrgentInterrupt)
	text := prompts.RenderA2AMessage(prompts.A2AMessage{ID: t.ID, Sender: source.Title, State: state,
		Request: e.Kind == "message", Urgent: urgent, Text: e.Text, Language: language, Executable: executable})
	return prompts.RelayMessageText(text, source, a2aDeliveryID(t.ID, e.Seq))
}

func (s *Service) budgetA2AReceipt(ctx context.Context, t *a2aTask, e *a2aEvent, to, from a2aRef) (string, error) {
	// Requests can carry the owner's own text. A question must go out with
	// every option visible to its recipient on the first turn.
	state := firstNonEmpty(e.State, t.State)
	if e.Kind == "message" || state == a2aInput || state == a2aAuth {
		return e.Text, nil
	}
	budget := eventA2ABytes
	if e.Kind == "progress" {
		budget = eventFYIBytes
	}
	return s.budgetSystemEvent(ctx, to.Machine, to.Session, systemEvent{
		budget: budget, key: a2aDeliveryID(t.ID, e.Seq), title: "A2A task " + t.ID, source: a2aMessageSource(from).Title,
		status: firstNonEmpty(e.State, e.Kind), payload: e.Text,
	})
}

// a2aSessionExecutable returns the recipient node's JSON-encoded executable when sess calls Persona's tools from a
// terminal the node can verify (a pane or a Codex thread) and has no Persona MCP tools, using task handoff's
// classification (#9846, #13893). Assistant sessions, Persona MCP integrations, and runtimes stay empty.
func (s *Service) a2aSessionExecutable(ctx context.Context, machine string, sess proto.Session) string {
	if sess.Assistant {
		return ""
	}
	entry := s.adoptedTaskEntry(ctx, machine, sess)
	if !entry.Terminal() {
		return ""
	}
	return entry.Executable
}

// a2aLaunchExecutable returns the target node's JSON-encoded executable for the first prompt of an Agent launched by
// A2A or dispatch_start, unless the launch runs on a runtime or its launcher is known to run Claude Code (which Persona
// starts with its MCP tools) (#13893).
func (s *Service) a2aLaunchExecutable(ctx context.Context, dev Device, params map[string]any) string {
	asked, _ := params["host"].(string)
	if models.AgentStartHost(dev, asked) != "" {
		return ""
	}
	launcher, _ := params["launcher"].(string)
	launcher = strings.TrimSpace(launcher)
	if launcher == "" || launcher == "claude" || proto.IsExternalLauncher(launcher) {
		return ""
	}
	if m, ok := s.models().ManagedNamed(ctx, launcher); ok {
		if m.AgentType() == "claude" || m.AgentType() == "agy" {
			return ""
		}
		return s.nodeExecutable(ctx, dev.ID)
	}
	if fit, ok := s.a2aLaunchAgent(ctx, dev.ID, launcher); ok {
		if !models.IsTerminalLauncherSource(fit.Source, fit.Agent) || fit.Agent == "claude" {
			return ""
		}
		return s.nodeExecutable(ctx, dev.ID)
	}
	if a2aKnownRuntimeLauncher(launcher) {
		return ""
	}
	return s.nodeExecutable(ctx, dev.ID)
}

func (s *Service) a2aLaunchAgent(ctx context.Context, machine, launcher string) (models.StartAgent, bool) {
	normalize := func(fit models.StartAgent) models.StartAgent {
		if fit.Snapshot == "" && fit.Agent == "claude" && (proto.IsWorkAgentType(launcher) || proto.IsNoModeAgentType(launcher)) {
			fit.Agent = launcher
		}
		return fit
	}
	lctx, cancel := context.WithTimeout(models.WithUnhidden(ctx, launcher), min(agentStartListTimeout, time.Second))
	defer cancel()
	if list, known := s.models().LaunchersHere(lctx, machine); known {
		discovered := make([]ConfiguredLauncher, 0, len(list))
		for _, l := range list {
			discovered = append(discovered, ConfiguredLauncher{Launcher: l})
		}
		overrides := s.hello(ctx).Models.Launchers[machine]
		if fit := models.ConfiguredStartAgentLookup(discovered, overrides)(launcher); fit != (models.StartAgent{}) {
			return normalize(fit), true
		}
	}
	if fit := s.models().LastSeenAgent(ctx, machine, launcher); fit != (models.StartAgent{}) {
		return normalize(fit), true
	}
	if l, ok := s.models().ConfiguredLauncher(ctx, machine, launcher); ok && l.Source != proto.ExternalLauncherSource {
		fit := models.LauncherStartAgent(l)
		if fit.Agent == "" {
			fit.Agent = cmp.Or(l.Agent, "claude")
			if l.Agent == "" && (launcher == "codex" || proto.IsWorkAgentType(launcher) || proto.IsNoModeAgentType(launcher)) {
				fit.Agent = launcher
			}
		}
		return fit, true
	}
	return models.StartAgent{}, false
}

func a2aKnownRuntimeLauncher(name string) bool { return relaypriority.A2AKnownRuntimeLauncher(name) }

// Reserve a launch before handing it to a node. An ambiguous startup stays
// discoverable by its reserved session ID and is never started a second time.
func (s *Service) a2aLaunch(ctx context.Context, st a2aStore, t *a2aTask) error {
	e := &t.Events[0]
	if e.Delivery != a2aQueued {
		if e.Delivery == a2aSending && time.Since(e.Attempted) <= agentStartTimeout {
			return nil
		}
		if sess, ok, _ := s.sessionNow(ctx, t.TargetMachine, t.TargetSession); ok {
			return s.a2aLaunched(ctx, st, t, sess, sess.StartError != "", sess.StartError)
		}
		if time.Since(e.Attempted) > agentStartTimeout+time.Minute {
			return s.a2aLaunched(ctx, st, t, proto.Session{}, true, "") // no answer and no session: unknown
		}
		return nil
	}
	if !t.Launch.Dispatch && !s.a2aConfig(ctx).LaunchAllowed() {
		t.fail("Starting new A2A subagent sessions is disabled by configuration.", true)
		s.forgetA2ASubagent(t.ID)
		return s.a2aSave(ctx, st, t)
	}
	dev, ok := s.machineByName(ctx, t.TargetMachine)
	if !ok || !dev.Online && !dev.Reachable {
		return nil
	}
	dev.ID = cmp.Or(dev.ID, t.TargetMachine)
	e.Delivery, e.Attempted = a2aSending, time.Now().UTC()
	if err := s.a2aSave(ctx, st, t); err != nil {
		return err
	}
	taskID, mid, sid := t.ID, t.TargetMachine, t.TargetSession
	permMode := cmp.Or(t.Launch.PermissionMode, "plan")
	taskSnap := a2aTask{A2ARow: db.A2ARow{ID: t.ID, State: t.State}}
	first := *e
	from := t.source()
	lang := string(s.lang(ctx))
	launchCopy := *t.Launch
	request := map[string]any{"cwd": launchCopy.CWD, "session_id": sid,
		"client_msg_id":  a2aDeliveryID(taskID, 1),
		"message_source": a2aMessageSource(from)}
	go func() {
		ctx, cancel := context.WithTimeout(s.runCtx(), agentStartTimeout)
		defer cancel()
		var resolved assistantwire.ResolvedLaunchWire
		var err error
		if launchCopy.Resolved != nil {
			resolved = *launchCopy.Resolved
		} else {
			ceiling, ceilingSource := launchCopy.CallerCeiling, launchCopy.CallerCeilingSource
			if ceiling == "" {
				ceiling, ceilingSource = s.callerCapabilityCeiling(ctx, from.Machine, from.Session)
			}
			resolved, _, err = s.models().ResolveLaunch(ctx, models.LaunchResolveReq{
				Draft: assistantwire.LaunchDraftInput{
					Machine: mid, Workdir: launchCopy.CWD, Branch: launchCopy.Branch, Preset: launchCopy.Tier,
					Runtime: launchCopy.Runtime, Channel: launchCopy.Channel, Launcher: launchCopy.Launcher, Model: launchCopy.Model,
					Effort: launchCopy.Effort, Speed: launchCopy.Speed, Capability: launchCopy.Capability, LegacyPermissionMode: permMode,
				},
				DraftFn: launchadapt.DraftFromA2ASend, EntryPoint: "a2a_send", Target: &dev,
				IgnorePresetPermission: true, AllowUnlistedExplicitLauncher: true, AllowManagedAgyReadonly: true, FailClosedReadonly: true,
				Caller: assistantwire.LaunchCallerInput{Ceiling: ceiling, CeilingSource: ceilingSource, ParentMachine: from.Machine, ParentSession: from.Session, Outbound: "allowed"},
			})
		}
		var started proto.Session
		definite := err != nil
		if err == nil {
			s.models().ApplyResolvedToParams(ctx, resolved, request)
			request["prompt"] = a2aPrompt(&taskSnap, &first, from, lang, s.a2aLaunchExecutable(ctx, dev, request))
			started, err = s.startResolved(context.WithValue(ctx, placementTaskKey{}, taskID), resolved, request, launchCustodyMeta{
				ParentMachine: from.Machine, ParentSession: from.Session, Origin: proto.SubagentOriginA2A, A2ATaskID: taskID,
			})
			definite = err != nil && !startResultUnknown(err) && !sendUnknown(err)
		}
		keep, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		if started.SessionID == "" && !definite {
			_ = s.a2aReceipt(keep, st, taskID, 1, a2aUncertain)
			return
		}
		why := ""
		if definite {
			why = err.Error()
		}
		t, readErr := decodeA2A(st.A2AGet(keep, taskID))
		if readErr == nil && t != nil && t.Launch.Pending && !relaypriority.A2ATerminal(t.State) {
			if err := s.a2aLaunched(keep, st, t, started, definite, why); err != nil {
				s.logf("A2A launch %s: %v", taskID, err)
			}
		}
		s.a2aSignal()
	}()
	return nil
}

func a2aNotStarted(why string) string { return relaypriority.NotStarted(why) }

// a2aLaunched records how t's launch ended: session started, or the launch failed. why is what a definite failure
// gives as its reason (a2aNotStarted), "" for a start whose outcome is unknown.
func (s *Service) a2aLaunched(ctx context.Context, st a2aStore, t *a2aTask, session proto.Session, failed bool, why string) error {
	previous := t.TargetSession
	t.Launch.Pending = false
	if failed {
		if len(t.Events) > 0 {
			t.Events[0].Delivery = a2aDiscarded
		}
		t.append(a2aReturn(t, a2aEvent{ID: randomHex(16), Kind: "status", State: a2aFailed, Text: a2aNotStarted(why)}))
	} else {
		t.TargetSession = session.SessionID
		if t.Launch.Branch != "" {
			t.Launch.Worktree = session.Cwd
		}
		// The first prompt may still be queued. Observe its exact message
		// before treating the child as running.
		if len(t.Events) > 0 && t.Events[0].Delivery != a2aDelivered {
			t.Events[0].Delivery = a2aUncertain
		}
	}
	if err := s.a2aSave(ctx, st, t); err != nil {
		return err
	}
	if failed {
		s.forgetA2ASubagent(t.ID)
	} else if t.TargetSession != "" {
		s.recordA2ASubagent(t)
		if r := t.Launch.Resolved; previous != t.TargetSession && r != nil && r.DelegatedReadScopes != nil {
			s.mcpChanges.Notify()
		}
		if s.fleetOn() {
			go s.publishSessions(t.TargetMachine)
		}
	}
	return nil
}

func a2aNoDelivery(err error) bool { return callerror.A2ANoDelivery(err) }

func a2aIdle(sess proto.Session) bool { return relaypriority.A2AIdle(sess) }

func a2aEventIndex(t *a2aTask, seq int) int {
	if t == nil {
		return -1
	}
	return relaypriority.EventIndex(t.Events, seq)
}

func (s *Service) a2aReceipt(ctx context.Context, st a2aStore, id string, seq int, receipt string, reasons ...string) error {
	for range 5 {
		t, err := decodeA2A(st.A2AGet(ctx, id))
		if err != nil || t == nil {
			return err
		}
		idx := a2aEventIndex(t, seq)
		if idx < 0 {
			return nil
		}
		e := &t.Events[idx]
		if !a2aActiveDelivery(*e) || e.Delivery == receipt {
			return nil
		}
		e.Delivery = receipt
		if receipt == a2aQueued && a2aReportSuperseded(t, idx) {
			e.Delivery, e.DeliveryReason = a2aDiscarded, ""
		} else if len(reasons) != 0 {
			e.DeliveryReason = reasons[0]
		}
		if e.Delivery == a2aQueued {
			if changed, err := s.a2aExpireDelivery(ctx, st, t, idx); changed || err != nil {
				if errors.Is(err, errA2AConflict) {
					continue
				}
				return err
			}
		}
		if receipt == a2aDelivered && e.Kind == "message" {
			t.discardStaleQueueAlert()
			if t.State == a2aSubmitted {
				t.append(a2aEvent{ID: randomHex(16), Kind: "status", State: a2aWorking})
			}
		}
		if err := s.a2aSave(ctx, st, t); !errors.Is(err, errA2AConflict) {
			if err == nil && receipt == a2aDelivered {
				s.a2aRecordDeliveredHop(ctx, t, *e)
			}
			return err
		}
	}
	return errA2AConflict
}

type a2aInteractionRecorder interface {
	InteractionRecord(context.Context, string) (*db.InteractionRecord, error)
}

func a2aTrackedAuthPending(ctx context.Context, st a2aStore, t *a2aTask, cards []proto.Interaction, sess proto.Session) bool {
	if len(t.AuthInteractions) == 0 {
		// No card record was available at auth entry; follow the session's aggregate pending state conservatively.
		return relaypriority.PendingInteraction(sess.Status, sess.State, sess.PendingInteractions)
	}
	if relaypriority.AuthCardsPending(t.AuthInteractions, cards) {
		return true
	}
	recorder, ok := st.(a2aInteractionRecorder)
	if !ok {
		return false
	}
	for _, id := range t.AuthInteractions {
		rec, err := recorder.InteractionRecord(ctx, id)
		if err != nil {
			// A database read failure is not evidence that the owner's card ended.
			return true
		}
		if rec != nil && rec.Status == "pending" {
			return true
		}
	}
	return false
}

func (s *Service) a2aObserve(ctx context.Context, st a2aStore, t *a2aTask) error {
	if t.State != a2aWorking && t.State != a2aAuth {
		return nil
	}
	idx := len(t.Events) - 1
	for idx >= 0 && t.Events[idx].Kind != "message" {
		idx--
	}
	if idx < 0 {
		return nil
	}
	message := t.Events[idx]
	sess, ok, err := s.sessionNow(ctx, t.TargetMachine, t.TargetSession)
	if err != nil || !ok {
		return nil
	}
	items, err := s.a2aItems(ctx, t.target())
	if err != nil {
		return nil
	}
	cards := s.pendingInteractionsForSession(t.TargetMachine, t.TargetSession)
	trackedPending := t.State == a2aAuth && a2aTrackedAuthPending(ctx, st, t, cards, sess)
	state, text, stale, clearAt, persist := relaypriority.ObserveTask(
		t.State, t.ID, a2aDeliveryID(t.ID, message.Seq), items, sess, message.Attempted,
		len(t.Events) >= a2aMaxEvents-1, t.AuthStale, t.AuthClearAt, trackedPending, t.AuthInteractions, a2aConfirmFor)
	t.AuthStale, t.AuthClearAt = stale, clearAt
	captureCards := relaypriority.ShouldCaptureAuthCards(t.State, state, t.AuthCardsCaptured)
	if captureCards {
		// Capture only this auth episode's entry observation. Cards raised by a later unrelated turn must not become
		// candidates whose approval result can complete or fail this task.
		t.AuthInteractions = relaypriority.AuthCardIDs(items, a2aDeliveryID(t.ID, message.Seq), cards)
		t.AuthCardsCaptured = true
	}
	if state != "" && state != a2aWorking && state != a2aAuth {
		t.AuthInteractions, t.AuthCardsCaptured = nil, false
	}
	if state == "" {
		if persist || captureCards {
			return s.a2aSave(ctx, st, t)
		}
		return nil
	}
	t.append(a2aReturn(t, a2aEvent{ID: randomHex(16), Kind: "status", State: state, Text: text}))
	return s.a2aSave(ctx, st, t)
}

func a2aWaitingReason(e a2aEvent) string { return relaypriority.WaitingReason(e.DeliveryReason) }
