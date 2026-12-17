package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/meetingwire"
	"github.com/nwverse/persona/server/internal/recordinghost"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// A meeting's card goes only to the owner the bot joined it for, and none is posted for a pick revoked while the bot
// was let in: whatever changes while the card's snapshot is read (the call that takes time right before the card is
// sent), the card is asked for right before it is sent (real Postgres, the real meeting service).
func TestAMeetingsCardGoesOnlyToTheOwnerItWasJoinedFor(t *testing.T) {
	join := func(t *testing.T, p meetingwire.Provider, b meetingwire.Binding, id, title string) chan error {
		done := make(chan error, 1)
		go func() {
			_, err := p.Join(t.Context(), meetingwire.JoinOrder{Account: b.Account, Gen: b.Gen, JoinID: meetingwire.MeetingJoinID(id),
				Meeting: "123456789", Title: title, Background: true})
			done <- err
		}()
		return done
	}
	left := func(t *testing.T, world *joinE2EWorld, done chan error) {
		t.Helper()
		if err := <-done; !errors.Is(err, meetingwire.ErrAccountChanged) {
			t.Fatalf("the revoked join answered %v, want ErrAccountChanged", err)
		}
		eventually(t, 5*time.Second, "the bot leaves", func() bool { return callsTo(world.api, "POST /open-apis/vc/v1/bots/leave") >= 1 })
	}

	t.Run("joining switched off and on while the card's snapshot is read: no card", func(t *testing.T) {
		world := newJoinE2EWorld(t)
		layer := &snapshotsPaused{Layer: world.layer}
		snap := layer.pause(1)
		hub := newJoinE2EHub(t, world.database, world.dir, world.api, layer, true)
		p := hub.w.h.larkMeeting().MeetingProvider()
		before := len(sentToOwner(world.api))
		world.meetings.start("123456789")
		done := join(t, p, p.Binding(), "55555555-5555-4555-8555-555555555555", "Board")
		snap.reached()
		switchJoining(t, hub.w, false)
		switchJoining(t, hub.w, true)
		snap.release()
		left(t, world, done)
		if sent := sentToOwner(world.api)[before:]; len(sent) != 0 {
			t.Fatalf("cards posted for a revoked pick: %q", sent)
		}
	})

	t.Run("the owner changed while the card's snapshot is read: nothing to the new owner", func(t *testing.T) {
		world := newJoinE2EWorld(t)
		layer := &snapshotsPaused{Layer: world.layer}
		snap := layer.pause(1)
		hub := newJoinE2EHub(t, world.database, world.dir, world.api, layer, true)
		p := hub.w.h.larkMeeting().MeetingProvider()
		before := len(sentPayloads(world.api))
		world.meetings.start("123456789")
		done := join(t, p, p.Binding(), "66666666-6666-4666-8666-666666666666", "Private review")
		snap.reached()
		if err := hub.w.h.unpairBot(t.Context()); err != nil {
			t.Fatal(err)
		}
		pairAnother(t, hub.w, "ou_other")
		eventually(t, 5*time.Second, "the other owner paired", func() bool {
			b := p.Binding()
			return b.State == meetingwire.BindingReady && b.Account == "ou_other"
		})
		snap.release()
		left(t, world, done)
		for _, m := range sentPayloads(world.api)[before:] {
			if m["receive_id"] == "ou_other" && m["msg_type"] == "interactive" {
				t.Fatalf("the meeting's card went to the owner paired since: %v", m)
			}
		}
	})

	t.Run("switched off while the card is sent, on again before the session ends: no ended card", func(t *testing.T) {
		world := newJoinE2EWorld(t)
		layer := &snapshotsPaused{Layer: world.layer}
		first, ended := layer.pause(1), layer.pause(2)
		hub := newJoinE2EHub(t, world.database, world.dir, world.api, layer, true)
		p := hub.w.h.larkMeeting().MeetingProvider()
		before := len(sentToOwner(world.api))
		world.meetings.start("123456789")
		done := join(t, p, p.Binding(), "66666666-6666-4666-8666-666666666667", "Planning")
		first.reached()
		switchJoining(t, hub.w, false) // the recording card finds joining off: none is posted
		first.release()
		ended.reached() // the session ends for the revoked pick: its last card would say ended
		switchJoining(t, hub.w, true)
		ended.release()
		left(t, world, done)
		if sent := sentToOwner(world.api)[before:]; len(sent) != 0 {
			t.Fatalf("a card posted for a pick that never had one: %q", sent)
		}
	})
}

// pairAnother pairs the bot with owner (their open id) and turns joining meetings on for them.
func pairAnother(t *testing.T, w *botWorld, owner string) {
	t.Helper()
	code, out := w.do(t, "POST", "/api/v1/bots/feishu/pair", "")
	pairing, _ := out["pairing"].(map[string]any)
	if code != http.StatusOK || pairing == nil {
		t.Fatalf("pairing: %d %v", code, out)
	}
	if _, err := w.h.botEvent(w.ctx, botMessageEvent("om_pair_"+owner, owner, "text", textContent(pairing["code"].(string)), nil)); err != nil {
		t.Fatal(err)
	}
	handled(w)
	if code, out := w.do(t, "PUT", "/api/v1/bots/feishu", `{"features":{"meetings":true}}`); code != http.StatusOK {
		t.Fatalf("joining on for %s: %d %v", owner, code, out)
	}
}

// snapshotsPaused is the recordings layer whose nth live snapshot read waits (pause) until the test releases it.
type snapshotsPaused struct {
	recordinghost.Layer
	mu     sync.Mutex
	n      int
	pauses map[int]*snapshotPause
}

// snapshotPause is one paused snapshot read: reached once it waits, release lets it go on.
type snapshotPause struct {
	hit, go_ chan struct{}
}

func (p *snapshotPause) reached() { <-p.hit }
func (p *snapshotPause) release() { close(p.go_) }

func (l *snapshotsPaused) pause(nth int) *snapshotPause {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pauses == nil {
		l.pauses = map[int]*snapshotPause{}
	}
	p := &snapshotPause{hit: make(chan struct{}), go_: make(chan struct{})}
	l.pauses[nth] = p
	return p
}

func (l *snapshotsPaused) Capture() recordinghost.Capture {
	return snapshotPausedCapture{Capture: l.Layer.Capture(), l: l}
}

type snapshotPausedCapture struct {
	recordinghost.Capture
	l *snapshotsPaused
}

func (c snapshotPausedCapture) LiveSnapshot(ctx context.Context, id string) (recordingwire.CaptureLiveSnapshot, error) {
	c.l.mu.Lock()
	c.l.n++
	p := c.l.pauses[c.l.n]
	c.l.mu.Unlock()
	if p != nil {
		close(p.hit)
		<-p.go_
	}
	return c.Capture.LiveSnapshot(ctx, id)
}

// sentPayloads are the messages the bot sent anyone so far, as their bodies.
func sentPayloads(api *fakeOpenAPI) []map[string]any {
	var out []map[string]any
	for _, c := range sentToOwner(api) {
		m := map[string]any{}
		if i := strings.IndexByte(c, '{'); i >= 0 && json.Unmarshal([]byte(c[i:]), &m) == nil {
			out = append(out, m)
		}
	}
	return out
}

// The minutes of a meeting go only to the owner it was recorded for, without a restart too: Alice's pick is revoked
// while its card's snapshot is read (she unpaired), so no card of it was ever posted; Bob pairs, and the minutes of
// Alice's recording are ready. They are Alice's, as its capture keeps it, and Bob is told nothing (real Postgres, the
// real meeting service).
func TestAMeetingsMinutesGoOnlyToTheOwnerItWasRecordedFor(t *testing.T) {
	world := newJoinE2EWorld(t)
	layer := &snapshotsPaused{Layer: world.layer}
	first := layer.pause(1)
	hub := newJoinE2EHub(t, world.database, world.dir, world.api, layer, true)
	defer hub.stop()
	p := hub.w.h.larkMeeting().MeetingProvider()
	eventually(t, 5*time.Second, "the provider ready for Alice", func() bool {
		return p.Binding().State == meetingwire.BindingReady
	})
	b := p.Binding()

	const recID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1"
	world.meetings.start("123456789")
	joined := make(chan error, 1)
	go func() {
		_, err := p.Join(t.Context(), meetingwire.JoinOrder{Account: b.Account, Gen: b.Gen, JoinID: recID,
			Meeting: "123456789", Title: "Alice's planning", Background: true})
		joined <- err
	}()
	first.reached()
	if err := hub.w.h.unpairBot(t.Context()); err != nil {
		t.Fatal(err)
	}
	first.release()
	if err := <-joined; !errors.Is(err, meetingwire.ErrAccountChanged) {
		t.Fatalf("Alice's pick after she unpaired: %v, want ErrAccountChanged", err)
	}
	eventually(t, 5*time.Second, "the bot left", func() bool {
		return callsTo(world.api, "POST /open-apis/vc/v1/bots/leave") >= 1
	})

	sent := len(sentPayloads(world.api))
	pairAnother(t, hub.w, "ou_bob")
	eventually(t, 5*time.Second, "the provider ready for Bob", func() bool {
		b := p.Binding()
		return b.State == meetingwire.BindingReady && b.Account == "ou_bob"
	})
	minutes, ok := hub.w.h.larkMeeting().(interface {
		OnMinutesReady(context.Context, recordingwire.Recording, recordingwire.Minutes) bool
	})
	if !ok {
		t.Fatalf("%T takes no minutes", hub.w.h.larkMeeting())
	}
	minutes.OnMinutesReady(t.Context(), recordingwire.Recording{ID: recID, Device: recordingwire.DeviceLark, Title: "Alice's planning"},
		recordingwire.Minutes{Version: 1, Title: "Alice's planning", Overview: &recordingwire.MinutesOverview{Headline: "Alice's numbers"}})
	for _, m := range sentPayloads(world.api)[sent:] {
		if m["msg_type"] == "interactive" {
			t.Fatalf("a card of Alice's meeting went out after Bob paired: %v", m)
		}
	}
}

// A meeting the bot was in before a restart resumes for the owner its capture keeps, never the one paired as it
// resumes: Alice's meeting had no card yet (Feishu refused it), the restart cannot list the recordings at first, and
// meanwhile Alice unpairs and Bob pairs; the meeting resumes and Bob is shown nothing of it (real Postgres, the real
// meeting service).
func TestAMeetingResumedAfterARestartTellsOnlyItsOwnOwner(t *testing.T) {
	world := newJoinE2EWorld(t)
	var refuse atomic.Bool
	refuse.Store(true)
	next := world.api.extra
	world.api.mu.Lock()
	world.api.extra = func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		if r.Method == http.MethodPost && r.URL.Path == "/open-apis/im/v1/messages" && strings.Contains(string(body), `"interactive"`) && refuse.Load() {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 230001, "msg": "cannot send the card now"})
			return true
		}
		return next(w, r, body)
	}
	world.api.mu.Unlock()

	before := newJoinE2EHub(t, world.database, world.dir, world.api, world.layer, true)
	world.meetings.start("123456789")
	if code, out := before.do(t, "POST", "/api/v1/meetings/lark/join", `{"meeting_no":"123 456 789"}`); code != http.StatusOK || out["state"] != "joined" {
		t.Fatalf("Alice's pick: %d %v", code, out)
	}
	before.stop() // the recording goes on, as kept
	refuse.Store(false)

	actives := &activesHeld{Layer: world.layer, hit: make(chan struct{}), go_: make(chan struct{})}
	actives.fail.Store(true)
	hub := restartOverUnreadyOn(t, world, world.database, actives)
	defer hub.stop()
	<-actives.hit // the restart lists the recordings going on
	if err := hub.w.h.unpairBot(t.Context()); err != nil {
		t.Fatal(err)
	}
	sent := len(sentPayloads(world.api))
	pairAnother(t, hub.w, "ou_bob")
	eventually(t, 5*time.Second, "Bob paired with joining on", func() bool { return hub.w.h.larkMeetingJoinOn() })
	close(actives.go_)
	eventually(t, 5*time.Second, "the first listing failed", func() bool { return actives.failed.Load() })
	actives.fail.Store(false)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if !hub.w.h.larkMeeting().WaitRestored(ctx) {
		t.Fatal("the restart never restored")
	}
	eventually(t, 5*time.Second, "the meeting resumed", func() bool {
		return callsTo(world.api, "POST /open-apis/vc/v1/bots/join") >= 2
	})
	for _, m := range sentPayloads(world.api)[sent:] {
		if m["receive_id"] == "ou_bob" {
			t.Fatalf("Bob was shown Alice's meeting: %v", m)
		}
	}
}

// activesHeld is a recordings layer whose first listing of the recordings going on waits at hit until go_, and fails
// while fail is set.
type activesHeld struct {
	recordinghost.Layer
	fail   atomic.Bool
	failed atomic.Bool
	hit    chan struct{}
	go_    chan struct{}
	held   atomic.Bool
}

func (l *activesHeld) Capture() recordinghost.Capture {
	return activesHeldCapture{Capture: l.Layer.Capture(), l: l}
}

type activesHeldCapture struct {
	recordinghost.Capture
	l *activesHeld
}

func (c activesHeldCapture) ActiveCaptures(ctx context.Context, kind recordingwire.CaptureKind) ([]recordingwire.ActiveCapture, error) {
	if c.l.held.CompareAndSwap(false, true) {
		close(c.l.hit)
		<-c.l.go_
	}
	if c.l.fail.Load() {
		c.l.failed.Store(true)
		return nil, errors.New("the recordings going on cannot be listed now")
	}
	return c.Capture.ActiveCaptures(ctx, kind)
}

// A join that cannot list the recordings going on cannot tell whose the meeting's recording is: Alice's meeting went
// on past a restart with its card refused, Alice unpaired and Bob paired, and Bob invites the bot into the same
// meeting while the listing fails. The bot leaves rather than take Alice's recording for Bob's: Bob is shown nothing of
// it and the recording keeps Alice as its owner and no card of Bob's. Invited again once the listing works, the bot
// goes on with Alice's recording, still showing Bob nothing (real Postgres, the real meeting service).
func TestAJoinThatCannotListTheRecordingsGoingOnShowsTheNewOwnerNothing(t *testing.T) {
	world := newJoinE2EWorld(t)
	var refuse atomic.Bool
	refuse.Store(true)
	next := world.api.extra
	world.api.mu.Lock()
	world.api.extra = func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		if r.Method == http.MethodPost && r.URL.Path == "/open-apis/im/v1/messages" && strings.Contains(string(body), `"interactive"`) && refuse.Load() {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 230001, "msg": "cannot send the card now"})
			return true
		}
		return next(w, r, body)
	}
	world.api.mu.Unlock()

	before := newJoinE2EHub(t, world.database, world.dir, world.api, world.layer, true)
	world.meetings.start("123456789")
	before.w.h.larkMeeting().OnInvite(t.Context(), larkmeetingwire.Invite{MeetingNo: "123456789", InviterOpenID: "ou_me", Topic: "Planning"})
	var id string
	eventually(t, 5*time.Second, "Alice's recording goes on", func() bool {
		actives, err := world.layer.Capture().ActiveCaptures(t.Context(), recordingwire.CaptureKindLark)
		if err != nil || len(actives) != 1 {
			return false
		}
		id = string(actives[0].ID)
		return actives[0].Capture.Owner == "ou_me"
	})
	before.stop() // the recording goes on, as kept
	refuse.Store(false)

	listed := make(chan struct{})
	close(listed)
	actives := &activesHeld{Layer: world.layer, hit: make(chan struct{}), go_: listed}
	actives.fail.Store(true)
	hub := restartOverUnreadyOn(t, world, world.database, actives)
	defer hub.stop()
	if err := hub.w.h.unpairBot(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if !hub.w.h.larkMeeting().WaitRestored(ctx) {
		t.Fatal("the restart never restored")
	}
	sent := len(sentPayloads(world.api))
	pairAnother(t, hub.w, "ou_bob")
	eventually(t, 5*time.Second, "Bob paired with joining on", func() bool { return hub.w.h.larkMeetingJoinOn() })

	hub.w.h.larkMeeting().OnInvite(t.Context(), larkmeetingwire.Invite{MeetingNo: "123456789", InviterOpenID: "ou_bob"})
	if joins, leaves := callsTo(world.api, "POST /open-apis/vc/v1/bots/join"), callsTo(world.api, "POST /open-apis/vc/v1/bots/leave"); joins != 2 || leaves != 1 {
		t.Fatalf("Bob's invite with the recordings unlisted: %d joins, %d leaves; want the bot in and out again", joins, leaves)
	}
	actives.fail.Store(false)
	hub.w.h.larkMeeting().OnInvite(t.Context(), larkmeetingwire.Invite{MeetingNo: "123456789", InviterOpenID: "ou_bob"})
	if joins := callsTo(world.api, "POST /open-apis/vc/v1/bots/join"); joins != 3 {
		t.Fatalf("invited again once the listing works: %d joins, want 3", joins)
	}
	snap, err := world.layer.Capture().LiveSnapshot(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Owner != "ou_me" || snap.CardMessageID != "" || snap.CardChatID != "" {
		t.Fatalf("Alice's recording keeps owner %q, card %q in chat %q; want ou_me and no card", snap.Owner, snap.CardMessageID, snap.CardChatID)
	}
	for _, m := range sentPayloads(world.api)[sent:] {
		if m["receive_id"] == "ou_bob" {
			t.Fatalf("Bob was shown Alice's meeting: %v", m)
		}
	}
}
