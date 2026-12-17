package agentdelivery_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestWakeIdentity(t *testing.T) {
	turn := time.Date(2026, 1, 2, 9, 0, 0, 123456789, time.UTC)
	e := db.SessionWork{MachineID: "box", SessionID: "s1", TurnAt: turn, Retries: 3, Wakes: 3}
	ordinary := agentdelivery.WakeID(e, "woke")
	rounded := e
	rounded.TurnAt = turn.Truncate(time.Microsecond)
	if got := agentdelivery.WakeID(rounded, "woke"); got != ordinary {
		t.Fatalf("timestamp round trip changed id %q to %q", ordinary, got)
	}
	if !strings.HasPrefix(ordinary, "work-wake:woke:") {
		t.Fatalf("ordinary wake id = %q", ordinary)
	}
	changed := e
	changed.MachineID = "other"
	if agentdelivery.WakeID(changed, "woke") == ordinary {
		t.Fatal("machine is missing from wake identity")
	}
	changed = e
	changed.Wakes++
	if agentdelivery.WakeID(changed, "woke") == ordinary {
		t.Fatal("attempt is missing from wake identity")
	}
	if got, want := agentdelivery.WakeID(e, "continued"), "model-retry:s1:1767344400123456000:3"; got != want {
		t.Fatalf("legacy transient id = %q, want %q", got, want)
	}
}

func TestRequest(t *testing.T) {
	method, params := agentdelivery.Request("session.send", "session.send_once", "", "s1", "hello")
	if method != "session.send" || params["session_id"] != "s1" || params["text"] != "hello" {
		t.Fatalf("ordinary request = %q %+v", method, params)
	}
	if _, exists := params["client_msg_id"]; exists {
		t.Fatal("ordinary request gained a once-only id")
	}
	method, params = agentdelivery.Request("session.send", "session.send_once", "wake-1", "s1", "hello")
	if method != "session.send_once" || params["client_msg_id"] != "wake-1" {
		t.Fatalf("once-only request = %q %+v", method, params)
	}
}

func TestReanswerIdentity(t *testing.T) {
	key := agentdelivery.ReanswerKey("ix1", "canonical answer")
	if key != agentdelivery.ReanswerKey("ix1", "canonical answer") || key == agentdelivery.ReanswerKey("ix1", "changed") ||
		key == agentdelivery.ReanswerKey("ix2", "canonical answer") {
		t.Fatalf("unstable reanswer key %q", key)
	}
	if got := agentdelivery.ReanswerMessageID(key); got != "reanswer:"+key {
		t.Fatalf("reanswer message id = %q", got)
	}
}

type onceBoundary struct {
	mu        sync.Mutex
	sending   map[string]bool
	delivered map[string]bool
	attempts  []string
	effects   []string
	before    func()
	failNext  error
	loseAck   bool
}

func newOnceBoundary() *onceBoundary {
	return &onceBoundary{sending: map[string]bool{}, delivered: map[string]bool{}}
}

func (b *onceBoundary) send(_ context.Context, id string) error {
	b.mu.Lock()
	b.attempts = append(b.attempts, id)
	if b.delivered[id] {
		b.mu.Unlock()
		return nil
	}
	if b.sending[id] {
		b.mu.Unlock()
		return errors.New("delivery in doubt")
	}
	b.sending[id] = true
	hook, fail, loseAck := b.before, b.failNext, b.loseAck
	b.failNext, b.loseAck = nil, false
	b.mu.Unlock()
	if hook != nil {
		hook()
	}
	b.mu.Lock()
	delete(b.sending, id)
	if fail != nil {
		b.mu.Unlock()
		return fail
	}
	b.effects = append(b.effects, id)
	b.delivered[id] = true
	b.mu.Unlock()
	if loseAck {
		return errors.New("acknowledgement lost")
	}
	return nil
}

func (b *onceBoundary) snapshot() (attempts, effects []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.attempts...), append([]string(nil), b.effects...)
}

type memoryWake struct {
	mu      sync.Mutex
	row     db.SessionWork
	deleted bool
	saves   int
}

func (m *memoryWake) current() (db.SessionWork, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.row, !m.deleted
}

func (m *memoryWake) update(apply func(db.SessionWork, bool) (db.SessionWork, bool)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	next, ok := apply(m.row, !m.deleted)
	if !ok {
		return
	}
	m.saves++
	m.row = next
	m.deleted = false
}

func (m *memoryWake) pending() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.row.WakeAt != nil && !m.row.Work.WakeAt.IsZero()
}

func wakeFixture(kind string) db.SessionWork {
	turn := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	due := turn.Add(5 * time.Minute)
	e := db.SessionWork{MachineID: "box", SessionID: "s1", TurnAt: turn, WakeAt: &due,
		Work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, WakeAt: due}}
	switch kind {
	case "woke":
		e.Wakes = 1
	case "limit_continued":
		e.Retries = 1
		e.Work.ResetsAt = turn.Add(time.Minute)
	case "continued":
		e.Retries = 1
		e.Work.On = proto.WaitTransient
		e.Work.Attempts, e.Work.Max = 1, 4
	default:
		panic("unknown wake kind")
	}
	return e
}

var wakeKinds = []string{"woke", "limit_continued", "continued"}

func requireOneEffect(t *testing.T, b *onceBoundary, wantID string) {
	t.Helper()
	_, effects := b.snapshot()
	if len(effects) != 1 || effects[0] != wantID {
		t.Fatalf("effects = %v, want only %q", effects, wantID)
	}
}

func TestDeliverWakeRetainsRowUntilAck(t *testing.T) {
	for _, kind := range wakeKinds {
		t.Run(kind, func(t *testing.T) {
			e := wakeFixture(kind)
			m := &memoryWake{row: e}
			b := newOnceBoundary()
			retained := false
			b.before = func() { retained = m.pending() }
			attempt, delivered, err := agentdelivery.DeliverWake(context.Background(), e, kind, time.Now(), kind == "continued", "coding",
				m.current, m.update, b.send)
			if err != nil || !delivered || attempt != 1 || !retained {
				t.Fatalf("delivery = attempt %d, delivered %v, retained %v, err %v", attempt, delivered, retained, err)
			}
			requireOneEffect(t, b, agentdelivery.WakeID(e, kind))
			if m.pending() {
				t.Fatal("acknowledged wake remains pending")
			}
			if kind == "continued" && (m.row.RateLimitRetries != 1 || m.row.RateLimitLauncher != "coding" || m.row.Work.Attempts != 0 || m.row.Work.Max != 0) {
				t.Fatalf("transient settlement = %+v", m.row)
			}
		})
	}
}

func TestDeliverWakeLostAckReplay(t *testing.T) {
	for _, kind := range wakeKinds {
		t.Run(kind, func(t *testing.T) {
			e := wakeFixture(kind)
			m := &memoryWake{row: e}
			b := newOnceBoundary()
			b.loseAck = true
			if _, delivered, err := agentdelivery.DeliverWake(context.Background(), e, kind, time.Now(), false, "", m.current, m.update, b.send); err == nil || delivered {
				t.Fatalf("lost acknowledgement = delivered %v, err %v", delivered, err)
			}
			if !m.pending() {
				t.Fatal("lost acknowledgement discarded the due row")
			}
			id := agentdelivery.WakeID(e, kind)
			requireOneEffect(t, b, id)
			retry := m.row
			if kind == "woke" {
				retry.Wakes++
			} else {
				retry.Retries++
			}
			if _, delivered, err := agentdelivery.DeliverWake(context.Background(), retry, kind, time.Now(), false, "", m.current, m.update, b.send); err != nil || !delivered {
				t.Fatalf("replay = delivered %v, err %v", delivered, err)
			}
			requireOneEffect(t, b, id)
			attempts, _ := b.snapshot()
			if len(attempts) != 2 || attempts[0] != id || attempts[1] != id {
				t.Fatalf("replay changed identity: %v", attempts)
			}
		})
	}
}

func TestDeliverWakeFailedSendLeavesInactiveTurnUntouched(t *testing.T) {
	clearWake := func(row *db.SessionWork) { row.WakeAt, row.Work.WakeAt = nil, time.Time{} }
	for _, tc := range []struct {
		name   string
		change func(*memoryWake, db.SessionWork)
	}{
		{"retirement", func(m *memoryWake, e db.SessionWork) {
			m.row.Work.RetiredAt, m.row.Work.RetiredTurnAt = time.Now().UTC(), e.TurnAt
			clearWake(&m.row)
		}},
		{"deferral", func(m *memoryWake, _ db.SessionWork) {
			m.row.Work.Deferred = true
			clearWake(&m.row)
		}},
		{"deletion", func(m *memoryWake, _ db.SessionWork) { m.deleted = true }},
		{"newer_turn", func(m *memoryWake, e db.SessionWork) {
			m.row.TurnAt = e.TurnAt.Add(time.Minute)
			m.row.Work.TurnAt = m.row.TurnAt
			clearWake(&m.row)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := wakeFixture("woke")
			m := &memoryWake{row: e}
			b := newOnceBoundary()
			b.failNext = errors.New("definite delivery failure")
			b.before = func() { tc.change(m, e) }
			if _, delivered, err := agentdelivery.DeliverWake(context.Background(), e, "woke", time.Now(), false, "", m.current, m.update, b.send); err == nil || delivered {
				t.Fatalf("failed delivery = delivered %v, err %v", delivered, err)
			}
			if m.saves != 0 {
				t.Fatalf("stale failure saved %d rows", m.saves)
			}
			attempts, effects := b.snapshot()
			if len(attempts) != 1 || len(effects) != 0 {
				t.Fatalf("failed delivery attempts = %v, effects = %v", attempts, effects)
			}
			m.mu.Lock()
			row, deleted := m.row, m.deleted
			m.mu.Unlock()
			if tc.name == "deletion" {
				if !deleted {
					t.Fatal("failed delivery resurrected the deleted row")
				}
			} else {
				if row.WakeAt != nil || !row.Work.WakeAt.IsZero() {
					t.Fatalf("stale failure rearmed wake: %+v", row)
				}
				switch tc.name {
				case "retirement":
					if row.Work.RetiredAt.IsZero() {
						t.Fatal("retirement was overwritten")
					}
				case "deferral":
					if !row.Work.Deferred {
						t.Fatal("deferral was overwritten")
					}
				case "newer_turn":
					if !row.TurnAt.After(e.TurnAt) {
						t.Fatal("newer turn was overwritten")
					}
				}
			}
			if _, delivered, err := agentdelivery.DeliverWake(context.Background(), e, "woke", time.Now(), false, "", m.current, m.update, b.send); delivered || err != nil {
				t.Fatalf("inactive replay = delivered %v, err %v", delivered, err)
			}
			attempts, _ = b.snapshot()
			if len(attempts) != 1 || m.saves != 0 {
				t.Fatalf("inactive replay sent or saved: attempts %v, saves %d", attempts, m.saves)
			}
		})
	}
}

func TestDeliverWakeSucceededSendLeavesDeferredTurnUntouched(t *testing.T) {
	e := wakeFixture("woke")
	m := &memoryWake{row: e}
	b := newOnceBoundary()
	b.before = func() {
		m.row.Work.Deferred = true
		m.row.WakeAt, m.row.Work.WakeAt = nil, time.Time{}
	}
	attempt, delivered, err := agentdelivery.DeliverWake(context.Background(), e, "woke", time.Now(), false, "", m.current, m.update, b.send)
	if err != nil || !delivered || attempt != 1 {
		t.Fatalf("delivery = attempt %d, delivered %v, err %v", attempt, delivered, err)
	}
	if m.saves != 0 || !m.row.Work.Deferred || m.row.WakeAt != nil || !m.row.Work.WakeAt.IsZero() {
		t.Fatalf("successful delivery overwrote deferral: saves %d, row %+v", m.saves, m.row)
	}
	requireOneEffect(t, b, agentdelivery.WakeID(e, "woke"))
	if _, delivered, err := agentdelivery.DeliverWake(context.Background(), e, "woke", time.Now(), false, "", m.current, m.update, b.send); delivered || err != nil {
		t.Fatalf("deferred replay = delivered %v, err %v", delivered, err)
	}
	attempts, _ := b.snapshot()
	if len(attempts) != 1 || m.saves != 0 {
		t.Fatalf("deferred replay sent or saved: attempts %v, saves %d", attempts, m.saves)
	}
}

func TestDeliverWakeConcurrentManagers(t *testing.T) {
	for _, kind := range wakeKinds {
		t.Run(kind, func(t *testing.T) {
			e := wakeFixture(kind)
			m := &memoryWake{row: e}
			b := newOnceBoundary()
			entered, release := make(chan struct{}), make(chan struct{})
			b.before = func() {
				close(entered)
				<-release
			}
			firstDone := make(chan struct{})
			go func() {
				_, _, _ = agentdelivery.DeliverWake(context.Background(), e, kind, time.Now(), false, "", m.current, m.update, b.send)
				close(firstDone)
			}()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("first manager did not reach delivery")
			}
			secondDone := make(chan struct{})
			go func() {
				_, _, _ = agentdelivery.DeliverWake(context.Background(), e, kind, time.Now(), false, "", m.current, m.update, b.send)
				close(secondDone)
			}()
			select {
			case <-secondDone:
			case <-time.After(5 * time.Second):
				t.Fatal("second manager did not observe the in-flight delivery")
			}
			close(release)
			select {
			case <-firstDone:
			case <-time.After(5 * time.Second):
				t.Fatal("first manager did not finish")
			}
			requireOneEffect(t, b, agentdelivery.WakeID(e, kind))
			if m.pending() {
				retry := m.row
				if kind == "woke" {
					retry.Wakes++
				} else {
					retry.Retries++
				}
				_, _, _ = agentdelivery.DeliverWake(context.Background(), retry, kind, time.Now(), false, "", m.current, m.update, b.send)
				requireOneEffect(t, b, agentdelivery.WakeID(e, kind))
			}
		})
	}
}

func TestDeliverWakeCancellationDuringSend(t *testing.T) {
	for _, kind := range wakeKinds {
		t.Run(kind, func(t *testing.T) {
			e := wakeFixture(kind)
			m := &memoryWake{row: e}
			b := newOnceBoundary()
			entered, release := make(chan struct{}), make(chan struct{})
			b.before = func() {
				close(entered)
				<-release
			}
			done := make(chan struct{})
			go func() {
				_, _, _ = agentdelivery.DeliverWake(context.Background(), e, kind, time.Now(), false, "", m.current, m.update, b.send)
				close(done)
			}()
			<-entered
			m.mu.Lock()
			m.row.Work.RetiredAt = time.Now().UTC()
			m.row.Work.RetiredTurnAt = e.TurnAt
			m.mu.Unlock()
			close(release)
			<-done
			if m.row.Work.RetiredAt.IsZero() {
				t.Fatal("cancelled wake lost its retirement")
			}
			if delivered, err := func() (bool, error) {
				_, delivered, err := agentdelivery.DeliverWake(context.Background(), e, kind, time.Now(), false, "", m.current, m.update, b.send)
				return delivered, err
			}(); delivered || err != nil {
				t.Fatalf("cancelled replay = delivered %v, err %v", delivered, err)
			}
			requireOneEffect(t, b, agentdelivery.WakeID(e, kind))
		})
	}
}

func TestDeliverWakeLoserCannotRearmAfterWinnerAck(t *testing.T) {
	e := wakeFixture("continued")
	m := &memoryWake{row: e}
	loserSent, winnerAcked := make(chan struct{}), make(chan struct{})
	loserUpdate := func(apply func(db.SessionWork, bool) (db.SessionWork, bool)) {
		// Pause after the failed send, right before entering the atomic update,
		// while the winner acknowledges and clears WakeAt.
		close(loserSent)
		<-winnerAcked
		m.update(apply)
	}
	loserDone := make(chan struct{})
	go func() {
		defer close(loserDone)
		_, _, _ = agentdelivery.DeliverWake(context.Background(), e, "continued", time.Now().Add(time.Hour), false, "",
			m.current, loserUpdate, func(context.Context, string) error { return errors.New("lost ack") })
	}()
	<-loserSent
	if _, delivered, err := agentdelivery.DeliverWake(context.Background(), e, "continued", time.Now(), false, "",
		m.current, m.update, func(context.Context, string) error { return nil }); err != nil || !delivered {
		t.Fatalf("winner delivery: delivered=%v err=%v", delivered, err)
	}
	close(winnerAcked)
	<-loserDone
	if m.pending() {
		t.Fatalf("acknowledged wake re-armed by the losing attempt: WakeAt=%v", m.row.WakeAt)
	}
}

type fakeCASStore struct {
	fn func(context.Context, db.SessionWork) (bool, error)
}

func (f fakeCASStore) PutSessionWorkIfWakeDue(ctx context.Context, e db.SessionWork) (bool, error) {
	return f.fn(ctx, e)
}

func TestPersistWakeIfDueRetriesLogsAndHonorsLock(t *testing.T) {
	e := wakeFixture("continued")

	t.Run("transient_retry_then_applied", func(t *testing.T) {
		var calls, locked, unlocked int
		var logs []string
		st := fakeCASStore{fn: func(context.Context, db.SessionWork) (bool, error) {
			calls++
			if calls == 1 {
				return false, context.DeadlineExceeded
			}
			return true, nil
		}}
		agentdelivery.PersistWakeIfDue(context.Background(), st, e,
			func(context.Context) (func(), error) { locked++; return func() { unlocked++ }, nil },
			func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
			func(db.SessionWork) { t.Fatal("fallback called on CAS store") },
		)
		if calls != 2 || locked != 1 || unlocked != 1 || len(logs) != 0 {
			t.Fatalf("calls=%d locked=%d unlocked=%d logs=%v", calls, locked, unlocked, logs)
		}
	})

	t.Run("write_error_logged", func(t *testing.T) {
		var logs []string
		st := fakeCASStore{fn: func(context.Context, db.SessionWork) (bool, error) {
			return false, errors.New("disk full")
		}}
		agentdelivery.PersistWakeIfDue(context.Background(), st, e, nil,
			func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
			func(db.SessionWork) { t.Fatal("fallback called on CAS store") },
		)
		if len(logs) != 1 || !strings.Contains(logs[0], "disk full") {
			t.Fatalf("expected error log, got %v", logs)
		}
	})

	t.Run("not_applied_logged_once", func(t *testing.T) {
		var logs []string
		st := fakeCASStore{fn: func(context.Context, db.SessionWork) (bool, error) {
			return false, nil
		}}
		agentdelivery.PersistWakeIfDue(context.Background(), st, e, nil,
			func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
			func(db.SessionWork) { t.Fatal("fallback called on CAS store") },
		)
		if len(logs) != 1 || !strings.Contains(logs[0], "not applied") {
			t.Fatalf("expected divergence log, got %v", logs)
		}
	})

	t.Run("lock_error_logged_and_skips_write", func(t *testing.T) {
		var calls int
		var logs []string
		st := fakeCASStore{fn: func(context.Context, db.SessionWork) (bool, error) {
			calls++
			return true, nil
		}}
		agentdelivery.PersistWakeIfDue(context.Background(), st, e,
			func(context.Context) (func(), error) { return nil, context.Canceled },
			func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
			func(db.SessionWork) { t.Fatal("fallback called on CAS store") },
		)
		if calls != 0 || len(logs) != 1 || !strings.Contains(logs[0], "context canceled") {
			t.Fatalf("calls=%d logs=%v", calls, logs)
		}
	})
}

func TestReanswerReentrantReservation(t *testing.T) {
	var reservations agentdelivery.Reservations
	b := newOnceBoundary()
	key := agentdelivery.ReanswerKey("ix1", "canonical")
	var entered atomic.Bool
	var innerAttempted bool
	var innerErr error
	b.before = func() {
		if entered.CompareAndSwap(false, true) {
			innerAttempted, innerErr = reservations.Do(key, func() error { return b.send(context.Background(), agentdelivery.ReanswerMessageID(key)) })
		}
	}
	attempted, err := reservations.Do(key, func() error { return b.send(context.Background(), agentdelivery.ReanswerMessageID(key)) })
	if err != nil || !attempted || innerErr != nil || innerAttempted {
		t.Fatalf("outer = (%v, %v), inner = (%v, %v)", attempted, err, innerAttempted, innerErr)
	}
	requireOneEffect(t, b, agentdelivery.ReanswerMessageID(key))
}

func TestReanswerConcurrentRequests(t *testing.T) {
	var reservations agentdelivery.Reservations
	b := newOnceBoundary()
	key := agentdelivery.ReanswerKey("ix1", "canonical")
	entered, release := make(chan struct{}), make(chan struct{})
	b.before = func() {
		close(entered)
		<-release
	}
	firstDone := make(chan struct{})
	go func() {
		_, _ = reservations.Do(key, func() error { return b.send(context.Background(), agentdelivery.ReanswerMessageID(key)) })
		close(firstDone)
	}()
	<-entered
	const others = 7
	var wg sync.WaitGroup
	for range others {
		wg.Add(1)
		go func() {
			defer wg.Done()
			attempted, err := reservations.Do(key, func() error { return b.send(context.Background(), agentdelivery.ReanswerMessageID(key)) })
			if attempted || err != nil {
				t.Errorf("overlapping reanswer = attempted %v, err %v", attempted, err)
			}
		}()
	}
	secondaryDone := make(chan struct{})
	go func() { wg.Wait(); close(secondaryDone) }()
	select {
	case <-secondaryDone:
	case <-time.After(5 * time.Second):
		t.Fatal("overlapping reanswers did not share their reservation")
	}
	close(release)
	<-firstDone
	requireOneEffect(t, b, agentdelivery.ReanswerMessageID(key))
}

func TestReanswerFailureAndReplay(t *testing.T) {
	for _, lostAck := range []bool{false, true} {
		name := "definite_failure"
		if lostAck {
			name = "lost_ack"
		}
		t.Run(name, func(t *testing.T) {
			var reservations agentdelivery.Reservations
			b := newOnceBoundary()
			key := agentdelivery.ReanswerKey("ix1", "canonical")
			deliver := func() error { return b.send(context.Background(), agentdelivery.ReanswerMessageID(key)) }
			if lostAck {
				b.loseAck = true
			} else {
				b.failNext = errors.New("refused before delivery")
			}
			if attempted, err := reservations.Do(key, deliver); !attempted || err == nil {
				t.Fatalf("failure = attempted %v, err %v", attempted, err)
			}
			if attempted, err := reservations.Do(key, deliver); !attempted || err != nil {
				t.Fatalf("retry = attempted %v, err %v", attempted, err)
			}
			id := agentdelivery.ReanswerMessageID(key)
			requireOneEffect(t, b, id)
			var restarted agentdelivery.Reservations
			if attempted, err := restarted.Do(key, deliver); !attempted || err != nil {
				t.Fatalf("restart replay = attempted %v, err %v", attempted, err)
			}
			requireOneEffect(t, b, id)
		})
	}
}

// A recorded answer's receipt tells the hub "yes" once its Agent has it, "none" and handed when the supervisor has it,
// "none" alone when the Agent's computer refused it; nothing while it is pending (#25289).
func TestAnswerDeliveredSaysHowARecordedAnswerWent(t *testing.T) {
	for _, c := range []struct {
		delivery, want string
		handed         bool
	}{{"sent", "yes", false}, {"none", "none", true}, {"blocked", "none", false}, {"pending", "", false}, {"", "", false}, {"later", "", false}} {
		if got, handed, ok := agentdelivery.AnswerDelivered(c.delivery); got != c.want || handed != c.handed || ok != (c.want != "") {
			t.Errorf("%q: %q handed %v %v, want %q handed %v", c.delivery, got, handed, ok, c.want, c.handed)
		}
	}
}
