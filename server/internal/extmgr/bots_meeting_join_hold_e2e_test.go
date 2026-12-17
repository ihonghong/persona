package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/meetings"
	"github.com/nwverse/persona/server/internal/meetingwire"
	"github.com/nwverse/persona/server/internal/recordinghost"
	"github.com/nwverse/persona/server/internal/secretkey"
)

// The Feishu-only join (POST /api/v1/meetings/lark/join: the web's Feishu meeting option) holds the assistant through
// the hub's meetings layer, as the meetings routes and the bookings do: it is in one meeting at a time across all of
// them, either way round, a wait included, and the hold goes once the bot lets the meeting go (real Postgres, the real
// meeting service, one meetings layer with a second provider beside Feishu).
func TestTheFeishuOnlyJoinIsInOneMeetingAtATimeWithTheMeetingsLayer(t *testing.T) {
	world := newJoinE2EWorld(t)
	newJoinE2EHub(t, world.database, world.dir, world.api, world.layer, true).stop()
	other := &leavingProvider{secondProvider: &secondProvider{}}
	hub := restartOver(t, world, world.database, withMeetingsProvider(other))
	defer hub.stop()
	layer := hub.w.h.meetings()
	wire := larkWire(t)
	busy := func(what string, code int, out map[string]any) {
		t.Helper()
		if code != http.StatusOK || out["state"] != "failed" || out["reason"] != string(larkmeetingwire.LarkMeetingJoinReasonBotBusy) ||
			out["retryable"] != true || out["action"] != "none" || out["message"] == "" {
			t.Fatalf("%s: %d %v, want a failed join, bot_busy", what, code, out)
		}
		for k := range out {
			if !wire["LarkMeetingJoin"][k] {
				t.Fatalf("%s answers %q, which LarkMeetingJoin does not have: %v", what, k, out)
			}
		}
	}
	feishuJoins := func() int { return callsTo(world.api, "POST /open-apis/vc/v1/bots/join") }
	stop := func(id string) {
		t.Helper()
		rec := httptest.NewRecorder()
		world.recordings.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/recordings/"+id+"/stop", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("stop of %s: %d %s", id, rec.Code, rec.Body.String())
		}
	}

	// In a meeting of the other provider: the Feishu-only join answers busy, and Feishu is not asked.
	j, err := layer.Join(t.Context(), meetingwire.MeetingJoinRequest{Provider: "other", Input: "999999999"})
	if err != nil || j.State != meetingwire.MeetingJoinStateJoined {
		t.Fatalf("the other provider's join: %+v %v", j, err)
	}
	world.meetings.start("123456789")
	asked := feishuJoins()
	code, out := hub.do(t, "POST", "/api/v1/meetings/lark/join", `{"meeting_no":"123 456 789"}`)
	busy("a Feishu-only join while in another meeting", code, out)
	if feishuJoins() != asked {
		t.Fatal("Feishu was asked to join while the assistant is in another meeting")
	}

	// That meeting let go: the Feishu-only join waits for a meeting not started, and that wait holds the assistant.
	other.left.Store(true)
	code, out = hub.do(t, "POST", "/api/v1/meetings/lark/join", `{"meeting_no":"111 111 111"}`)
	if code != http.StatusOK || out["state"] != "waiting" {
		t.Fatalf("a Feishu-only pick once free: %d %v", code, out)
	}
	waiting, _ := out["recording_id"].(string)
	other.left.Store(false)
	n := other.joined()
	if j, err := layer.Join(t.Context(), meetingwire.MeetingJoinRequest{Provider: "other", Input: "888888888"}); err != nil ||
		j.State != meetingwire.MeetingJoinStateFailed || j.Reason != "busy" || other.joined() != n {
		t.Fatalf("a join now while a Feishu-only pick waits: %+v %v (asked %d times)", j, err, other.joined()-n)
	}
	code, out = hub.do(t, "POST", "/api/v1/meetings/lark/join", `{"meeting_no":"123 456 789"}`)
	busy("a second Feishu-only pick while the first waits", code, out)

	// The owner stops the wait (the card's stop): the hold goes with it; the Feishu-only join gets into a meeting that
	// began, and holds the assistant there.
	stop(waiting)
	eventually(t, 10*time.Second, "the Feishu-only join once the wait stopped", func() bool {
		code, out = hub.do(t, "POST", "/api/v1/meetings/lark/join", `{"meeting_no":"123 456 789"}`)
		return out["reason"] != string(larkmeetingwire.LarkMeetingJoinReasonBotBusy)
	})
	if code != http.StatusOK || out["state"] != "joined" {
		t.Fatalf("the Feishu-only join of a meeting going on: %d %v", code, out)
	}
	inMeeting, _ := out["recording_id"].(string)
	if j, err := layer.Join(t.Context(), meetingwire.MeetingJoinRequest{Provider: "other", Input: "888888888"}); err != nil ||
		j.State != meetingwire.MeetingJoinStateFailed || j.Reason != "busy" || other.joined() != n {
		t.Fatalf("a join now while the bot is in a Feishu meeting: %+v %v", j, err)
	}

	// The bot's recording stopped (it leaves the meeting): the other provider may join again.
	stop(inMeeting)
	eventually(t, 10*time.Second, "the other provider's join once the bot left", func() bool {
		j, err := layer.Join(t.Context(), meetingwire.MeetingJoinRequest{Provider: "other", Input: "888888888"})
		return err == nil && j.State == meetingwire.MeetingJoinStateJoined
	})
}

// A restart whose first read of the bot's kept joins fails lets no booking go for it: the meetings layer is told the
// provider cannot tell, the booking and its wait stay, nobody is told anything, and once the joins are read again the
// wait is back (real Postgres, the real meeting service and meetings layer).
func TestARestartThatCannotReadTheKeptJoinsLetsNoBookingGo(t *testing.T) {
	world := newJoinE2EWorld(t)
	first := newJoinE2EHub(t, world.database, world.dir, world.api, world.layer, true)
	now := time.Now().UTC().Truncate(time.Second)
	booked := meetings.New(meetingsHost{first.w.h})
	booked.SetClock(func() time.Time { return now })
	if _, err := booked.Book(t.Context(), meetings.OwnerBooking(meetingwire.MeetingBookingRequest{Provider: "feishu",
		Input: "111 111 111", Start: now.Add(2 * time.Minute)})); err != nil {
		t.Fatal(err)
	}
	booked.Sweep(t.Context()) // handed over: the bot waits for it
	kept := keptJoinsRaw(t, world.database)
	if len(kept) != 1 {
		t.Fatalf("kept before the restart: %v", kept)
	}
	first.stop()

	store := &joinsReadFails{DB: world.database}
	store.fail.Store(true)
	h := restartOverUnready(t, world, store)
	defer h.stop()
	eventually(t, 5*time.Second, "the start's read of the kept joins fails", func() bool { return store.reads.Load() >= 1 })
	told := len(sentToOwner(world.api))
	layer := meetings.New(meetingsHost{h.w.h})
	layer.SetClock(func() time.Time { return now.Add(30 * time.Second) })
	if b := h.w.h.larkMeeting().MeetingProvider().Binding(); b.State != meetingwire.BindingUnknown {
		t.Fatalf("the provider's binding while the kept joins cannot be read: %+v", b)
	}
	layer.Sweep(t.Context())
	if got := storedBookings(t, world.database); len(got) != 1 {
		t.Fatalf("the bookings kept after a sweep while the kept joins could not be read: %v", got)
	}
	if got := keptJoinsRaw(t, world.database); len(got) != 1 || got[0]["recording"] != kept[0]["recording"] {
		t.Fatalf("the kept wait after that sweep: %v", got)
	}

	store.fail.Store(false)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if !h.w.h.larkMeeting().WaitRestored(ctx) {
		t.Fatal("the kept joins were never read again")
	}
	layer.Sweep(t.Context())
	id, _ := kept[0]["recording"].(string)
	if st := h.w.h.larkMeeting().MeetingProvider().Holds(t.Context(), meetingwire.MeetingJoinID(id)); st != meetingwire.HoldWaiting {
		t.Fatalf("the kept wait once read again: %s", st)
	}
	if v, err := layer.Bookings(t.Context()); err != nil || len(v.Bookings) != 1 {
		t.Fatalf("the bookings once the kept joins were read: %+v %v", v, err)
	}
	if sent := sentToOwner(world.api)[told:]; len(sent) != 0 {
		t.Fatalf("the owner was told something: %q", sent)
	}
}

// Picks made while a restart still reads the kept joins (the read fails once) wait for it, and what they keep is kept
// beside the waits from before (kept by a version that kept no hold for them), never over them. The meeting service
// keeps every pick; the route keeps one, the assistant being in one meeting at a time, and tells the others it is busy.
func TestPicksDuringTheFirstReadKeepEveryWaitBesideThem(t *testing.T) {
	for _, route := range []bool{false, true} {
		name := map[bool]string{false: "the meeting service", true: "the Feishu-only route"}[route]
		t.Run(name, func(t *testing.T) {
			world := newJoinE2EWorld(t)
			first := newJoinE2EHub(t, world.database, world.dir, world.api, world.layer, true)
			if out, err := first.w.h.larkMeeting().JoinByNumber(t.Context(), larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "111 111 111"}); err != nil ||
				out.State != larkmeetingwire.LarkMeetingJoinStateWaiting {
				t.Fatalf("the wait from before: %+v %v", out, err)
			}
			first.stop()

			store := &joinsReadFails{DB: world.database, hit: make(chan struct{}), go_: make(chan struct{})}
			store.fail.Store(true)
			store.once = true
			h := restartOverUnready(t, world, store)
			defer h.stop()
			<-store.hit // the start reads the kept joins

			numbers := []string{"222 222 222", "333 333 333", "444 444 444"}
			answers := make(chan larkmeetingwire.LarkMeetingJoin, len(numbers))
			var wg sync.WaitGroup
			for _, no := range numbers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if route {
						code, out := h.do(t, "POST", "/api/v1/meetings/lark/join", `{"meeting_no":"`+no+`"}`)
						var j larkmeetingwire.LarkMeetingJoin
						raw, _ := json.Marshal(out)
						if code != http.StatusOK || json.Unmarshal(raw, &j) != nil {
							t.Errorf("pick %s: %d %v", no, code, out)
						}
						answers <- j
						return
					}
					out, err := h.w.h.larkMeeting().JoinByNumber(t.Context(), larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: no})
					if err != nil {
						t.Errorf("pick %s: %v", no, err)
					}
					answers <- out
				}()
			}
			eventually(t, 5*time.Second, "the picks wait for the read", pickWaitsForTheRead)
			close(store.go_) // the start's read fails; the picks have it read again
			wg.Wait()
			close(answers)

			waits, busy := 0, 0
			for a := range answers {
				switch {
				case a.State == larkmeetingwire.LarkMeetingJoinStateWaiting:
					waits++
				case a.Reason == larkmeetingwire.LarkMeetingJoinReasonBotBusy:
					busy++
				default:
					t.Errorf("a pick answered %+v", a)
				}
			}
			if want := map[bool][2]int{false: {3, 0}, true: {1, 2}}[route]; waits != want[0] || busy != want[1] {
				t.Fatalf("%d picks wait and %d are told the assistant is busy, want %v", waits, busy, want)
			}
			seen := map[any]bool{}
			for _, k := range keptJoinsRaw(t, world.database) {
				seen[k["meeting_no"]] = true
			}
			if !seen["111111111"] || len(seen) != 1+waits {
				t.Fatalf("kept after the picks during the first read: %v", seen)
			}
		})
	}
}

// storedBookings are the bookings the meetings layer keeps in the settings, as stored.
func storedBookings(t *testing.T, database *db.DB) []map[string]any {
	t.Helper()
	var records []map[string]any
	if _, err := database.Setting(t.Context(), meetingwire.SettingBookings, &records); err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, r := range records {
		if r["kind"] == "booking" {
			out = append(out, r)
		}
	}
	return out
}

// withMeetingsProvider makes the manager's meetings layer with p beside the build's providers.
func withMeetingsProvider(p meetingwire.Provider) func(*Manager) {
	return func(h *Manager) {
		h.meetingsL.once.Do(func() { h.meetingsL.svc = meetings.New(withSecond{meetingsHost: meetingsHost{h}, second: p}) })
	}
}

// leavingProvider is the second provider, holding the assistant in its meeting until it left.
type leavingProvider struct {
	*secondProvider
	left atomic.Bool
}

func (p *leavingProvider) Holds(ctx context.Context, id meetingwire.MeetingJoinID) meetingwire.HoldState {
	if p.left.Load() {
		return meetingwire.HoldNone
	}
	return p.secondProvider.Holds(ctx, id)
}

// joinsReadFails is the database whose reads of the bot's kept joins fail while fail is set (only the first, with
// once), the first waiting at hit until go_ when they are set.
type joinsReadFails struct {
	*db.DB
	reads   atomic.Int32
	fail    atomic.Bool
	once    bool
	hit     chan struct{}
	go_     chan struct{}
	reached atomic.Bool
}

func (s *joinsReadFails) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == larkmeetingwire.SettingMeetingJoins {
		defer s.reads.Add(1)
		if s.hit != nil && s.reached.CompareAndSwap(false, true) {
			close(s.hit)
			<-s.go_
		}
		if s.fail.Load() {
			if s.once {
				s.fail.Store(false)
			}
			return false, errors.New("the kept joins cannot be read now")
		}
	}
	return s.DB.Setting(ctx, key, out)
}

// restartOverUnready is restartOver without waiting for the provider to be ready, its start running beside the test.
func restartOverUnready(t *testing.T, world *joinE2EWorld, store Store) *joinE2EHub {
	t.Helper()
	return restartOverUnreadyOn(t, world, store, world.layer)
}

// restartOverUnreadyOn is restartOverUnready over the recordings layer (a stand-in for the world's).
func restartOverUnreadyOn(t *testing.T, world *joinE2EWorld, store Store, layer recordinghost.Layer) *joinE2EHub {
	t.Helper()
	h := newTestManager(t)
	h.cfg.dir, h.opts.Dir = world.dir, world.dir
	h.secret = secretkey.NewWithFallback(filepath.Join(world.dir, "secret.key"))
	h.store = store
	h.opts.RecordingCapture = layer.Capture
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
	go h.larkMeetingStart(ctx)
	return &joinE2EHub{w: w, stop: cancel, routes: routes}
}

// A restart that cannot read the kept joins at first resumes a password meeting the bot was in only once it can: the
// meeting's password is kept with them, and the meeting resumed without it is refused (121009) and lost, its hold let
// go by the meetings layer at its next sweep (real Postgres, the real meeting service).
func TestARestartThatCannotReadTheKeptJoinsResumesAPasswordMeetingWithItsPassword(t *testing.T) {
	world := newJoinE2EWorld(t)
	next := world.api.extra
	world.api.mu.Lock()
	world.api.extra = func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		if r.Method == http.MethodPost && r.URL.Path == "/open-apis/vc/v1/bots/join" {
			var in map[string]any
			_ = json.Unmarshal(body, &in)
			ident, _ := in["join_identify"].(map[string]any)
			if ident["meeting_no"] == "123456789" && in["password"] != "2468" {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 121009, "msg": "password required"})
				return true
			}
		}
		return next(w, r, body)
	}
	world.api.mu.Unlock()
	world.meetings.start("123456789")

	before := newJoinE2EHub(t, world.database, world.dir, world.api, world.layer, true)
	code, out := before.do(t, "POST", "/api/v1/meetings/lark/join", `{"meeting_no":"123 456 789","password":"2468"}`)
	if code != http.StatusOK || out["state"] != "joined" {
		t.Fatalf("the password meeting: %d %v", code, out)
	}
	recID := out["recording_id"].(string)
	if kept := keptJoinsRaw(t, world.database); len(kept) != 1 {
		t.Fatalf("kept before the restart: %v, want the meeting's password", kept)
	}
	before.stop()

	store := &joinsReadFails{DB: world.database, once: true}
	store.fail.Store(true)
	hub := restartOverUnready(t, world, store)
	defer hub.stop()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if !hub.w.h.larkMeeting().WaitRestored(ctx) {
		t.Fatal("the restart never restored")
	}
	if held := hub.w.h.larkMeeting().MeetingProvider().Holds(t.Context(), meetingwire.MeetingJoinID(recID)); held != meetingwire.HoldInMeeting {
		t.Fatalf("Holds(the password meeting) = %s after one failed read of the kept joins, want in_meeting", held)
	}
}

// A start with joining on and the owner paired whose bot cannot connect yet (its app secret cannot be opened) cannot
// tell whose the kept joins are: it keeps every one as it is, resumes nothing and stays unknown to the meetings layer,
// rather than dropping them all as another owner's (real Postgres, the real meeting service).
func TestAStartWithTheBotNotConnectedKeepsEveryKeptJoin(t *testing.T) {
	world := newJoinE2EWorld(t)
	before := newJoinE2EHub(t, world.database, world.dir, world.api, world.layer, true)
	now := time.Now().UTC().Truncate(time.Second)
	layer := before.w.h.meetings()
	layer.SetClock(func() time.Time { return now })
	if _, err := layer.Book(t.Context(), meetings.OwnerBooking(meetingwire.MeetingBookingRequest{
		Provider: "feishu",
		Input:    "111 111 111",
		Start:    now.Add(2 * time.Minute),
	})); err != nil {
		t.Fatal(err)
	}
	layer.Sweep(t.Context())
	if kept := keptJoinsRaw(t, world.database); len(kept) != 1 {
		t.Fatalf("kept before the restart: %v, want the booking's wait", kept)
	}
	before.stop()

	// The bot's settings read (joining on, the owner paired) but its app secret does not open with this key: the
	// manager keeps no client for it.
	h := newTestManager(t)
	h.cfg.dir, h.opts.Dir = world.dir, world.dir
	h.secret = secretkey.NewWithFallback(filepath.Join(t.TempDir(), "another-secret.key"))
	h.store = world.database
	h.opts.RecordingCapture = world.layer.Capture
	_ = withAssistant(h)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.startBots(ctx)
	h.larkMeetingStart(ctx)

	if kept := keptJoinsRaw(t, world.database); len(kept) != 1 {
		t.Fatalf("kept after a start with the bot not connected: %v, want the wait as it was", kept)
	}
	p := h.larkMeeting().MeetingProvider()
	if b := p.Binding(); b.State != meetingwire.BindingUnknown {
		t.Fatalf("Binding with the bot not connected = %+v, want unknown", b)
	}
	if held := p.Holds(t.Context(), "any"); held != meetingwire.HoldUnknown {
		t.Fatalf("Holds with the bot not connected = %s, want unknown", held)
	}
}

// The Feishu-only join, the meetings join (Feishu and another provider) and a booking's hand-over, all at once, join
// one meeting: the others are told the assistant is busy (real Postgres, the real meeting service).
func TestEveryJoinRouteAndADueBookingAtOnceJoinOneMeeting(t *testing.T) {
	world := newJoinE2EWorld(t)
	newJoinE2EHub(t, world.database, world.dir, world.api, world.layer, true).stop()
	other := &leavingProvider{secondProvider: &secondProvider{}}
	hub := restartOver(t, world, world.database, withMeetingsProvider(other))
	defer hub.stop()
	hub.w.h.meetingsRoutes(hub.routes)

	now := time.Now().UTC().Truncate(time.Second)
	layer := hub.w.h.meetings()
	layer.SetClock(func() time.Time { return now })
	if _, err := layer.Book(t.Context(), meetings.OwnerBooking(meetingwire.MeetingBookingRequest{
		Provider: "feishu",
		Input:    "111 111 111",
		Start:    now.Add(20 * time.Minute),
	})); err != nil {
		t.Fatal(err)
	}
	layer.SetClock(func() time.Time { return now.Add(18 * time.Minute) }) // the booking is due
	world.meetings.start("222222222")
	world.meetings.start("333333333")

	start := make(chan struct{})
	var wg sync.WaitGroup
	ask := func(path, body string, busy string) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			code, out := hub.do(t, "POST", path, body)
			if code != http.StatusOK || (out["state"] != "joined" && out["state"] != "waiting" && out["reason"] != busy) {
				t.Errorf("%s %s: %d %v", path, body, code, out)
			}
		}()
	}
	ask("/api/v1/meetings/lark/join", `{"meeting_no":"222 222 222"}`, string(larkmeetingwire.LarkMeetingJoinReasonBotBusy))
	ask("/api/v1/meetings/join", `{"provider":"feishu","input":"333 333 333"}`, "busy")
	ask("/api/v1/meetings/join", `{"provider":"other","input":"444444444"}`, "busy")
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		layer.Sweep(t.Context())
	}()
	close(start)
	wg.Wait()

	if feishu, others := callsTo(world.api, "POST /open-apis/vc/v1/bots/join"), other.joined(); feishu+others != 1 {
		t.Fatalf("Feishu was asked %d times and the other provider %d: one meeting at a time asks one", feishu, others)
	}
}

// A start with the bot not connected yet (its settings read, its client not made) leaves every kept join and booking
// as it is however often the meetings layer sweeps or asks, and stays unknown to it: a new join through the meetings
// routes is answered unavailable. Once the bot connects, the password meeting it was in resumes with its password and
// the booking ahead is kept, once (real Postgres, the real meeting service).
func TestABotConnectedLateResumesThePasswordMeetingAndKeepsTheBookings(t *testing.T) {
	world := newJoinE2EWorld(t)
	next := world.api.extra
	world.api.mu.Lock()
	world.api.extra = func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		if r.Method == http.MethodPost && r.URL.Path == "/open-apis/vc/v1/bots/join" {
			var in map[string]any
			_ = json.Unmarshal(body, &in)
			ident, _ := in["join_identify"].(map[string]any)
			if ident["meeting_no"] == "123456789" && in["password"] != "2468" {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 121009, "msg": "password required"})
				return true
			}
		}
		return next(w, r, body)
	}
	world.api.mu.Unlock()
	world.meetings.start("123456789")

	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	before := newJoinE2EHub(t, world.database, world.dir, world.api, world.layer, true)
	layer := before.w.h.meetings()
	layer.SetClock(func() time.Time { return now })
	code, out := before.do(t, "POST", "/api/v1/meetings/lark/join", `{"meeting_no":"123 456 789","password":"2468"}`)
	if code != http.StatusOK || out["state"] != "joined" {
		t.Fatalf("the password meeting: %d %v", code, out)
	}
	id := out["recording_id"].(string)
	if _, err := layer.Book(t.Context(), meetings.OwnerBooking(meetingwire.MeetingBookingRequest{
		Provider: "feishu", Input: "555 666 777", Start: now.Add(2 * time.Hour),
	})); err != nil {
		t.Fatal(err)
	}
	if kept := keptJoinsRaw(t, world.database); len(kept) != 1 {
		t.Fatalf("kept joins before the restart: %v, want the password meeting's", kept)
	}
	before.stop()

	// The restart reads the bot's settings but cannot open its secret: no client.
	h := newTestManager(t)
	h.cfg.dir, h.opts.Dir = world.dir, world.dir
	h.secret = secretkey.NewWithFallback(filepath.Join(t.TempDir(), "another-secret.key"))
	h.store = world.database
	h.opts.RecordingCapture = world.layer.Capture
	_ = withAssistant(h)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.startBots(ctx)
	h.larkMeetingStart(ctx)
	after := h.meetings()
	after.SetClock(func() time.Time { return now.Add(5 * time.Minute) })
	routes := http.NewServeMux()
	h.meetingsRoutes(routes)
	h.larkMeetingJoinRoutes(routes)
	hub := &joinE2EHub{w: &botWorld{h: h, ctx: ctx}, stop: cancel, routes: routes}

	p := h.larkMeeting().MeetingProvider()
	if b := p.Binding(); b.State != meetingwire.BindingUnknown {
		t.Fatalf("binding with the bot not connected = %+v, want unknown", b)
	}
	if held := p.Holds(t.Context(), meetingwire.MeetingJoinID(id)); held != meetingwire.HoldUnknown {
		t.Fatalf("the password meeting's hold with the bot not connected = %s, want unknown", held)
	}
	after.Sweep(t.Context())
	after.Sweep(t.Context())
	if _, ok := h.larkMeeting().JoinStatus(t.Context(), "any-id"); ok {
		t.Fatal("a join's status is known with the bot not connected")
	}
	if kept := keptJoinsRaw(t, world.database); len(kept) != 1 {
		t.Fatalf("kept joins with the bot not connected: %v, want the password meeting's", kept)
	}
	if code, out := hub.do(t, "POST", "/api/v1/meetings/join", `{"provider":"feishu","input":"999 888 777"}`); code != http.StatusServiceUnavailable {
		t.Fatalf("a join with the bot not connected: %d %v, want 503", code, out)
	}

	h.secret = secretkey.NewWithFallback(filepath.Join(world.dir, "secret.key"))
	h.restartBot()
	waitCtx, waitCancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer waitCancel()
	if !h.larkMeeting().WaitRestored(waitCtx) {
		t.Fatal("the bot connected and nothing was restored")
	}
	if b := p.Binding(); b.State != meetingwire.BindingReady {
		t.Fatalf("binding once connected = %+v, want ready", b)
	}
	if held := p.Holds(t.Context(), meetingwire.MeetingJoinID(id)); held != meetingwire.HoldInMeeting {
		t.Fatalf("the password meeting once connected = %s, want in the meeting", held)
	}
	after.Sweep(t.Context())
	got, err := after.Bookings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Bookings) != 1 || got.Bookings[0].MeetingDisplay != "555 666 777" {
		t.Fatalf("bookings once connected = %+v, want the one ahead, once", got.Bookings)
	}
}
