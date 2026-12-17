package meetingbot

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/modules/lark/feishubot"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// The gate every word to a meeting's owner passes (toOwner) fails closed: only the meeting's own owner, known and
// paired now, with joining on, an owner bot (not a member hub) connected, and the pick that joined it holding.
func TestTheOwnerGateFailsClosed(t *testing.T) {
	yes := func() bool { return true }
	no := func() bool { return false }
	for _, c := range []struct {
		name    string
		owner   string
		admit   func() bool
		setUp   func(h *joinHost)
		allowed bool
	}{
		{name: "the meeting's owner, paired, joining on", owner: "ou_owner", allowed: true},
		{name: "its pick holding", owner: "ou_owner", admit: yes, allowed: true},
		{name: "its pick revoked", owner: "ou_owner", admit: no},
		{name: "whom it is for not known", owner: ""},
		{name: "another owner paired since", owner: "ou_owner", setUp: func(h *joinHost) { h.setOwner("ou_bob") }},
		{name: "joining switched off", owner: "ou_owner", setUp: func(h *joinHost) { h.setOff(true) }},
		{name: "a member hub", owner: "ou_owner", setUp: func(h *joinHost) { h.member = true }},
		{name: "the bot not connected", owner: "ou_owner", setUp: func(h *joinHost) { h.client = nil }},
	} {
		t.Run(c.name, func(t *testing.T) {
			feishu := newJoinFeishu(t)
			host := newJoinHost(t, feishu.fakeFeishuServer, newFakeCapturePort(true), t.Context())
			if c.setUp != nil {
				c.setUp(host)
			}
			svc := NewService(host)
			client, ownerOpenID, _, ok := svc.toOwner(c.owner, c.admit)
			if ok != c.allowed || (ok && (client == nil || ownerOpenID != c.owner)) {
				t.Fatalf("toOwner(%q) = %v, %q, %v; want allowed %v", c.owner, client != nil, ownerOpenID, ok, c.allowed)
			}
		})
	}
}

// An answer to a caption and the card asking the owner to authorize go to the meeting's own owner only while joining
// is on and the pick that joined it holds: switched off, or a pick revoked before the bot was let in for good, nothing
// is sent (the same session sends both once they may go).
func TestNoCaptionAnswerOrGrantCardWhileJoiningIsOffOrThePickIsRevoked(t *testing.T) {
	type word struct {
		name string
		send func(sess *session, capPort *askingCapture, id string)
	}
	for _, w := range []word{
		{"the answer to a caption", func(sess *session, capPort *askingCapture, id string) {
			sess.askCaption(t.Context(), capPort, id, addressedCaption{key: "k-" + id, speaker: "Sam", text: "Persona, sum it up?", at: 1})
		}},
		{"the card asking the owner to authorize", func(sess *session, _ *askingCapture, id string) {
			sess.sendOwnerGrantCard(t.Context(), id, "https://example.test/grant")
		}},
	} {
		t.Run(w.name, func(t *testing.T) {
			feishu := newJoinFeishu(t)
			capPort := &askingCapture{fakeCapturePort: newFakeCapturePort(true)}
			host := newJoinHost(t, feishu.fakeFeishuServer, capPort.fakeCapturePort, t.Context())
			svc := NewService(host)
			var holds atomic.Bool
			sent := func(sess *session, id string) int {
				before := len(feishu.sentCardsSnapshot())
				w.send(sess, capPort, id)
				return len(feishu.sentCardsSnapshot()) - before
			}

			off := newSession(svc, feishu.client(), capPort, "111222333", "m_off", "Board")
			off.recordingID = "rec-off"
			off.forOwner("ou_owner", nil)
			host.setOff(true)
			if n := sent(off, "rec-off"); n != 0 {
				t.Errorf("joining off: %d sent", n)
			}
			host.setOff(false)
			if n := sent(off, "rec-off-on"); n != 1 {
				t.Errorf("joining on again: %d sent, want 1", n)
			}

			revoked := newSession(svc, feishu.client(), capPort, "111222334", "m_revoked", "Board")
			revoked.recordingID = "rec-revoked"
			revoked.forOwner("ou_owner", holds.Load) // a pick not let in for good yet, revoked
			if n := sent(revoked, "rec-revoked"); n != 0 {
				t.Errorf("its pick revoked: %d sent", n)
			}
			holds.Store(true)
			if n := sent(revoked, "rec-revoked-holding"); n != 1 {
				t.Errorf("its pick holding: %d sent, want 1", n)
			}

			another := newSession(svc, feishu.client(), capPort, "111222335", "m_alice", "Board")
			another.recordingID = "rec-alice"
			another.forOwner("ou_alice", nil) // Alice's meeting; the owner paired now is ou_owner
			if n := sent(another, "rec-alice"); n != 0 {
				t.Errorf("another owner's meeting: %d sent", n)
			}
			unknown := newSession(svc, feishu.client(), capPort, "111222336", "m_unknown", "Board")
			unknown.recordingID = "rec-unknown"
			if n := sent(unknown, "rec-unknown"); n != 0 {
				t.Errorf("a meeting whose owner is not known: %d sent", n)
			}
		})
	}
}

// The minutes card goes to the owner the meeting's capture keeps, read with the recording (or its snapshot), never to
// the owner paired now for a recording whose owner is not known or is another; the generic minutes notice stays
// suppressed either way.
func TestTheMinutesGoOnlyToTheOwnerTheCaptureKeeps(t *testing.T) {
	for _, c := range []struct {
		name     string
		conv     recordingwire.CaptureOwnerID // the recording's capture, as read with it
		snapshot recordingwire.CaptureOwnerID // the capture as its snapshot reads it
		sent     bool
	}{
		{name: "kept with the recording", conv: "ou_owner", sent: true},
		{name: "kept, read from the snapshot", snapshot: "ou_owner", sent: true},
		{name: "not known", sent: false},
		{name: "another owner's", conv: "ou_alice", snapshot: "ou_alice", sent: false},
	} {
		t.Run(c.name, func(t *testing.T) {
			feishu := newJoinFeishu(t)
			capPort := newFakeCapturePort(true)
			const id = "77777777-7777-4777-8777-777777777777"
			if c.snapshot != "" {
				capPort.owners[id] = c.snapshot
			}
			host := newJoinHost(t, feishu.fakeFeishuServer, capPort, t.Context())
			svc := NewService(host)
			rec := recordingwire.Recording{ID: id, Device: recordingwire.DeviceLark, Title: "Planning",
				Conv: &recordingwire.Meeting{Capture: &recordingwire.MeetingCapture{Kind: recordingwire.CaptureKindLark, Owner: c.conv}}}
			if !svc.OnMinutesReady(t.Context(), rec, recordingwire.Minutes{Version: 1, Title: "Planning"}) {
				t.Fatal("OnMinutesReady did not take a meeting's minutes: the generic notice would go out")
			}
			if got := len(feishu.sentCardsSnapshot()); (got == 1) != c.sent || got > 1 {
				t.Fatalf("minutes cards sent %d, want sent %v", got, c.sent)
			}
		})
	}
}

// Whom a meeting is for is fixed when its session is made and kept in its capture once the meeting is theirs for good:
// an invite's (or a recovery's) at once, a pick's once the bot was let in, never a pick's revoked before; a recording
// going on keeps its own (none known stays none), whoever joins it.
func TestACaptureKeepsWhomItsMeetingIsForOnceItIsTheirs(t *testing.T) {
	feishu := newJoinFeishu(t)
	capPort := newFakeCapturePort(true)
	svc := NewService(newJoinHost(t, feishu.fakeFeishuServer, capPort, t.Context()))
	upload := func(sess *session) recordingwire.CaptureOwnerID {
		sess.mu.Lock()
		defer sess.mu.Unlock()
		return sess.buildUploadLocked(svc.clock(), false).Capture.Owner
	}

	invite := newSession(svc, feishu.client(), capPort, "111", "m1", "Invite")
	invite.forOwner("ou_owner", nil)
	if got := upload(invite); got != "ou_owner" {
		t.Errorf("an invite's capture keeps %q, want ou_owner", got)
	}
	pick := newSession(svc, feishu.client(), capPort, "222", "m2", "Pick")
	pick.forOwner("ou_owner", func() bool { return true })
	if got := upload(pick); got != "" {
		t.Errorf("a pick not let in yet keeps %q, want none", got)
	}
	pick.letIn()
	if got := upload(pick); got != "ou_owner" {
		t.Errorf("a pick let in keeps %q, want ou_owner", got)
	}

	for _, kept := range []recordingwire.CaptureOwnerID{"ou_alice", ""} {
		going := newSession(svc, feishu.client(), capPort, "333", "m3", "Going on")
		going.forOwner("ou_owner", nil) // joined now by the owner paired now
		going.mu.Lock()
		going.seedFromActiveLocked(recordingwire.ActiveCapture{ID: "rec-going",
			Capture: recordingwire.MeetingCapture{Kind: recordingwire.CaptureKindLark, Owner: kept}}, "ou_bot_self", "", "")
		going.mu.Unlock()
		if owner, _ := going.cardOwner(); owner != string(kept) {
			t.Errorf("a recording going on that keeps %q is for %q", kept, owner)
		}
	}
}

// A join that cannot read the recordings going on cannot tell whose the meeting's recording is (it may be one begun for
// the owner paired before): the bot leaves at once, records and tells nothing, and joins afresh when asked again. Once
// the read works, a recording going on stays its own owner's: the owner paired now gets no card of it.
func TestAJoinThatCannotReadTheRecordingsGoingOnLeaves(t *testing.T) {
	feishu := newFakeFeishuServer(t)
	capPort := newFakeCapturePort(true)
	runCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	svc := NewService(&fakeHost{t: t, runCtx: runCtx, client: feishu.client(), ownerOpenID: "ou_owner",
		ownerChatID: "oc_owner_dm", botOpenID: "ou_bot_self", enabled: true, cap: capPort})
	svc.SetIntervals(time.Hour, time.Hour)
	id := RecordingID(feishu.joinMeetingID)
	alices := recordingwire.ActiveCapture{ID: recordingwire.ID(id), StartedAt: time.Now().Add(-time.Hour),
		Capture: recordingwire.MeetingCapture{Kind: recordingwire.CaptureKindLark, MeetingID: recordingwire.CaptureMeetingID(feishu.joinMeetingID),
			Owner: "ou_alice"}}
	capPort.mu.Lock()
	capPort.actives[id], capPort.owners[id] = alices, "ou_alice" // begun for Alice, paired before the owner now
	capPort.activesErr = errors.New("recordings unavailable")
	capPort.mu.Unlock()

	svc.OnInvite(runCtx, larkmeetingwire.Invite{MeetingNo: "123123123", CallID: "c_unread", InviterOpenID: "ou_owner"})
	capPort.mu.Lock()
	puts := len(capPort.putIDs)
	capPort.activesErr = nil
	capPort.mu.Unlock()
	if feishu.joinCount() != 1 || feishu.leaveCount() != 1 || puts != 0 || svc.findSession(feishu.joinMeetingID, "") != nil {
		t.Fatalf("a join that cannot read the recordings going on: joins %d, leaves %d, uploads %d, session %v; want it left",
			feishu.joinCount(), feishu.leaveCount(), puts, svc.findSession(feishu.joinMeetingID, "") != nil)
	}

	svc.OnInvite(runCtx, larkmeetingwire.Invite{MeetingNo: "123123123", CallID: "c_read", InviterOpenID: "ou_owner"})
	sess := svc.findSession(feishu.joinMeetingID, "")
	if sess == nil {
		t.Fatal("asked again once the read works, the bot did not join")
	}
	if owner, _ := sess.cardOwner(); owner != "ou_alice" {
		t.Errorf("the recording going on is for %q now, want its own owner ou_alice", owner)
	}
	if n := len(feishu.sentCardsSnapshot()); n != 0 {
		t.Errorf("%d card(s) of Alice's recording went to the owner paired now", n)
	}
	cancel()
	waitCtx, waitCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer waitCancel()
	if err := svc.Wait(waitCtx); err != nil {
		t.Fatal(err)
	}
}

// A session made for the owner paired now that goes on with a recording begun for another owner (one the join did not
// see as going on) is that owner's from its first upload's answer, or failing that from the live snapshot: no card of
// it goes to the owner paired now, and the recording's card is never taken over.
func TestASessionGoingOnWithAnotherOwnersRecordingIsTheirs(t *testing.T) {
	for _, c := range []struct {
		name        string
		noMeeting   bool // the upload's answer does not say whose it is
		noSnapOwner bool // the live snapshot does not say whose it is
	}{
		{name: "only the upload's answer says whose it is", noSnapOwner: true},
		{name: "only the live snapshot says whose it is", noMeeting: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			feishu := newFakeFeishuServer(t)
			capPort := newFakeCapturePort(true)
			runCtx, cancel := context.WithCancel(t.Context())
			defer cancel()
			svc := NewService(&fakeHost{t: t, runCtx: runCtx, client: feishu.client(), ownerOpenID: "ou_owner",
				ownerChatID: "oc_owner_dm", botOpenID: "ou_bot_self", enabled: true, cap: capPort})
			svc.SetIntervals(time.Hour, time.Hour)
			id := RecordingID(feishu.joinMeetingID)
			capPort.mu.Lock()
			capPort.owners[id] = "ou_alice" // kept with the recording; not listed as going on
			capPort.noMeeting, capPort.noSnapOwner = c.noMeeting, c.noSnapOwner
			capPort.mu.Unlock()

			svc.OnInvite(runCtx, larkmeetingwire.Invite{MeetingNo: "123123123", CallID: "c_going", InviterOpenID: "ou_owner"})
			sess := svc.findSession(feishu.joinMeetingID, "")
			if sess == nil {
				t.Fatal("the bot did not join")
			}
			if _, err := sess.syncLiveCard(runCtx, larkmeetingwire.MeetingCardRecording); err != nil {
				t.Fatal(err)
			}
			if owner, _ := sess.cardOwner(); owner != "ou_alice" {
				t.Errorf("the session is for %q, want the recording's own owner ou_alice", owner)
			}
			capPort.mu.Lock()
			cardID := capPort.cardIDs[id]
			capPort.mu.Unlock()
			if n := len(feishu.sentCardsSnapshot()); n != 0 || cardID != "" {
				t.Errorf("Alice's recording: %d card(s) sent to the owner paired now, card id kept %q", n, cardID)
			}
			cancel()
			waitCtx, waitCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer waitCancel()
			if err := svc.Wait(waitCtx); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A room reads a document as the owner (a document shared or linked in its meeting) only for the owner its recording is
// for, through its gate: its session's while it goes on (a pick not let in yet: while the pick holds), else the gate
// for the owner its capture keeps. Never while joining is off or on a member hub (where the bot reads nothing for a
// room), never with the token of the owner paired now for another owner's recording or one whose owner is not known.
// The host is never asked for anyone else's token.
func TestARoomReadsAsTheOwnerOnlyForTheOwnerItsRecordingKeeps(t *testing.T) {
	var userTokenCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		asOwner := r.Header.Get("Authorization") == "Bearer "+testUserToken
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case "/open-apis/docx/v1/documents/doxcnOwnerOnly":
			if asOwner {
				userTokenCalls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"document": map[string]any{"title": "Strategy"}}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 1770032, "msg": "no permission"})
		case "/open-apis/docx/v1/documents/doxcnOwnerOnly/raw_content":
			if asOwner {
				userTokenCalls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"content": "Owner-only content."}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 1770032, "msg": "no permission"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	holds := func() bool { return true }
	revoked := func() bool { return false }
	type going struct { // the recording's session going on
		owner string
		admit func() bool
	}
	for _, c := range []struct {
		name    string
		owner   recordingwire.CaptureOwnerID // whom the room's recording is for, as its capture keeps it
		session *going
		off     bool
		member  bool
		read    bool // the bot reads for the room at all
		asOwner bool
	}{
		{name: "the recording's owner, paired, joining on", owner: "ou_owner", read: true, asOwner: true},
		{name: "joining switched off", owner: "ou_owner", off: true},
		{name: "a member hub", owner: "ou_owner", member: true},
		{name: "another owner's recording", owner: "ou_alice", read: true},
		{name: "a recording whose owner is not known", owner: "", read: true},
		{name: "its session going on, for its owner", owner: "ou_owner", session: &going{owner: "ou_owner"}, read: true, asOwner: true},
		{name: "its pick's session not let in yet, holding", session: &going{owner: "ou_owner", admit: holds}, read: true, asOwner: true},
		{name: "its pick's session not let in yet, revoked", session: &going{owner: "ou_owner", admit: revoked}, read: true},
		{name: "its session going on for another owner than the capture keeps", owner: "ou_alice",
			session: &going{owner: "ou_owner"}, read: true},
		{name: "its session going on, joining switched off", owner: "ou_owner", session: &going{owner: "ou_owner"}, off: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			userTokenCalls.Store(0)
			grant := &fakeGrant{token: testUserToken}
			host := &ownerHost{fakeHost: &fakeHost{t: t, runCtx: t.Context(), client: feishubot.New("cli_test", "secret", srv.URL),
				ownerOpenID: "ou_owner", botOpenID: "ou_bot", enabled: !c.off, member: c.member}, g: grant}
			svc := NewService(host)
			const id = "55555555-5555-4555-8555-555555555555"
			if c.session != nil {
				sess := newSession(svc, host.client, nil, "111222333", "70005", "Board")
				sess.recordingID = id
				sess.forOwner(c.session.owner, c.session.admit)
				svc.mu.Lock()
				svc.byMeetingID["70005"] = sess
				svc.mu.Unlock()
			}
			doc, handled, err := svc.readDocForRoom(t.Context(), recordingwire.CaptureDocRead{URL: srv.URL + "/docx/doxcnOwnerOnly",
				RecordingID: id, Owner: c.owner, AllowOwnerFallback: true})
			if err != nil || handled != c.read {
				t.Fatalf("readDocForRoom: handled %v err %v, want handled %v", handled, err, c.read)
			}
			used := userTokenCalls.Load() != 0 || doc.UsedOwnerToken || doc.Content != ""
			if used != c.asOwner {
				t.Fatalf("read as the owner %v (token calls %d, content %q), want %v", used, userTokenCalls.Load(), doc.Content, c.asOwner)
			}
			grant.mu.Lock()
			others := grant.othersAsked
			grant.mu.Unlock()
			if others != 0 {
				t.Fatalf("the host was asked %d time(s) for another owner's token", others)
			}
		})
	}
}

// Every use of the owner's authorization for a meeting, and every word to them about it, holds to the gate with the
// owner changed, unknown, joining off or the pick revoked: the realtime audio's user token, a shared document read as
// them (from the screen or the meeting chat), a minutes card retried after the owner changed, and the card of a
// recovered meeting that ended.
func TestTheOwnersAuthorizationAndWordsHoldToTheGate(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

	t.Run("the realtime audio's user token", func(t *testing.T) {
		var asUser atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/open-apis/auth/v3/tenant_access_token/internal":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
			case "/open-apis/vc/v1/realtime/endpoint":
				if r.Header.Get("Authorization") == "Bearer "+testUserToken {
					asUser.Add(1)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"url": "wss://rt.example.test/ws"}})
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)

		capPort := newFakeCapturePort(true)
		host := &ownerHost{fakeHost: &fakeHost{t: t, runCtx: t.Context(), client: feishubot.New("cli_test", "secret", srv.URL),
			ownerOpenID: "ou_bob", botOpenID: "ou_bot", enabled: true, cap: capPort}, g: &fakeGrant{token: testUserToken}}
		svc := NewService(host)
		svc.SetClock(func() time.Time { return now })
		var holds atomic.Bool
		for _, c := range []struct {
			name  string
			owner string
			admit func() bool
			off   bool
		}{
			{"another owner's meeting", "ou_alice", nil, false},
			{"whom it is for not known", "", nil, false},
			{"joining switched off", "ou_bob", nil, true},
			{"its pick revoked", "ou_bob", holds.Load, false},
		} {
			host.enabled = !c.off
			asUser.Store(0)
			sess := newSession(svc, host.client, capPort, "111222333", "70001", "Board")
			sess.recordingID = "rec-rt-" + c.name
			sess.forOwner(c.owner, c.admit)
			if _, _, err := sess.realtimeAsOwner(t.Context(), "70001", sess.recordingID); err == nil {
				t.Errorf("%s: the realtime endpoint was asked as the owner", c.name)
			}
			if n := asUser.Load(); n != 0 {
				t.Errorf("%s: %d realtime endpoint call(s) with the owner's token", c.name, n)
			}
		}
	})

	t.Run("a shared document read as the owner", func(t *testing.T) {
		var asUser atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal" {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
				return
			}
			if r.Header.Get("Authorization") == "Bearer "+testUserToken {
				asUser.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"document": map[string]any{"title": "Secret"}, "content": "Secret"}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 1770032, "msg": "no permission"})
		}))
		t.Cleanup(srv.Close)

		capPort := newFakeCapturePort(true)
		host := &ownerHost{fakeHost: &fakeHost{t: t, runCtx: t.Context(), client: feishubot.New("cli_test", "secret", srv.URL),
			ownerOpenID: "ou_bob", botOpenID: "ou_bot", enabled: true, cap: capPort}, g: &fakeGrant{token: testUserToken}}
		svc := NewService(host)
		svc.SetClock(func() time.Time { return now })
		var holds atomic.Bool
		for _, c := range []struct {
			name   string
			owner  string
			admit  func() bool
			off    bool
			sender string // who posted the link in the meeting chat
		}{
			{"another owner's meeting, their own link", "ou_alice", nil, false, "ou_alice"},
			{"another owner's meeting, a link of the owner paired now", "ou_alice", nil, false, "ou_bob"},
			{"whom it is for not known", "", nil, false, "ou_bob"},
			{"joining switched off", "ou_bob", nil, true, "ou_bob"},
			{"its pick revoked", "ou_bob", holds.Load, false, "ou_bob"},
		} {
			host.enabled = !c.off
			asUser.Store(0)
			sess := newSession(svc, host.client, capPort, "111222333", "70002", "Share")
			sess.recordingID = "rec-doc-" + c.name
			sess.startedAt = now
			sess.clock = newCaptionClock(now)
			sess.forOwner(c.owner, c.admit)
			sess.persistShareMaterial(t.Context(), sess.recordingID, larkmeetingwire.ShareItem{
				ShareID: larkmeetingwire.ShareID("sh-" + c.name), URL: srv.URL + "/docx/doxcnShared", TimeMs: now.UnixMilli(),
			}, now)
			sess.persistChatMaterial(t.Context(), sess.recordingID, larkmeetingwire.ChatItem{
				Sender: "User", SenderOpenID: larkmeetingwire.OpenID(c.sender), MessageID: larkmeetingwire.MessageID("om-" + c.name),
				Links: []string{srv.URL + "/docx/doxcnLinked"}, TimeMs: now.UnixMilli(),
			}, now)
			if n := asUser.Load(); n != 0 {
				t.Errorf("%s: %d document read(s) with the owner's token", c.name, n)
			}
		}
	})

	t.Run("a minutes card retried after the owner changed, and a recovered meeting's card", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		feishu := newJoinFeishu(t)
		capPort := newFakeCapturePort(false)
		host := newJoinHost(t, feishu.fakeFeishuServer, capPort, ctx)
		host.lang = i18n.En
		svc := NewService(host)
		svc.SetClock(func() time.Time { return now })
		svc.SetCardRetryDelays([]time.Duration{5 * time.Millisecond})
		var updates atomic.Int32
		feishu.mu.Lock()
		feishu.updateCardFn = func(int, updatedCardCall) (int, int, string) {
			if updates.Add(1) == 1 {
				host.setOwner("ou_bob") // paired anew while Feishu answers the first update: rate limited
				return http.StatusBadRequest, 230020, "frequency limit"
			}
			return http.StatusOK, 0, ""
		}
		feishu.mu.Unlock()

		rec := recordingwire.Recording{ID: "88888888-8888-4888-8888-888888888888", Device: recordingwire.DeviceLark, Title: "Planning",
			Conv: &recordingwire.Meeting{Capture: &recordingwire.MeetingCapture{Kind: recordingwire.CaptureKindLark,
				CardMessageID: "om_card", CardChatID: "oc_owner_dm", Owner: "ou_owner"}}}
		if !svc.OnMinutesReady(ctx, rec, recordingwire.Minutes{Version: 1, Title: "Planning"}) {
			t.Fatal("OnMinutesReady did not take a meeting's minutes")
		}
		if err := svc.Wait(ctx); err != nil {
			t.Fatal(err)
		}
		if n := updates.Load(); n != 1 {
			t.Fatalf("the minutes card was updated %d times, the retry after the owner changed included; want 1", n)
		}

		before := len(feishu.updatedCardsSnapshot())
		for _, owner := range []recordingwire.CaptureOwnerID{"ou_owner", ""} {
			svc.updateRecoveredEndedCard(ctx, capPort, recordingwire.ActiveCapture{ID: "99999999-9999-4999-8999-999999999999",
				StartedAt: now.Add(-10 * time.Minute), Capture: recordingwire.MeetingCapture{Kind: recordingwire.CaptureKindLark,
					CardMessageID: "om_ended", CardChatID: "oc_owner_dm", Owner: owner}}, "Ended", []string{"Sam"}, now, 600, true)
		}
		if n := len(feishu.updatedCardsSnapshot()) - before; n != 0 {
			t.Fatalf("a recovered meeting's card was updated %d times for the owner before or an unknown one", n)
		}
	})
}

// A press on a meeting card's attendance buttons acts only on a meeting of the owner paired now: on another owner's
// meeting, or one whose owner is not known, it changes nothing and its answer shows nothing of the meeting.
func TestAnAttendancePressActsOnlyOnThePairedOwnersMeeting(t *testing.T) {
	for _, c := range []struct {
		name  string
		owner string
		acts  bool
	}{
		{name: "the paired owner's meeting", owner: "ou_owner", acts: true},
		{name: "another owner's meeting", owner: "ou_alice"},
		{name: "a meeting whose owner is not known", owner: ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			feishu := newJoinFeishu(t)
			capPort := newFakeCapturePort(true)
			svc := NewService(newJoinHost(t, feishu.fakeFeishuServer, capPort, t.Context()))
			const id = "66666666-6666-4666-8666-666666666666"
			sess := newSession(svc, feishu.client(), capPort, "111222333", "70009", "Board")
			sess.recordingID = id
			sess.forOwner(c.owner, nil)
			sess.attendance = recordingwire.AttendanceListener
			sess.audioUplink = &audioUplink{protocol: extwire.MeetingAudioProtocolV2, utterances: map[string]*uplinkUtteranceState{}}
			svc.mu.Lock()
			svc.byMeetingID["70009"] = sess
			svc.mu.Unlock()

			resp, err := svc.SetAttendance(t.Context(), id, recordingwire.AttendanceParticipant)
			if err != nil || resp == nil || resp.Toast == nil {
				t.Fatalf("SetAttendance = %+v, %v", resp, err)
			}
			capPort.mu.Lock()
			set := capPort.attendanceSet[id]
			capPort.mu.Unlock()
			acted := resp.Toast.Type == "success" && resp.Card != nil
			if acted != c.acts || (set == recordingwire.AttendanceParticipant) != c.acts || (!c.acts && resp.Card != nil) {
				t.Fatalf("the press acted %v (attendance kept %q, card %v); want %v", acted, set, resp.Card != nil, c.acts)
			}
		})
	}
}
