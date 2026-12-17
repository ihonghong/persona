package meetingbot

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/meetingwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// A start that cannot read the joins kept before a restart says it cannot tell (Binding and Holds unknown) for as long
// as it cannot, and never that a wait it could not read is gone: the meetings layer would let a booking go for it. It
// reads them again by itself, at once when a join waits for it (WaitRestored), and the wait is back.
func TestAStartThatCannotReadTheKeptJoinsCannotTellUntilItDoes(t *testing.T) {
	now := time.Now().UTC()
	feishu := newJoinFeishu(t)
	feishu.joinErrCode = 121014 // not started: a wait stays a wait
	host := newJoinHost(t, feishu.fakeFeishuServer, newFakeCapturePort(true), t.Context())
	host.keep(t, []keptJoin{{Recording: "r-mine", MeetingNo: "111222333", Owner: "ou_owner", Since: now, GiveUpAt: now.Add(time.Hour)}})
	host.mu.Lock()
	host.readFails = 1 << 20 // until the test lets it read
	host.mu.Unlock()
	svc := joinService(t, host)
	p := svc.MeetingProvider()

	if b := p.Binding(); b.State != meetingwire.BindingUnknown {
		t.Fatalf("Binding while the kept joins cannot be read = %+v", b)
	}
	if h := p.Holds(t.Context(), "r-mine"); h != meetingwire.HoldUnknown {
		t.Fatalf("Holds of the wait that could not be read = %s, want unknown", h)
	}
	short, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	if svc.WaitRestored(short) {
		t.Fatal("WaitRestored said restored while the kept joins cannot be read")
	}
	cancel()

	host.mu.Lock()
	host.readFails = 0
	host.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if !svc.WaitRestored(ctx) {
		t.Fatal("the kept joins were never read again")
	}
	if b := p.Binding(); b.State != meetingwire.BindingReady {
		t.Fatalf("Binding once read = %+v", b)
	}
	if h := p.Holds(t.Context(), "r-mine"); h != meetingwire.HoldWaiting {
		t.Fatalf("Holds of the wait once read = %s, want waiting", h)
	}
	if got := host.kept(t); len(got) != 1 || got[0].Recording != "r-mine" {
		t.Fatalf("kept after the read = %+v", got)
	}
}

// A start that cannot list the recordings going on (to resume the meetings the bot was in) cannot tell either until
// it lists them.
func TestAStartThatCannotListTheRecordingsGoingOnCannotTellUntilItDoes(t *testing.T) {
	feishu := newJoinFeishu(t)
	capPort := &activesFail{fakeCapturePort: newFakeCapturePort(true)}
	capPort.fail.Store(true)
	host := &captureOf{joinHost: newJoinHost(t, feishu.fakeFeishuServer, capPort.fakeCapturePort, t.Context()), capture: capPort}
	svc := NewService(host)
	svc.Start(host.runCtx)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = svc.Wait(ctx)
	})
	p := svc.MeetingProvider()
	if b := p.Binding(); b.State != meetingwire.BindingUnknown {
		t.Fatalf("Binding while the recordings going on cannot be listed = %+v", b)
	}
	capPort.fail.Store(false)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if !svc.WaitRestored(ctx) || p.Binding().State != meetingwire.BindingReady {
		t.Fatalf("not restored once the recordings could be listed: %+v", p.Binding())
	}
}

// activesFail is a capture whose recordings going on cannot be listed while fail is set.
type activesFail struct {
	*fakeCapturePort
	fail atomic.Bool
}

func (c *activesFail) ActiveCaptures(ctx context.Context, kind recordingwire.CaptureKind) ([]recordingwire.ActiveCapture, error) {
	if c.fail.Load() {
		return nil, errors.New("the recordings cannot be listed now")
	}
	return c.fakeCapturePort.ActiveCaptures(ctx, kind)
}

// captureOf is a join host whose capture is capture.
type captureOf struct {
	*joinHost
	capture recordingwire.Capture
}

func (h *captureOf) Capture() recordingwire.Capture { return h.capture }

// With joining on and the owner paired but the bot not connected yet, whose the kept joins are cannot be told: no
// start, and no call that reads them on its way (a join's status), takes them for read, drops or writes over them, and
// the provider stays unknown. Once the bot connects, the start restores them as they were.
func TestNothingTakesTheKeptJoinsForAnotherOwnersWhileTheBotIsNotConnected(t *testing.T) {
	now := time.Now().UTC()
	feishu := newJoinFeishu(t)
	feishu.joinErrCode = 121014 // not started: a wait stays a wait
	host := newJoinHost(t, feishu.fakeFeishuServer, newFakeCapturePort(true), t.Context())
	host.keep(t, []keptJoin{{Recording: "r-mine", MeetingNo: "111222333", Owner: "ou_owner", Since: now, GiveUpAt: now.Add(time.Hour)}})
	host.mu.Lock()
	host.down = true
	host.mu.Unlock()
	svc := joinService(t, host)
	p := svc.MeetingProvider()

	if _, ok := svc.JoinStatus(t.Context(), "r-mine"); ok {
		t.Fatal("a join's status was told while the kept joins cannot be read as anyone's")
	}
	short, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	if svc.WaitRestored(short) {
		t.Fatal("restored while the bot is not connected")
	}
	cancel()
	if svc.joinsLoaded() {
		t.Fatal("the kept joins were taken for read while the bot is not connected")
	}
	if b, h := p.Binding(), p.Holds(t.Context(), "r-mine"); b.State != meetingwire.BindingUnknown || h != meetingwire.HoldUnknown {
		t.Fatalf("Binding %+v, Holds %s while the bot is not connected; want unknown", b, h)
	}
	if got := host.kept(t); len(got) != 1 || got[0].Recording != "r-mine" {
		t.Fatalf("kept while the bot is not connected = %+v", got)
	}

	host.mu.Lock()
	host.down = false
	host.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if !svc.WaitRestored(ctx) {
		t.Fatal("never restored once the bot connected")
	}
	if h := p.Holds(t.Context(), "r-mine"); h != meetingwire.HoldWaiting {
		t.Fatalf("Holds of the wait once connected = %s, want waiting", h)
	}
	if got := host.kept(t); len(got) != 1 || got[0].Recording != "r-mine" {
		t.Fatalf("kept once connected = %+v", got)
	}
}

// A restore whose read of the kept joins is slow and then fails, and whose listing of the recordings going on fails too,
// is unknown to the meetings layer all the while (Binding and Holds), the kept joins read included while the recordings
// cannot be listed; once both can be read, a join waiting for it (WaitRestored) has it read at once, and the wait kept
// waits again, neither lost nor doubled.
func TestARestoreStaysUnknownThroughFailedReadsAndRecoversOnce(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	feishu := newJoinFeishu(t)
	feishu.joinErrCode = 121014 // not started

	capFail := &activesFail{fakeCapturePort: newFakeCapturePort(true)}
	capFail.fail.Store(true)

	slowHit, slowGo := make(chan struct{}), make(chan struct{})
	baseHost := newJoinHost(t, feishu.fakeFeishuServer, capFail.fakeCapturePort, t.Context())
	baseHost.keep(t, []keptJoin{{Recording: "r-wait-1", MeetingNo: "111222333", Owner: "ou_owner", Since: now, GiveUpAt: now.Add(time.Hour)}})

	host := &slowJoinsHost{
		joinHost: baseHost,
		capture:  capFail,
		slowHit:  slowHit,
		slowGo:   slowGo,
	}
	host.failSettings.Store(true)

	svc := NewService(host)
	svc.SetClock(func() time.Time { return now })
	svc.SetJoinRetry(time.Hour) // no background noise

	startDone := make(chan struct{})
	go func() {
		defer close(startDone)
		svc.Start(t.Context())
	}()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = svc.Wait(ctx)
	})

	// Wait until Start is blocked inside the slow Setting read.
	<-slowHit
	p := svc.MeetingProvider()
	if b := p.Binding(); b.State != meetingwire.BindingUnknown {
		t.Fatalf("Binding during slow read = %+v, want BindingUnknown", b)
	}
	if h := p.Holds(t.Context(), "r-wait-1"); h != meetingwire.HoldUnknown {
		t.Fatalf("Holds during slow read = %s, want HoldUnknown", h)
	}

	// Release slow read (which fails), so Start finishes attempt 1 and launches restoreLater.
	close(slowGo)
	<-startDone
	if b := p.Binding(); b.State != meetingwire.BindingUnknown {
		t.Fatalf("Binding after failed loadWaiting = %+v, want BindingUnknown", b)
	}
	if h := p.Holds(t.Context(), "r-wait-1"); h != meetingwire.HoldUnknown {
		t.Fatalf("Holds after failed loadWaiting = %s, want HoldUnknown", h)
	}

	// Allow loadWaiting to succeed, while ActiveCaptures STILL fails -> must remain Unknown!
	host.failSettings.Store(false)
	waitDone := make(chan bool, 1)
	go func() {
		waitDone <- svc.WaitRestored(t.Context())
	}()

	// Wait until loadWaiting has succeeded (joinsLoaded == true), while captures still fail.
	waitUntil(t, "loadWaiting succeeds on retry", func() bool { return svc.joinsLoaded() })
	if svc.restored.Load() {
		t.Fatal("restored became true while ActiveCaptures is still failing")
	}
	if b := p.Binding(); b.State != meetingwire.BindingUnknown {
		t.Fatalf("Binding while ActiveCaptures fails = %+v, want BindingUnknown", b)
	}
	if h := p.Holds(t.Context(), "r-wait-1"); h != meetingwire.HoldUnknown {
		t.Fatalf("Holds while ActiveCaptures fails = %s, want HoldUnknown", h)
	}

	// Now allow ActiveCaptures to succeed and wake WaitRestored.
	capFail.fail.Store(false)
	select {
	case svc.readAgain <- struct{}{}:
	default:
	}
	if !<-waitDone {
		t.Fatal("WaitRestored returned false after all reads recovered")
	}
	if b := p.Binding(); b.State != meetingwire.BindingReady {
		t.Fatalf("Binding once restored = %+v, want BindingReady", b)
	}
	if h := p.Holds(t.Context(), "r-wait-1"); h != meetingwire.HoldWaiting {
		t.Fatalf("Holds once restored = %s, want HoldWaiting", h)
	}
	if got := baseHost.kept(t); len(got) != 1 || got[0].Recording != "r-wait-1" {
		t.Fatalf("kept joins corrupted or duplicated: %+v", got)
	}
}

// slowJoinsHost is a host whose first read of the kept joins waits at slowHit until slowGo, and whose reads of them fail
// while failSettings is set.
type slowJoinsHost struct {
	*joinHost
	capture      recordingwire.Capture
	failSettings atomic.Bool
	once         sync.Once
	slowHit      chan struct{}
	slowGo       chan struct{}
}

func (h *slowJoinsHost) Capture() recordingwire.Capture { return h.capture }

func (h *slowJoinsHost) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == joinsKey {
		h.once.Do(func() {
			close(h.slowHit)
			<-h.slowGo
		})
		if h.failSettings.Load() {
			return false, context.DeadlineExceeded
		}
	}
	return h.joinHost.Setting(ctx, key, out)
}
