package meetingbot

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/meetingwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// The sealed fields db.SealedSettings re-seals on a key rotation are the JSON keys a kept join really has: a renamed
// field would otherwise leave its password sealed with a key the rotation drops.
func TestKeptJoinSealedFieldsAreItsKeys(t *testing.T) {
	raw, err := json.Marshal(keptJoin{Recording: "r", MeetingNo: "123456789", PasswordEnc: "sealed:x", Owner: "ou_owner"})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, f := range larkmeetingwire.SealedMeetingJoinFields {
		if _, ok := fields[f]; !ok {
			t.Errorf("sealed field %q is not a key of a kept join: %s", f, raw)
		}
	}
	if joinsKey != larkmeetingwire.SettingMeetingJoins {
		t.Fatalf("the joins are kept under %q, not the setting db.SealedSettings lists", joinsKey)
	}
}

// S1: a kept join never outlives the feature, its owner or its give-up: a start with Join online meetings off drops
// them, a load drops another owner's and long-past ones, all without a word to anyone; a recent past give-up still
// ends with the owner told.
func TestKeptJoinsDroppedWithoutTheFeatureOrTheirOwner(t *testing.T) {
	now := time.Now().UTC()
	kept := func() []keptJoin {
		return []keptJoin{
			{Recording: "r-mine", MeetingNo: "111222333", Owner: "ou_owner", Since: now, GiveUpAt: now.Add(time.Hour), PasswordEnc: "sealed:1"},
			{Recording: "r-other", MeetingNo: "222333444", Owner: "ou_previous", Since: now, GiveUpAt: now.Add(time.Hour), Title: "Their board meeting"},
			{Recording: "r-old", MeetingNo: "333444555", Owner: "ou_owner", Since: now.Add(-50 * time.Hour), GiveUpAt: now.Add(-47 * time.Hour), Title: "Old board meeting"},
			{Recording: "r-recent", MeetingNo: "444555666", Owner: "ou_owner", Since: now.Add(-2 * time.Hour), GiveUpAt: now.Add(-10 * time.Minute), Title: "Standup"},
		}
	}

	t.Run("a start with the feature off drops them all quietly", func(t *testing.T) {
		feishu := newJoinFeishu(t)
		feishu.joinErrCode = 121014
		host := newJoinHost(t, feishu.fakeFeishuServer, newFakeCapturePort(true), t.Context())
		host.keep(t, kept())
		host.setOff(true)
		svc := joinService(t, host)
		if got := host.kept(t); len(got) != 0 {
			t.Fatalf("kept after a start with meetings off: %+v", got)
		}
		// Turned on again later: nothing comes back, not on a status read nor on a stop.
		host.setOff(false)
		if _, ok := svc.JoinStatus(t.Context(), "r-old"); ok {
			t.Fatal("a dropped join answers its status")
		}
		if svc.stopWaitingJoin(t.Context(), "r-mine") {
			t.Fatal("a dropped join was stopped as if it waited")
		}
		if feishu.joinCount() != 0 || len(feishu.ownerTexts()) != 0 {
			t.Fatalf("joins %d, owner told %v: a dropped join acted", feishu.joinCount(), feishu.ownerTexts())
		}
	})

	t.Run("a load drops another owner's and long-past ones, and tells of a recent past give-up", func(t *testing.T) {
		feishu := newJoinFeishu(t)
		feishu.joinErrCode = 121014
		host := newJoinHost(t, feishu.fakeFeishuServer, newFakeCapturePort(true), t.Context())
		host.keep(t, kept())
		svc := joinService(t, host)
		waitUntil(t, "the recent past give-up told", func() bool { return len(feishu.ownerTexts()) == 1 })
		got := host.kept(t)
		if len(got) != 1 || got[0].Recording != "r-mine" || got[0].PasswordEnc != "sealed:1" {
			t.Fatalf("kept = %+v, want only the current owner's live wait with its password", got)
		}
		if text := strings.Join(feishu.ownerTexts(), "\n"); !strings.Contains(text, "Standup") ||
			strings.Contains(text, "Old board meeting") || strings.Contains(text, "Their board meeting") {
			t.Fatalf("the owner was told %q", text)
		}
		if st, ok := svc.JoinStatus(t.Context(), "r-mine"); !ok || st.State != larkmeetingwire.LarkMeetingJoinStateWaiting {
			t.Fatalf("the live wait = %+v, %v", st, ok)
		}
	})

	t.Run("statuses and stops do not read kept joins while the feature is off", func(t *testing.T) {
		feishu := newJoinFeishu(t)
		host := newJoinHost(t, feishu.fakeFeishuServer, newFakeCapturePort(true), t.Context())
		svc := NewService(host)
		host.keep(t, kept())
		host.setOff(true)
		if _, ok := svc.JoinStatus(t.Context(), "r-mine"); ok {
			t.Fatal("a status read revived a kept join while meetings are off")
		}
		if svc.stopWaitingJoin(t.Context(), "r-mine") {
			t.Fatal("a stop revived a kept join while meetings are off")
		}
		svc.joins.mu.Lock()
		loaded := svc.joins.loaded
		svc.joins.mu.Unlock()
		if loaded {
			t.Fatal("the kept joins were read while meetings are off")
		}
	})
}

// S1, S2: when the owner changes or leaves, the joins they picked end quietly, and nothing cached of them (their name,
// their calendar) is used for the next owner.
func TestForgetOwnerEndsTheirJoinsAndCaches(t *testing.T) {
	feishu := newJoinFeishu(t)
	feishu.joinErrFn = func(call int) int {
		if call == 1 {
			return 121014 // the first pick waits; the second joins
		}
		return 0
	}
	now := time.Now().UTC().Truncate(time.Second)
	feishu.calendar = []map[string]any{calendarEvent("ev_1", "Sync", now.Add(-time.Minute), now.Add(time.Hour), "vc", "https://vc.feishu.cn/j/987654321", "cal_owner", "", "default")}
	capPort := newFakeCapturePort(true)
	host := newJoinHost(t, feishu.fakeFeishuServer, capPort, t.Context())
	host.calendarTok = "u-owner"
	svc := joinService(t, host)
	svc.SetJoinRetry(time.Hour)

	out, _ := svc.JoinByNumber(t.Context(), larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "123456789", Password: "2468"})
	if out.State != larkmeetingwire.LarkMeetingJoinStateWaiting {
		t.Fatalf("answer = %+v, want waiting", out)
	}
	if _, err := svc.Upcoming(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, _ := svc.JoinByNumber(t.Context(), larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "987654321"}); got.State != larkmeetingwire.LarkMeetingJoinStateJoined {
		t.Fatalf("second pick = %+v", got)
	}
	waitUntil(t, "the notice by the first owner's name", func() bool { return feishu.messageCount() == 1 })

	host.setOwner("ou_new")
	svc.ForgetOwner(t.Context())
	if got := host.kept(t); len(got) != 0 {
		t.Fatalf("kept after the owner changed: %+v", got)
	}
	if st, ok := svc.JoinStatus(t.Context(), out.RecordingID); ok {
		t.Fatalf("the previous owner's join still answers: %+v", st)
	}
	svc.joins.mu.Lock()
	left, cachedName, cachedCalendar := len(svc.joins.waiting), svc.joins.ownerName, svc.joins.calendar
	svc.joins.mu.Unlock()
	if left != 0 || cachedName != "" || cachedCalendar != "" {
		t.Fatalf("after forgetting the owner: %d waits, name %q, calendar %q", left, cachedName, cachedCalendar)
	}
	if len(feishu.ownerTexts()) != 0 {
		t.Fatalf("someone was told: %v", feishu.ownerTexts())
	}

	// The new owner's calendar is read afresh (their own primary calendar) and their name is the one the bot gives.
	feishu.mu.Lock()
	before := feishu.primaryCalls
	feishu.mu.Unlock()
	if _, err := svc.Upcoming(t.Context()); err != nil {
		t.Fatal(err)
	}
	feishu.mu.Lock()
	after := feishu.primaryCalls
	feishu.mu.Unlock()
	if after != before+1 {
		t.Fatalf("primary calendar reads %d → %d: the new owner's calendar id was not read afresh", before, after)
	}
	if name := svc.ownerName(t.Context(), feishu.client(), "ou_new"); name != "Sam Roe" {
		t.Fatalf("the new owner's name = %q, want Sam Roe", name)
	}
	svc.announce(t.Context(), feishu.client(), "7000111222333", svc.ownerName(t.Context(), feishu.client(), "ou_new"), nil)
	feishu.mu.Lock()
	last := feishu.messages[len(feishu.messages)-1]["content"]
	feishu.mu.Unlock()
	if last != i18n.T(i18n.En, "hub-meeting_join.notice", i18n.Args{"owner": "Sam Roe"}) {
		t.Fatalf("the notice names %v", last)
	}
}

// Joining meetings switched off while the owner stays paired: the joins waiting end quietly and are kept no more, so
// turning it on again joins none of them; the password meeting the bot is in goes on, and stays kept.
func TestStopWaitsKeepsTheMeetingsTheBotIsIn(t *testing.T) {
	feishu := newJoinFeishu(t)
	feishu.joinErrFn = func(call int) int {
		if call == 1 {
			return 121014 // the first pick waits; the second joins
		}
		return 0
	}
	capPort := newFakeCapturePort(true)
	host := newJoinHost(t, feishu.fakeFeishuServer, capPort, t.Context())
	svc := joinService(t, host)
	svc.SetJoinRetry(time.Hour)
	waiting, _ := svc.JoinByNumber(t.Context(), larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "123456789", Password: "2468"})
	if waiting.State != larkmeetingwire.LarkMeetingJoinStateWaiting {
		t.Fatalf("first pick = %+v, want waiting", waiting)
	}
	in, _ := svc.JoinByNumber(t.Context(), larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "987654321", Password: "1357"})
	if in.State != larkmeetingwire.LarkMeetingJoinStateJoined {
		t.Fatalf("second pick = %+v, want joined", in)
	}

	host.setOff(true)
	svc.StopWaits(t.Context())
	host.setOff(false)
	kept := host.kept(t)
	if len(kept) != 1 || !kept[0].Joined || kept[0].MeetingNo != "987654321" {
		t.Fatalf("kept after joining was switched off = %+v, want only the meeting the bot is in", kept)
	}
	if st, _ := svc.JoinStatus(t.Context(), waiting.RecordingID); st.State != larkmeetingwire.LarkMeetingJoinStateCancelled {
		t.Fatalf("the wait's status = %+v, want cancelled", st)
	}
	if h := svc.MeetingProvider().Holds(t.Context(), meetingwire.MeetingJoinID(waiting.RecordingID)); h != meetingwire.HoldNone {
		t.Fatalf("the stopped wait still holds the bot: %s", h)
	}
	if feishu.leaveCount() != 0 || len(feishu.ownerTexts()) != 0 {
		t.Fatalf("leaves = %d, told = %v: the meeting the bot is in must go on, and nobody is told", feishu.leaveCount(), feishu.ownerTexts())
	}
}

// S1: the owner who asked for a wait leaves it (another owner paired) while it waits: it ends quietly.
func TestWaitEndsWhenItsOwnerIsNoLongerTheOwner(t *testing.T) {
	feishu := newJoinFeishu(t)
	feishu.joinErrCode = 121014
	host := newJoinHost(t, feishu.fakeFeishuServer, newFakeCapturePort(true), t.Context())
	svc := joinService(t, host)
	out, _ := svc.JoinByNumber(t.Context(), larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "123456789"})
	host.setOwner("ou_new")
	waitUntil(t, "the wait to end and its kept copy to go", func() bool {
		st, _ := svc.JoinStatus(t.Context(), out.RecordingID)
		return st.State == larkmeetingwire.LarkMeetingJoinStateCancelled && len(host.kept(t)) == 0
	})
	if len(feishu.ownerTexts()) != 0 || len(host.kept(t)) != 0 {
		t.Fatalf("told %v, kept %+v", feishu.ownerTexts(), host.kept(t))
	}
}

// S3: saves land in order: an older snapshot still being written is never written after a newer one, so a wait the
// owner cancelled is not kept (and retried after a restart).
func TestKeptJoinSavesLandInOrder(t *testing.T) {
	feishu := newJoinFeishu(t)
	feishu.joinErrCode = 121014
	capPort := newFakeCapturePort(true)
	host := newJoinHost(t, feishu.fakeFeishuServer, capPort, t.Context())
	svc := joinService(t, host)
	out, _ := svc.JoinByNumber(t.Context(), larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "123456789"})
	if len(host.kept(t)) != 1 {
		t.Fatal("the wait is not kept")
	}
	gate, entered := make(chan struct{}), make(chan struct{})
	host.mu.Lock()
	host.putGate, host.putEntered = gate, entered
	host.mu.Unlock()
	go svc.saveKept(t.Context()) // its snapshot still has the wait; its write is held
	<-entered
	stopped := make(chan bool, 1)
	go func() { stopped <- svc.stopWaitingJoin(t.Context(), string(out.RecordingID)) }() // the owner cancels meanwhile
	waitUntil(t, "the cancel to be taken", func() bool {
		svc.joins.mu.Lock()
		defer svc.joins.mu.Unlock()
		return len(svc.joins.waiting) == 0
	})
	close(gate)
	if !<-stopped {
		t.Fatal("the cancel did not find the wait")
	}
	if got := host.kept(t); len(got) != 0 {
		t.Fatalf("kept after the cancel's save: %+v (an older snapshot landed last)", got)
	}
}

// S4: two asks at once for a meeting that has not started share one wait: one recording id, one join a minute.
func TestConcurrentPicksShareOneWait(t *testing.T) {
	feishu := newJoinFeishu(t)
	feishu.joinErrCode = 121014
	host := newJoinHost(t, feishu.fakeFeishuServer, newFakeCapturePort(true), t.Context())
	svc := NewService(host)
	svc.SetJoinRetry(time.Hour)
	svc.Start(t.Context())
	var wg sync.WaitGroup
	answers := make([]larkmeetingwire.LarkMeetingJoin, 4)
	for i := range answers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			answers[i], _ = svc.JoinByNumber(t.Context(), larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "123456789"})
		}()
	}
	wg.Wait()
	for _, a := range answers {
		if a.State != larkmeetingwire.LarkMeetingJoinStateWaiting || a.RecordingID != answers[0].RecordingID {
			t.Fatalf("answers = %+v, want one wait for all", answers)
		}
	}
	if n := len(host.kept(t)); n != 1 {
		t.Fatalf("waits kept = %d, want 1", n)
	}
	if n := feishu.joinCount(); n != 1 {
		t.Fatalf("bots/join asked %d times for one meeting, want once", n)
	}
}

// S5: an event whose meeting is another number than the one sent does not name the wait or set its give-up: the
// request counts as a typed number.
func TestPickedEventMustBeTheNumbersMeeting(t *testing.T) {
	feishu := newJoinFeishu(t)
	feishu.joinErrCode = 121014
	now := time.Now().UTC()
	feishu.calendar = []map[string]any{calendarEvent("ev_x", "Board meeting", now.Add(-time.Minute), now.Add(30*time.Minute), "vc", "https://vc.feishu.cn/j/111111111", "cal_owner", "", "default")}
	host := newJoinHost(t, feishu.fakeFeishuServer, newFakeCapturePort(true), t.Context())
	host.calendarTok = "u-owner"
	svc := joinService(t, host)
	out, _ := svc.JoinByNumber(t.Context(), larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "222222222", EventID: "ev_x"})
	if d := out.GiveUpAt.Sub(now); d < typedNumberWait-time.Minute {
		t.Fatalf("give-up in %v: the other meeting's end was taken", d)
	}
	if k := host.kept(t); len(k) != 1 || k[0].Title != "" || k[0].Event != "" {
		t.Fatalf("kept = %+v, want a typed number's wait", k)
	}
	same, _ := svc.JoinByNumber(t.Context(), larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "111111111", EventID: "ev_x"})
	if d := same.GiveUpAt.Sub(now); d > time.Hour {
		t.Fatalf("give-up in %v: the event's own number did not take its end", d)
	}
}

// N1: a wait ends at once on Feishu's internal error or invalid parameters, gives up after maxJoinFailedTries failures
// Feishu does not name, and waits longer each time Feishu asks it to slow down.
func TestWaitRetryRules(t *testing.T) {
	for _, code := range []int{121001, 121002} {
		feishu := newJoinFeishu(t)
		feishu.joinErrFn = func(call int) int {
			if call == 1 {
				return 121014
			}
			return code
		}
		host := newJoinHost(t, feishu.fakeFeishuServer, newFakeCapturePort(true), t.Context())
		svc := joinService(t, host)
		out, _ := svc.JoinByNumber(t.Context(), larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "123456789"})
		waitUntil(t, "the wait to fail", func() bool {
			st, _ := svc.JoinStatus(t.Context(), out.RecordingID)
			return st.State == larkmeetingwire.LarkMeetingJoinStateFailed
		})
		if n := feishu.joinCount(); n != 2 {
			t.Fatalf("code %d: tried %d times, want the one try after the wait began", code, n)
		}
	}

	feishu := newJoinFeishu(t)
	feishu.joinErrFn = func(call int) int {
		if call == 1 {
			return 121014
		}
		return 99999 // nothing Feishu names: may pass, but not for ever
	}
	host := newJoinHost(t, feishu.fakeFeishuServer, newFakeCapturePort(true), t.Context())
	svc := joinService(t, host)
	out, _ := svc.JoinByNumber(t.Context(), larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "123456789"})
	waitUntil(t, "the wait to give up", func() bool {
		st, _ := svc.JoinStatus(t.Context(), out.RecordingID)
		return st.State == larkmeetingwire.LarkMeetingJoinStateFailed
	})
	if n := feishu.joinCount(); n != 1+maxJoinFailedTries {
		t.Fatalf("tried %d times, want %d", n, 1+maxJoinFailedTries)
	}

	w := &keptJoin{GiveUpAt: time.Now().Add(time.Hour)}
	svc.SetJoinRetry(time.Second)
	for slow, want := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 16 * time.Second} {
		w.slowDowns = slow
		if got := svc.nextTry(w); got != want {
			t.Errorf("after %d slow-downs: next try in %v, want %v", slow, got, want)
		}
	}
	w.GiveUpAt = time.Now().Add(3 * time.Second)
	if got := svc.nextTry(w); got > 3*time.Second {
		t.Errorf("next try %v past the give-up", got)
	}
}

// N4: a kept password that no longer opens (a key it was not re-sealed with) is said in the log without its value and
// kept sealed as it is, not dropped by the next save.
func TestUnopenableKeptPasswordIsKept(t *testing.T) {
	feishu := newJoinFeishu(t)
	feishu.joinErrCode = 121014
	host := newJoinHost(t, feishu.fakeFeishuServer, newFakeCapturePort(true), t.Context())
	now := time.Now().UTC()
	host.keep(t, []keptJoin{{Recording: "r-1", MeetingNo: "123456789", Owner: "ou_owner", Since: now, GiveUpAt: now.Add(time.Hour), PasswordEnc: "v2:opaque"}})
	svc := joinService(t, host)
	if !strings.Contains(host.logText(), "opening a kept join's password meeting_no=…6789") || strings.Contains(host.logText(), "v2:opaque") {
		t.Fatalf("log:\n%s", host.logText())
	}
	svc.saveKept(t.Context())
	if k := host.kept(t); len(k) != 1 || k[0].PasswordEnc != "v2:opaque" {
		t.Fatalf("kept = %+v, want the sealed password as it was", k)
	}
}

// N3: a client that cannot join by number fails a pick closed instead of taking the invite's join (which would retry
// 121005 and drop the password).
func TestPickFailsClosedWithoutJoinByNumber(t *testing.T) {
	feishu := newJoinFeishu(t)
	host := newJoinHost(t, feishu.fakeFeishuServer, newFakeCapturePort(true), t.Context())
	host.client = inviteOnlyClient{feishu.client()}
	svc := joinService(t, host)
	out, err := svc.JoinByNumber(t.Context(), larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "123456789", Password: "2468"})
	if err != nil || out.State != larkmeetingwire.LarkMeetingJoinStateFailed || out.Reason != larkmeetingwire.LarkMeetingJoinReasonJoinFailed {
		t.Fatalf("answer = %+v, %v; want failed", out, err)
	}
	if feishu.joinCount() != 0 {
		t.Fatal("the invite's join was used for a pick")
	}
}

// inviteOnlyClient is a meeting client without BotJoinByNumber.
type inviteOnlyClient struct{ meetingClient }

// N5: a meeting with a password the bot is in keeps its sealed password until its recording ends, so a restart joins
// it again with it; once the meeting ends the password is gone.
func TestJoinedPasswordMeetingRejoinsAfterARestart(t *testing.T) {
	feishu := newJoinFeishu(t)
	capPort := newFakeCapturePort(true)
	firstRun, stopFirst := context.WithCancel(t.Context())
	host := newJoinHost(t, feishu.fakeFeishuServer, capPort, firstRun)
	first := NewService(host)
	first.SetIntervals(20*time.Millisecond, time.Hour)
	first.Start(firstRun)
	out, err := first.JoinByNumber(firstRun, larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "123456789", Password: "2468"})
	if err != nil || out.State != larkmeetingwire.LarkMeetingJoinStateJoined {
		t.Fatalf("JoinByNumber = %+v, %v", out, err)
	}
	if k := host.kept(t); len(k) != 1 || !k[0].Joined || k[0].PasswordEnc != "sealed:2468" || k[0].Recording != out.RecordingID {
		t.Fatalf("kept = %+v, want the joined meeting's sealed password", k)
	}
	stopFirst()
	if err := first.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(host.kept(t)) != 1 {
		t.Fatal("a stopping hub dropped the joined meeting's password")
	}
	// The capture stays active (the hub stopped, the meeting did not end): a restart recovers it with the password.
	capPort.mu.Lock()
	capPort.actives[string(out.RecordingID)] = recordingwire.ActiveCapture{ID: recordingwire.ID(out.RecordingID), StartedAt: time.Now().UTC(),
		Capture: recordingwire.MeetingCapture{Kind: recordingwire.CaptureKindLark, MeetingID: recordingwire.CaptureMeetingID(feishu.joinMeetingID), MeetingNo: "123456789"}}
	capPort.mu.Unlock()
	joinsBefore := feishu.joinCount()
	host.runCtx = t.Context()
	second := joinService(t, host)
	waitUntil(t, "the recovery join", func() bool { return feishu.joinCount() > joinsBefore })
	if body := feishu.lastJoin(t); body["password"] != "2468" {
		t.Fatalf("the recovery join = %v, want it with the password", body)
	}
	// The meeting ends: the session wraps up and the password goes.
	feishu.setEventError(20001, "meeting has ended")
	waitCtx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := second.Wait(waitCtx); err != nil {
		t.Fatalf("the session did not end: %v", err)
	}
	if k := host.kept(t); len(k) != 0 {
		t.Fatalf("kept after the meeting ended: %+v", k)
	}
}

// joinedCounts is how many waits and joined password meetings svc keeps in memory.
func joinedCounts(svc *Service) (waits, joined int) {
	svc.joins.mu.Lock()
	defer svc.joins.mu.Unlock()
	return len(svc.joins.waiting), len(svc.joins.joined)
}

// F3: the owner changes (and is forgotten) while Feishu is asked to join the meeting they picked. Nothing is kept for
// them, the bot leaves a meeting it got into for them, and the device that asked hears it failed and may try again.
func TestOwnerChangedDuringAPickKeepsNothing(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
	}{{"joined", 0}, {"not started", 121014}} {
		t.Run(tc.name, func(t *testing.T) {
			feishu := newJoinFeishu(t)
			started, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			feishu.fakeFeishuServer.extra = func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != "/open-apis/vc/v1/bots/join" {
					return feishu.handle(w, r)
				}
				once.Do(func() { close(started) })
				<-release
				if tc.code != 0 {
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(map[string]any{"code": tc.code, "msg": "meeting not started"})
					return true
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting_id": feishu.joinMeetingID}})
				return true
			}
			host := newJoinHost(t, feishu.fakeFeishuServer, newFakeCapturePort(true), t.Context())
			svc := joinService(t, host)
			svc.SetJoinRetry(time.Hour)
			answers := make(chan larkmeetingwire.LarkMeetingJoin, 1)
			go func() {
				out, _ := svc.JoinByNumber(t.Context(), larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "123456789", Password: "2468"})
				answers <- out
			}()
			<-started
			host.setOwner("ou_new")
			svc.ForgetOwner(t.Context())
			close(release)
			out := <-answers
			if out.State != larkmeetingwire.LarkMeetingJoinStateFailed || out.Reason != larkmeetingwire.LarkMeetingJoinReasonJoinFailed || !out.Retryable {
				t.Fatalf("answer = %+v, want failed (join_failed), retryable", out)
			}
			if kept := host.kept(t); len(kept) != 0 {
				t.Fatalf("kept for the previous owner: %+v", kept)
			}
			if waits, joined := joinedCounts(svc); waits+joined != 0 {
				t.Fatalf("in memory for the previous owner: %d waits, %d joined", waits, joined)
			}
			if tc.code == 0 {
				waitUntil(t, "the bot to leave the meeting it got into for the previous owner", func() bool { return feishu.leaveCount() >= 1 })
			}
		})
	}
}

// F3: a wait's try gets in just as the owner stops the wait, or as its owner is forgotten: the bot leaves at once and
// no password is kept for the meeting.
func TestWaitEndedJustAsItGotInLeaves(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(t *testing.T, svc *Service, host *joinHost, capPort *fakeCapturePort, id string)
	}{
		{"stopped by the owner", func(t *testing.T, _ *Service, _ *joinHost, capPort *fakeCapturePort, id string) {
			capPort.mu.Lock()
			stopper := capPort.waitStopper
			capPort.mu.Unlock()
			if !stopper(t.Context(), id) {
				t.Error("the wait was not stopped")
			}
		}},
		{"its owner forgotten", func(t *testing.T, svc *Service, host *joinHost, _ *fakeCapturePort, _ string) {
			host.setOwner("ou_new")
			svc.ForgetOwner(t.Context())
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			feishu := newJoinFeishu(t)
			feishu.joinErrFn = func(call int) int {
				if call == 1 {
					return 121014
				}
				return 0
			}
			capPort := newFakeCapturePort(true)
			host := newJoinHost(t, feishu.fakeFeishuServer, capPort, t.Context())
			svc := joinService(t, host)
			svc.SetJoinRetry(20 * time.Millisecond)
			out, _ := svc.JoinByNumber(t.Context(), larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "123456789", Password: "2468"})
			if out.State != larkmeetingwire.LarkMeetingJoinStateWaiting {
				t.Fatalf("answer = %+v, want waiting", out)
			}
			var once sync.Once
			svc.joins.mu.Lock()
			svc.joins.gotIn = func() {
				once.Do(func() { tc.end(t, svc, host, capPort, string(out.RecordingID)) })
			}
			svc.joins.mu.Unlock()
			waitUntil(t, "the bot to leave the meeting it got into as the wait ended", func() bool { return feishu.leaveCount() >= 1 })
			if waits, joined := joinedCounts(svc); waits+joined != 0 {
				t.Fatalf("in memory after the wait ended: %d waits, %d joined", waits, joined)
			}
			for _, k := range host.kept(t) {
				if k.Joined || k.PasswordEnc != "" {
					t.Fatalf("kept after the wait ended: %+v", k)
				}
			}
		})
	}
}

// A read of the kept joins that fails at a start is made again the next time they are needed (a status, a pick), and
// nothing is written over them meanwhile: the wait kept comes back once they can be read.
func TestKeptJoinsThatCouldNotBeReadAreReadAgain(t *testing.T) {
	now := time.Now().UTC()
	feishu := newJoinFeishu(t)
	feishu.joinErrCode = 121014
	host := newJoinHost(t, feishu.fakeFeishuServer, newFakeCapturePort(true), t.Context())
	host.keep(t, []keptJoin{{Recording: "r-mine", MeetingNo: "111222333", Owner: "ou_owner", Since: now, GiveUpAt: now.Add(time.Hour)}})
	host.mu.Lock()
	host.readFails = 1
	host.mu.Unlock()
	svc := joinService(t, host)
	svc.saveKept(t.Context()) // anything kept now must not write over what could not be read
	if got := host.kept(t); len(got) != 1 || got[0].Recording != "r-mine" {
		t.Fatalf("the kept joins were written over before they were read: %+v", got)
	}
	if st, ok := svc.JoinStatus(t.Context(), "r-mine"); !ok || st.State != larkmeetingwire.LarkMeetingJoinStateWaiting {
		t.Fatalf("the kept wait after its read failed once = %+v, %v; want waiting again", st, ok)
	}
}
