package extmgr

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/botport"
)

// The meeting service finds the owner's grant on its host by these methods (meetingbot ownerGrantHost): a host that
// lost one would quietly ask as the app only.
func TestLarkMeetingHostOffersTheOwnersGrant(t *testing.T) {
	var h any = &larkMeetingHost{}
	if _, ok := h.(interface {
		OwnerMeetingToken(ctx context.Context, owner, refused string) (string, bool, error)
		AskOwnerMeetingGrant(ctx context.Context, owner string, done func()) (string, error)
		AwaitOwnerMeetingGrant(ctx context.Context, owner string, done func()) bool
	}); !ok {
		t.Fatal("larkMeetingHost no longer offers the owner's meeting grant")
	}
	// Without the Lark user sync (no store, a member hub) there is no grant and no ask.
	m := &Manager{}
	host := larkMeetingHost{m}
	if tok, ok, err := host.OwnerMeetingToken(t.Context(), "ou_owner", ""); tok != "" || ok || err != nil {
		t.Fatalf("OwnerMeetingToken without a sync = %q %v %v", tok, ok, err)
	}
	if link, err := host.AskOwnerMeetingGrant(t.Context(), "ou_owner", nil); link != "" || err == nil {
		t.Fatalf("AskOwnerMeetingGrant without a sync = %q %v", link, err)
	}
	if host.AwaitOwnerMeetingGrant(t.Context(), "ou_owner", nil) {
		t.Fatal("AwaitOwnerMeetingGrant without a sync joined something")
	}
}

// The owner's grant is given to a meeting only for the owner its gate answered, while they are the one paired now with
// joining meetings on: a meeting asking for an owner paired before (or none), with joining switched off, or on a member
// hub gets no token (for the meeting or the calendar), no authorization page and no wait, and the grant holder is never
// asked for them.
func TestTheOwnersMeetingGrantIsGivenOnlyForTheOwnerPairedNow(t *testing.T) {
	needsLarkModule(t)
	for _, c := range []struct {
		name   string
		owner  string
		off    bool
		member bool
		given  bool
	}{
		{name: "the owner paired now, joining on", owner: "ou_owner", given: true},
		{name: "an owner paired before", owner: "ou_alice"},
		{name: "no owner", owner: ""},
		{name: "joining switched off", owner: "ou_owner", off: true},
		{name: "a member hub", owner: "ou_owner", member: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newTestManager(t)
			grants := &fakeOwnerGrants{}
			h.bots.mu.Lock()
			h.bots.loaded = true
			h.bots.set = FeishuBotSettings{Enabled: true, Owner: &BotOwner{OpenID: "ou_owner"}, Features: BotFeatures{Meetings: !c.off}}
			h.bots.mu.Unlock()
			h.bots.syncMu.Lock()
			h.bots.sync = grants
			h.bots.syncMu.Unlock()
			h.isMemberNow.Store(c.member)
			host := larkMeetingHost{h}

			tok, ok, err := host.OwnerMeetingToken(t.Context(), c.owner, "")
			if err != nil || ok != c.given || (tok != "") != c.given {
				t.Fatalf("OwnerMeetingToken(%q) = %q %v %v; want given %v", c.owner, tok, ok, err, c.given)
			}
			if link, err := host.AskOwnerMeetingGrant(t.Context(), c.owner, nil); (err == nil && link != "") != c.given {
				t.Fatalf("AskOwnerMeetingGrant(%q) = %q %v; want given %v", c.owner, link, err, c.given)
			}
			if host.AwaitOwnerMeetingGrant(t.Context(), c.owner, nil) != c.given {
				t.Fatalf("AwaitOwnerMeetingGrant(%q); want given %v", c.owner, c.given)
			}
			if tok, ok, err := host.OwnerCalendarToken(t.Context(), c.owner, "u-refused"); err != nil || ok != c.given || (tok != "") != c.given {
				t.Fatalf("OwnerCalendarToken(%q) = %q %v %v; want given %v", c.owner, tok, ok, err, c.given)
			}
			for _, asked := range grants.asked {
				if asked != "ou_owner" || !c.given {
					t.Fatalf("the grant holder was asked for %q", asked)
				}
			}
		})
	}
}

// fakeOwnerGrants is the Lark user sync's hold of the owner's grant (larksync), recording whom it was asked for.
type fakeOwnerGrants struct {
	botport.SyncService
	asked []string
}

func (g *fakeOwnerGrants) OwnerToken(_ context.Context, owner, _, _ string) (string, bool, error) {
	g.asked = append(g.asked, owner)
	return "u-token-" + owner, true, nil
}

func (g *fakeOwnerGrants) AskOwner(_ context.Context, owner, _ string, _ func()) (string, error) {
	g.asked = append(g.asked, owner)
	return "https://example.test/authorize", nil
}

func (g *fakeOwnerGrants) AwaitOwner(_ context.Context, owner string, _ func()) bool {
	g.asked = append(g.asked, owner)
	return true
}

func (g *fakeOwnerGrants) CanAskOwner(context.Context) bool { return true }

func (g *fakeOwnerGrants) OwnerAskLink(_ context.Context, owner, _ string) (string, bool) {
	g.asked = append(g.asked, owner)
	return "", false
}
