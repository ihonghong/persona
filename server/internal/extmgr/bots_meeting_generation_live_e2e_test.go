package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/meetingwire"
	"github.com/nwverse/persona/server/internal/secretkey"
)

// Every action of the bot's joins (asking Feishu, keeping what it let the bot into, telling the owner, stopping and
// dropping waits) is checked against the joining generation as it is at that moment, with the real meeting service on
// Postgres: a switch-off, or off and on again, revokes what was asked before, and nothing else.

// botWriteFailStore is the manager's store whose writes of the bot's settings fail on demand.
type botWriteFailStore struct {
	*flakyJoinsStore
	failBotWrite atomic.Bool
}

func (s *botWriteFailStore) PutSetting(ctx context.Context, key string, v any) error {
	if key == botSettingsKey && s.failBotWrite.Load() {
		return errors.New("the bot's settings cannot be written now")
	}
	return s.flakyJoinsStore.PutSetting(ctx, key, v)
}

// restartOver is a manager over store on the world's database, as the first run (newJoinE2EHub) left it: paired, with
// joining meetings on.
func restartOver(t *testing.T, world *joinE2EWorld, store Store, opts ...func(*Manager)) *joinE2EHub {
	t.Helper()
	h := newTestManager(t)
	for _, o := range opts {
		o(h)
	}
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
	eventually(t, 5*time.Second, "provider ready", func() bool {
		return h.larkMeeting().MeetingProvider().Binding().State == meetingwire.BindingReady
	})
	return &joinE2EHub{w: w, stop: cancel, routes: routes}
}

// sentToOwner are the messages the bot sent anyone so far.
func sentToOwner(api *fakeOpenAPI) []string {
	api.mu.Lock()
	defer api.mu.Unlock()
	var out []string
	for _, c := range api.calls {
		if strings.HasPrefix(c, "POST /open-apis/im/v1/messages") {
			out = append(out, c)
		}
	}
	return out
}

// handled waits for the bot's chat to have handled every message it took so far.
func handled(w *botWorld) {
	w.h.bots.mu.Lock()
	done := w.h.bots.line
	w.h.bots.mu.Unlock()
	if done != nil {
		<-done
	}
}

// A booked meeting's hand-over that Feishu lets in while joining is turned off and on again: the bot leaves before
// anything of the meeting is recorded or posted, the hand-over answers that its account changed, and the owner is told
// nothing (no failure, no recording card).
func TestARevokedHandOverTellsTheOwnerNothing(t *testing.T) {
	world := newJoinE2EWorld(t)
	hub := newJoinE2EHub(t, world.database, world.dir, world.api, world.layer, true)
	p := hub.w.h.larkMeeting().MeetingProvider()
	eventually(t, 5*time.Second, "provider ready", func() bool { return p.Binding().State == meetingwire.BindingReady })
	bd := p.Binding()
	before := len(sentToOwner(world.api))

	world.meetings.start("123456789")
	gate, asked := make(chan struct{}), make(chan struct{})
	world.meetings.mu.Lock()
	world.meetings.gate, world.meetings.asked = gate, asked
	world.meetings.mu.Unlock()
	type answer struct {
		j   meetingwire.MeetingJoin
		err error
	}
	done := make(chan answer, 1)
	go func() {
		j, err := p.Join(t.Context(), meetingwire.JoinOrder{Account: bd.Account, Gen: bd.Gen, JoinID: "11111111-1111-4111-8111-111111111111",
			Meeting: "123456789", Title: "Weekly Sync", Background: true})
		done <- answer{j, err}
	}()
	<-asked // Feishu is asked
	switchJoining(t, hub.w, false)
	switchJoining(t, hub.w, true)
	close(gate) // and lets the bot in
	got := <-done

	if sent := sentToOwner(world.api)[before:]; len(sent) != 0 {
		t.Fatalf("a hand-over revoked while Feishu was asked told the owner: %+v %q", got, sent)
	}
	if !errors.Is(got.err, meetingwire.ErrAccountChanged) {
		t.Fatalf("a hand-over revoked while Feishu was asked answered %+v, want ErrAccountChanged", got)
	}
	if held := p.Holds(t.Context(), "11111111-1111-4111-8111-111111111111"); held != meetingwire.HoldNone {
		t.Fatalf("the bot stays in a meeting revoked while it was let in: %s", held)
	}
}

// Joining turned off while the bot stays paired: nothing is told to the owner on its channel any more.
func TestNoWordToTheOwnerWhileJoiningIsOff(t *testing.T) {
	world := newJoinE2EWorld(t)
	hub := newJoinE2EHub(t, world.database, world.dir, world.api, world.layer, true)
	p := hub.w.h.larkMeeting().MeetingProvider()
	eventually(t, 5*time.Second, "provider ready", func() bool { return p.Binding().State == meetingwire.BindingReady })
	owner := p.Binding().Account
	switchJoining(t, hub.w, false)
	before := len(sentToOwner(world.api))
	err := p.TellOwner(t.Context(), owner, "Persona skipped “Standup”: it overlaps “Other”.", "notice-key")
	if sent := sentToOwner(world.api)[before:]; err == nil || len(sent) != 0 {
		t.Fatalf("told the owner while joining is off: err=%v sent=%q", err, sent)
	}
	if !errors.Is(err, meetingwire.ErrOff) {
		t.Fatalf("TellOwner while joining is off = %v, want ErrOff", err)
	}
}

// The clean-up of a switch-off (or of an owner leaving) that runs late, after joining was turned on again (or the owner
// paired again) and a new wait was asked for, ends and drops only what that revoked: the new wait goes on, kept in
// Postgres.
func TestALateCleanUpNeverEndsANewerWait(t *testing.T) {
	for _, tc := range []struct {
		name    string
		revoke  func(t *testing.T, w *botWorld)
		cleanUp func(ctx context.Context, w *botWorld)
	}{
		{"switched off and on", func(t *testing.T, w *botWorld) {
			switchJoining(t, w, false)
			switchJoining(t, w, true)
		}, func(ctx context.Context, w *botWorld) { w.h.larkMeeting().StopWaits(ctx) }},
		{"unpaired and paired again", func(t *testing.T, w *botWorld) {
			if err := w.h.unpairBot(t.Context()); err != nil {
				t.Fatal(err)
			}
			code, out := w.do(t, "POST", "/api/v1/bots/feishu/pair", "")
			pairing, _ := out["pairing"].(map[string]any)
			if code != http.StatusOK || pairing == nil {
				t.Fatalf("pair: %d %v", code, out)
			}
			if _, err := w.h.botEvent(w.ctx, botMessageEvent("om_pair_again", "ou_me", "text", textContent(pairing["code"].(string)), nil)); err != nil {
				t.Fatal(err)
			}
			handled(w)
		}, func(ctx context.Context, w *botWorld) { w.h.larkMeeting().ForgetOwner(ctx) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			world := newJoinE2EWorld(t)
			hub := newJoinE2EHub(t, world.database, world.dir, world.api, world.layer, true)
			p := hub.w.h.larkMeeting().MeetingProvider()
			eventually(t, 5*time.Second, "provider ready", func() bool { return p.Binding().State == meetingwire.BindingReady })
			if code, out := hub.do(t, "POST", "/api/v1/meetings/lark/join", `{"meeting_no":"111 111 111"}`); code != http.StatusOK || out["state"] != "waiting" {
				t.Fatalf("first wait: %d %v", code, out)
			}
			tc.revoke(t, hub.w)
			eventually(t, 5*time.Second, "provider ready again", func() bool { return p.Binding().State == meetingwire.BindingReady })
			code, out := hub.do(t, "POST", "/api/v1/meetings/lark/join", `{"meeting_no":"222 222 222"}`)
			if code != http.StatusOK || out["state"] != "waiting" {
				t.Fatalf("new wait: %d %v", code, out)
			}
			id := meetingwire.MeetingJoinID(out["recording_id"].(string))
			tc.cleanUp(t.Context(), hub.w) // the clean-up of the revocation, late
			kept := keptJoinsRaw(t, world.database)
			if held := p.Holds(t.Context(), id); held != meetingwire.HoldWaiting || len(kept) != 1 || kept[0]["meeting_no"] != "222222222" {
				t.Fatalf("a late clean-up ended the newer wait: held=%s kept=%v", held, kept)
			}
		})
	}
}

// A pairing whose write fails leaves the joining generation as it was kept: memory and Postgres never part.
func TestAPairingThatCouldNotBeSavedKeepsTheGenerationAsKept(t *testing.T) {
	world := newJoinE2EWorld(t)
	newJoinE2EHub(t, world.database, world.dir, world.api, world.layer, true).stop()
	store := &botWriteFailStore{flakyJoinsStore: &flakyJoinsStore{DB: world.database}}
	hub := restartOver(t, world, store)
	h, w := hub.w.h, hub.w
	if err := h.unpairBot(t.Context()); err != nil {
		t.Fatalf("unpair: %v", err)
	}
	code, out := w.do(t, "POST", "/api/v1/bots/feishu/pair", "")
	pairing, _ := out["pairing"].(map[string]any)
	if code != http.StatusOK || pairing == nil {
		t.Fatalf("pair: %d %v", code, out)
	}
	store.failBotWrite.Store(true)
	if _, err := h.botEvent(w.ctx, botMessageEvent("om_pair_fail", "ou_me", "text", textContent(pairing["code"].(string)), nil)); err != nil {
		t.Fatal(err)
	}
	handled(w) // the pairing was tried, and its write failed
	store.failBotWrite.Store(false)

	var kept FeishuBotSettings
	if found, err := world.database.Setting(t.Context(), botSettingsKey, &kept); err != nil || !found {
		t.Fatalf("read the bot's settings: %v %v", found, err)
	}
	if mem := (larkMeetingHost{h}).MeetingJoinGen(); mem != kept.MeetingJoinGen || kept.Owner != nil {
		t.Fatalf("a pairing that was not kept moved the generation: memory=%d Postgres=%d owner=%+v", mem, kept.MeetingJoinGen, kept.Owner)
	}
}

// Moving the bot to another app (its owner goes with it) revokes the meeting bookings at once, as unpairing does.
func TestBotTokenSwitchToAnotherAppRevokesTheBookingsAtOnce(t *testing.T) {
	w, _, _ := newTokenBotWorld(t)
	w.h.meetingsRoutes(w.mux.(*http.ServeMux))
	svc := installFakeMeetingService(w.h)
	w.pair(t)
	svc.provider = routeProvider{start: time.Now().Add(26 * time.Hour).Truncate(time.Second), gen: larkMeetingHost{w.h}.MeetingJoinGen}
	if code, out := w.do(t, "PUT", "/api/v1/bots/feishu", `{"features":{"meetings":true}}`); code != http.StatusOK {
		t.Fatalf("turning joining on: %d %v", code, out)
	}
	start := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	if code, out := w.doAsCaller(t, ownApp, "POST", "/api/v1/meetings/bookings", `{"input":"123456789","start":"`+start+`"}`); code != http.StatusOK {
		t.Fatalf("book: %d %v", code, out)
	}
	if n := keptBookings(t, w); n != 1 {
		t.Fatalf("kept bookings = %d, want 1", n)
	}
	if code, out := w.do(t, "POST", "/api/v1/bots/feishu/token-source", `{"provider":"`+testTokenProvider+`","app_id":"cli_other"}`); code != http.StatusOK {
		t.Fatalf("switch: %d %v", code, out)
	}
	if n := keptBookings(t, w); n != 0 {
		t.Fatalf("a booking outlived its owner moving to another app: %d kept", n)
	}
}

// keptBookings is how many bookings the meetings layer keeps in w's store.
func keptBookings(t *testing.T, w *botWorld) int {
	t.Helper()
	var records []map[string]any
	if _, err := w.h.store.Setting(t.Context(), meetingwire.SettingBookings, &records); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range records {
		if r["kind"] == "booking" {
			n++
		}
	}
	return n
}

// A registration whose owner cannot be kept pairs nobody: the owner, and the joining generation with it, stay as they
// were kept, and finishing it again pairs them.
func TestARegistrationWhoseOwnerCannotBeSavedPairsNobody(t *testing.T) {
	needsLarkModule(t)
	w, _, _ := registerWorldWith(t, &ownerWriteFailStore{botStore: newBotStore()},
		`{"error":"authorization_pending"}`,
		`{"client_id":"cli_new","client_secret":"new-secret","user_info":{"open_id":"ou_me","tenant_brand":"feishu"}}`)
	store := w.h.store.(*ownerWriteFailStore)
	w.bind(t, "")
	w.bind(t, stepRegister) // pending
	store.fail.Store(true)
	if p := w.bind(t, stepRegister); p["done"] == true {
		t.Fatalf("a registration whose owner was not kept is done: %v", p)
	}
	w.h.bots.mu.Lock()
	owner, gen, keptGen := w.h.bots.set.Owner, w.h.bots.set.MeetingJoinGen, w.h.bots.keptGen
	w.h.bots.mu.Unlock()
	if owner != nil || gen != keptGen {
		t.Fatalf("an owner that was not kept is paired: owner=%+v gen=%d kept=%d", owner, gen, keptGen)
	}
	store.fail.Store(false)
	if p := w.bind(t, stepRegister); p["done"] != true {
		t.Fatalf("finishing again: %v", p)
	}
	w.h.bots.mu.Lock()
	owner = w.h.bots.set.Owner
	w.h.bots.mu.Unlock()
	if owner == nil || owner.OpenID != "ou_me" {
		t.Fatalf("finishing again paired %+v", owner)
	}
}

// ownerWriteFailStore fails, on demand, every write of the bot's settings that pairs an owner.
type ownerWriteFailStore struct {
	*botStore
	fail atomic.Bool
}

func (s *ownerWriteFailStore) PutSetting(ctx context.Context, key string, v any) error {
	if key == botSettingsKey && s.fail.Load() {
		raw, _ := json.Marshal(v)
		var set FeishuBotSettings
		if json.Unmarshal(raw, &set) == nil && set.Owner != nil {
			return errors.New("the bot's settings cannot be written now")
		}
	}
	return s.botStore.PutSetting(ctx, key, v)
}
