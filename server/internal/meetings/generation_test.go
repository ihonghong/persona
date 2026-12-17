package meetings

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/meetingwire"
)

// A provider's joining generation revokes: what was made under an older one is never handed over or joined, and every
// release of the hold keeps its join to stop until the provider says it let go.

// Joining now at another provider lets a hold at a provider switched off (or whose account changed) go: its wait is
// kept to stop all the same, so turning that provider on again finds nothing waiting.
func TestJoiningNowElsewhereStopsTheWaitOfAProviderSwitchedOff(t *testing.T) {
	for name, change := range map[string]func(p *fakeProvider){
		"off":             func(p *fakeProvider) { p.state = meetingwire.BindingOff },
		"another_account": func(p *fakeProvider) { p.owner = "acct-2" },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			other := newFakeProvider()
			other.id = "other"
			r.host.mu.Lock()
			r.host.providers = append(r.host.providers, other)
			r.host.mu.Unlock()
			start := base.Add(time.Hour)
			r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
			r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", Input: "111111111", Start: start})
			r.at(start.Add(-4 * time.Minute))
			first := r.p.joined()[0].JoinID

			r.p.set(change) // before any sweep or revocation saw it
			j, err := r.svc.Join(t.Context(), meetingwire.MeetingJoinRequest{Provider: "other", Input: "222222222"})
			if err != nil || j.State != meetingwire.MeetingJoinStateJoined {
				t.Fatalf("join now at the other provider: %+v, %v", j, err)
			}
			if !strings.Contains(r.host.stored(), `"kind":"stop"`) {
				t.Fatalf("the hold was let go without keeping its join to stop: %s", r.host.stored())
			}
			r.at(start.Add(-3 * time.Minute))
			r.p.set(func(p *fakeProvider) { p.state, p.owner = meetingwire.BindingReady, "acct-1" })
			r.at(start.Add(-2 * time.Minute))
			r.p.mu.Lock()
			held := r.p.holds[first]
			r.p.mu.Unlock()
			if held != meetingwire.HoldNone || !slices.Contains(r.p.stops(), first) {
				t.Fatalf("the wait at the provider switched back on still holds: %s (stopped %v)", held, r.p.stops())
			}
		})
	}
}

// A revocation whose write failed is not lost with a restart: the provider's generation moved, so the bookings made
// under the old one are never handed over meanwhile, and the first sweep that can write drops them.
func TestARevocationWhoseWriteFailedHoldsAcrossARestart(t *testing.T) {
	r := newRig(t)
	start := base.Add(time.Hour)
	r.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: start})
	r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingOff })
	r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingReady }) // off and on again: two generations on
	r.host.fail(true, false)
	if err := r.svc.Revoke(t.Context(), "fake"); err == nil {
		t.Fatal("a revocation that could not be kept answered success")
	}
	r.svc = r.restart() // what was pending in memory is gone
	r.at(start.Add(-4 * time.Minute))
	if len(r.p.joined()) != 0 {
		t.Fatalf("a booking of an older generation was handed over after a restart: %+v", r.p.joined())
	}
	if list := r.bookings(t); len(list) != 0 {
		t.Fatalf("a booking of an older generation is shown: %+v", list)
	}
	r.host.fail(false, false)
	r.at(start.Add(-3 * time.Minute))
	if strings.Contains(r.host.stored(), `"kind":"booking"`) || len(r.p.joined()) != 0 {
		t.Fatalf("the revoked booking was kept or joined once the write worked: %s joins=%+v", r.host.stored(), r.p.joined())
	}
}

// A wait to stop for an account the provider no longer has is kept until the provider says it let go, as every other.
func TestAWaitToStopOutlivesAnAccountSwitchUntilItLetsGo(t *testing.T) {
	r := newRig(t)
	start := base.Add(time.Hour)
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	b := r.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: start})
	r.at(start.Add(-4 * time.Minute))
	first := r.p.joined()[0].JoinID
	r.p.set(func(p *fakeProvider) { p.slowStops = 10 })
	if _, err := r.svc.Cancel(t.Context(), b.ID, meetingwire.MeetingBookingRepeatOnce); err != nil {
		t.Fatal(err)
	}
	r.p.set(func(p *fakeProvider) { p.owner = "acct-2" })
	r.at(start.Add(2 * time.Minute))
	r.p.mu.Lock()
	held := r.p.holds[first]
	r.p.mu.Unlock()
	if held != meetingwire.HoldNone && len(r.svc.snapshot().stops) == 0 {
		t.Fatalf("the wait to stop was dropped with the account switch while it still holds: %s", held)
	}
	r.p.set(func(p *fakeProvider) { p.slowStops = 0 })
	r.at(start.Add(20 * time.Minute))
	r.p.mu.Lock()
	held = r.p.holds[first]
	r.p.mu.Unlock()
	if held != meetingwire.HoldNone || len(r.svc.snapshot().stops) != 0 {
		t.Fatalf("after it let go: holds=%s stops=%d", held, len(r.svc.snapshot().stops))
	}
}

// A wait to stop whose provider cannot tell is asked again later and later (never more often than maxBackoff), and
// given up only long past its own give-up, when no wait of the provider can be going on any more.
func TestAWaitToStopIsGivenUpOnlyLongPastItsOwnGiveUp(t *testing.T) {
	r := newRig(t)
	start := base.Add(time.Hour)
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	b := r.book(t, meetingwire.MeetingBookingRequest{Input: "111111111", Start: start})
	r.at(start.Add(-4 * time.Minute))
	first := r.p.joined()[0].JoinID
	r.p.set(func(p *fakeProvider) { p.holds[first] = meetingwire.HoldUnknown })
	if _, err := r.svc.Cancel(t.Context(), b.ID, meetingwire.MeetingBookingRepeatOnce); err != nil {
		t.Fatal(err)
	}
	giveUp := start.Add(typedLength) // a typed meeting's wait gives up when it is taken to end
	cur := start
	for cur.Before(giveUp.Add(stopGrace - 10*time.Minute)) {
		cur = cur.Add(10 * time.Minute)
		r.at(cur)
	}
	snap := r.svc.snapshot()
	if len(snap.stops) != 1 {
		t.Fatalf("a wait that could still be going on is no longer kept to stop: stops=%d", len(snap.stops))
	}
	if gap := snap.stops[0].RetryAt.Sub(cur); gap > maxBackoff {
		t.Fatalf("asked again after %v, past maxBackoff", gap)
	}
	r.at(giveUp.Add(stopGrace + time.Minute))
	if n := len(r.svc.snapshot().stops); n != 0 {
		t.Fatalf("a wait long past its own give-up is still kept to stop: stops=%d", n)
	}
}

// Every release of the hold goes through state.letGo, which keeps its join to stop: nothing else in the package
// clears the hold.
func TestEveryReleaseOfTheHoldKeepsItsJoinToStop(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	checked := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				as, ok := n.(*ast.AssignStmt)
				if !ok {
					return true
				}
				for i, lhs := range as.Lhs {
					sel, ok := lhs.(*ast.SelectorExpr)
					if !ok || sel.Sel.Name != "holder" || i >= len(as.Rhs) {
						continue
					}
					checked++
					if id, ok := as.Rhs[i].(*ast.Ident); ok && id.Name == "nil" && fn.Name.Name != "letGo" {
						t.Errorf("%s: %s clears the hold without keeping its join to stop; use state.letGo", fset.Position(as.Pos()), fn.Name.Name)
					}
				}
				return true
			})
		}
	}
	if checked == 0 {
		t.Fatal("no assignment of the hold was found: the check looks at nothing")
	}
}
