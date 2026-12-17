//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
)

func followingGateSnapshot(t *testing.T, h *inboxHub) string {
	t.Helper()
	done := make(chan struct{})
	h.Service.takeSnapshot(done)
	<-done
	if h.Service.live.snap == nil {
		t.Fatal("takeSnapshot did not store a snapshot")
	}
	return fitSnapshot(*h.Service.live.snap)
}

func TestTakeSnapshotReadsInboxBeforeKnowledge(t *testing.T) {
	h, e := newInboxHubKB(t)
	h.in.configHook = func() {
		_ = e.Store.PutProject(&kb.Project{Slug: "sample", Name: "Sample project", Status: "active"})
	}
	h.enableTwin()

	text := followingGateSnapshot(t, h)
	if !strings.Contains(h.Service.live.snap.KB, "Sample project") {
		t.Fatal("knowledge read before inbox")
	}
	const want = "- 在跟的事：没有"
	var sectionLines []string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "- 在跟的事") {
			sectionLines = append(sectionLines, line)
		}
	}
	if len(sectionLines) != 1 || sectionLines[0] != want {
		t.Fatalf("Following up section lines = %q, want exactly %q:\n%s", sectionLines, want, text)
	}
}

func TestSnapshotFollowingDisabledOmitsSectionAndItemTitles(t *testing.T) {
	h := newInboxHub(t)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = false })
	waiting := followingReviewItem("gate-disabled", &InboxFollow{Who: "对方", Next: "再问一次"},
		&InboxHandling{State: HandlingWaiting}, TierAction)
	h.putItems(waiting)

	text := followingGateSnapshot(t, h)
	if strings.Contains(text, "- 在跟的事") {
		t.Errorf("a disabled inbox still has a Following up section:\n%s", text)
	}
	if strings.Contains(text, waiting.Title) {
		t.Errorf("a disabled inbox leaked the waiting matter title %q:\n%s", waiting.Title, text)
	}
}

func TestSnapshotFollowingStoreUnavailableOmitsSection(t *testing.T) {
	h := newInboxHub(t)
	h.enableTwin()
	h.st.imu.Lock()
	h.st.fail = errors.New("inbox store unavailable")
	h.st.imu.Unlock()

	text := followingGateSnapshot(t, h)
	if strings.Contains(text, "- 在跟的事") {
		t.Fatalf("an unavailable inbox store produced a Following up section instead of leaving it out:\n%s", text)
	}
}

func TestInboxConfigUnlockedAndFresh(t *testing.T) {
	h := newInboxHub(t)
	h.enableTwin()
	b := &h.Service.inbox
	h.in.configHook = func() {
		if !b.cfgMu.TryLock() {
			t.Fatal("locked during read")
		}
		b.cfgMu.Unlock()
	}
	h.Service.inboxConfig(t.Context())
	b.cfgAt = b.cfgAt.Add(-inboxConfigFor)
	h.in.configErr = errors.New("unavailable")
	if _, err := h.Service.inboxConfigFresh(t.Context()); err == nil {
		t.Fatal("accepted cached policy")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	h.in.configHook = func() { t.Fatal("called after cancellation") }
	if !h.Service.inboxConfig(ctx).Agent.Enabled {
		t.Fatal("lost cached switch")
	}
}

func TestTakeSnapshotSlowKnowledge(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, e := newInboxHubKB(t)
		h.enableTwin()
		entered := false
		e.OwnerLanguage = func() i18n.Lang {
			entered = true
			<-time.After(snapshotSlowest + time.Second)
			return i18n.ZhHans
		}
		followingGateSnapshot(t, h)
		if !entered || !h.Service.live.snap.FollowingEnabled || h.Service.live.snap.KB != "" {
			t.Fatal("slow knowledge lost following context or published a late digest")
		}
	})
}

func TestInboxConfigRefreshOrder(t *testing.T) {
	for _, notify := range []bool{false, true} {
		for _, cached := range []bool{false, true} {
			h := newInboxHub(t)
			s := h.Service
			ctx := t.Context()
			s.inbox.handing.Lock()
			if !cached && !notify {
				h.enableTwin()
			}
			started, resume, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
			h.in.configHook = func() { close(started); <-resume }
			go func() { _, err := s.readInboxConfig(ctx, cached); done <- err }()
			<-started
			h.in.mu.Lock()
			h.in.configHook = nil
			h.in.cfg.Agent.Enabled = notify || cached
			h.in.mu.Unlock()
			var err error
			if notify {
				_, err = s.inboxTwinChangedCall(ctx, assistantwire.InboxTwinChanged{Enabled: true})
			} else {
				_, err = s.readInboxConfig(ctx, !cached)
			}
			close(resume)
			readErr := <-done
			s.inbox.handing.Unlock()
			if err != nil || readErr != nil || !s.inbox.cfg.Agent.Enabled {
				t.Fatalf("notify=%v cached=%v: %v %v", notify, cached, err, readErr)
			}
		}
	}
}

func TestInboxConfigFailureLogs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, cached := range []bool{true, false} {
			for _, deadline := range []bool{true, false} {
				h := newInboxHub(t)
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				logged := false
				h.Service.logf = func(format string, _ ...any) {
					if strings.Contains(format, "configuration read failed") {
						logged = true
					}
				}
				h.in.configErr = context.Canceled
				h.in.configHook = cancel
				if deadline {
					h.in.configErr = context.DeadlineExceeded
					h.in.configHook = func() { <-ctx.Done() }
				}
				_, err := h.Service.readInboxConfig(ctx, cached)
				cancel()
				if !errors.Is(err, ctx.Err()) || logged != (!cached || deadline) {
					t.Fatalf("cached=%v deadline=%v logged=%v err=%v", cached, deadline, logged, err)
				}
			}
		}
	})
}
