package extmgr

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/meetingwire"
	"github.com/nwverse/persona/server/internal/secretkey"
)

// Joining turned off revokes the bot's waits through the joining generation the bot's settings keep, with the real
// meeting service on Postgres: not through dropping them from the settings, which may fail, be cut off or never run
// before a restart, and not through any clock.

// flakyJoinsStore is the manager's store with the bot's settings unreadable, and the kept joins unreadable or
// unwritable, on demand; a read of the kept joins can be held at a gate.
type flakyJoinsStore struct {
	*db.DB
	failBotRead    atomic.Bool
	failJoinsRead  atomic.Bool
	failJoinsWrite atomic.Bool

	mu        sync.Mutex
	joinsRead chan struct{} // closed when a read of the kept joins reached the gate
	joinsGo   chan struct{} // the held read goes on once it is closed
}

func (s *flakyJoinsStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == botSettingsKey && s.failBotRead.Load() {
		return false, errors.New("the bot's settings cannot be read now")
	}
	if key == larkmeetingwire.SettingMeetingJoins {
		s.mu.Lock()
		reached, goOn := s.joinsRead, s.joinsGo
		s.joinsRead, s.joinsGo = nil, nil
		s.mu.Unlock()
		if reached != nil {
			close(reached)
			<-goOn
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if s.failJoinsRead.Load() {
			return false, errors.New("the kept joins cannot be read now")
		}
	}
	return s.DB.Setting(ctx, key, out)
}

func (s *flakyJoinsStore) PutSetting(ctx context.Context, key string, v any) error {
	if key == larkmeetingwire.SettingMeetingJoins && s.failJoinsWrite.Load() {
		return errors.New("the kept joins cannot be written now")
	}
	return s.DB.PutSetting(ctx, key, v)
}

// waitKept is a first manager's wait for meeting 123 456 789, kept in Postgres, and how many joins Feishu was asked
// for by then.
func waitKept(t *testing.T, world *joinE2EWorld) int {
	t.Helper()
	first := newJoinE2EHub(t, world.database, world.dir, world.api, world.layer, true)
	code, out := first.do(t, "POST", "/api/v1/meetings/lark/join", `{"meeting_no":"123 456 789"}`)
	if code != http.StatusOK || out["state"] != "waiting" {
		t.Fatalf("join: %d %v", code, out)
	}
	first.stop()
	return len(world.meetings.joinsOf("123456789"))
}

// managerOver is a manager started over store, the bot's settings unreadable at its start (store.failBotRead), with
// its bot routes; stop ends it.
func managerOver(t *testing.T, world *joinE2EWorld, store *flakyJoinsStore) (w *botWorld, stop context.CancelFunc) {
	t.Helper()
	h := newTestManager(t)
	h.cfg.dir, h.opts.Dir = world.dir, world.dir
	h.secret = secretkey.NewWithFallback(filepath.Join(world.dir, "secret.key"))
	h.store = store
	h.opts.RecordingCapture = world.layer.Capture
	withAssistant(h)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.startBots(ctx)
	h.larkMeetingStart(ctx)
	tuner, _ := h.larkMeeting().(interface{ SetJoinRetry(time.Duration) })
	tuner.SetJoinRetry(150 * time.Millisecond)
	mux := http.NewServeMux()
	h.botRoutes(mux)
	return &botWorld{h: h, mux: mux}, cancel
}

// settingsReadable makes the bot's settings of w's manager readable now.
func settingsReadable(w *botWorld, store *flakyJoinsStore) {
	store.failBotRead.Store(false)
	w.h.bots.mu.Lock()
	w.h.bots.loadAfter = time.Time{}
	w.h.bots.mu.Unlock()
}

func switchJoining(t *testing.T, w *botWorld, on bool) {
	t.Helper()
	body := `{"features":{"meetings":false}}`
	if on {
		body = `{"features":{"meetings":true}}`
	}
	if code, out := w.do(t, "PUT", "/api/v1/bots/feishu", body); code != http.StatusOK {
		t.Fatalf("joining on=%v: %d %v", on, code, out)
	}
}

// Joining turned off while the kept waits cannot be written, then on again, then a restart: the wait kept from before
// is of an older generation and never comes back.
func TestJoiningOffSurvivesAFailedWriteOfTheWaitsAndARestart(t *testing.T) {
	world := newJoinE2EWorld(t)
	asked := waitKept(t, world)
	store := &flakyJoinsStore{DB: world.database}
	store.failBotRead.Store(true)
	w, stop := managerOver(t, world, store)
	settingsReadable(w, store)
	store.failJoinsWrite.Store(true)
	switchJoining(t, w, false)
	store.failJoinsWrite.Store(false)
	switchJoining(t, w, true)
	stop()

	next := newJoinE2EHub(t, world.database, world.dir, world.api, world.layer, false)
	tuner, _ := next.w.h.larkMeeting().(interface{ SetJoinRetry(time.Duration) })
	tuner.SetJoinRetry(150 * time.Millisecond)
	world.meetings.start("123456789")
	if joinedAgain(world, "123456789", asked) || len(keptJoinsRaw(t, world.database)) != 0 {
		t.Fatalf("a wait revoked by joining off came back after a restart: kept=%v joins=%d (want %d)",
			keptJoinsRaw(t, world.database), len(world.meetings.joinsOf("123456789")), asked)
	}
}

// Stopping the waits for a request that is cut off (its context cancelled) still drops the kept ones: a restart does
// not bring them back.
func TestStoppingTheWaitsOutlivesTheRequestThatAskedIt(t *testing.T) {
	world := newJoinE2EWorld(t)
	asked := waitKept(t, world)
	store := &flakyJoinsStore{DB: world.database}
	store.failBotRead.Store(true)
	w, stop := managerOver(t, world, store)
	cut, cancel := context.WithCancel(context.Background())
	cancel()
	w.h.larkMeeting().StopWaits(cut)
	stop()

	next := newJoinE2EHub(t, world.database, world.dir, world.api, world.layer, false)
	tuner, _ := next.w.h.larkMeeting().(interface{ SetJoinRetry(time.Duration) })
	tuner.SetJoinRetry(150 * time.Millisecond)
	world.meetings.start("123456789")
	if joinedAgain(world, "123456789", asked) || len(keptJoinsRaw(t, world.database)) != 0 {
		t.Fatalf("the waits stopped for a cut-off request came back after a restart: kept=%v joins=%d (want %d)",
			keptJoinsRaw(t, world.database), len(world.meetings.joinsOf("123456789")), asked)
	}
}

// A wait kept with a time ahead of the clock (the clock was set back since) is revoked by joining off all the same:
// in the same run, with dropping it from the settings failing, it is not restored.
func TestJoiningOffSurvivesAClockSetBack(t *testing.T) {
	world := newJoinE2EWorld(t)
	asked := waitKept(t, world)
	var raw []map[string]any
	if found, err := world.database.Setting(t.Context(), larkmeetingwire.SettingMeetingJoins, &raw); err != nil || !found || len(raw) != 1 {
		t.Fatalf("kept joins: found=%v err=%v %v", found, err, raw)
	}
	raw[0]["since"] = time.Now().UTC().Add(time.Minute).Format(time.RFC3339Nano)
	if err := world.database.PutSetting(t.Context(), larkmeetingwire.SettingMeetingJoins, raw); err != nil {
		t.Fatal(err)
	}
	store := &flakyJoinsStore{DB: world.database}
	store.failBotRead.Store(true)
	w, _ := managerOver(t, world, store)
	settingsReadable(w, store)
	store.failJoinsWrite.Store(true)
	switchJoining(t, w, false)
	store.failJoinsWrite.Store(false)
	switchJoining(t, w, true)
	p := w.h.larkMeeting().MeetingProvider()
	eventually(t, 10*time.Second, "the restore once the settings could be read", func() bool {
		return p.Binding().State == meetingwire.BindingReady
	})
	world.meetings.start("123456789")
	if joinedAgain(world, "123456789", asked) || len(keptJoinsRaw(t, world.database)) != 0 {
		t.Fatalf("a wait kept ahead of the clock came back after joining off and on: kept=%v joins=%d (want %d)",
			keptJoinsRaw(t, world.database), len(world.meetings.joinsOf("123456789")), asked)
	}
}

// Joining turned off while Feishu answers a pick: the generation moved with the settings, before the waits are
// stopped or dropped, so the pick that got in leaves at once and answers failed, whatever stopping the waits is doing.
func TestJoiningOffStopsAPickThatFeishuAnswersMeanwhile(t *testing.T) {
	world := newJoinE2EWorld(t)
	newJoinE2EHub(t, world.database, world.dir, world.api, world.layer, true).stop()
	store := &flakyJoinsStore{DB: world.database}
	h := newTestManager(t)
	h.cfg.dir, h.opts.Dir = world.dir, world.dir
	h.secret = secretkey.NewWithFallback(filepath.Join(world.dir, "secret.key"))
	h.store = store
	h.opts.RecordingCapture = world.layer.Capture
	a := withAssistant(h)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.startBots(ctx)
	mux := http.NewServeMux()
	h.botRoutes(mux)
	w := &botWorld{h: h, st: newBotStore(), api: world.api, a: a, mux: mux, ctx: ctx}
	w.botStarted(t)
	routes := http.NewServeMux()
	h.larkMeetingJoinRoutes(routes)
	h.larkMeetingStart(ctx)
	hub := &joinE2EHub{w: w, stop: cancel, routes: routes}
	eventually(t, 5*time.Second, "the provider ready", func() bool {
		return h.larkMeeting().MeetingProvider().Binding().State == meetingwire.BindingReady
	})

	world.meetings.start("123456789") // Feishu lets the bot in once asked
	gate, asked := make(chan struct{}), make(chan struct{})
	world.meetings.mu.Lock()
	world.meetings.gate, world.meetings.asked = gate, asked
	world.meetings.mu.Unlock()
	answered := make(chan map[string]any, 1)
	go func() {
		_, out := hub.do(t, "POST", "/api/v1/meetings/lark/join", `{"meeting_no":"123 456 789"}`)
		answered <- out
	}()
	<-asked
	reached, goOn := make(chan struct{}), make(chan struct{})
	store.mu.Lock()
	store.joinsRead, store.joinsGo = reached, goOn
	store.mu.Unlock()
	switched := make(chan struct{})
	go func() {
		defer close(switched)
		switchJoining(t, w, false)
	}()
	<-reached // stopping the waits is reading the kept ones
	close(gate)
	out := <-answered
	close(goOn)
	<-switched
	if out["state"] == "joined" {
		t.Fatalf("a pick Feishu answered after joining was turned off was kept: %v", out)
	}
}
