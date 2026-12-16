package program

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	gh "github.com/nwverse/persona/server/extensions/github"
)

func TestInboxLegacyLast(t *testing.T) {
	head := func(at, ids string) string { return fmt.Sprintf(`gh-message:{"at":%q,"ids":%s}`, at, ids) }
	review := head(t1, `["review:201"]`)
	inline := head(t1, `["review-comment:202","review:201"]`)
	approval := head(t1, `["review:301"]`)
	reply := head(t2, `["review-comment:302"]`)
	for _, tc := range []struct {
		name, previous, reviewAt, reviewState, inlineAt, notifyAt, wantLast, wantLegacy string
		reviewID, inlineID                                                              int
		epoch                                                                           uint64
	}{
		{name: "F2 same second", reviewID: 201, reviewAt: t1, reviewState: "COMMENTED", inlineID: 202, inlineAt: t1, notifyAt: t1, previous: review, wantLast: inline, wantLegacy: review},
		{name: "F3 later reply", reviewID: 301, reviewAt: t1, reviewState: "APPROVED", inlineID: 302, inlineAt: t2, notifyAt: t2, previous: approval, wantLast: reply, wantLegacy: approval},
		{name: "review only", reviewID: 201, reviewAt: t1, reviewState: "COMMENTED", notifyAt: t1, wantLast: review},
		{name: "same cursor", reviewID: 301, reviewAt: t2, reviewState: "APPROVED", inlineID: 302, inlineAt: t1, notifyAt: t2, wantLast: head(t2, `["review:301"]`)},
		{name: "different account", reviewID: 201, reviewAt: t1, reviewState: "COMMENTED", inlineID: 202, inlineAt: t1, notifyAt: t1, epoch: 2, wantLast: inline + "#2"},
		{name: "built-in checkpoint", reviewID: 201, reviewAt: t1, reviewState: "COMMENTED", inlineID: 202, inlineAt: t1, notifyAt: t1, previous: inline, wantLast: inline},
		{name: "new reply after notification", reviewID: 301, reviewAt: t1, reviewState: "APPROVED", inlineID: 302, inlineAt: t2, notifyAt: t1, wantLast: reply},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := notificationsFixture()
			f.notifications = "[" + note("1", "mention", "PullRequest", "https://api.github.com"+api12, tc.notifyAt) + "]"
			f.comments["/repos/example-org/example-repo/issues/12/comments"] = "[]"
			f.comments[api12+"/reviews"] = fmt.Sprintf(`[{"id":%d,"user":{"login":"alex"},"state":%q,"submitted_at":%q}]`, tc.reviewID, tc.reviewState, tc.reviewAt)
			if tc.inlineID != 0 {
				f.prs[api12] = strings.TrimSuffix(f.prs[api12], "}") + `,"review_comments":1}`
				f.comments[api12+"/comments"] = fmt.Sprintf(`[{"id":%d,"user":{"login":"blair"},"body":"Synthetic inline reply","created_at":%q}]`, tc.inlineID, tc.inlineAt)
			}
			saved := login{Token: oldToken}
			if tc.previous != "" {
				saved.InboxMessages = map[string]gh.MessageRecord{newestMessageThread: {Last: tc.previous, Seen: fixtureDay.Add(10 * time.Hour)}}
			}
			if tc.epoch != 0 {
				saved.Account = &gh.AccountRecord{Login: "me", Epoch: tc.epoch}
			}
			raw, err := json.Marshal(saved)
			if err != nil {
				t.Fatal(err)
			}
			store := &checkpoints{data: raw}
			c := store.start(t, f)
			if _, _, err := c.poller().Poll(t.Context()); err != nil {
				t.Fatal(err)
			}
			got := things(t, c)[newestMessageThread]
			if got.Last != tc.wantLast || got.LegacyLast != tc.wantLegacy || got.At.Format(time.RFC3339) != tc.notifyAt {
				t.Fatalf("collect: Last=%q LegacyLast=%q At=%v, want %q, %q, %s", got.Last, got.LegacyLast, got.At, tc.wantLast, tc.wantLegacy, tc.notifyAt)
			}
		})
	}
}

const newestMessageThread = "example-org/example-repo#12"

func newestMessageFixture(t *testing.T) (*fakeNotifications, *connector) {
	t.Helper()
	f := notificationsFixture()
	c := f.server(t)
	return f, c
}

func replaceNewestMessageData(t *testing.T, f *fakeNotifications, c *connector, mutate func()) {
	t.Helper()
	f.mu.Lock()
	mutate()
	f.mu.Unlock()
	c.inbox.Refresh()
	if _, _, err := c.poller().Poll(context.Background()); err != nil {
		t.Fatalf("poll refreshed fixture: %v", err)
	}
}

func newestMessageThing(t *testing.T, c *connector) (got map[string]wire.ConnectorInboxThing) {
	t.Helper()
	return things(t, c)
}

func TestNewestDistinctCommentsInSameSecond(t *testing.T) {
	f, c := newestMessageFixture(t)
	at := fixtureAt(9*time.Hour + 5*time.Minute)
	f.mu.Lock()
	f.comments["/repos/example-org/example-repo/issues/12/comments"] = `[
		{"id":101,"user":{"login":"alex"},"body":"First synthetic comment.","created_at":"` + at + `"}]`
	f.mu.Unlock()
	c.inbox.Refresh()
	if _, _, err := c.poller().Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	before := newestMessageThing(t, c)[newestMessageThread]
	if before.Last == "" || before.Preview != "First synthetic comment." {
		t.Fatalf("initial comment was not observed: %+v", before)
	}

	replaceNewestMessageData(t, f, c, func() {
		f.comments["/repos/example-org/example-repo/issues/12/comments"] = `[
			{"id":101,"user":{"login":"alex"},"body":"First synthetic comment.","created_at":"` + at + `"},
			{"id":102,"user":{"login":"blair"},"body":"Second synthetic comment.","created_at":"` + at + `"}]`
		f.notifications = "[" + note("1", "author", "PullRequest", "https://api.github.com"+api12, t2) + "]"
	})
	after := newestMessageThing(t, c)[newestMessageThread]
	if after.Last == before.Last {
		t.Fatalf("same-second distinct comment did not advance Last: %q", before.Last)
	}
	if after.Preview != "Second synthetic comment." {
		t.Fatalf("same-second comment id 102 did not win Preview: %+v", after)
	}
}

func TestNewestDistinctSubmittedReviewsInSameSecond(t *testing.T) {
	f, c := newestMessageFixture(t)
	at := fixtureAt(9*time.Hour + 6*time.Minute)
	f.mu.Lock()
	f.comments["/repos/example-org/example-repo/issues/12/comments"] = `[]`
	f.comments["/repos/example-org/example-repo/pulls/12/reviews"] = `[
		{"id":201,"user":{"login":"alex"},"state":"COMMENTED","body":"First synthetic review.","submitted_at":"` + at + `"}]`
	f.mu.Unlock()
	c.inbox.Refresh()
	if _, _, err := c.poller().Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	before := newestMessageThing(t, c)[newestMessageThread]
	if before.Last == "" || before.Preview != "\u8bc4\u5ba1\u4e86 First synthetic review." {
		t.Fatalf("initial review was not observed: %+v", before)
	}

	replaceNewestMessageData(t, f, c, func() {
		f.comments["/repos/example-org/example-repo/pulls/12/reviews"] = `[
			{"id":201,"user":{"login":"alex"},"state":"COMMENTED","body":"First synthetic review.","submitted_at":"` + at + `"},
			{"id":202,"user":{"login":"blair"},"state":"COMMENTED","body":"Second synthetic review.","submitted_at":"` + at + `"}]`
		f.notifications = "[" + note("1", "author", "PullRequest", "https://api.github.com"+api12, t2) + "]"
	})
	after := newestMessageThing(t, c)[newestMessageThread]
	if after.Last == before.Last {
		t.Fatalf("same-second distinct review did not advance Last: %q", before.Last)
	}
	if after.Preview != "\u8bc4\u5ba1\u4e86 Second synthetic review." {
		t.Fatalf("same-second review id 202 did not win Preview: %+v", after)
	}
}

func TestDeletingNewestCommentPreservesLast(t *testing.T) {
	f, c := newestMessageFixture(t)
	older, newest := fixtureAt(9*time.Hour+2*time.Minute), fixtureAt(9*time.Hour+3*time.Minute)
	f.mu.Lock()
	f.comments["/repos/example-org/example-repo/issues/12/comments"] = `[
		{"id":301,"user":{"login":"alex"},"body":"Older synthetic comment.","created_at":"` + older + `"},
		{"id":302,"user":{"login":"blair"},"body":"Newest synthetic comment.","created_at":"` + newest + `"}]`
	f.mu.Unlock()
	c.inbox.Refresh()
	if _, _, err := c.poller().Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	before := newestMessageThing(t, c)[newestMessageThread]
	if before.Last == "" || before.Preview != "Newest synthetic comment." {
		t.Fatalf("initial newest comment was not observed: %+v", before)
	}

	replaceNewestMessageData(t, f, c, func() {
		f.comments["/repos/example-org/example-repo/issues/12/comments"] = `[{"id":301,"user":{"login":"alex"},"body":"Older synthetic comment.","created_at":"` + older + `"}]`
		f.notifications = "[" + note("1", "author", "PullRequest", "https://api.github.com"+api12, fixtureAt(9*time.Hour+4*time.Minute)) + "]"
	})
	after := newestMessageThing(t, c)[newestMessageThread]
	if after.Last != before.Last {
		t.Fatalf("deleting newest comment changed Last: %q \u2192 %q", before.Last, after.Last)
	}
}

func TestDeletingAllCommentsPreservesLast(t *testing.T) {
	f, c := newestMessageFixture(t)
	commentAt := fixtureAt(9*time.Hour + 7*time.Minute)
	f.mu.Lock()
	f.comments["/repos/example-org/example-repo/issues/12/comments"] = `[{"id":401,"user":{"login":"alex"},"body":"Synthetic comment to remove.","created_at":"` + commentAt + `"}]`
	f.mu.Unlock()
	c.inbox.Refresh()
	if _, _, err := c.poller().Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	before := newestMessageThing(t, c)[newestMessageThread]
	if before.Last == "" {
		t.Fatalf("initial comment was not observed: %+v", before)
	}
	replaceNewestMessageData(t, f, c, func() {
		f.comments["/repos/example-org/example-repo/issues/12/comments"] = `[]`
		f.notifications = "[" + note("1", "author", "PullRequest", "https://api.github.com"+api12, fixtureAt(9*time.Hour+8*time.Minute)) + "]"
	})
	after := newestMessageThing(t, c)[newestMessageThread]
	if after.Last != before.Last {
		t.Fatalf("deleting all comments changed Last: %q \u2192 %q", before.Last, after.Last)
	}
}

func TestDismissingLatestReviewPreservesLast(t *testing.T) {
	f, c := newestMessageFixture(t)
	older, latest := fixtureAt(9*time.Hour+9*time.Minute), fixtureAt(9*time.Hour+10*time.Minute)
	f.mu.Lock()
	f.comments["/repos/example-org/example-repo/issues/12/comments"] = `[{"id":501,"user":{"login":"alex"},"body":"Earlier synthetic comment.","created_at":"` + older + `"}]`
	f.comments["/repos/example-org/example-repo/pulls/12/reviews"] = `[{"id":502,"user":{"login":"blair"},"state":"CHANGES_REQUESTED","body":"Synthetic review to dismiss.","submitted_at":"` + latest + `"}]`
	f.mu.Unlock()
	c.inbox.Refresh()
	if _, _, err := c.poller().Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	before := newestMessageThing(t, c)[newestMessageThread]
	if before.Last == "" || !strings.Contains(before.Preview, "Synthetic review to dismiss.") {
		t.Fatalf("initial latest review was not observed: %+v", before)
	}
	replaceNewestMessageData(t, f, c, func() {
		f.comments["/repos/example-org/example-repo/pulls/12/reviews"] = `[{"id":502,"user":{"login":"blair"},"state":"DISMISSED","body":"Synthetic review to dismiss.","submitted_at":"` + latest + `"}]`
		f.notifications = "[" + note("1", "author", "PullRequest", "https://api.github.com"+api12, fixtureAt(9*time.Hour+11*time.Minute)) + "]"
	})
	after := newestMessageThing(t, c)[newestMessageThread]
	if after.Last != before.Last {
		t.Fatalf("dismissing latest review changed Last: %q \u2192 %q", before.Last, after.Last)
	}
}

func TestCommentInSameSecondAsReviewAdvancesLastAndPreview(t *testing.T) {
	f, c := newestMessageFixture(t)
	at := fixtureAt(9*time.Hour + 12*time.Minute)
	f.mu.Lock()
	f.comments["/repos/example-org/example-repo/issues/12/comments"] = `[]`
	f.comments["/repos/example-org/example-repo/pulls/12/reviews"] = `[{"id":601,"user":{"login":"alex"},"state":"COMMENTED","body":"Synthetic review in shared second.","submitted_at":"` + at + `"}]`
	f.mu.Unlock()
	c.inbox.Refresh()
	if _, _, err := c.poller().Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	before := newestMessageThing(t, c)[newestMessageThread]
	if before.Last == "" {
		t.Fatalf("initial review was not observed: %+v", before)
	}
	replaceNewestMessageData(t, f, c, func() {
		f.comments["/repos/example-org/example-repo/issues/12/comments"] = `[{"id":602,"user":{"login":"blair"},"body":"New synthetic comment in same second.","created_at":"` + at + `"}]`
		f.notifications = "[" + note("1", "author", "PullRequest", "https://api.github.com"+api12, fixtureAt(9*time.Hour+13*time.Minute)) + "]"
	})
	after := newestMessageThing(t, c)[newestMessageThread]
	if after.Last == before.Last {
		t.Fatalf("same-second new comment did not advance Last: %q", after.Last)
	}
	if after.Preview != "New synthetic comment in same second." {
		t.Fatalf("same-second comment did not win Preview: %+v", after)
	}
}

func TestSameSecondSelectedMoveDrivesTier(t *testing.T) {
	f, c := newestMessageFixture(t)
	at := fixtureAt(9*time.Hour + 14*time.Minute)
	f.mu.Lock()
	f.comments["/repos/example-org/example-repo/issues/12/comments"] = `[]`
	f.comments["/repos/example-org/example-repo/pulls/12/reviews"] = `[{"id":701,"user":{"login":"ci-bot[bot]","type":"Bot"},"state":"COMMENTED","body":"Bot review.","submitted_at":"` + at + `"}]`
	f.notifications = "[" + note("1", "mention", "PullRequest", "https://api.github.com"+api12, at) + "]"
	f.mu.Unlock()
	c.inbox.Refresh()
	if _, _, err := c.poller().Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	before := newestMessageThing(t, c)[newestMessageThread]
	if before.Tier != wire.ConnectorTierFyi {
		t.Fatalf("initial bot mention tier = %q, want %q", before.Tier, wire.ConnectorTierFyi)
	}

	// A human comment arrives in the same second; comments precede reviews in moves, so the
	// trailing slice entry is still the already-seen bot review, while newestID selects the human comment.
	replaceNewestMessageData(t, f, c, func() {
		f.comments["/repos/example-org/example-repo/issues/12/comments"] = `[{"id":702,"user":{"login":"blair"},"body":"@me please check this.","created_at":"` + at + `"}]`
		f.notifications = "[" + note("1", "mention", "PullRequest", "https://api.github.com"+api12, fixtureAt(9*time.Hour+15*time.Minute)) + "]"
	})
	after := newestMessageThing(t, c)[newestMessageThread]
	if after.Sender != "blair" || after.Preview != "@me please check this." {
		t.Fatalf("human same-second comment did not win Sender/Preview: %+v", after)
	}
	if after.Tier != wire.ConnectorTierAction {
		t.Fatalf("same-second human mention tier = %q (why %q), want %q", after.Tier, after.Why, wire.ConnectorTierAction)
	}
}
