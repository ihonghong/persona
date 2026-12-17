package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/proto"
)

const reconnectConfirmMaxRetries = 5

func (s *Service) scheduleReconnectEndRecheck(ctx context.Context, machine string, row proto.Session, batch []proto.Session, connAt, at time.Time) {
	w := s.newReceiptRecheck(ctx, machine, row.SessionID, at)
	w.Receipt.ReconnectConfirm = true
	w.Receipt.ConnAt = connAt
	w.Receipt.RowStatus, w.Receipt.RowRev, w.Receipt.RowUpdatedAt = row.Status, row.Rev, row.UpdatedAt
	for _, m := range batch {
		w.Receipt.AddReconnectBatchMember(m.SessionID, m.Status, m.Rev, m.UpdatedAt)
	}
	persisted := false
	if w.Receipt.TodoID != "" && s.store() != nil {
		pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		selected, arm, err := s.schedule().PersistReceiptRecheck(pctx, w)
		cancel()
		if err != nil {
			s.logf("persist reconnect end recheck %s/%s: %v", machine, row.SessionID, err)
		} else {
			if !arm {
				return
			}
			w, persisted = selected, true
		}
	}
	s.armReceiptRecheck(w, persisted)
}

func (s *Service) runReconnectEndRecheck(ctx context.Context, w schedule.DelayedWait) (retry bool) {
	rec := w.Receipt
	if rec == nil {
		return false
	}
	machine, connAt := rec.MachineID, rec.ConnAt
	if s.devs != nil && !connAt.IsZero() && !s.devs.ConnectedAt(machine).Equal(connAt) {
		return false
	}
	if s.devs != nil {
		if sum, ok := s.devs.Summary(machine); !ok || !sum.Reachable {
			return false // connection connAt is dead; a future reconnect establishes a new connection and handles it
		}
	}
	if !s.machineFresh(machine) {
		return true
	}
	n, now := max(rec.ReconnectBatchCount(), 1), time.Now()
	rows := make([]proto.Session, 0, n)
	for i := range n {
		sid, rev, uat := rec.SessionID, rec.RowRev, rec.RowUpdatedAt
		if rec.ReconnectBatchCount() > 0 {
			sid, _, rev, uat = rec.ReconnectBatchAt(i)
		}
		row, presence, err := s.sessionState(ctx, machine, sid)
		if presence == sessionPresenceUnknown || err != nil && presence != sessionPresenceMissing {
			return true
		}
		if presence != sessionPresencePresent || row.Status == proto.StatusWorking ||
			taskapp.SessionSettleVeto(row, now) || taskapp.SessionPendingWorkVeto(row) ||
			!taskapp.ReconnectRowUnchanged(row, rev, uat) {
			return false
		}
		rows = append(rows, row)
	}
	rep, retry, ok := s.verifyReconnectRows(ctx, machine, connAt, rows, false)
	if !ok {
		return retry
	}
	s.turnEndSeen(machine, rep, time.Now())
	return false
}

// verifyReconnectRows checks that every row in a reconnect batch has a readable, closed, non-awaiting transcript
// on connection connAt (allowing aborted non-runnable stopped children when a live peer exists) and picks the
// representative session. On read failure it returns retry=true (and when scheduleOnReadFail is true, persists a
// batch ReconnectConfirm recheck).
func (s *Service) verifyReconnectRows(ctx context.Context, machine string, connAt time.Time, rows []proto.Session, scheduleOnReadFail bool) (rep proto.Session, retry, ok bool) {
	gen, curConn := s.machineProofEpoch(machine)
	if !connAt.IsZero() && !curConn.Equal(connAt) {
		return proto.Session{}, false, false
	}
	livePeer, prev := hasLivePeer(rows), s.fleetPrevious(machine)
	for _, row := range rows {
		items, read := s.lastTurnItems(ctx, machine, row.SessionID)
		if !read {
			if scheduleOnReadFail {
				s.scheduleReconnectEndRecheck(ctx, machine, row, rows, curConn, time.Now().Add(receiptRetryAfter))
			}
			return proto.Session{}, true, false
		}
		if s.devs != nil && !connAt.IsZero() && !s.devs.ConnectedAt(machine).Equal(connAt) {
			return proto.Session{}, false, false
		}
		_, closed := turnEndForSession(row, items)
		interrupted := closed && taskapp.TurnEndInterrupted(items)
		if !closed || taskTurnAwaitingAnswer(items) || interrupted && !(livePeer && taskapp.NonRunnableStoppedChild(row)) {
			return proto.Session{}, false, false
		}
		if interrupted || taskapp.ProvenStoppedRow(row) || row.Status == proto.StatusUnknown {
			s.noteProofRowAt(row, curConn, gen, interrupted)
		}
		if p, present := prev[row.SessionID]; !present && scheduleOnReadFail || present && p.Status == proto.StatusWorking {
			return proto.Session{}, false, false
		}
	}
	rep, ok = taskapp.SelectRepresentativeSession(rows, func(c proto.Session) bool { return !taskapp.ProvenStoppedRow(c) })
	return rep, false, ok
}

func (s *Service) newReceiptRecheck(ctx context.Context, machine, sid string, at time.Time) schedule.DelayedWait {
	r := schedule.ReceiptRecheckFor(machine, sid)
	if t, ok := s.taskOf(ctx, machine, sid); ok {
		for _, a := range t.Agents {
			if a.MachineID == machine && a.SessionID == sid && a.ReleasedAt == nil && a.DismissedAt == nil {
				r.TodoID, r.LinkedAt = t.ID, a.LinkedAt
				if t.ReopenedAt != nil {
					reopened := *t.ReopenedAt
					r.ReopenedAt = &reopened
				}
				break
			}
		}
	}
	return schedule.DelayedWait{ID: scheduledrun.ReceiptWaitID(machine, sid, at), Kind: schedule.DelayedReceiptRecheck, At: at, Receipt: r}
}

// armReceiptRecheck retains the existing earliest-deadline map semantics. Superseded persisted timers lose their
// claim, so replacing the map value cannot make a later look run ahead of the earliest one.
func (s *Service) armReceiptRecheck(w schedule.DelayedWait, persisted bool) {
	if w.Receipt == nil {
		return
	}
	ref := SessionRef{MachineID: w.Receipt.MachineID, SessionID: w.Receipt.SessionID}
	s.tasks.mu.Lock()
	if s.tasks.limitLooks == nil {
		s.tasks.limitLooks = map[SessionRef]time.Time{}
	}
	if pending, ok := s.tasks.limitLooks[ref]; ok && !pending.After(w.At) && !w.Replace {
		s.tasks.mu.Unlock()
		return
	}
	s.tasks.limitLooks[ref] = w.At
	s.tasks.mu.Unlock()
	s.afterReceiptRecheck(time.Until(w.At), func(ctx context.Context) {
		s.tasks.mu.Lock()
		if s.tasks.limitLooks[ref].Equal(w.At) {
			delete(s.tasks.limitLooks, ref)
		}
		s.tasks.mu.Unlock()
		s.runReceiptRecheck(ctx, w, persisted)
	})
}

func (s *Service) afterReceiptRecheck(d time.Duration, fn func(context.Context)) {
	s.tasks.mu.Lock()
	if s.tasks.recheckStopped {
		s.tasks.mu.Unlock()
		return
	}
	if s.tasks.recheckTimers == nil {
		s.tasks.recheckTimers = map[*time.Timer]struct{}{}
	}
	if s.tasks.recheckCtx == nil {
		s.tasks.recheckCtx, s.tasks.recheckCancel = context.WithCancel(context.Background())
	}
	recheckCtx := s.tasks.recheckCtx
	s.tasks.recheckWG.Add(1)
	var tm *time.Timer
	tm = time.AfterFunc(max(d, 0), func() {
		defer s.tasks.recheckWG.Done()
		s.tasks.mu.Lock()
		delete(s.tasks.recheckTimers, tm)
		stopped := s.tasks.recheckStopped
		s.tasks.mu.Unlock()
		if stopped {
			return
		}
		ctx, cancel := context.WithCancel(s.runCtx())
		defer cancel()
		stop := context.AfterFunc(recheckCtx, cancel)
		defer stop()
		fn(ctx)
	})
	s.tasks.recheckTimers[tm] = struct{}{}
	s.tasks.mu.Unlock()
}

func (s *Service) stopReceiptRechecks() {
	s.tasks.mu.Lock()
	s.tasks.recheckStopped = true
	cancel := s.tasks.recheckCancel
	for tm := range s.tasks.recheckTimers {
		if tm.Stop() {
			delete(s.tasks.recheckTimers, tm)
			s.tasks.recheckWG.Done()
		}
	}
	s.tasks.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.tasks.recheckWG.Wait()
	s.stopTaskSettleTimers()
}

func (s *Service) runReceiptRecheck(ctx context.Context, w schedule.DelayedWait, persisted bool) {
	if ctx.Err() != nil || w.Receipt == nil {
		return
	}
	if !persisted {
		if w.Receipt.ReconnectConfirm {
			if s.runReconnectEndRecheck(ctx, w) && w.Receipt.RetryCount < reconnectConfirmMaxRetries {
				delay := taskapp.ReconnectBackoff(w.Receipt.RetryCount, receiptRetryAfter, turnRetryMost)
				w.Receipt.RetryCount++
				w.At, w.Replace = time.Now().Add(delay), true
				s.armReceiptRecheck(w, false)
			}
			return
		}
		s.taskTurnEnded(ctx, w.Receipt.MachineID, w.Receipt.SessionID)
		return
	}
	token := randomHex(16)
	claimed, ok, err := s.schedule().ClaimDelayedWait(ctx, w.ID, token, time.Now())
	if err != nil {
		s.rearmReceiptRecheckAfterClaimError(ctx, w, err)
		return
	}
	if !ok {
		return
	}
	current, err := s.receiptRecheckCurrent(ctx, claimed)
	if err != nil {
		s.retryClaimedReceiptRecheck(ctx, claimed, token)
		return
	}
	if !current {
		s.completeReceiptRecheck(claimed, token)
		return
	}
	if claimed.Receipt.ReconnectConfirm {
		retry := s.runReconnectEndRecheck(ctx, claimed)
		if ctx.Err() != nil {
			return
		}
		if retry && claimed.Receipt.RetryCount < reconnectConfirmMaxRetries {
			delay := taskapp.ReconnectBackoff(claimed.Receipt.RetryCount, receiptRetryAfter, turnRetryMost)
			s.retryClaimedReceiptRecheckAfter(ctx, claimed, token, delay)
			return
		}
		s.completeReceiptRecheck(claimed, token)
		return
	}
	outcome, unreachable := s.taskTurnEndedOutcome(ctx, claimed.Receipt.MachineID, claimed.Receipt.SessionID)
	if ctx.Err() != nil {
		return
	}
	if outcome == settleLater && unreachable {
		s.retryClaimedReceiptRecheck(ctx, claimed, token)
		return
	}
	s.completeReceiptRecheck(claimed, token)
}

func (s *Service) receiptRecheckCurrent(ctx context.Context, w schedule.DelayedWait) (bool, error) {
	r := w.Receipt
	if r == nil || r.TodoID == "" {
		return true, nil
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return false, err
	}
	t, ok := s.taskOf(ctx, r.MachineID, r.SessionID)
	if !ok || t.ID != r.TodoID || !sameOptionalTime(t.ReopenedAt, r.ReopenedAt) {
		return false, nil
	}
	for _, a := range t.Agents {
		if a.MachineID == r.MachineID && a.SessionID == r.SessionID && a.ReleasedAt == nil && a.DismissedAt == nil {
			return a.LinkedAt.Truncate(time.Microsecond).Equal(r.LinkedAt.Truncate(time.Microsecond)), nil
		}
	}
	return false, nil
}

func sameOptionalTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Truncate(time.Microsecond).Equal(b.Truncate(time.Microsecond))
}

func (s *Service) rearmReceiptRecheckAfterClaimError(ctx context.Context, w schedule.DelayedWait, why error) {
	if ctx.Err() != nil {
		return
	}
	s.logf("claim receipt recheck %s: %v", w.ID, why)
	nextAt := schedule.DelayedWaitRetryAt()
	rescheduled, err := s.schedule().RescheduleDelayedWait(ctx, w, nextAt, false)
	if err != nil {
		s.logf("rearm receipt recheck %s: %v", w.ID, err)
		s.afterReceiptRecheck(s.schedule().RecoveryDelay(), func(ctx context.Context) { s.rearmReceiptRecheckAfterClaimError(ctx, w, why) })
		return
	}
	if rescheduled {
		// The failed callback may already have removed or replaced its map entry. Persist first, then force the new
		// timer past any older entry so this recheck cannot disappear until the next manager restart.
		w.At, w.Replace = nextAt, true
		s.armReceiptRecheck(w, true)
	}
}

func (s *Service) retryClaimedReceiptRecheck(ctx context.Context, w schedule.DelayedWait, token string) {
	s.retryClaimedReceiptRecheckAfter(ctx, w, token, receiptRetryAfter)
}

func (s *Service) retryClaimedReceiptRecheckAfter(ctx context.Context, w schedule.DelayedWait, token string, delay time.Duration) {
	if ctx.Err() != nil {
		return
	}
	nextAt := time.Now().Add(delay)
	released, err := s.schedule().ReleaseReceiptRecheck(ctx, w, token, nextAt)
	if err != nil {
		s.logf("retain receipt recheck %s: %v", w.ID, err)
		// This manager still owns the claim. Retry the release instead of arming a second local callback or
		// leaving the claimed row stranded until an unrelated restart.
		s.afterReceiptRecheck(s.schedule().RecoveryDelay(), func(ctx context.Context) { s.retryClaimedReceiptRecheckAfter(ctx, w, token, delay) })
		return
	}
	if released {
		w.Claim, w.At = "", nextAt
		if w.Receipt != nil {
			w.Receipt.RetryCount++
		}
		s.armReceiptRecheck(w, true)
	}
}

func (s *Service) completeReceiptRecheck(w schedule.DelayedWait, token string) {
	if err := s.schedule().CompleteDelayedWait(context.Background(), w.ID, token); err != nil {
		s.logf("finish receipt recheck %s: %v", w.ID, err)
	}
}
