package urgentcall

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// fakeHost is the component's Host in its tests: the platform's fake, and no hub, card, track or chat channel behind
// it. A test that needs one of those answers gives this struct the field that says it.
type fakeHost struct {
	*platformtest.FakeBase
}

var errNoFake = errors.New("urgentcall test: not faked")

func (fakeHost) Presence(context.Context, time.Time, string) assistantwire.UrgentCallPresence {
	return assistantwire.UrgentCallPresence{}
}

func (fakeHost) ChannelsCopied(string, string, string, string) {}

func (fakeHost) ChannelsPushed(string, string, string, string) {}

func (fakeHost) ExitRedacts(context.Context, string, string, string) bool { return false }

func (fakeHost) JustMeNow(string, string) bool { return false }

func (fakeHost) MainConversation(context.Context) (machine, conversation string) { return "", "" }

func (fakeHost) NorthStarNoted() {}

func (fakeHost) PendingIx(string) (proto.Interaction, bool) { return proto.Interaction{}, false }

func (fakeHost) PushResult(context.Context, assistantwire.Notification) (assistantwire.NotifyResult, error) {
	return assistantwire.NotifyResult{}, errNoFake
}

func (fakeHost) RecordNotify(context.Context, string, string, string) {}

func (fakeHost) RedactedNotice(context.Context, i18n.Lang, string) (string, string) { return "", "" }

func (fakeHost) ReviewCallLive(context.Context, db.UrgentCall, string, wireids.DeviceID, time.Time) {}

func (fakeHost) Ringer() CallRinger { return nil }

func (fakeHost) SelfSpace(context.Context, string) (string, bool) { return "", false }

func (fakeHost) ToolsChanged() {}

func (fakeHost) TrackRedacts(context.Context, string) bool { return false }

func (fakeHost) WorkEvent(string, string, string, map[string]any) {}

func TestAppointmentReviewCompatibility(t *testing.T) {
	const review assistantwire.WeeklyReviewID = "2026-W49"
	now := time.Now()
	legacy := NewReviewCall(review, "Meeting", "Review", now)
	booked := NewAppointmentCall(review, "Meeting", now)
	if legacy.Matter == booked.Matter || booked.Attempt != 1 || booked.Step != StepRingTimeout {
		t.Fatalf("not an independent one-shot meeting: %+v", booked)
	}
	for _, call := range []db.UrgentCall{legacy, booked} {
		view := urgentCallView(call)
		if view["kind"] != assistantwire.UrgentCallKindReview || view["review"] != review || view["max_seconds"] != 600 {
			t.Fatalf("incompatible review call: %+v", view)
		}
	}
}

type meetingStore struct {
	CallStore
	call db.UrgentCall
}

func (store *meetingStore) UrgentCall(context.Context, string) (db.UrgentCall, bool, error) {
	return store.call, true, nil
}

func (store *meetingStore) UpdateUrgentCall(_ context.Context, call db.UrgentCall) (bool, error) {
	store.call = call
	return true, nil
}

type meetingHost struct {
	fakeHost
	pushes int
}

func (host *meetingHost) PushResult(context.Context, assistantwire.Notification) (assistantwire.NotifyResult, error) {
	host.pushes++
	return assistantwire.NotifyResult{}, nil
}

func TestAppointmentCallsDoNotEscalate(test *testing.T) {
	now := time.Now()
	call := NewExtensionAppointmentCall(db.TodoAppointment{Owner: assistantwire.AppointmentInstallation{Extension: "sample"}, Binding: "opaque", Title: "Planning"}, now)
	view := urgentCallView(call)
	if call.Why != WhyAppointment || call.Matter != "appointment:sample:opaque" || view["kind"] != nil || view["review"] != nil || view["max_seconds"] != nil {
		test.Fatalf("unexpected appointment identity: %+v", view)
	}
	host := &meetingHost{fakeHost: fakeHost{platformtest.NewBase(test)}}
	component := New(host)
	for _, meeting := range []db.UrgentCall{call, NewAppointmentCall("2026-W49", "Meeting", now)} {
		for _, state := range []string{CallMissed, CallDeclined} {
			store := &meetingStore{call: meeting}
			next, err := component.reportCall(test.Context(), store, meeting.ID, callReport{state: state}, now)
			if err != nil || next.State != state || next.Step != "" || next.NextAt != nil || host.pushes != 0 || urgentCounted(next) {
				test.Fatalf("meeting escalated: %+v, pushes=%d, err=%v", next, host.pushes, err)
			}
		}
	}
	urgent := db.UrgentCall{ID: "urgent", Why: WhyRule, State: CallRinging, Attempt: 1}
	store := &meetingStore{call: urgent}
	component.urgentMissed(test.Context(), store, urgent, now)
	if !urgentCounted(urgent) || store.call.Step != StepRetry || store.call.NextAt == nil {
		test.Fatalf("urgent retry lost: %+v", store.call)
	}
	store.call = urgent
	if _, err := component.reportCall(test.Context(), store, urgent.ID, callReport{state: CallDeclined}, now); err != nil || host.pushes != 1 {
		test.Fatalf("urgent push lost: pushes=%d, err=%v", host.pushes, err)
	}
}

// New builds the component on a fake Host alone, so the component's tests compile and run without the assistant's root
// package, which is what a component is for (docs/server/architecture.md "The assistant root package"); its routes are
// the six the apps call.
func TestNewTakesNoService(t *testing.T) {
	base := platformtest.NewBase(t)
	c := New(fakeHost{base})
	if c.host.Store() == nil {
		t.Fatal("the component's Host hands it no store")
	}
	c.Routes()
	want := []string{"GET /api/v1/assistant/urgent-call", "PUT /api/v1/assistant/urgent-call",
		"POST /api/v1/assistant/urgent-call/test", "POST /api/v1/assistant/urgent-call/undo-tighten",
		"GET /api/v1/assistant/calls", "GET /api/v1/assistant/calls/{id}",
		"POST /api/v1/assistant/calls/{id}/state", "POST /api/v1/assistant/calls/{id}/feedback"}
	if got := base.Patterns(); !slices.Equal(got, want) {
		t.Fatalf("routes %v, want %v", got, want)
	}
}
