//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extwire"
)

func githubHandoffLast(at time.Time, ids ...string) string {
	head, _ := json.Marshal(struct {
		At  time.Time `json:"at"`
		IDs []string  `json:"ids"`
	}{at, ids})
	return "gh-message:" + string(head)
}

func collectGitHubInbox(t *testing.T, s *Service, things ...connector.InboxThing) {
	t.Helper()
	round := assistantwire.InboxRound{Round: assistantwire.RoundPoll, Sources: []assistantwire.InboxSource{{
		ID: "github", Name: "GitHub", Things: things,
	}}}
	if err := s.InboxCollected(t.Context(), round); err != nil {
		t.Fatal(err)
	}
}

func TestInboxGitHubLegacyLastAliasesWithoutActivity(t *testing.T) {
	h := newInboxHub(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	f2 := thing(githubHandoffLast(at, "review:201"), at)
	f3 := thing(githubHandoffLast(at.Add(-time.Second), "review:301"), at)
	legacy := []connector.InboxThing{f2, f3, f2, f3, thing("survivor", at.Add(-time.Minute))}
	for i := range legacy {
		legacy[i].Thread = fmt.Sprintf("example-org/example-repo#%d", i+2)
		legacy[i].URL = fmt.Sprintf("https://github.com/example-org/example-repo/pull/%d", i+2)
	}
	collectGitHubInbox(t, h.Service, legacy...)

	cfg := replyPolicyTestConfig()
	cfg.Sources = []string{"github"}
	b := &h.Service.inbox
	b.mu.Lock()
	var original []*InboxItem
	for _, seed := range legacy {
		it := b.items[connectorInboxItemID("github", seed.Thread, seed.Last)]
		if it == nil {
			b.mu.Unlock()
			t.Fatalf("legacy thread %s was not admitted", seed.Thread)
		}
		it.Read = true
		it.TodoForward = &InboxTodoForward{TodoID: "synthetic-task", Status: TodoForwardSent, Last: it.Last}
		replyPolicySetReviewSnapshot(it, cfg, true)
		it.ReplyClassifiedOf = replyPolicyContentVersion(it)
		it.Suggestion = &InboxSuggestion{Version: 1, Kind: SuggestReply, Text: "Thanks for the review",
			SourceOf: suggestionReplyTarget(it), ReplyClassifiedOf: it.ReplyClassifiedOf, ReplyPolicy: cloneReplyPolicySnapshot(it.ReplyPolicy)}
		it.Handoffs = []InboxHandoff{{MachineID: "box", SessionID: "sec00001", SourceOf: it.Suggestion.SourceOf}}
		it.SuggestionAttempts = []*InboxSuggestionAttempt{
			{Version: 1, Status: suggestionFailed, Retryable: true, ClientID: recoveryFirstID, Proposal: copySuggestion(it.Suggestion),
				Target: it.Suggestion.SourceOf, ContentVersion: it.ReplyClassifiedOf, Category: it.ReplyPolicy.Category,
				Route: it.ReplyPolicy.Route, PolicyRevision: it.ReplyPolicy.PolicyRevision, Reviewed: true},
		}
		original = append(original, it)
	}
	survivor := original[4]
	b.file(survivor, at, "user")
	for _, member := range original[2:4] {
		member.MergedInto = survivor.ID
		survivor.MergedFrom = append(survivor.MergedFrom, InboxMergeRef{ID: member.ID, Source: member.Source})
	}
	b.mu.Unlock()
	if failed := h.Service.saveInbox(ctx, original); len(failed) != 0 {
		t.Fatalf("saving the legacy items: %v", failed)
	}

	builtin := slices.Clone(legacy)
	aliases := []string{
		githubHandoffLast(at, "review-comment:202", "review:201"),
		githubHandoffLast(at, "review-comment:302"),
	}
	var before [][]byte
	for i, it := range original {
		raw, err := json.Marshal(it)
		if err != nil {
			t.Fatal(err)
		}
		before = append(before, raw)
		if i < 4 {
			builtin[i].Last, builtin[i].LegacyLast = aliases[i%2], legacy[i].Last
		}
	}
	check := func(s *Service) {
		t.Helper()
		b := &s.inbox
		b.mu.Lock()
		defer b.mu.Unlock()
		if len(b.items) != len(original) {
			t.Fatalf("got %d Inbox items, want %d", len(b.items), len(original))
		}
		for i, old := range original {
			item := b.items[old.ID]
			if item == nil {
				t.Fatalf("item %s was lost", old.ID)
			}
			wantAlias := ""
			if i < 4 {
				wantAlias = aliases[i%2]
			}
			if item.LastAlias != wantAlias || item.listed().LastAlias != "" {
				t.Errorf("thread %s: alias = %q, want %q internally and empty when listed", legacy[i].Thread, item.LastAlias, wantAlias)
			}
			row := *item
			row.LastAlias = ""
			raw, err := json.Marshal(&row)
			if err != nil || !bytes.Equal(raw, before[i]) {
				t.Errorf("thread %s changed beyond the alias: %v\n before %s\n after %s", legacy[i].Thread, err, before[i], raw)
			}
		}
	}

	pushes := h.in.pushes()
	collectGitHubInbox(t, h.Service, builtin...)
	check(h.Service)
	s := wakeSlotsStateTestReload(t, h)
	check(s)
	for i := range builtin {
		builtin[i].LegacyLast = ""
	}
	collectGitHubInbox(t, s, builtin...)
	check(s)
	if got := h.in.pushes(); got != pushes {
		t.Fatalf("the two reads pushed %d Inbox changes", got-pushes)
	}

	metadata := builtin[2]
	metadata.Avatar = "https://example.com/avatar.png"
	collectGitHubInbox(t, s, metadata)
	member := wakeSlotsStateTestItem(t, s, original[2].ID)
	if member.Connector.Avatar != metadata.Avatar || member.Count != 1 || !member.Read {
		t.Fatalf("aliased member did not apply its avatar as metadata: %+v", member)
	}
	merged := wakeSlotsStateTestItem(t, s, survivor.ID)
	if raw, err := json.Marshal(merged); err != nil || !bytes.Equal(raw, before[4]) {
		t.Fatalf("aliased member's metadata advanced the survivor: %v, %s", err, raw)
	}

	pushes = h.in.pushes()
	later := builtin[0]
	later.At = at.Add(time.Second)
	later.Last = githubHandoffLast(later.At, "comment:203")
	collectGitHubInbox(t, s, later)
	s = wakeSlotsStateTestReload(t, h)
	it := wakeSlotsStateTestItem(t, s, original[0].ID)
	if it.Read || it.Count != 2 || it.Last != later.Last || it.LastAlias != "" ||
		!it.UpdatedAt.Equal(later.At) || h.in.pushes() <= pushes {
		t.Fatalf("new activity did not advance the original item and clear its alias: %+v", it)
	}
}

func TestInboxGitHubLegacyLastPreservesOrdinaryMoves(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name   string
		legacy string
		offset time.Duration
		ids    []string
	}{
		{name: "absent", ids: []string{"review-comment:202"}},
		{name: "new comment", legacy: githubHandoffLast(now, "comment:203", "review:201"), ids: []string{"comment:203", "review-comment:202", "review:201"}},
		{name: "later activity", legacy: githubHandoffLast(now, "review:201"), offset: time.Second, ids: []string{"review-comment:202"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newInbox()
			initial := thing(githubHandoffLast(now, "review:201"), now)
			it := b.applyConnector("github", "GitHub", []connector.InboxThing{initial}, now)[0]
			it.Read = true
			count := it.Count
			move := initial
			move.At = now.Add(tc.offset)
			move.Last, move.LegacyLast = githubHandoffLast(move.At, tc.ids...), tc.legacy
			changed := b.applyConnector("github", "GitHub", []connector.InboxThing{move}, now)
			if len(changed) != 1 || changed[0] != it || it.Read || it.Count != count+1 || it.Last != move.Last || it.LastAlias != "" {
				t.Fatalf("ordinary move did not update the open item: %+v", changed)
			}
		})
	}
}

func TestInboxGitHubLegacyLastPreservesSurvivorMoves(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	prAt := now.Add(-10 * time.Minute)
	old := thing(githubHandoffLast(prAt, "review:201"), prAt)
	move := old
	// The notification time matches the member's activity, but the reply came earlier.
	move.At, move.LegacyLast = now, old.Last
	move.Last = githubHandoffLast(prAt.Add(5*time.Minute), "review-comment:202")
	for _, action := range []string{"keep merged", "undo", "remerge"} {
		t.Run(action, func(t *testing.T) {
			b := newInbox()
			it := b.applyConnector("github", "GitHub", []connector.InboxThing{old}, now)[0]
			memberAt := prAt.Add(-time.Minute)
			member := &InboxItem{ID: "member", StartedAt: memberAt, UpdatedAt: memberAt, Count: 1}
			b.items[member.ID] = member
			b.merge([]*InboxItem{it, member}, prAt)
			it.VisibilityContentRefs = nil // Old merges predate these durable references.
			member.UpdatedAt = now
			b.followMerged([]*InboxItem{member}, now)
			switch action {
			case "remerge":
				later := now.Add(time.Second)
				newSurvivor := &InboxItem{ID: "new-survivor", StartedAt: later, UpdatedAt: later, Count: 1}
				b.items[newSurvivor.ID] = newSurvivor
				b.merge([]*InboxItem{it, newSurvivor}, later)
			case "undo":
				b.unmerge(it, now)
			}
			if action != "keep merged" && (len(it.MergedFrom) != 0 || len(it.VisibilityContentRefs) == 0) {
				t.Fatalf("expected the former survivor to retain its content references: %+v", it)
			}
			if !it.UpdatedAt.Equal(now) || it.Last != old.Last {
				t.Fatalf("expected an inherited timestamp and the original cursor: %+v", it)
			}
			it.Read = true
			count := it.Count
			changed := b.applyConnector("github", "GitHub", []connector.InboxThing{move}, now)
			if len(changed) != 1 || changed[0] != it || it.Read || it.Count != count+1 || it.Last != move.Last || it.LastAlias != "" {
				t.Fatalf("reply did not advance the survivor: %+v", it)
			}
		})
	}
}

// seedGitHubAliasRollback sets up an alias and a separate unmuted thread to trigger the routing check.
func seedGitHubAliasRollback(t *testing.T, tags ...connector.Tag) (*inboxHub, *InboxItem, connector.InboxThing, connector.InboxThing) {
	t.Helper()
	h := newInboxHub(t)
	at := time.Now().UTC().Truncate(time.Second)
	old := thing(githubHandoffLast(at, "review:201"), at)
	old.Tags = tags
	collectGitHubInbox(t, h.Service, old)
	it := wakeSlotsStateTestItem(t, h.Service, connectorInboxItemID("github", old.Thread, old.Last))
	move := old
	move.LegacyLast, move.Last = old.Last, githubHandoffLast(at, "review-comment:202", "review:201")
	other := thing("other review", at)
	other.Thread, other.URL = "example-org/example-repo#13", "https://github.com/example-org/example-repo/pull/13"
	return h, it, move, other
}

type legacyAliasCaptureStore struct {
	*inboxMemStore
	*fakeExternalWatchInboxStore
	duringCapture func(context.Context)
}

func (s *legacyAliasCaptureStore) ExternalInboxCaptureRefs(ctx context.Context, _ []assistantwire.ExternalRef) ([]assistantwire.ExternalRef, []assistantwire.ExternalRef, error) {
	s.duringCapture(ctx)
	return nil, nil, nil
}

func collectGitHubDuringRouting(t *testing.T, h *inboxHub, capture func(context.Context), things ...connector.InboxThing) {
	t.Helper()
	checked := false
	store := &legacyAliasCaptureStore{inboxMemStore: h.st, fakeExternalWatchInboxStore: newFakeExternalWatchInboxStore(),
		duringCapture: func(ctx context.Context) {
			capture(ctx)
			checked = true
		}}
	h.Service.setStore(func() Store { return store })
	collectGitHubInbox(t, h.Service, things...)
	if !checked {
		t.Fatal("the collection did not reach external routing")
	}
}

func TestInboxGitHubLegacyLastMuteRollback(t *testing.T) {
	tag := connector.Tag{Key: connector.TagRepo, Value: "example-org/example-repo"}
	h, it, move, other := seedGitHubAliasRollback(t, tag)
	b := &h.Service.inbox
	b.mu.Lock()
	arrived := it.ArrivedAt
	b.mutes = []InboxMute{{Source: "github", Tag: tag.Key, Value: tag.Value}}
	b.mu.Unlock()
	inboxWriteFails(h.st, true)
	collectGitHubDuringRouting(t, h, func(context.Context) {
		b.mu.Lock()
		defer b.mu.Unlock()
		w := b.batch.writes[it.ID]
		if it.DoneAt == nil || it.LastAlias != move.Last || w == nil || w.applied != nil {
			t.Fatal("the aliased row filed by the mute must still have an open round write during routing")
		}
	}, move, other)
	b.mu.Lock()
	defer b.mu.Unlock()
	oldLast := move.LegacyLast
	if !it.open() || it.LastAlias != "" || it.Last != oldLast || it.TriagedAt != oldLast || it.ArrivedOf != oldLast || !it.ArrivedAt.Equal(arrived) {
		t.Fatalf("failed save did not undo both the mute and the cursor alias: %+v", it)
	}
}

func TestInboxGitHubLegacyLastRollbackKeepsConcurrentReply(t *testing.T) {
	h, it, move, other := seedGitHubAliasRollback(t)
	b := &h.Service.inbox
	collectGitHubDuringRouting(t, h, func(ctx context.Context) {
		// A reply completes while the collection is reading routing configuration.
		at := move.At.Add(time.Second)
		b.mu.Lock()
		w := beginWrite(it)
		b.noteSent(it, at)
		it.done(at, "replied")
		b.settle(w)
		b.mu.Unlock()
		if failed := h.Service.saveWrites(ctx, []*inboxWrite{w}, "its reply"); len(failed) != 0 {
			t.Fatalf("saving the reply: %v", failed)
		}
		inboxWriteFails(h.st, true)
	}, move, other)
	b.mu.Lock()
	defer b.mu.Unlock()
	if it.DoneAt == nil || it.DoneBy != "replied" || it.LastAlias != move.Last || !slices.Contains(chainKinds(it), ChainSent) {
		t.Fatalf("collection rollback undid the saved reply: %+v", it)
	}
	if b.has(connectorInboxItemID("github", other.Thread, other.Last)) {
		t.Fatal("the collection did not roll back its failed new row")
	}
}

// One open item per thread gathers its moves; done, a later move starts a new item, the same one does not; a thing
// that is over closes the open item.
func TestConnectorThingsBecomeItems(t *testing.T) {
	h := newInboxHub(t)
	now := time.Now()
	apply := func(things ...connector.InboxThing) []*InboxItem {
		h.Service.inbox.mu.Lock()
		defer h.Service.inbox.mu.Unlock()
		return h.Service.inbox.applyConnector("example", "Example", things, now)
	}

	if ch := apply(thing("a", now.Add(-time.Hour))); len(ch) != 1 {
		t.Fatalf("changed %d", len(ch))
	}
	it := openItems(h)[0]
	if it.Source != "example" || it.AccountName != "Example" || it.Connector.Label != "请你 review" || !it.Connector.CanReply || it.Count != 1 {
		t.Fatalf("%+v %+v", it, it.Connector)
	}
	if h.Service.inbox.ruleTier(it) != TierAction {
		t.Fatalf("rule tier %s", h.Service.inbox.ruleTier(it))
	}
	if ch := apply(thing("a", now.Add(-time.Hour))); len(ch) != 0 {
		t.Fatal("the same move changed the item")
	}
	apply(thing("b", now.Add(-time.Minute)))
	if len(openItems(h)) != 1 || it.Count != 2 || it.Last != "b" {
		t.Fatalf("a later move did not join the open item: %d open, count %d", len(openItems(h)), it.Count)
	}

	it.done(now, "user")
	apply(thing("b", now.Add(-time.Minute)))
	if len(openItems(h)) != 0 {
		t.Fatal("a move already dealt with came back")
	}
	apply(thing("c", now))
	if len(openItems(h)) != 1 || openItems(h)[0] == it {
		t.Fatal("a move after done did not start a new item")
	}

	over := thing("d", now)
	over.Done = connector.DoneRead
	apply(over)
	if len(openItems(h)) != 0 {
		t.Fatal("a thread that is over left its item open")
	}

	// Old or already read: never an item.
	old := thing("e", now.Add(-inboxWindow-time.Hour))
	old.Thread = "example-org/example-repo#1"
	read := thing("f", now)
	read.Thread, read.Read = "example-org/example-repo#2", true
	if ch := apply(old, read); len(ch) != 0 {
		t.Fatalf("old or read things became items: %d", len(ch))
	}
}

// A connector that reads its notifications again (after a restart) may hand an earlier move of an open thread: it
// is neither counted nor allowed to wind the item's time back, and the next real move still joins (#1527).
func TestConnectorOlderMoveDoesNotRewind(t *testing.T) {
	h := newInboxHub(t)
	day := time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC)
	now := day.Add(36 * time.Hour)
	ci := func(at time.Time) connector.InboxThing {
		th := thing(at.Format(time.RFC3339), at)
		th.Thread, th.Kind = "ci:example-org/example-app@main", "ci_failed"
		return th
	}
	apply := func(things ...connector.InboxThing) []*InboxItem {
		h.Service.inbox.mu.Lock()
		defer h.Service.inbox.mu.Unlock()
		return h.Service.inbox.applyConnector("example", "Example", things, now)
	}

	apply(ci(day.Add(15*time.Hour + 11*time.Minute)))
	newest := day.Add(24*time.Hour + 39*time.Minute)
	apply(ci(newest))
	it := openItems(h)[0]
	if it.Count != 2 || !it.UpdatedAt.Equal(newest) {
		t.Fatalf("setup: count %d at %v", it.Count, it.UpdatedAt)
	}
	for _, earlier := range []time.Duration{22*time.Hour + 56*time.Minute, 21*time.Hour + 14*time.Minute} {
		if ch := apply(ci(day.Add(earlier))); len(ch) != 0 {
			t.Fatalf("an earlier move changed the item: %+v", ch[0])
		}
	}
	if it.Count != 2 || !it.UpdatedAt.Equal(newest) || it.Last != newest.Format(time.RFC3339) {
		t.Fatalf("an earlier move wound the item back: count %d, at %v, last %s", it.Count, it.UpdatedAt, it.Last)
	}
	later := newest.Add(time.Second)
	if ch := apply(ci(later)); len(ch) != 1 || it.Count != 3 || !it.UpdatedAt.Equal(later) {
		t.Fatalf("a later move did not join: count %d at %v", it.Count, it.UpdatedAt)
	}
}

// An item handled after its time was wound back (stored before the fix) is not replaced by a new item when its own
// move comes again: the new item's id would be the same (#1527).
func TestConnectorMoveOfAHandledItemDoesNotReplaceIt(t *testing.T) {
	h := newInboxHub(t)
	now := time.Now()
	newer, older := now.Add(-2*time.Hour), now.Add(-3*time.Hour)
	moveAt := func(at time.Time) connector.InboxThing { return thing(at.Format(time.RFC3339), at) }
	h.Service.inbox.mu.Lock()
	defer h.Service.inbox.mu.Unlock()
	h.Service.inbox.applyConnector("example", "Example", []connector.InboxThing{moveAt(newer)}, now)
	var it *InboxItem
	for _, x := range h.Service.inbox.items {
		it = x
	}
	it.Count, it.Last, it.UpdatedAt = 2, older.Format(time.RFC3339), older // wound back by an older build
	it.done(now, "read")

	if ch := h.Service.inbox.applyConnector("example", "Example", []connector.InboxThing{moveAt(newer)}, now); len(ch) != 0 {
		t.Fatalf("the handled item's own move changed the inbox: %+v", ch[0])
	}
	if len(h.Service.inbox.items) != 1 || h.Service.inbox.items[it.ID] != it || it.open() || it.Count != 2 {
		t.Fatalf("the handled item was replaced or reopened: %d items, open %v, count %d", len(h.Service.inbox.items), it.open(), it.Count)
	}
}

// Read elsewhere: an item that does not need the user is done; one that does stays.
func TestConnectorThingReadElsewhere(t *testing.T) {
	h := newInboxHub(t)
	now := time.Now()
	h.Service.inbox.mu.Lock()
	fyi := thing("a", now)
	fyi.Tier = TierFYI // the rules make it FYI
	h.Service.inbox.applyConnector("example", "Example", []connector.InboxThing{fyi}, now)
	it := openItems(h)[0]
	read := fyi
	read.Read = true
	h.Service.inbox.applyConnector("example", "Example", []connector.InboxThing{read}, now)
	h.Service.inbox.mu.Unlock()
	if it.open() || it.DoneBy != "read" {
		t.Fatalf("an FYI read on GitHub is still open: %+v", it)
	}
}

// A thing older than the open item's newest move says nothing of whether that move was read: a GitHub connector that
// restarted after the CI follow-up folded in a later run (one GitHub sent no notification of) reports the item's
// older notification read on GitHub. The item at the later run stays unread and open, whatever its tier (#2207
// review); the same move read elsewhere still counts.
func TestConnectorOlderThingReadLeavesTheNewerMoveUnread(t *testing.T) {
	for _, tier := range []connector.Tier{TierAction, TierFYI} {
		t.Run(string(tier), func(t *testing.T) {
			h := newInboxHub(t)
			now := time.Now()
			notified, later := now.Add(-3*time.Hour), now.Add(-time.Hour)
			ci := func(at time.Time, read bool) connector.InboxThing {
				th := thing(at.UTC().Format(time.RFC3339), at)
				th.Thread, th.Kind, th.Tier, th.Read = "ci:example-org/example-repo@main", "ci_failed", tier, read
				return th
			}
			h.Service.inbox.mu.Lock()
			defer h.Service.inbox.mu.Unlock()
			h.Service.inbox.applyConnector("example", "Example", []connector.InboxThing{ci(notified, false)}, now)
			h.Service.inbox.applyConnector("example", "Example", []connector.InboxThing{ci(later, false)}, now) // the follow-up folded a later run
			it := openItems(h)[0]
			if it.Last != ci(later, false).Last || it.Read {
				t.Fatalf("setup: %+v", it)
			}
			h.Service.inbox.applyConnector("example", "Example", []connector.InboxThing{ci(notified, true)}, now) // after a restart
			if it.Read || !it.open() {
				t.Fatalf("the item at the later run (Last %s) is read %v, open %v: an older thing read on GitHub marked it", it.Last, it.Read, it.open())
			}
			h.Service.inbox.applyConnector("example", "Example", []connector.InboxThing{ci(later, true)}, now)
			if !it.Read || it.open() != (tier == TierAction) {
				t.Fatalf("the later run itself read on GitHub: read %v, open %v", it.Read, it.open())
			}
		})
	}
}

// A new move is unread even when an earlier action in the same open thread was read elsewhere.
func TestConnectorNewMoveIsUnreadAfterReadElsewhere(t *testing.T) {
	h := newInboxHub(t)
	h.in.model, _ = captureModel(t, `{"tier":"fyi","summary":"A new update","reason":"FYI"}`)
	now := time.Now()
	first := thing("a", now.Add(-time.Minute))
	h.Service.inbox.mu.Lock()
	h.Service.inbox.applyConnector("example", "Example", []connector.InboxThing{first}, now)
	it := openItems(h)[0]
	first.Read = true
	h.Service.inbox.applyConnector("example", "Example", []connector.InboxThing{first}, now)
	if !it.Read || !it.open() {
		h.Service.inbox.mu.Unlock()
		t.Fatal("an action read elsewhere should stay open")
	}
	fresh := thing("b", now)
	fresh.Tier = "" // An ordinary comment leaves its tier to the model.
	h.Service.inbox.applyConnector("example", "Example", []connector.InboxThing{fresh}, now)
	h.Service.inbox.mu.Unlock()

	if !h.Service.triageOne(context.Background(), it) {
		t.Fatal("the new move was not triaged")
	}
	if it.Read || !it.open() || it.Tier != TierFYI {
		t.Fatalf("new unread content was treated as read: read=%v done_by=%q tier=%q", it.Read, it.DoneBy, it.Tier)
	}
	fresh.Read = true
	h.Service.inbox.mu.Lock()
	h.Service.inbox.applyConnector("example", "Example", []connector.InboxThing{fresh}, now)
	h.Service.inbox.mu.Unlock()
	if !it.Read || it.open() || it.DoneBy != "read" {
		t.Fatalf("the new move read elsewhere stayed open: %+v", it)
	}
}

// Old apps never see a connector's items (they would draw a PR as a mail); new ones ask for them. Reply goes to the
// connector once, and files the item as replied.
func TestConnectorItemsListAndReply(t *testing.T) {
	h := newInboxHub(t)
	c := &inboxConnector{things: []connector.InboxThing{thing("a", time.Now())}}
	h.addConnector(c, false)
	h.Service.inboxReady(context.Background())
	h.Service.inbox.mu.Lock()
	h.Service.inbox.items["mail:1"] = &InboxItem{ID: "mail:1", Source: "mail", Kind: KindMail, UpdatedAt: time.Now()}
	h.Service.inbox.mu.Unlock()
	h.collectInbox(context.Background(), roundPoll)
	if n := len(openItems(h)); n != 2 {
		t.Fatalf("collected %d", n-1)
	}
	mux := h.routes()
	_, old := inboxCall(t, mux, "GET", "/api/v1/inbox", "")
	_, all := inboxCall(t, mux, "GET", "/api/v1/inbox?sources=all", "")
	if len(old["items"].([]any)) != 1 || len(all["items"].([]any)) != 2 {
		t.Fatalf("old %v\nall %v", old, all)
	}
	id := ""
	for _, it := range openItems(h) { // a map's order: read it once
		if it.Connector != nil {
			id = it.ID
		}
	}
	for range 2 { // pressed twice (phone and watch): sent once
		code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/"+id+"/reply", `{"text":"看过了"}`)
		if code != 200 || out["done_by"] != "replied" {
			t.Fatalf("%d %v", code, out)
		}
	}
	if len(c.replies) != 1 || c.replies[0] != "example-org/example-repo#12: 看过了" {
		t.Fatalf("replies %v", c.replies)
	}
}

// settlingConnector settles every "old:" thread.
type settlingConnector struct {
	inboxConnector
}

func (*settlingConnector) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapInbox, connector.CapSettle},
		Kinds: []string{"review_requested"}}
}

func (*settlingConnector) Settle(_ context.Context, threads []string) map[string]string {
	out := map[string]string{}
	for _, t := range threads {
		if strings.HasPrefix(t, "old:") {
			out[t] = "示例：按新规则合并"
		}
	}
	return out
}

// Items made under older rules are filed as done with why (not deleted); a rule's tier wins over the model's, also
// for an item already open.
func TestConnectorRulesSettleAndTier(t *testing.T) {
	h := newInboxHub(t)
	now := time.Now()
	c := &settlingConnector{}
	h.addConnector(c, false)
	old := thing("a", now)
	old.Thread, old.Tier = "old:1", ""
	h.Service.inbox.mu.Lock()
	h.Service.inbox.applyConnector("example", "Example", []connector.InboxThing{old}, now)
	h.Service.inbox.mu.Unlock()
	modelTiered := openItems(h)[0]
	modelTiered.Tier, modelTiered.TriagedAt = TierAction, "a" // what the model said before

	c.things = []connector.InboxThing{thing("b", now)}
	c.things[0].Tier, c.things[0].Why = TierFYI, "示例规则：知悉即可"
	h.collectInbox(context.Background(), roundPoll)
	if modelTiered.open() || modelTiered.DoneBy != "read" || modelTiered.Reason != "示例：按新规则合并" {
		t.Fatalf("old item: %+v", modelTiered)
	}
	if _, ok := h.Service.inbox.items[modelTiered.ID]; !ok {
		t.Fatal("the old item was deleted")
	}
	var fresh *InboxItem
	for _, it := range openItems(h) {
		fresh = it
	}
	if fresh == nil || fresh.Tier != TierFYI || fresh.Reason != "示例规则：知悉即可" || fresh.TriagedAt != fresh.Last {
		t.Fatalf("rule tier: %+v", fresh)
	}
	// Same move, the rule now says otherwise (other options): the open item follows.
	c.things[0].Tier, c.things[0].Why = TierAction, "示例规则：需要你"
	h.collectInbox(context.Background(), roundPoll)
	if fresh.Tier != TierAction || fresh.Reason != "示例规则：需要你" {
		t.Fatalf("re-tiered: %+v", fresh)
	}

}

// A connector that took the hub's GitHub over (#2830) hands its things with extra carrying only the rule tier: they
// are generic connector items like the hub's own made, not the items' own blocks a Feishu thing keeps.
func TestMigratedThingsWithoutABlockAreGeneric(t *testing.T) {
	h := newInboxHub(t)
	gh := thing("a", time.Now().Add(-time.Hour))
	gh.Tier = ""
	gh.Extra = &connector.ThingExtra{RuleTier: string(TierAction)}
	h.Service.collectSource(context.Background(), assistantwire.InboxSource{ID: "github", Name: "GitHub", Migrated: true, Extension: true,
		Things: []connector.InboxThing{gh}})
	items := openItems(h)
	if len(items) != 1 || items[0].Source != "github" || items[0].Connector == nil || items[0].Connector.Label != "请你 review" {
		t.Fatalf("%d items: %+v", len(items), items)
	}
	if h.Service.inbox.ruleTier(items[0]) != TierAction {
		t.Fatalf("rule tier %s", h.Service.inbox.ruleTier(items[0]))
	}
}

func TestRenamedConnectorRenamesItsItems(t *testing.T) {
	h := newInboxHub(t)
	now := time.Now()
	apply := func(name string, things ...connector.InboxThing) []*InboxItem {
		h.Service.inbox.mu.Lock()
		defer h.Service.inbox.mu.Unlock()
		return h.Service.inbox.applyConnector("example", name, things, now)
	}
	other := thing("b1", now.Add(-time.Hour))
	other.Thread = "example-org/example-repo#13"
	apply("Old name", thing("a1", now.Add(-time.Hour)), other)
	// One thread moves in the same round as the rename: it is listed once.
	moved := thing("a2", now)
	ch := apply("New name", moved)
	if len(ch) != 2 {
		t.Fatalf("changed %d, want both items once", len(ch))
	}
	h.Service.inbox.mu.Lock()
	for _, it := range h.Service.inbox.items {
		if it.Source == "example" && it.AccountName != "New name" {
			t.Errorf("%s keeps account name %q", it.ID, it.AccountName)
		}
	}
	h.Service.inbox.mu.Unlock()
	if ch := apply("New name"); len(ch) != 0 {
		t.Fatalf("an unchanged name changed %d items", len(ch))
	}
}

// A thing's picture (#10923) is kept on the item's connector block and listed as the avatars route's path, apart from
// Feishu's avatar and never as the source's value: a new picture shows on the open item without a move, an older thing
// never puts an earlier one back, and a value that names none (too long, http://) is none.
func TestConnectorThingsPictureIsTheOpenItems(t *testing.T) {
	h := newInboxHub(t)
	now := time.Now()
	apply := func(things ...connector.InboxThing) []*InboxItem {
		h.Service.inbox.mu.Lock()
		defer h.Service.inbox.mu.Unlock()
		return h.Service.inbox.applyConnector("example", "Example", things, now)
	}
	pictured := func(last, avatar string, at time.Time) connector.InboxThing {
		th := thing(last, at)
		th.Avatar = avatar
		return th
	}
	avatar := func() (string, int) {
		h.Service.inbox.mu.Lock()
		defer h.Service.inbox.mu.Unlock()
		items := openItems(h)
		if len(items) != 1 || items[0].Connector == nil {
			t.Fatalf("open items %d", len(items))
		}
		return items[0].Connector.Avatar, items[0].Count
	}
	moved := now.Add(-time.Hour)
	if ch := apply(pictured("a", "a.u1.501", moved)); len(ch) != 1 {
		t.Fatalf("changed %d", len(ch))
	}
	if got, _ := avatar(); got != "a.u1.501" {
		t.Fatalf("avatar %q", got)
	}
	// The same move, a new picture: the open item takes it, and nothing else moves.
	if ch := apply(pictured("a", "a.u1.502", moved)); len(ch) != 1 {
		t.Fatalf("a new picture changed %d", len(ch))
	}
	if got, count := avatar(); got != "a.u1.502" || count != 1 {
		t.Fatalf("avatar %q, count %d", got, count)
	}
	if ch := apply(pictured("a", "a.u1.502", moved)); len(ch) != 0 {
		t.Fatalf("the same picture changed %d", len(ch))
	}
	// An earlier move read again (a connector restarted) says nothing of the picture.
	if ch := apply(pictured("z", "a.u1.400", moved.Add(-time.Minute))); len(ch) != 0 {
		t.Fatalf("an older thing changed %d", len(ch))
	}
	if got, _ := avatar(); got != "a.u1.502" {
		t.Fatalf("an older thing put back %q", got)
	}
	// A ref is a name, not a picture: one past AvatarValueMost is none, and the row draws the initial; so is an address
	// the hub does not fetch.
	apply(pictured("a", "a."+strings.Repeat("x", extwire.AvatarValueMost), moved))
	if got, _ := avatar(); got != "" {
		t.Fatalf("an over-long ref kept: %d bytes", len(got))
	}
	apply(pictured("a", "https://avatars.example.com/u/1?v=4", moved))
	apply(pictured("a", "http://avatars.example.com/u/1", moved))
	if got, _ := avatar(); got != "" {
		t.Fatalf("an http address kept: %q", got)
	}
	// A connector that sends none (older ones) leaves the block without one: listed with no "avatar" key.
	apply(pictured("b", "a.c2.900", now))
	h.Service.inbox.mu.Lock()
	var listed InboxItem
	for _, it := range openItems(h) {
		listed = it.listed()
	}
	h.Service.inbox.mu.Unlock()
	b, err := json.Marshal(listed)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Avatar    *string `json:"avatar"`
		Connector struct {
			Avatar    *string `json:"avatar"`
			AvatarURL string  `json:"avatar_url"`
		} `json:"connector"`
	}
	if err := json.Unmarshal(b, &wire); err != nil {
		t.Fatal(err)
	}
	if wire.Connector.AvatarURL != "/api/v1/avatars/example/YS5jMi45MDA" || wire.Connector.Avatar != nil || wire.Avatar != nil {
		t.Fatalf("listed %s", b)
	}
	// Kept as the source named it: the route's path is made when listed.
	if got, _ := avatar(); got != "a.c2.900" {
		t.Fatalf("kept %q", got)
	}
	if ch := apply(pictured("c", "", now.Add(time.Minute))); len(ch) != 1 {
		t.Fatalf("changed %d", len(ch))
	}
	if got, _ := avatar(); got != "" {
		t.Fatalf("a thing without a picture kept %q", got)
	}
}

// A subscription's row of several items (#5671) says how many a move brings (extra.count, InboxSource.Counts): the
// item counts them as a chat row counts its unread messages. Another source's extra.count means nothing there: each
// of its moves counts one.
func TestAMoveCountsWhatItBringsWhereTheSourceSaysSo(t *testing.T) {
	now := time.Now()
	move := func(last string, at time.Time, n int) connector.InboxThing {
		t := thing(last, at)
		t.Tier, t.Extra = "", &connector.ThingExtra{RuleTier: string(TierFYI), Count: n}
		return t
	}
	for _, counts := range []bool{true, false} {
		h := newInboxHub(t)
		collect := func(th connector.InboxThing) {
			h.Service.collectSource(context.Background(), assistantwire.InboxSource{ID: "sub_a", Name: "Notices", Extension: true, Counts: counts,
				Things: []connector.InboxThing{th}})
		}
		collect(move("a", now.Add(-time.Hour), 3))
		items := openItems(h)
		if len(items) != 1 {
			t.Fatalf("counts %v: %d items", counts, len(items))
		}
		it := items[0]
		want := map[bool][2]int{true: {3, 5}, false: {1, 2}}[counts]
		if it.Count != want[0] {
			t.Fatalf("counts %v: a new item of a move of three counts %d, want %d", counts, it.Count, want[0])
		}
		collect(move("b", now.Add(-time.Minute), 2))
		collect(move("b", now.Add(-time.Minute), 2)) // the same move again adds nothing
		if it.Count != want[1] {
			t.Fatalf("counts %v: after a move of two %d, want %d", counts, it.Count, want[1])
		}
		if counts {
			last := it.Chain[len(it.Chain)-1]
			if last.Kind != ChainReceived || last.Count != want[1] {
				t.Fatalf("the merged received entry: %+v", last)
			}
		}
	}
}

// A source's rows are moves, not the list of what exists: a thread a round does not hand keeps its item as it was, open
// and unchanged (#13637: a switched source hands its connector's latest answer, which a thread can fall out of, and a
// batch it related no longer comes). Only a row that says it is done closes an item.
func TestAThreadARoundDoesNotHandKeepsItsItem(t *testing.T) {
	h := newInboxHub(t)
	ctx, now := context.Background(), time.Now()
	row := func(thread, last string) connector.InboxThing {
		th := thing(last, now.Add(-time.Hour))
		th.Thread = thread
		return th
	}
	src := assistantwire.InboxSource{ID: "example", Name: "Example", Things: []connector.InboxThing{row("x", "1"), row("y", "1")}}
	h.Service.collectSource(ctx, src)
	var y *InboxItem
	for _, it := range openItems(h) {
		if it.Connector.Thread == "y" {
			y = it
		}
	}
	if len(openItems(h)) != 2 || y == nil {
		t.Fatalf("open items: %+v", openItems(h))
	}
	src.Things = []connector.InboxThing{row("x", "2")}
	h.Service.collectSource(ctx, src)
	src.Things = nil
	h.Service.collectSource(ctx, src)
	if !y.open() || y.Last != "1" || y.Count != 1 || len(openItems(h)) != 2 {
		t.Fatalf("y after rounds without it: open %v last %s count %d; %d open", y.open(), y.Last, y.Count, len(openItems(h)))
	}
}
