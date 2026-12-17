package extmgr

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/meetingwire"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/recordinghost"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/secretkey"
)

// The bot's waits for meetings the owner picked, with the real meeting service on Postgres: joining turned off stops
// them for good, and a start that cannot read the bot's settings keeps them for when it can.

// joinE2EWorld is the shared database, the real recording module and the fake open platform of these tests.
type joinE2EWorld struct {
	database *db.DB
	layer    recordinghost.Layer
	api      *fakeOpenAPI
	meetings *joinE2EMeetings
	dir      string
	// recordings are the recording module's routes (POST /api/v1/recordings/{id}/stop).
	recordings *http.ServeMux
}

func newJoinE2EWorld(t *testing.T) *joinE2EWorld {
	t.Helper()
	needsLarkModule(t)
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	url, cleanup, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	database, err := db.Open(t.Context(), url, db.ManagerSet, db.WithLogf(t.Logf))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	runCtx, stopRecording := context.WithCancel(context.Background())
	st, err := kb.NewStore(filepath.Join(t.TempDir(), "kb"))
	if err != nil {
		t.Fatal(err)
	}
	recordings := http.NewServeMux()
	recHost := &joinE2ERecordingHost{t: t, runCtx: runCtx, mux: recordings}
	layer, ok := recordinghost.New(moduleswitch.Set{}, recHost)
	if !ok {
		t.Skip("the recording module is not in this build")
	}
	eng := &kb.Engine{Store: st, Logf: t.Logf, TranscriptionReady: func() bool { return false }, ModelFor: func(string) kb.Model { return nil }}
	recHost.eng = eng
	eng.HookRecording(layer.Hook)
	layer.Routes(func(http.ResponseWriter, *http.Request) recordingwire.SyncStore { return eng })
	t.Cleanup(func() {
		stopRecording()
		wctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = layer.Wait(wctx)
	})
	api := newFakeOpenAPI(t)
	meetings := &joinE2EMeetings{started: map[string]bool{}, meetingID: "7000555666777"}
	api.mu.Lock()
	api.extra = meetings.handle
	api.mu.Unlock()
	return &joinE2EWorld{database: database, layer: layer, api: api, meetings: meetings, dir: shortTempDir(t), recordings: recordings}
}

// Turning Join online meetings off while the bot waits for a meeting stops that wait at once and for good: turned on
// again before the wait's next try, and the meeting starting, the bot joins nothing nobody asked for any more.
func TestTurningJoiningOffStopsTheBotsWaitsForGood(t *testing.T) {
	world := newJoinE2EWorld(t)
	hub := newJoinE2EHub(t, world.database, world.dir, world.api, world.layer, true)
	tuner, _ := hub.w.h.larkMeeting().(interface{ SetJoinRetry(time.Duration) })
	tuner.SetJoinRetry(400 * time.Millisecond) // off and on again fall between two tries
	code, out := hub.do(t, "POST", "/api/v1/meetings/lark/join", `{"meeting_no":"123 456 789","password":"2468"}`)
	if code != http.StatusOK || out["state"] != "waiting" {
		t.Fatalf("join: %d %v", code, out)
	}
	waiting, _ := out["recording_id"].(string)
	if kept := keptJoinsRaw(t, world.database); len(kept) != 1 {
		t.Fatalf("kept = %v", kept)
	}
	if code, out := hub.w.do(t, "PUT", "/api/v1/bots/feishu", `{"features":{"meetings":false}}`); code != http.StatusOK {
		t.Fatalf("joining off: %d %v", code, out)
	}
	keptOff := keptJoinsRaw(t, world.database)
	holds := hub.w.h.larkMeeting().MeetingProvider().Holds(t.Context(), meetingwire.MeetingJoinID(waiting))
	if code, out := hub.w.do(t, "PUT", "/api/v1/bots/feishu", `{"features":{"meetings":true}}`); code != http.StatusOK {
		t.Fatalf("joining on: %d %v", code, out)
	}
	world.meetings.start("123456789")
	zombie := false
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	for tick := time.NewTicker(10 * time.Millisecond); !zombie; {
		select {
		case <-deadline.C:
			tick.Stop()
			goto checked
		case <-tick.C:
			zombie = len(world.meetings.joinsOf("123456789")) > 1
		}
	}
checked:
	if len(keptOff) != 0 || holds != meetingwire.HoldNone || zombie {
		t.Fatalf("the wait outlived joining turned off: kept=%d holds=%s, and joined after it was turned on again: %v", len(keptOff), holds, zombie)
	}
}

// joinedAgain reports whether the bot asked to join meeting no more than asked times within a second.
func joinedAgain(world *joinE2EWorld, no string, asked int) bool {
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-deadline.C:
			return false
		case <-tick.C:
			if len(world.meetings.joinsOf(no)) > asked {
				return true
			}
		}
	}
}

// Joining turned off and on again while Feishu is still being asked about a pick: the pick keeps nothing, and the
// meeting starting later is not joined.
func TestJoiningTurnedOffWhileAPickIsAskedKeepsNothing(t *testing.T) {
	world := newJoinE2EWorld(t)
	hub := newJoinE2EHub(t, world.database, world.dir, world.api, world.layer, true)
	tuner, _ := hub.w.h.larkMeeting().(interface{ SetJoinRetry(time.Duration) })
	tuner.SetJoinRetry(400 * time.Millisecond)
	gate, asked := make(chan struct{}), make(chan struct{})
	world.meetings.mu.Lock()
	world.meetings.gate, world.meetings.asked = gate, asked
	world.meetings.mu.Unlock()
	answered := make(chan map[string]any, 1)
	go func() {
		_, out := hub.do(t, "POST", "/api/v1/meetings/lark/join", `{"meeting_no":"123 456 789"}`)
		answered <- out
	}()
	<-asked // Feishu is being asked
	if code, out := hub.w.do(t, "PUT", "/api/v1/bots/feishu", `{"features":{"meetings":false}}`); code != http.StatusOK {
		t.Fatalf("joining off: %d %v", code, out)
	}
	if code, out := hub.w.do(t, "PUT", "/api/v1/bots/feishu", `{"features":{"meetings":true}}`); code != http.StatusOK {
		t.Fatalf("joining on: %d %v", code, out)
	}
	close(gate) // the meeting has not started
	out := <-answered
	world.meetings.start("123456789")
	zombie := joinedAgain(world, "123456789", 1)
	if kept := keptJoinsRaw(t, world.database); out["state"] == "waiting" || len(kept) != 0 || zombie {
		t.Fatalf("a pick asked while joining was turned off outlived it: answer=%v kept=%v, joined later: %v", out, kept, zombie)
	}
}

// Joining turned off and on again after a start that could not read the bot's settings, before the waits kept were
// restored: none of them is restored, and the meeting starting later is not joined.
func TestJoiningTurnedOffBeforeTheRestoreRevivesNothing(t *testing.T) {
	world := newJoinE2EWorld(t)
	first := newJoinE2EHub(t, world.database, world.dir, world.api, world.layer, true)
	code, out := first.do(t, "POST", "/api/v1/meetings/lark/join", `{"meeting_no":"123 456 789"}`)
	if code != http.StatusOK || out["state"] != "waiting" {
		t.Fatalf("join: %d %v", code, out)
	}
	first.stop()
	asked := len(world.meetings.joinsOf("123456789"))

	h := newTestManager(t)
	h.cfg.dir, h.opts.Dir = world.dir, world.dir
	h.secret = secretkey.NewWithFallback(filepath.Join(world.dir, "secret.key"))
	store := &unreadBotSettings{DB: world.database}
	store.fail.Store(true)
	h.store = store
	h.opts.RecordingCapture = world.layer.Capture
	withAssistant(h)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.startBots(ctx)
	h.larkMeetingStart(ctx)
	tuner, _ := h.larkMeeting().(interface{ SetJoinRetry(time.Duration) })
	tuner.SetJoinRetry(400 * time.Millisecond)
	mux := http.NewServeMux()
	h.botRoutes(mux)
	w := &botWorld{h: h, mux: mux}

	store.fail.Store(false)
	h.bots.mu.Lock()
	h.bots.loadAfter = time.Time{}
	h.bots.mu.Unlock()
	if code, out := w.do(t, "PUT", "/api/v1/bots/feishu", `{"features":{"meetings":false}}`); code != http.StatusOK {
		t.Fatalf("joining off: %d %v", code, out)
	}
	if code, out := w.do(t, "PUT", "/api/v1/bots/feishu", `{"features":{"meetings":true}}`); code != http.StatusOK {
		t.Fatalf("joining on: %d %v", code, out)
	}
	p := h.larkMeeting().MeetingProvider()
	eventually(t, 10*time.Second, "the restore once the settings could be read", func() bool {
		return p.Binding().State == meetingwire.BindingReady
	})
	world.meetings.start("123456789")
	zombie := joinedAgain(world, "123456789", asked)
	if kept := keptJoinsRaw(t, world.database); len(kept) != 0 || zombie {
		t.Fatalf("a wait revoked before the restore came back: kept=%v, joined: %v", kept, zombie)
	}
}

// unreadBotSettings is the manager's store with the bot's settings unreadable while fail is set.
type unreadBotSettings struct {
	*db.DB
	fail atomic.Bool
}

func (s *unreadBotSettings) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == botSettingsKey && s.fail.Load() {
		return false, errors.New("the bot's settings cannot be read now")
	}
	return s.DB.Setting(ctx, key, out)
}

// A start that cannot read the bot's settings drops none of the waits kept before: neither on nor off is known, and
// once the settings can be read the waits are restored.
func TestUnreadBotSettingsAtStartKeepTheWaits(t *testing.T) {
	world := newJoinE2EWorld(t)
	first := newJoinE2EHub(t, world.database, world.dir, world.api, world.layer, true)
	code, out := first.do(t, "POST", "/api/v1/meetings/lark/join", `{"meeting_no":"123 456 789"}`)
	if code != http.StatusOK || out["state"] != "waiting" {
		t.Fatalf("join: %d %v", code, out)
	}
	waiting, _ := out["recording_id"].(string)
	first.stop()

	// The next start: the bot's settings cannot be read.
	h := newTestManager(t)
	h.cfg.dir, h.opts.Dir = world.dir, world.dir
	h.secret = secretkey.NewWithFallback(filepath.Join(world.dir, "secret.key"))
	store := &unreadBotSettings{DB: world.database}
	store.fail.Store(true)
	h.store = store
	h.opts.RecordingCapture = world.layer.Capture
	withAssistant(h)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.startBots(ctx)
	h.larkMeetingStart(ctx)
	p := h.larkMeeting().MeetingProvider()
	if kept := keptJoinsRaw(t, world.database); len(kept) != 1 {
		t.Fatalf("a start that could not read the bot's settings dropped the kept waits: %v", kept)
	}
	if b := p.Binding(); b.State != meetingwire.BindingUnknown {
		t.Fatalf("Binding with the settings unread = %+v", b)
	}

	// Readable again: the wait is restored, as it was kept.
	store.fail.Store(false)
	h.bots.mu.Lock()
	h.bots.loadAfter = time.Time{}
	h.bots.mu.Unlock()
	eventually(t, 10*time.Second, "the wait restored once the settings could be read", func() bool {
		return p.Binding().State == meetingwire.BindingReady && p.Holds(t.Context(), meetingwire.MeetingJoinID(waiting)) == meetingwire.HoldWaiting
	})
	if kept := keptJoinsRaw(t, world.database); len(kept) != 1 {
		t.Fatalf("kept after the restore = %v", kept)
	}
}
