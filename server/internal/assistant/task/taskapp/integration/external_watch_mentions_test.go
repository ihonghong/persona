package integration_test

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

type watchEventStore struct {
	*memPersonalInboxStore
	mu     sync.Mutex
	events []w.ExternalInboxEvent
}

func (s *watchEventStore) SaveExternalInboxItems(ctx context.Context, rows []db.InboxRow, events []w.ExternalInboxEvent, _ time.Time) error {
	for _, row := range rows {
		if err := s.PutInboxItem(ctx, row.ID, row.Data, row.UpdatedAt, row.DoneAt); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, events...)
	return nil
}

func (s *watchEventStore) saved() []w.ExternalInboxEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.events)
}

func (*watchEventStore) ConfiguredExternalRefs(context.Context, []w.ExternalRef) ([]w.ExternalRef, error) {
	return nil, nil
}

func (*watchEventStore) ExternalInboxCaptureRefs(_ context.Context, refs []w.ExternalRef) ([]w.ExternalRef, []w.ExternalRef, error) {
	return nil, refs, nil
}

func (*watchEventStore) ClaimExternalWatchHit(context.Context, w.ExternalWatchID, string, time.Time) (w.ExternalWatch, bool, error) {
	return w.ExternalWatch{}, false, nil
}

func (*watchEventStore) ReleaseExternalWatchHit(context.Context, w.ExternalWatchID, string, time.Time) error {
	return nil
}

func (*watchEventStore) ClaimLegacyExternalInbox(context.Context, []w.ExternalInboxEvent, string, time.Time) (bool, error) {
	return false, nil
}

func (*watchEventStore) ExternalRoutingConfiguration(context.Context, []w.ExternalRef) (w.ExternalRoutingConfiguration, error) {
	return w.ExternalRoutingConfiguration{}, nil
}

func (*watchEventStore) AcquireExternalInboxSweepLease(context.Context, string, time.Duration) (*db.ManagerBackgroundLease, error) {
	return nil, nil
}

func (*watchEventStore) RenewExternalInboxSweepLease(context.Context, *db.ManagerBackgroundLease, time.Duration) error {
	return nil
}

func (*watchEventStore) ReleaseExternalInboxSweepLease(context.Context, *db.ManagerBackgroundLease) error {
	return nil
}

func (*watchEventStore) ReadyExternalInboxEvents(context.Context, time.Time, int) ([]w.ExternalInboxWork, error) {
	return nil, nil
}

func (*watchEventStore) LoadExternalInboxItem(context.Context, w.ExternalInboxItemID) (json.RawMessage, error) {
	return nil, nil
}

func (*watchEventStore) RecentExternalInboxOwners(context.Context, w.ExternalRef, string) ([]w.ExternalInboxDelivery, error) {
	return nil, nil
}

func (*watchEventStore) SaveExternalInboxProgress(context.Context, string, time.Time, *w.ExternalInboxPlan, bool) error {
	return nil
}

func TestExternalWatchMatchesConnectorOwnerMentionsAndDirectChats(t *testing.T) {
	st := &watchEventStore{memPersonalInboxStore: newMemPersonalInboxStore(t)}
	svc := assistant.New(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
	thing := func(thread, kind, title, preview string, mentioned bool) connectorwire.InboxThing {
		return connectorwire.InboxThing{Thread: thread, Kind: kind, Title: title, Preview: preview, Mentioned: mentioned,
			Last: thread + ":1", Sender: "Example Peer", At: time.Now()}
	}
	if err := svc.InboxCollected(t.Context(), w.InboxRound{Sources: []w.InboxSource{{ID: "teamchat", Things: []connectorwire.InboxThing{
		thing("finance", "mention", "Finance room", "@Example Owner the billing report is ready", true),
		thing("alice", "dm", "Alice", "a billing question for you", false),
		thing("random", "group", "Random room", "billing chatter, nothing for you", false),
		thing("announcements", "mention", "Announcements room", "@all billing closes on Friday", false),
		thing("bob", "dm", "Bob", "lunch today?", false),
		thing("helper", "bot", "Helper bot", "your billing summary", false),
	}}}}); err != nil {
		t.Fatal(err)
	}
	rule := w.ExternalWatch{ID: "watch_billing_for_me", Status: w.ExternalWatchActive, ExternalWatchInput: w.ExternalWatchInput{
		ExternalRef: w.ExternalRef{Provider: "teamchat", Container: w.ExternalRefNode{Kind: "source", ID: "teamchat"}},
		PreFilter:   w.ExternalPreFilter{Keywords: []string{"billing"}, Mentions: []string{"me", "dm"}},
	}}
	wantMentions := map[string][]string{
		"Finance room": {w.ExternalMentionMe}, "Alice": {w.ExternalMentionDirect}, "Random room": nil,
		"Announcements room": nil, "Bob": {w.ExternalMentionDirect}, "Helper bot": nil,
	}
	events := st.saved()
	var captured, matched []string
	for _, ev := range events {
		captured = append(captured, ev.Title)
		if want, ok := wantMentions[ev.Title]; !ok || !slices.Equal(ev.Mentions, want) {
			t.Errorf("event %q has mentions %q, want %q", ev.Title, ev.Mentions, want)
		}
		if len(taskapp.SelectExternalWatches(ev, []w.ExternalWatch{rule})) == 1 {
			matched = append(matched, ev.Title)
		}
	}
	if len(events) != 6 {
		t.Fatalf("captured %q, want one event per thing", captured)
	}
	if slices.Sort(matched); !slices.Equal(matched, []string{"Alice", "Finance room"}) {
		t.Fatalf("watch matched %q, want the owner's mention and the direct chat with the keyword", matched)
	}
}

func TestMigratedLarkEventsReportMentionAndDirectFlags(t *testing.T) {
	for _, tc := range []struct {
		name      string
		kind      string
		block     string
		mentioned bool
		want      []string
	}{
		{"an unread @me", "mention", `"is_group":true,"at_me":true`, false, []string{w.ExternalMentionMe}},
		{"@all only", "mention", `"is_group":true,"at_all":true`, false, []string{w.ExternalMentionAll}},
		{"@me also flagged by the connector", "mention", `"is_group":true,"at_me":true`, true, []string{w.ExternalMentionMe}},
		{"a direct chat", "dm", `"is_group":false`, false, []string{w.ExternalMentionDirect}},
		{"a group without flags", "group", `"is_group":true`, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := &watchEventStore{memPersonalInboxStore: newMemPersonalInboxStore(t)}
			svc := assistant.New(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
			thing := connectorwire.InboxThing{Thread: "chat:feed_example", Kind: tc.kind, Title: "Example chat", Preview: "the billing report is ready",
				Mentioned: tc.mentioned, Last: "om_example_1", Sender: "Example Peer", At: time.Now(),
				Extra: &connectorwire.ThingExtra{Lark: json.RawMessage(`{"account_id":1,"feed_id":"feed_example",` + tc.block + `}`)}}
			if err := svc.InboxCollected(t.Context(), w.InboxRound{Sources: []w.InboxSource{{ID: "lark", Migrated: true, Things: []connectorwire.InboxThing{thing}}}}); err != nil {
				t.Fatal(err)
			}
			events := st.saved()
			if len(events) != 1 || !slices.Equal(events[0].Mentions, tc.want) {
				t.Fatalf("events %+v, want one event with mentions %q", events, tc.want)
			}
		})
	}
}
