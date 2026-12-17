package truth

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type capture struct {
	complete bool
	live     []string
}

func (c *capture) ReconcileMatters(_ context.Context, _, live []string, complete bool, _ time.Time, _ bool) ([]db.MatterTransition, error) {
	c.live, c.complete = live, complete
	return nil, nil
}
func TestSweepCarriers(t *testing.T) {
	now := time.Now()
	later := now.Add(time.Hour)
	for _, source := range []string{"", "agents", "questions", "schedule"} {
		p := Read(t.Context(), scan(func(p *Projection) {
			p.Ask("question", "answer")
			if source != "" {
				p.Missing(source)
			}
		}))
		s := NewSweep(p, now)
		s.Follow("scheduled", later)
		s.Follow("expired", now)
		s.Observe("working", true, time.Time{}, nil)
		s.Observe("park", false, later, nil)
		w := &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal, Until: later, Target: assistantwire.TaskWaitTarget{Ref: "event"}}
		s.Observe("external", false, time.Time{}, w)
		w.WaitingOn = assistantwire.WaitUser
		s.Observe("unverified", false, time.Time{}, w)
		for _, id := range []string{"scheduled", "expired", "answer", "stopped"} {
			s.Observe(id, false, now, nil)
		}
		var got capture
		if err := s.Apply(t.Context(), &got, "", nil); err != nil || got.complete != (source == "") || !slices.Equal(got.live, []string{"working", "park", "external", "scheduled", "answer"}) {
			t.Fatalf("%s: %+v %v", source, got, err)
		}
	}
}

func TestNodeFailureIsLocalToItsTree(t *testing.T) {
	p := Read(t.Context(), scan(func(p *Projection) { p.Unreachable("offline") }))
	s := NewSweep(p, time.Now())
	s.Observe("offline", false, time.Time{}, nil)
	s.Observe("other", false, time.Time{}, nil)
	if p.Complete() || !slices.Equal(s.seen, []string{"other"}) {
		t.Fatal(s.seen)
	}
	var got capture
	if err := s.Apply(t.Context(), &got, "", nil); err != nil || !got.complete {
		t.Fatal(err)
	}
}

type participants struct {
	calls int
	err   error
}

func (p *participants) A2AWaitingParticipants(_ context.Context, refs []db.A2AParticipant) ([]db.A2AParticipant, error) {
	p.calls++
	return refs, p.err
}
func TestParticipantBatch(t *testing.T) {
	refs := map[int][]string{}
	for i := range 100 {
		refs[i] = []string{strconv.Itoa(i)}
	}
	for _, failure := range []error{nil, context.DeadlineExceeded} {
		reader := &participants{err: failure}
		p := Read(t.Context(), scan(func(p *Projection) {
			ReadParticipants(t.Context(), p, reader, refs, func(i int) db.A2AParticipant {
				id := strconv.Itoa(i)
				return db.A2AParticipant{Owner: "owner" + id, Machine: "node", Session: id}
			})
		}))
		if p.Complete() != (failure == nil) || reader.calls != 1 || failure == nil && len(p.ids) != 100 {
			t.Fatalf("calls %d, complete %t, count %d", reader.calls, p.Complete(), len(p.ids))
		}
	}
}

type incidents struct{ changes []db.MatterTransition }

func (f incidents) ReconcileMatters(context.Context, []string, []string, bool, time.Time, bool) ([]db.MatterTransition, error) {
	return f.changes, nil
}
func TestMatterEscalationsAggregateBeforeQueueing(t *testing.T) {
	now := time.Now()
	f := incidents{[]db.MatterTransition{{ID: "first", Supervisor: "private", State: "escalated", At: now}, {ID: "second", Supervisor: "other", State: "escalated", At: now}}}
	calls := 0
	if err := NewSweep(Projection{}, now).Apply(t.Context(), f, "main", func(id, kind, key, to string) {
		calls++
		if id != "" || kind != Escalated || to != "main" || key != now.UTC().Format(time.RFC3339Nano) {
			t.Fatal(id, kind, key, to)
		}
	}); err != nil || calls != 1 {
		t.Fatal(calls, err)
	}
}

func TestParkDueActive(t *testing.T) {
	now := time.Now().UTC()
	until := now.Add(-48 * time.Hour)
	const maxResends = 3
	const resendAfter = 24 * time.Hour
	if !ParkDueActive(true, time.Time{}, until, time.Time{}, 0, maxResends, resendAfter, now) {
		t.Fatal("pending parked_due signal must stay active")
	}
	if ParkDueActive(false, time.Time{}, until, time.Time{}, 0, maxResends, resendAfter, now) {
		t.Fatal("park with no parked_due signal and zero DueAt (handoff/todo-wait) must not stay active past Until")
	}
	if ParkDueActive(false, until, until, time.Time{}, maxResends, maxResends, resendAfter, now) {
		t.Fatal("exhausted resends past resend window must not stay active")
	}
	if !ParkDueActive(false, now.Add(-time.Hour), until, time.Time{}, maxResends, maxResends, resendAfter, now) {
		t.Fatal("final resend still inside its resend window must stay active")
	}
	if !ParkDueActive(false, now.Add(-time.Hour), until, time.Time{}, 1, maxResends, resendAfter, now) {
		t.Fatal("in-window undelivered resend must stay active")
	}
	if ParkDueActive(false, until, until, time.Time{}, 1, maxResends, resendAfter, now) {
		t.Fatal("expired resend window must not stay active")
	}
}
