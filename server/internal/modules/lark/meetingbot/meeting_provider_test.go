package meetingbot

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/meetingwire"
)

// serveEvents answers a calendar event read by its id from feishu's calendar (as GET .../events/:event_id does).
func serveEvents(feishu *joinFeishu) {
	prev := feishu.fakeFeishuServer.extra
	feishu.fakeFeishuServer.extra = func(w http.ResponseWriter, r *http.Request) bool {
		path := r.URL.Path
		if r.Method == http.MethodGet && strings.Contains(path, "/events/") && !strings.HasSuffix(path, "/instances") &&
			!strings.HasSuffix(path, "/instance_view") {
			id := path[strings.LastIndex(path, "/")+1:]
			feishu.mu.Lock()
			defer feishu.mu.Unlock()
			for _, ev := range feishu.calendar {
				if ev["event_id"] == id {
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"event": ev}})
					return true
				}
			}
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 193001, "msg": "event not found"})
			return true
		}
		return prev(w, r)
	}
}

// The Feishu provider of the meetings layer: the calendar view, one event by its id and a series' instances as
// occurrences, the join as the owner's pick, everything for the account it names, what is Feishu's kept behind it.
func TestFeishuProviderCalendarSeriesAndJoin(t *testing.T) {
	feishu := newJoinFeishu(t)
	now := time.Now().UTC().Truncate(time.Second)
	repeating := calendarEvent("uid-9_1765785600", "Weekly", now.Add(26*time.Hour), now.Add(27*time.Hour), "vc", "https://vc.feishu.cn/j/111222333", "cal_owner", "Me", "default")
	declined := calendarEvent("uid-9_1766390400", "Weekly", now.Add(194*time.Hour), now.Add(195*time.Hour), "vc", "https://vc.feishu.cn/j/111222333", "cal_owner", "Me", "default")
	declined["self_rsvp_status"] = "decline"
	feishu.calendar = []map[string]any{
		repeating, declined,
		calendarEvent("one_0", "Offsite", now.Add(30*time.Hour), now.Add(31*time.Hour), "vc", "https://vc.feishu.cn/j/444555666", "cal_alex", "Alex Doe", "private"),
		calendarEvent("zoom_0", "Elsewhere", now.Add(time.Hour), now.Add(2*time.Hour), "third_party", "https://example.com/m/1", "cal_owner", "Me", "default"),
	}
	serveEvents(feishu)
	seriesCode := 0
	prev := feishu.fakeFeishuServer.extra
	feishu.fakeFeishuServer.extra = func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, "/instances") {
			if !strings.Contains(r.URL.Path, "/events/uid-9_0/") {
				t.Errorf("instances asked of %s", r.URL.Path)
			}
			if seriesCode != 0 {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"code":193003,"msg":"event is deleted"}`))
				return true
			}
		}
		return prev(w, r)
	}
	capPort := newFakeCapturePort(true)
	host := newJoinHost(t, feishu.fakeFeishuServer, capPort, t.Context())
	host.calendarTok = "u-owner"
	svc := joinService(t, host)
	p := svc.MeetingProvider()

	if p.ID() != FeishuProvider {
		t.Fatalf("id = %s", p.ID())
	}
	if b := p.Binding(); b.State != meetingwire.BindingReady || b.Account != "ou_owner" {
		t.Fatalf("Binding = %+v", b)
	}
	cal, err := p.Calendar(t.Context(), "ou_owner", now, now.Add(14*24*time.Hour))
	if err != nil || cal.Access != meetingwire.MeetingCalendarAccessReady || len(cal.Occurrences) != 3 {
		t.Fatalf("Calendar = %+v, %v; want the three Feishu video meetings", cal, err)
	}
	first := cal.Occurrences[0]
	if first.Series != "uid-9_0" || first.Meeting != "111222333" || first.Display != "111 222 333" || !first.IsOrganizer || first.Declined {
		t.Fatalf("occurrence = %+v", first)
	}
	if !cal.Occurrences[1].Declined || cal.Occurrences[2].Series != "" || !cal.Occurrences[2].Private || cal.Occurrences[2].OrganizerName != "Alex Doe" {
		t.Fatalf("occurrences = %+v", cal.Occurrences)
	}
	if _, err := p.Calendar(t.Context(), "ou_someone_else", now, now.Add(time.Hour)); !errors.Is(err, meetingwire.ErrAccountChanged) {
		t.Fatalf("another account's calendar: %v", err)
	}
	// One event by its id: found as it is, gone when Feishu has none.
	o, st, err := p.Event(t.Context(), "ou_owner", "one_0")
	if err != nil || st != meetingwire.EventFound || o.Meeting != "444555666" || !o.Private {
		t.Fatalf("Event = %+v, %s, %v", o, st, err)
	}
	if _, st, err := p.Event(t.Context(), "ou_owner", "nothing_0"); err != nil || st != meetingwire.EventGone {
		t.Fatalf("an event Feishu does not have: %s, %v", st, err)
	}
	occ, err := p.Series(t.Context(), "ou_owner", "uid-9_0", now, now.Add(700*24*time.Hour))
	if err != nil || len(occ) == 0 {
		t.Fatalf("Series = %+v, %v", occ, err)
	}
	seriesCode = 193003
	if _, err := p.Series(t.Context(), "ou_owner", "uid-9_0", now, now.Add(time.Hour)); !errors.Is(err, meetingwire.ErrSeriesGone) {
		t.Fatalf("a deleted series: %v", err)
	}

	if no, display, ok := p.ParseMeeting("https://vc.feishu.cn/j/123456789"); !ok || no != "123456789" || display != "123 456 789" {
		t.Fatalf("ParseMeeting = %q %q %v", no, display, ok)
	}
	if _, _, ok := p.ParseMeeting("https://example.com/j/123456789"); ok {
		t.Fatal("a link of another host read as a Feishu meeting")
	}
	if p.CheckPasscode(strings.Repeat("9", 65)) == nil {
		t.Fatal("a 65-character password taken")
	}

	// Joined at once with the id it was given: the join id is the recording, and the bot holds it.
	const id = meetingwire.MeetingJoinID("0b9c6a54-6f1a-4b8e-9d55-0d1f2e3a4b5c")
	order := meetingwire.JoinOrder{Account: "ou_owner", JoinID: id, Meeting: "123456789", Passcode: "2468"}
	j, err := p.Join(i18n.With(t.Context(), i18n.En), order)
	if err != nil || j.State != meetingwire.MeetingJoinStateJoined || j.JoinID != id || string(j.RecordingID) != string(id) || j.Provider != FeishuProvider {
		t.Fatalf("Join = %+v, %v", j, err)
	}
	if body := feishu.lastJoin(t); body["password"] != "2468" {
		t.Fatalf("join body = %v", body)
	}
	calls := feishu.joinCallCount()
	if again, err := p.Join(t.Context(), order); err != nil || again.JoinID != id || again.State != meetingwire.MeetingJoinStateJoined || feishu.joinCallCount() != calls {
		t.Fatalf("asked again with its id = %+v, %v; Feishu asked %d more times", again, err, feishu.joinCallCount()-calls)
	}
	if h := p.Holds(t.Context(), j.JoinID); h != meetingwire.HoldInMeeting {
		t.Fatalf("the bot in the meeting holds its join as %s", h)
	}
	if st, ok := p.JoinStatus(t.Context(), j.JoinID); !ok || st.State != meetingwire.MeetingJoinStateJoined {
		t.Fatalf("JoinStatus = %+v, %v", st, ok)
	}
	if h := p.Holds(t.Context(), "never"); h != meetingwire.HoldNone {
		t.Fatalf("an unknown join holds %s", h)
	}
}

func TestFeishuProviderRefusesAnotherAccount(t *testing.T) {
	feishu := newJoinFeishu(t)
	capPort := newFakeCapturePort(true)
	host := newJoinHost(t, feishu.fakeFeishuServer, capPort, t.Context())
	svc := joinService(t, host)
	p := svc.MeetingProvider()

	if _, err := p.Join(t.Context(), meetingwire.JoinOrder{Account: "ou_before", Meeting: "123456789", Passcode: "2468"}); !errors.Is(err, meetingwire.ErrAccountChanged) {
		t.Fatalf("a join for the owner before: %v", err)
	}
	if n := feishu.joinCallCount(); n != 0 {
		t.Fatalf("Feishu was asked %d times for an account that left", n)
	}
	if err := p.TellOwner(t.Context(), "ou_before", "hello", "k"); !errors.Is(err, meetingwire.ErrAccountChanged) || len(feishu.ownerTexts()) != 0 {
		t.Fatalf("told an account that left: %v %q", err, feishu.ownerTexts())
	}
	if err := p.TellOwner(t.Context(), "ou_owner", "hello", "k"); err != nil || len(feishu.ownerTexts()) != 1 {
		t.Fatalf("TellOwner = %v %q", err, feishu.ownerTexts())
	}
}

func TestFeishuProviderCannotTellUntilRestoredOrRead(t *testing.T) {
	feishu := newJoinFeishu(t)
	capPort := newFakeCapturePort(true)
	host := newJoinHost(t, feishu.fakeFeishuServer, capPort, t.Context())
	svc := NewService(host) // not started: the waits and meetings of before a restart are not restored yet
	p := svc.MeetingProvider()
	if b := p.Binding(); b.State != meetingwire.BindingUnknown {
		t.Fatalf("Binding before Start = %+v", b)
	}
	if h := p.Holds(t.Context(), "any"); h != meetingwire.HoldUnknown {
		t.Fatalf("Holds before Start = %s", h)
	}
	svc.Start(host.runCtx)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = svc.Wait(ctx)
	})
	if b := p.Binding(); b.State != meetingwire.BindingReady {
		t.Fatalf("Binding after Start = %+v", b)
	}
	// The bot's settings cannot be read: neither on nor off.
	unread := &settingsUnread{joinHost: host}
	unread.unknown.Store(true)
	q := feishuProvider{s: svc}
	svc.host = unread
	if b := q.Binding(); b.State != meetingwire.BindingUnknown {
		t.Fatalf("Binding with the settings unread = %+v", b)
	}
	unread.unknown.Store(false)
	host.setOff(true)
	if b := q.Binding(); b.State != meetingwire.BindingOff {
		t.Fatalf("Binding with joining off = %+v", b)
	}
}

// settingsUnread is a host whose bot settings could not be read yet.
type settingsUnread struct {
	*joinHost
	unknown atomic.Bool
}

func (h *settingsUnread) MeetingsSettingsKnown() bool { return !h.unknown.Load() }

func TestFeishuProviderBackgroundFailureTellsTheOwner(t *testing.T) {
	feishu := newJoinFeishu(t)
	feishu.joinErrCode, feishu.joinErrMsg = 121009, "password required"
	capPort := newFakeCapturePort(true)
	host := newJoinHost(t, feishu.fakeFeishuServer, capPort, t.Context())
	svc := joinService(t, host)
	p := svc.MeetingProvider()

	j, err := p.Join(t.Context(), meetingwire.JoinOrder{Account: "ou_owner", Meeting: "123456789", Title: "Board", Background: true})
	if err != nil || j.State != meetingwire.MeetingJoinStateFailed || j.Action != meetingwire.MeetingJoinActionPasscode ||
		j.Reason != string(larkmeetingwire.LarkMeetingJoinReasonPasswordRequired) || !j.Retryable {
		t.Fatalf("Join = %+v, %v", j, err)
	}
	texts := feishu.ownerTexts()
	if len(texts) != 1 || !strings.Contains(texts[0], "Board") {
		t.Fatalf("owner told %q, want the failure of “Board”", texts)
	}
	// A private event is named by its number, never its title.
	if _, err := p.Join(t.Context(), meetingwire.JoinOrder{Account: "ou_owner", Meeting: "555666777", Title: "PRIVATE-MARKER", Private: true, Background: true}); err != nil {
		t.Fatal(err)
	}
	texts = feishu.ownerTexts()
	if len(texts) != 2 || strings.Contains(texts[1], "PRIVATE-MARKER") || !strings.Contains(texts[1], "6777") {
		t.Fatalf("owner told %q, want the private one by its number", texts)
	}
	// Asked from a page, the owner is not told in the chat as well.
	if _, err := p.Join(t.Context(), meetingwire.JoinOrder{Account: "ou_owner", Meeting: "987654321"}); err != nil || len(feishu.ownerTexts()) != 2 {
		t.Fatalf("a join from a page told the owner in the chat: %q", feishu.ownerTexts())
	}
	host.setOff(true)
	if b := p.Binding(); b.State != meetingwire.BindingOff {
		t.Fatalf("Binding with Join online meetings off = %+v", b)
	}
	if _, err := p.Join(t.Context(), meetingwire.JoinOrder{Account: "ou_owner", Meeting: "123456789"}); !errors.Is(err, meetingwire.ErrOff) {
		t.Fatalf("Join while off: %v", err)
	}
}

func TestAWaitOfAPrivateEventIsToldByItsNumber(t *testing.T) {
	feishu := newJoinFeishu(t)
	feishu.joinErrCode, feishu.joinErrMsg = 121014, "meeting not started"
	capPort := newFakeCapturePort(true)
	host := newJoinHost(t, feishu.fakeFeishuServer, capPort, t.Context())
	svc := joinService(t, host)
	p := svc.MeetingProvider()
	j, err := p.Join(t.Context(), meetingwire.JoinOrder{Account: "ou_owner", Meeting: "555666777", Title: "PRIVATE-MARKER", Private: true,
		GiveUp: time.Now().Add(time.Hour), Background: true})
	if err != nil || j.State != meetingwire.MeetingJoinStateWaiting {
		t.Fatalf("Join = %+v, %v", j, err)
	}
	kept := host.kept(t)
	if len(kept) != 1 || !kept[0].Private {
		t.Fatalf("the wait does not keep that its event is private: %+v", kept)
	}
	// The wait fails in the background: the owner is told by the meeting's number.
	feishu.fakeFeishuServer.mu.Lock()
	feishu.joinErrCode, feishu.joinErrMsg = 121009, "password required"
	feishu.fakeFeishuServer.mu.Unlock()
	waitUntil(t, "the owner told of the failed wait", func() bool { return len(feishu.ownerTexts()) > 0 })
	texts := feishu.ownerTexts()
	if len(texts) != 1 || strings.Contains(texts[0], "PRIVATE-MARKER") || !strings.Contains(texts[0], "6777") {
		t.Fatalf("owner told %q", texts)
	}
}

// joinCallCount is how many bots/join calls Feishu had.
func (j *joinFeishu) joinCallCount() int {
	j.fakeFeishuServer.mu.Lock()
	defer j.fakeFeishuServer.mu.Unlock()
	return len(j.joinCalls)
}

// An occurrence says the owner's answer to it, which the auto-join rules read: the organizer's own event counts as
// accepted, and an event with no answer as not answered.
func TestAnOccurrenceSaysTheOwnersAnswer(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	base := larkmeetingwire.CalendarMeeting{Event: "e_0", Title: "Review", Start: now, End: now.Add(time.Hour), FeishuVideo: true,
		MeetingURL: "https://vc.feishu.cn/j/111222333"}
	for name, c := range map[string]struct {
		edit func(m *larkmeetingwire.CalendarMeeting)
		want meetingwire.Answer
	}{
		"accepted":     {func(m *larkmeetingwire.CalendarMeeting) { m.RSVP = "accept" }, meetingwire.AnswerAccepted},
		"tentative":    {func(m *larkmeetingwire.CalendarMeeting) { m.RSVP = "tentative" }, meetingwire.AnswerTentative},
		"not answered": {func(*larkmeetingwire.CalendarMeeting) {}, meetingwire.AnswerNone},
		"organizer":    {func(m *larkmeetingwire.CalendarMeeting) { m.OwnOrganized = true }, meetingwire.AnswerAccepted},
		"declined":     {func(m *larkmeetingwire.CalendarMeeting) { m.RSVP = " Decline " }, meetingwire.AnswerNone},
	} {
		m := base
		c.edit(&m)
		o, ok := occurrenceOf(m)
		if !ok || o.Answer != c.want {
			t.Errorf("%s: answer = %q (%v), want %q", name, o.Answer, ok, c.want)
		}
	}
	noVideo := base
	noVideo.FeishuVideo = false
	if _, ok := occurrenceOf(noVideo); ok {
		t.Error("an event without a Feishu video meeting is an occurrence the meetings layer may book")
	}
}
