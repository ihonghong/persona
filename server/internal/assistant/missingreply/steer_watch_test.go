package missingreply

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestSteerSettledAndExpired(t *testing.T) {
	for _, st := range []string{"idle", "done", "interrupted", "offline"} {
		if !steerSettled(st) {
			t.Errorf("steerSettled(%q)=false want true", st)
		}
	}
	for _, st := range []string{"working", "starting", "unknown", ""} {
		if steerSettled(st) {
			t.Errorf("steerSettled(%q)=true want false", st)
		}
	}
	if steerExpired(steerMaxVerify - time.Nanosecond) {
		t.Fatal("just under cap must not expire")
	}
	if !steerExpired(steerMaxVerify) {
		t.Fatal("at cap must expire")
	}
}

func TestSteerWatchSinglePerConversation(t *testing.T) {
	const m, s = "m", "s"
	releaseSteerWatch(m, s)
	defer releaseSteerWatch(m, s)
	if !acquireSteerWatch(m, s) {
		t.Fatal("first acquire wins")
	}
	if acquireSteerWatch(m, s) {
		t.Fatal("duplicate steer_timeout must not arm a second watcher")
	}
	releaseSteerWatch(m, s)
	if !acquireSteerWatch(m, s) {
		t.Fatal("after release a watcher may arm again")
	}
}

func TestSteerWatchConcurrentExactlyOne(t *testing.T) {
	const m, s = "m2", "s2"
	releaseSteerWatch(m, s)
	defer releaseSteerWatch(m, s)
	const n = 32
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	start := make(chan struct{})
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if acquireSteerWatch(m, s) {
				mu.Lock()
				won++
				mu.Unlock()
			}
		}()
	}
	close(start)
	wg.Wait()
	if won != 1 {
		t.Fatalf("concurrent acquires won=%d want 1", won)
	}
}

func fastSteerTimings(t *testing.T) {
	t.Helper()
	oldInterval, oldMax := steerVerifyInterval, steerMaxVerify
	steerVerifyInterval = time.Millisecond
	steerMaxVerify = time.Millisecond
	t.Cleanup(func() { steerVerifyInterval, steerMaxVerify = oldInterval, oldMax })
}

func runWatch(t *testing.T, c *Component, m, s string, issuedAt time.Time) {
	t.Helper()
	releaseSteerWatch(m, s)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { c.WatchSteerTimeout(ctx, m, s, issuedAt); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("watcher did not close")
	}
}

// R2-Q4: at the cap a still-working turn with an EMPTY queue must still get a
// retry notice; the previous code called Recover and silently returned.
func TestWatchSteerTimeoutWorkingEmptyQueueAtCapNotice(t *testing.T) {
	c, h := newFake(t)
	const m, s = "server", "conv-empty"
	h.queued = 0
	h.SetSessions(m, proto.Session{SessionID: s, MachineID: m, Assistant: true, Status: proto.StatusWorking})
	fastSteerTimings(t)
	t.Cleanup(func() { releaseSteerWatch(m, s) })
	runWatch(t, c, m, s, time.Now())
	if len(h.feed) != 1 || !strings.HasPrefix(h.feed[0], "assistant-steer-timeout-") {
		t.Fatalf("feed=%v want one notice for working empty-queue expiry", h.feed)
	}
}

// At the hard bound with a queued relay, the watcher leaves one notice.
func TestWatchSteerTimeoutHardCapQueuedNotice(t *testing.T) {
	c, h := newFake(t)
	const m, s = "server", "conv1"
	h.queued = 1
	h.SetSessions(m, proto.Session{SessionID: s, MachineID: m, Assistant: true, Status: proto.StatusWorking})
	fastSteerTimings(t)
	t.Cleanup(func() { releaseSteerWatch(m, s) })
	runWatch(t, c, m, s, time.Now())
	if len(h.feed) != 1 {
		t.Fatalf("feed=%v want one notice", h.feed)
	}
}

func TestWatchSteerTimeoutInterruptedLeavesNotice(t *testing.T) {
	c, h := newFake(t)
	const m, s = "server", "conv3"
	h.SetSessions(m, proto.Session{SessionID: s, MachineID: m, Assistant: true, Status: proto.StatusInterrupted})
	old := steerVerifyInterval
	steerVerifyInterval = time.Millisecond
	t.Cleanup(func() { steerVerifyInterval = old; releaseSteerWatch(m, s) })
	runWatch(t, c, m, s, time.Now())
	if len(h.feed) != 1 {
		t.Fatalf("feed=%v want one retryable notice", h.feed)
	}
}

func TestWatchSteerTimeoutStoppedTurnErrorLeavesNotice(t *testing.T) {
	c, h := newFake(t)
	const m, s = "server", "conv4"
	h.SetSessions(m, proto.Session{SessionID: s, MachineID: m, Assistant: true,
		Status: proto.StatusIdle, TurnErrorKind: proto.TurnErrorStopped})
	old := steerVerifyInterval
	steerVerifyInterval = time.Millisecond
	t.Cleanup(func() { steerVerifyInterval = old; releaseSteerWatch(m, s) })
	runWatch(t, c, m, s, time.Now())
	if len(h.feed) != 1 {
		t.Fatalf("feed=%v want one retryable notice", h.feed)
	}
}

// R2-Q5: the notice id is bound to the interrupted owner input, so two
// independent timeouts on different turns produce distinct notice ids.
func TestSteerNoticeIDBoundToOwnerInput(t *testing.T) {
	c, h := newFake(t)
	ctx := context.Background()
	const m, s = "server", "conv5"
	b1 := boundOwnerInput{id: "owner-turn-1", at: time.Now().Add(-time.Hour)}
	b2 := boundOwnerInput{id: "owner-turn-2", at: time.Now().Add(-time.Minute)}
	issued := time.Now()
	c.writeSteerNotice(ctx, m, s, b1, issued)
	c.writeSteerNotice(ctx, m, s, b2, issued)
	if len(h.feed) != 2 || h.feed[0] == h.feed[1] {
		t.Fatalf("feed=%v want two distinct per-turn ids", h.feed)
	}
	// An empty bound falls back to the interrupt issue time instead of year 1.
	c.writeSteerNotice(ctx, m, s, boundOwnerInput{}, issued)
	if len(h.feed) != 3 {
		t.Fatalf("feed=%d want a third time-bound notice", len(h.feed))
	}
	wantID := "assistant-steer-timeout-" + fmt.Sprintf("%x", sha256.Sum256(
		[]byte(m+"\x00"+s+"\x00"+"turn-"+issued.UTC().Format(time.RFC3339Nano))))
	if h.feed[2] != wantID {
		t.Fatalf("empty-bound notice id=%s want issuedAt-bound %s", h.feed[2], wantID)
	}
	if strings.Contains(h.feed[2], "0001-01-01") {
		t.Fatalf("empty-bound notice fell back to zero time: %s", h.feed[2])
	}
}

// An owner input arriving after the interrupt issue time is a new turn and must
// supersede the watcher (covers the Esc-to-watcher arming window).
func TestOwnerInputSupersedesInFlightInterrupt(t *testing.T) {
	ctx := context.Background()
	const m, s = "server", "conv2"
	issued := time.Now()

	// Fresh component: ledger's latest input is newer than the issue time.
	cNew, _ := newFake(t)
	cNew.RememberInput(ctx, m, s, "new-owner-msg", issued.Add(time.Second))
	if !cNew.ownerInputSuperseded(ctx, m, s, boundOwnerInput{}, issued) {
		t.Fatal("an owner input after issue time must supersede")
	}

	// Fresh component whose latest input is exactly the bound turn's own input:
	// it must not supersede even though the bound id is known.
	cOld, _ := newFake(t)
	old := issued.Add(-time.Second)
	cOld.RememberInput(ctx, m, s, "old-owner-msg", old)
	bound := cOld.boundSteerInput(ctx, m, s, issued)
	if bound.id != "old-owner-msg" {
		t.Fatalf("bound=%+v want old-owner-msg", bound)
	}
	if cOld.ownerInputSuperseded(ctx, m, s, bound, issued) {
		t.Fatal("the bound turn's own input must not supersede")
	}
}
