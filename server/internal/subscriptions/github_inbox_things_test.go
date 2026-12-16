//go:build !persona_core_only && !persona_without_github

package subscriptions_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/connector/conformance/githubtest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/githubwire"
	_ "github.com/nwverse/persona/server/internal/modules/all"
	"github.com/nwverse/persona/server/internal/subscriptions"
)

func init() { githubtest.RunChild() }

func githubInboxRecipe() subscriptions.Recipe {
	return subscriptions.Recipe{Mode: wire.ConnectorSubscriptionModeThings, Tool: subscriptions.InboxThingsTool, ItemsPath: "$.things",
		Kind: wire.ConnectorSubscriptionKindSubNotice, GroupBy: wire.ConnectorSubscriptionGroupThread}
}

// GitHub's Inbox feed switched to its default subscription hands the Inbox, under GitHub's own id, exactly the rows its
// Collect does (#6404, G1 of the migration): the same fixtures, through the real subscription service and the generic
// inbox_things (#6381), which answers GitHub's Collect. Collect has no side effects: read again, before and after the
// subscription read it, it has the same rows.
func TestTheSwitchedGitHubFeedHandsCollectsRows(t *testing.T) {
	ctx := t.Context()
	c := githubtest.OpenInbox(t)
	want, err := c.Collect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(want) != 2 {
		t.Fatalf("want the review request and assignment, got %+v", want)
	}
	for _, row := range want {
		if row.Thread == "example-org/example-repo#12" && row.LegacyLast == "" {
			t.Fatalf("the program's Collect lost the PR's legacy cursor: %+v", row)
		}
	}
	again, err := c.Collect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sameRows(t, "Collect read again", again, want)
	svc := subscriptions.New(subscriptions.Options{Store: subscriptions.NewMemStore(), Connectors: oneConnector{c},
		Location: func() *time.Location { return time.UTC }})
	if _, err := svc.Migrate(ctx, subscriptions.Migration{Connector: githubwire.ID, Source: githubwire.ID, Label: c.Name(), Recipe: githubInboxRecipe()}, true,
		subscriptions.Actor{ID: "device:phone"}); err != nil {
		t.Fatal(err)
	}
	svc.RunDue(ctx)
	sameRows(t, "the switched feed", switchedRows(t, svc, githubwire.ID), want)
	after, err := c.Collect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sameRows(t, "Collect after the subscription read it", after, want)
}

// The latest answer kept (#13637) changes nothing GitHub's switched feed hands the Inbox: with one row a thread, it
// is each thread's newest stored, what the feed handed before, after the first run and after another.
func TestTheKeptAnswerHandsWhatGitHubsFeedHandedBefore(t *testing.T) {
	ctx := t.Context()
	c := githubtest.OpenInbox(t)
	store, clock := subscriptions.NewMemStore(), &stepClock{t: time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)}
	svc := subscriptions.New(subscriptions.Options{Store: store, Connectors: oneConnector{c}, Clock: clock,
		Location: func() *time.Location { return time.UTC }})
	sub, err := svc.Migrate(ctx, subscriptions.Migration{Connector: githubwire.ID, Source: githubwire.ID, Label: c.Name(), Recipe: githubInboxRecipe()}, true,
		subscriptions.Actor{ID: "device:phone"})
	if err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 2; run++ {
		clock.step(time.Hour)
		svc.RunDue(ctx)
		after := switchedRows(t, svc, githubwire.ID)
		cur, err := store.GetSubscription(ctx, sub.ID)
		if err != nil {
			t.Fatal(err)
		}
		if cur == nil || cur.AnswerAt == nil || !cur.AnswerAt.Equal(clock.Now()) {
			t.Fatalf("run %d kept no answer: %+v", run, cur)
		}
		old := *cur
		old.Answer, old.AnswerAt = nil, nil // as a build before #13637 hands it
		if ok, err := store.UpdateSubscription(ctx, old, cur.Revision); !ok || err != nil {
			t.Fatal(ok, err)
		}
		sameRows(t, "the kept answer against each thread's newest stored", after, switchedRows(t, svc, githubwire.ID))
	}
}

// Fail the item insert after the transaction has claimed the keys and updated the cursor.
type brokenGitHubItems struct {
	subscriptions.DB
	failed bool
}

func (d *brokenGitHubItems) CommitSubscriptionRun(ctx context.Context, id string,
	merge func([]byte, int64, map[string]bool) ([]byte, error), seen []db.SubscriptionSeenRow,
	items []db.SubscriptionItemRow, read []string, now time.Time) error {
	if id == subscriptions.MigrationID(githubwire.ID) && len(items) > 0 {
		items[0].Data = []byte("{")
		d.failed = true
	}
	return d.DB.CommitSubscriptionRun(ctx, id, merge, seen, items, read, now)
}

func TestGitHubSubscriptionCheckpointPostgres(t *testing.T) {
	ctx := t.Context()
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip(dbtest.Env + " not set")
	}
	d, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	c := githubtest.OpenInbox(t)
	want, err := c.Collect(ctx)
	if err != nil || len(want) != 2 {
		t.Fatalf("collect: %v, %v", want, err)
	}
	clock := &stepClock{t: want[len(want)-1].At.Add(time.Hour)}
	var deliveries int
	service := func(database subscriptions.DB) *subscriptions.Service {
		return subscriptions.New(subscriptions.Options{
			Store: subscriptions.NewDBStore(database), Connectors: oneConnector{c}, Clock: clock,
			Location: func() *time.Location { return time.UTC },
			Delivered: func(sub subscriptions.Subscription) {
				if sub.ID == subscriptions.MigrationID(githubwire.ID) {
					deliveries++
				}
			},
		})
	}
	broken := &brokenGitHubItems{DB: d}
	svc := service(broken)
	sub, err := svc.Migrate(ctx, subscriptions.Migration{Connector: githubwire.ID, Source: githubwire.ID,
		Label: c.Name(), Recipe: githubInboxRecipe()}, true, subscriptions.Actor{ID: "device:phone"})
	if err != nil {
		t.Fatal(err)
	}
	store := subscriptions.NewDBStore(d)
	defer store.DeleteSubscription(ctx, sub.ID)
	load := func() subscriptions.Subscription {
		cur, err := store.GetSubscription(ctx, sub.ID)
		if err != nil || cur == nil {
			t.Fatalf("read subscription: %v, %v", cur, err)
		}
		return *cur
	}
	old := want[0].At.Add(-time.Hour)
	prev := load()
	prev.SinceAt = &old
	if ok, err := store.UpdateSubscription(ctx, prev, prev.Revision); err != nil || !ok {
		t.Fatalf("seed cursor: %t, %v", ok, err)
	}
	svc.RunDue(ctx)
	cur := load()
	if !broken.failed || deliveries != 0 || cur.LeaseUntil == nil || cur.SinceAt == nil || !cur.SinceAt.Equal(old) ||
		cur.AnswerAt != nil || len(switchedRows(t, svc, githubwire.ID)) != 0 {
		t.Fatalf("failed run escaped the transaction: %+v, deliveries %d", cur, deliveries)
	}
	restarted := service(d)
	restarted.RunDue(ctx)
	if load().AnswerAt != nil {
		t.Fatal("the replacement ran before the failed worker's lease expired")
	}
	clock.step(time.Hour)
	restarted.RunDue(ctx)
	cur = load()
	if cur.SinceAt == nil || !cur.SinceAt.Equal(want[len(want)-1].At) || cur.LastNewCount != len(want) || deliveries != 1 {
		t.Fatalf("retry did not commit the cursor and both rows: %+v, deliveries %d", cur, deliveries)
	}
	sameRows(t, "retry", switchedRows(t, restarted, githubwire.ID), want)
	clock.step(time.Hour)
	c = githubtest.OpenInbox(t)
	replay := service(d)
	replay.RunDue(ctx)
	after := load()
	held, err := store.HeldItems(ctx, sub.ID, subscriptions.ItemQuery{Limit: 10})
	if err != nil || len(held) != len(want) || after.AnswerAt == nil || !after.AnswerAt.Equal(clock.Now()) ||
		after.LastNewCount != 0 || after.SinceAt == nil || !after.SinceAt.Equal(*cur.SinceAt) || deliveries != 1 {
		t.Fatalf("replay: %d rows, %d deliveries, %+v, %v", len(held), deliveries, after, err)
	}
	sameRows(t, "replay", switchedRows(t, replay, githubwire.ID), want)
}
