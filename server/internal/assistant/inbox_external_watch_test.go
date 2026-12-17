//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

func TestExternalWatchDirectPushMatchesDeterministicallyWithZeroModelCalls(t *testing.T) {
	f := newExternalRoutingFixture(t)
	ctx := t.Context()
	setSettings(t, f.Service, func(cfg *Settings) { cfg.Main = "main" })

	f.Service.inbox.externalTriage = func(context.Context, externalTriageInput) ([]externalVerdict, error) {
		t.Fatal("watch routing must never call the external triage model")
		return nil, nil
	}

	// Create 4 direct-push watches covering mail, lark, github, and subscription.
	rules := []struct {
		id    w.ExternalWatchID
		input w.ExternalWatchInput
	}{
		{
			id: "watch_mail_alice",
			input: w.ExternalWatchInput{
				Title:       "Alice email",
				ExternalRef: w.ExternalRef{Provider: "mail", Channel: "work"},
				PreFilter:   w.ExternalPreFilter{Senders: []string{"alice@example.com"}},
				OnMatch:     w.ExternalWatchActionNotify,
				MachineID:   "server",
				SessionID:   "main",
			},
		},
		{
			id: "watch_lark_billing",
			input: w.ExternalWatchInput{
				Title:       "Ops billing",
				ExternalRef: w.ExternalRef{Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: "oc_ops"}},
				PreFilter:   w.ExternalPreFilter{Keywords: []string{"billing"}, Mentions: []string{"me"}},
				OnMatch:     w.ExternalWatchActionNotify,
				MachineID:   "server",
				SessionID:   "main",
			},
		},
		{
			id: "watch_gh_invoice",
			input: w.ExternalWatchInput{
				Title:       "Repo invoice",
				ExternalRef: w.ExternalRef{Provider: "github", Container: w.ExternalRefNode{Kind: "repository", ID: "example/repo"}},
				PreFilter:   w.ExternalPreFilter{Keywords: []string{"invoice"}},
				OnMatch:     w.ExternalWatchActionNotify,
				MachineID:   "server",
				SessionID:   "main",
			},
		},
		{
			id: "watch_sub_outage",
			input: w.ExternalWatchInput{
				Title:       "Status outage",
				ExternalRef: w.ExternalRef{Provider: "subscription", Container: w.ExternalRefNode{Kind: "source", ID: "sub_status"}},
				PreFilter:   w.ExternalPreFilter{Keywords: []string{"outage"}},
				OnMatch:     w.ExternalWatchActionNotify,
				MachineID:   "server",
				SessionID:   "main",
			},
		},
	}
	for _, r := range rules {
		got := addExternalWatch(t, f, r.id, r.input)
		if got.OneShot || got.Status != w.ExternalWatchActive {
			t.Fatalf("unexpected created watch: %+v", got)
		}
	}

	// Non-matching events across all four providers: zero pushes, zero wakes, zero model calls.
	now := f.collect(t,
		w.InboxSource{ID: "lark", Migrated: true, Things: []connector.InboxThing{{
			Thread: "chat:oc_ops", Last: "lark_miss_1", Title: "Ops chat", Preview: "billing mentioned without at-me",
			Sender: "Bob", At: time.Now(),
			Extra: &connector.ThingExtra{Lark: json.RawMessage(`{"feed_id":"oc_ops","account_id":1,"at_me":false}`)},
		}}},
		w.InboxSource{ID: "github", Things: []connector.InboxThing{{
			Thread: "example/repo#10", Last: "gh_miss_1", URL: "https://github.com/example/repo/pull/10",
			Title: "Refactor tests", Preview: "No match here", Sender: "Carol", At: time.Now(),
		}}},
		w.InboxSource{ID: "sub_status", Things: []connector.InboxThing{{
			Thread: "sub:sub_status:entry/1", Last: "sub_miss_1", Title: "Weekly digest",
			Preview: "All systems healthy", Sender: "Status", At: time.Now(),
		}}},
	)
	if err := f.Service.InboxCollected(ctx, w.InboxRound{Mail: &w.InboxMailRead{Accounts: []w.InboxMailAccount{{
		ID: "work", Email: "owner@example.com",
		Messages: []w.InboxMailSummary{{
			UID: 101, Mailbox: "INBOX", MessageID: "<bob1@example.com>",
			Subject: "Lunch?", Snippet: "Want to grab lunch?", Date: time.Now().UTC().Format(time.RFC3339),
			From: w.MailAddress{Name: "Bob", Email: "bob@example.com"},
		}},
	}}}}); err != nil {
		t.Fatal(err)
	}
	f.sweep(t, now)

	f.hub.mu.Lock()
	pushesAfterMiss := len(f.hub.pushes)
	sendsAfterMiss := len(f.hub.sends)
	startsAfterMiss := len(f.hub.starts)
	modelReqsAfterMiss := f.hub.modelRequests
	f.hub.mu.Unlock()
	if pushesAfterMiss != 0 || sendsAfterMiss != 0 || startsAfterMiss != 0 || modelReqsAfterMiss != 0 {
		t.Fatalf("non-matching events triggered work: pushes=%d sends=%d starts=%d modelReqs=%d",
			pushesAfterMiss, sendsAfterMiss, startsAfterMiss, modelReqsAfterMiss)
	}

	// Watch-only mail source must not hijack ExternalRouteOf on unrelated items.
	f.Service.inbox.mu.Lock()
	for _, it := range f.Service.inbox.items {
		if it.Mail != nil && it.Mail.MessageID == "<bob1@example.com>" && it.ExternalRouteOf != "" {
			f.Service.inbox.mu.Unlock()
			t.Fatalf("watch-only rule hijacked ExternalRouteOf on unrelated mail item: %q", it.ExternalRouteOf)
		}
	}
	f.Service.inbox.mu.Unlock()

	// Matching events across all four providers: 4 direct pushes, zero model calls, zero wakes.
	if err := f.Service.InboxCollected(ctx, w.InboxRound{Mail: &w.InboxMailRead{Accounts: []w.InboxMailAccount{{
		ID: "work", Email: "owner@example.com",
		Messages: []w.InboxMailSummary{{
			UID: 102, Mailbox: "INBOX", MessageID: "<alice1@example.com>",
			Subject: "Q4 contract", Snippet: "Please see the signed contract.", Date: time.Now().UTC().Format(time.RFC3339),
			From: w.MailAddress{Name: "Alice", Email: "alice@example.com"},
		}},
	}}}}); err != nil {
		t.Fatal(err)
	}
	now = f.collect(t,
		w.InboxSource{ID: "lark", Migrated: true, Things: []connector.InboxThing{{
			Thread: "chat:oc_ops", Last: "lark_hit_1", Title: "Ops chat", Preview: "Please check billing today",
			Sender: "Dave", At: time.Now(),
			Extra: &connector.ThingExtra{Lark: json.RawMessage(`{"feed_id":"oc_ops","account_id":1,"at_me":true,"reply_to":"om_hit_1"}`)},
		}}},
		w.InboxSource{ID: "github", Things: []connector.InboxThing{{
			Thread: "example/repo#42", Last: "gh_hit_1", URL: "https://github.com/example/repo/pull/42",
			Title: "Fix invoice parser", Preview: "Updated invoice export", Sender: "Eve", At: time.Now(),
		}}},
		w.InboxSource{ID: "sub_status", Things: []connector.InboxThing{{
			Thread: "sub:sub_status:entry/2", Last: "sub_hit_1", URL: "https://status.example.com/incidents/2",
			Title: "API outage alert", Preview: "Elevated errors detected", Sender: "StatusBot", At: time.Now(),
		}}},
	)
	f.sweep(t, now)

	f.hub.mu.Lock()
	pushes := slices.Clone(f.hub.pushes)
	sends := len(f.hub.sends)
	starts := len(f.hub.starts)
	modelReqs := f.hub.modelRequests
	f.hub.mu.Unlock()
	if sends != 0 || starts != 0 || modelReqs != 0 {
		t.Fatalf("direct-push watch called model or woke a chat: sends=%d starts=%d modelReqs=%d", sends, starts, modelReqs)
	}
	if len(pushes) != 4 {
		t.Fatalf("got %d pushes, want 4: %+v", len(pushes), pushes)
	}
	allPushText := func(p Notification) string { return p.Subtitle + "\n" + p.Title + "\n" + p.Body }
	wantChecks := [][]string{
		{"Alice", "Q4 contract"},
		{"Dave", "Ops chat"},
		{"Eve", "Fix invoice parser", "https://github.com/example/repo/pull/42"},
		{"StatusBot", "API outage alert", "https://status.example.com/incidents/2"},
	}
	for _, wantParts := range wantChecks {
		if !slices.ContainsFunc(pushes, func(p Notification) bool {
			text := allPushText(p)
			for _, part := range wantParts {
				if !strings.Contains(text, part) {
					return false
				}
			}
			return true
		}) {
			t.Fatalf("missing direct watch push containing %v in %+v", wantParts, pushes)
		}
	}

	// Verify direct watch pushes are recorded as owner-subscribed alerts (cardCatSubscribed, category 7)
	// and logged in assistant.notifications.
	if c := cardsToday(t, f.Service)[cardExternalWatch]; c.Category != cardCatSubscribed || c.N != 4 {
		t.Fatalf("card ledger for %s = %+v, want category=%d n=4", cardExternalWatch, c, cardCatSubscribed)
	}
	f.Service.notifs.mu.Lock()
	var watchNotifs int
	for _, rec := range f.Service.notifs.items {
		if rec.Source == cardExternalWatch {
			watchNotifs++
		}
	}
	f.Service.notifs.mu.Unlock()
	if watchNotifs != 4 {
		t.Fatalf("recorded %d watch notifications in assistant.notifications, want 4", watchNotifs)
	}
}

func TestExternalWatchWakeDeliversToOriginatingOrNewConversation(t *testing.T) {
	f := newExternalRoutingFixture(t)
	ctx := t.Context()
	setSettings(t, f.Service, func(cfg *Settings) { cfg.Main = "main"; cfg.MachineID = "server" })
	registerWatchSession(f, "side_trip")
	registerWatchSession(f, "side_new")

	got := addExternalWatch(t, f, "watch_wake_origin", w.ExternalWatchInput{
		Title:       "Summarize Alice mail",
		ExternalRef: w.ExternalRef{Provider: "mail", Channel: "work"},
		PreFilter:   w.ExternalPreFilter{Senders: []string{"alice@example.com"}},
		OnMatch:     w.ExternalWatchActionWake,
		Instruction: "Summarize the email and check dates",
		MachineID:   "server",
		SessionID:   "side_trip",
	})
	if got.SessionID != "side_trip" {
		t.Fatalf("watch did not record originating session: %+v", got)
	}

	gotNew := addExternalWatch(t, f, "watch_wake_new", w.ExternalWatchInput{
		Title:           "Release check",
		ExternalRef:     w.ExternalRef{Provider: "github", Container: w.ExternalRefNode{Kind: "repository", ID: "example/repo"}},
		PreFilter:       w.ExternalPreFilter{Keywords: []string{"release"}},
		OnMatch:         w.ExternalWatchActionWake,
		NewConversation: true,
		Instruction:     "Inspect release notes",
		MachineID:       "server",
		SessionID:       "side_new",
	})
	if !gotNew.NewConversation {
		t.Fatalf("new_conversation watch not saved: %+v", gotNew)
	}

	if err := f.Service.InboxCollected(ctx, w.InboxRound{Mail: &w.InboxMailRead{Accounts: []w.InboxMailAccount{{
		ID: "work", Email: "owner@example.com",
		Messages: []w.InboxMailSummary{{
			UID: 201, Mailbox: "INBOX", MessageID: "<trip1@example.com>",
			Subject: "Flight itinerary", Snippet: "Departing Friday at 10:00", Date: time.Now().UTC().Format(time.RFC3339),
			From: w.MailAddress{Name: "Alice", Email: "alice@example.com"},
		}},
	}}}}); err != nil {
		t.Fatal(err)
	}
	now := f.collect(t, w.InboxSource{ID: "github", Things: []connector.InboxThing{{
		Thread: "example/repo#99", Last: "rel_1", URL: "https://github.com/example/repo/issues/99",
		Title: "Release v2.0 ready", Preview: "Checklist complete", Sender: "Maintainer", At: time.Now(),
	}}})
	f.sweep(t, now)

	f.hub.mu.Lock()
	sends, newWakeSession := slices.Clone(f.hub.sends), fmt.Sprintf("s%d", f.hub.made) // a start send names no session: its id is the node's answer, here the fake's last
	f.hub.mu.Unlock()

	var wokeOrigin, wokeNew bool
	for _, s := range sends {
		sid, _ := s["session_id"].(string)
		text, _ := s["text"].(string)
		if sid == "side_trip" && strings.Contains(text, "Flight itinerary") && strings.Contains(text, "Summarize the email and check dates") {
			wokeOrigin = true
		}
		if sid != "side_trip" && sid != "side_new" && strings.Contains(text, "Release v2.0 ready") && strings.Contains(text, "Inspect release notes") {
			wokeNew = true
		}
	}
	if !wokeOrigin {
		t.Fatalf("expected wake delivery into originating conversation side_trip, got sends: %+v", sends)
	}
	if !wokeNew {
		t.Fatalf("expected wake delivery into a new conversation, got sends: %+v", sends)
	}
	origins, _ := f.Service.conversationOrigins() // the conversation the wake started is the watch's
	if mark, live := f.Service.activeExternalWatchWake("server", newWakeSession, now); !live || mark.watchID != gotNew.ID || mark.machine != "server" || origins[newWakeSession].ref != string(gotNew.ID) {
		t.Fatalf("new conversation %s (origin %+v) wake = %+v/live=%v, want %q/live=true on server", newWakeSession, origins[newWakeSession], mark, live, gotNew.ID)
	}

	// When the originating conversation is gone, wake falls back to starting a new conversation.
	f.hub.mu.Lock()
	delete(f.hub.known, "side_trip")
	beforeFallback := len(f.hub.sends)
	f.hub.mu.Unlock()
	if err := f.Service.InboxCollected(ctx, w.InboxRound{Mail: &w.InboxMailRead{Accounts: []w.InboxMailAccount{{
		ID: "work", Email: "owner@example.com",
		Messages: []w.InboxMailSummary{{
			UID: 202, Mailbox: "INBOX", MessageID: "<trip2@example.com>",
			Subject: "Hotel booking", Snippet: "Confirmed for Friday night", Date: time.Now().UTC().Format(time.RFC3339),
			From: w.MailAddress{Name: "Alice", Email: "alice@example.com"},
		}},
	}}}}); err != nil {
		t.Fatal(err)
	}
	f.sweep(t, time.Now())
	f.hub.mu.Lock()
	fallbackSends := slices.Clone(f.hub.sends[beforeFallback:])
	f.hub.mu.Unlock()
	if !slices.ContainsFunc(fallbackSends, func(s map[string]any) bool {
		sid, _ := s["session_id"].(string)
		text, _ := s["text"].(string)
		return sid == "" && strings.Contains(text, "Hotel booking")
	}) {
		t.Fatalf("expected fallback to start a new conversation when side_trip is gone, got %+v", fallbackSends)
	}
}

func TestExternalWatchTriggersAtMostOncePerEventAndRule(t *testing.T) {
	f := newExternalRoutingFixture(t)
	setSettings(t, f.Service, func(cfg *Settings) { cfg.Main = "main" })

	addExternalWatch(t, f, "watch_once_outage", w.ExternalWatchInput{
		Title:       "Outage watch",
		ExternalRef: w.ExternalRef{Provider: "github", Container: w.ExternalRefNode{Kind: "repository", ID: "example/repo"}},
		PreFilter:   w.ExternalPreFilter{Keywords: []string{"outage"}},
		OnMatch:     w.ExternalWatchActionNotify,
		MachineID:   "server",
		SessionID:   "main",
	})

	thing := connector.InboxThing{
		Thread: "example/repo#55", Last: "comment:55", URL: "https://github.com/example/repo/issues/55",
		Title: "Outage report", Preview: "Regional outage ongoing", Sender: "Oncall", At: time.Now(),
	}
	now := f.collect(t,
		w.InboxSource{ID: "github", Things: []connector.InboxThing{thing}},
		w.InboxSource{ID: "mirror", Via: "github", Things: []connector.InboxThing{thing}},
	)
	f.sweep(t, now)
	f.sweep(t, now.Add(time.Second))

	// Fresh manager restart receiving the same event from a third source must not re-fire.
	next := New(Options{Hub: f.hub, Store: func() Store { return f.store }, Logf: testLogf(t)})
	f.Service = next
	now = f.collect(t, w.InboxSource{ID: "third", Via: "github", Things: []connector.InboxThing{thing}})
	f.sweep(t, now)

	f.hub.mu.Lock()
	nPushes := len(f.hub.pushes)
	f.hub.mu.Unlock()
	if nPushes != 1 {
		t.Fatalf("same event triggered watch %d times, want 1", nPushes)
	}
}

func TestExternalWatchStandingOneShotAndPauseResumeLifecycle(t *testing.T) {
	f := newExternalRoutingFixture(t)
	ctx := t.Context()
	setSettings(t, f.Service, func(cfg *Settings) { cfg.Main = "main" })

	standing := addExternalWatch(t, f, "watch_standing", w.ExternalWatchInput{
		Title:       "Deploy standing",
		ExternalRef: w.ExternalRef{Provider: "github", Container: w.ExternalRefNode{Kind: "repository", ID: "example/repo"}},
		PreFilter:   w.ExternalPreFilter{Keywords: []string{"deploy"}},
		OnMatch:     w.ExternalWatchActionNotify,
		MachineID:   "server",
		SessionID:   "main",
	})
	oneShot := addExternalWatch(t, f, "watch_oneshot", w.ExternalWatchInput{
		Title:       "Hotfix next time",
		ExternalRef: w.ExternalRef{Provider: "github", Container: w.ExternalRefNode{Kind: "repository", ID: "example/repo"}},
		PreFilter:   w.ExternalPreFilter{Keywords: []string{"hotfix"}},
		OnMatch:     w.ExternalWatchActionNotify,
		OneShot:     true,
		MachineID:   "server",
		SessionID:   "main",
	})
	if standing.OneShot || !oneShot.OneShot {
		t.Fatalf("unexpected lifecycle flags: standing=%+v oneShot=%+v", standing, oneShot)
	}

	// Event 1 matches both standing and one-shot.
	now := f.collect(t, w.InboxSource{ID: "github", Things: []connector.InboxThing{{
		Thread: "example/repo#70", Last: "ev1", URL: "https://github.com/example/repo/pull/70",
		Title: "Deploy hotfix 1", Preview: "First deploy hotfix", Sender: "Bot", At: time.Now(),
	}}})
	f.sweep(t, now)

	// Event 2 matches both keywords, but only standing fires.
	now = f.collect(t, w.InboxSource{ID: "github", Things: []connector.InboxThing{{
		Thread: "example/repo#71", Last: "ev2", URL: "https://github.com/example/repo/pull/71",
		Title: "Deploy hotfix 2", Preview: "Second deploy hotfix", Sender: "Bot", At: time.Now(),
	}}})
	f.sweep(t, now)

	f.hub.mu.Lock()
	nPushes := len(f.hub.pushes)
	f.hub.mu.Unlock()
	if nPushes != 3 {
		t.Fatalf("expected 3 pushes (2 standing + 1 one-shot), got %d", nPushes)
	}

	listed, err := f.store.ListExternalWatches(ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}
	var sawCompleted, sawActive bool
	for _, rule := range listed {
		if rule.ID == oneShot.ID && rule.Status == w.ExternalWatchCompleted {
			sawCompleted = true
		}
		if rule.ID == standing.ID && rule.Status == w.ExternalWatchActive {
			sawActive = true
		}
	}
	if !sawCompleted || !sawActive {
		t.Fatalf("unexpected statuses after firing: %+v", listed)
	}

	// Pausing stops matching; resuming re-enables matching.
	if _, err := f.store.SetExternalWatchStatus(ctx, standing.ID, w.ExternalWatchPaused, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	now = f.collect(t, w.InboxSource{ID: "github", Things: []connector.InboxThing{{
		Thread: "example/repo#72", Last: "ev3", URL: "https://github.com/example/repo/pull/72",
		Title: "Deploy while paused", Preview: "Deploy paused", Sender: "Bot", At: time.Now(),
	}}})
	f.sweep(t, now)
	f.hub.mu.Lock()
	afterPause := len(f.hub.pushes)
	f.hub.mu.Unlock()
	if afterPause != 3 {
		t.Fatalf("paused watch still pushed: got %d pushes, want 3", afterPause)
	}

	if _, err := f.store.SetExternalWatchStatus(ctx, standing.ID, w.ExternalWatchActive, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	now = f.collect(t, w.InboxSource{ID: "github", Things: []connector.InboxThing{{
		Thread: "example/repo#73", Last: "ev4", URL: "https://github.com/example/repo/pull/73",
		Title: "Deploy after resume", Preview: "Deploy resumed", Sender: "Bot", At: time.Now(),
	}}})
	f.sweep(t, now)
	f.hub.mu.Lock()
	afterResume := len(f.hub.pushes)
	f.hub.mu.Unlock()
	if afterResume != 4 {
		t.Fatalf("resumed watch did not fire: got %d pushes, want 4", afterResume)
	}
}

func TestExternalWatchCoexistsWithDirectionRoutingWithoutCallingTriage(t *testing.T) {
	f := newExternalRoutingFixture(t)
	setSettings(t, f.Service, func(cfg *Settings) { cfg.Main = "main" })

	scope := externalPushRef()
	f.bind(t, scope, externalTarget{ID: "dir_source", Kind: w.ExternalTargetDirection}, w.ExternalPolicy{
		Mode: new(w.ExternalForwardMode("digest")), DigestIntervalMinutes: new(60), ActionRole: new(w.ExternalActionRole("owner")),
	})

	addExternalWatch(t, f, "watch_coex_critical", w.ExternalWatchInput{
		Title:       "Critical push",
		ExternalRef: scope,
		PreFilter:   w.ExternalPreFilter{Keywords: []string{"critical"}},
		OnMatch:     w.ExternalWatchActionNotify,
		MachineID:   "server",
		SessionID:   "main",
	})

	f.Service.inbox.externalTriage = func(context.Context, externalTriageInput) ([]externalVerdict, error) {
		t.Fatal("watch coexisting with a single direction binding must not invoke triage")
		return nil, nil
	}

	alert := externalPush("alerts", "c1", "Critical database alert")
	alert.Tier = connector.TierAction
	now := f.collect(t, w.InboxSource{ID: "push", Things: []connector.InboxThing{alert}})
	// Watch fires immediately even while direction digest waits 60m.
	f.sweep(t, now)
	f.hub.mu.Lock()
	pushesNow := len(f.hub.pushes)
	f.hub.mu.Unlock()
	if pushesNow != 1 {
		t.Fatalf("expected immediate watch push while direction waits for digest, got %d", pushesNow)
	}
	// Later when digest window arrives, direction delivers and watch does NOT fire a second time.
	f.sweep(t, now.Add(time.Hour))
	f.hub.mu.Lock()
	pushesLater := len(f.hub.pushes)
	f.hub.mu.Unlock()
	if pushesLater != 1 {
		t.Fatalf("watch fired again during direction digest delivery: %d", pushesLater)
	}
	if len(f.feed(t, externalTarget{ID: "dir_source", Kind: w.ExternalTargetDirection})) != 1 {
		t.Fatal("direction binding lost its delivery when coexisting with a watch")
	}
}

// The event of a connector's newest message carries its last_text as Body (none without it, so watch rules match the
// preview), and the item no longer holds the text once that event is built.
func TestInboxConnectorEventCarriesTheNewestMessageFullTextOnce(t *testing.T) {
	long := strings.Repeat("status update, nothing to do yet. ", 8) + "Please review https://git.example.com/group/repo/-/merge_requests/1"
	for _, lastText := range []string{long, ""} {
		h := newInboxHub(t)
		h.Service.inbox.externalCapture = true
		thing := connector.InboxThing{Thread: "oc_example", Kind: KindGroup, Title: "Ops chat", Preview: clipRunesTo(long, 200),
			LastText: lastText, Mentioned: true, Last: "om_1", At: time.Now(), Tags: []connector.Tag{{Key: connector.TagChat, Value: "oc_example"}}}
		h.Service.inbox.mu.Lock()
		h.Service.inbox.applyConnector("larkx", "LarkX", []connector.InboxThing{thing}, time.Now())
		it := h.Service.inbox.items[connectorInboxItemID("larkx", thing.Thread, thing.Last)]
		h.Service.inbox.mu.Unlock()
		if it == nil || len(it.externalMoves) != 1 || it.externalMoves[0].Body != lastText || it.externalMoves[0].Summary != thing.Preview || !slices.Equal(it.externalMoves[0].Mentions, []string{w.ExternalMentionMe}) {
			t.Fatalf("item %+v; want one event with body %q, the preview as summary and the owner's mention", it, lastText)
		}
		if it.lastText != "" || it.lastTextOf != "" || it.lastMentioned {
			t.Fatal("the item still holds the full text or the mention flag after its message's event was built")
		}
	}
}

// Kept full text never goes with another message's event or outlives a thing without last_text, for connector and
// migrated things; it is folded to one line before it is cut, so blank lines do not push its words out.
func TestInboxExternalUpdateSendsFullTextOnlyForItsOwnMessage(t *testing.T) {
	fills := map[string]func(*InboxItem, connector.InboxThing){"connector": fillConnectorItem, "migrated": fillMigrated}
	for name, fill := range fills {
		it, extra := &InboxItem{ID: "larkx:oc_example:om_1", Source: "larkx"}, &connector.ThingExtra{}
		fill(it, connector.InboxThing{Thread: "oc_example", Kind: KindGroup, Last: "om_2", Extra: extra, Mentioned: true,
			LastText: strings.Repeat("\n", inboxLastTextMax) + "Please review it"})
		if ev := inboxExternalUpdate(it); ev.Body != "Please review it" || ev.Kind != KindGroup || !slices.Equal(ev.Mentions, []string{w.ExternalMentionMe}) {
			t.Fatalf("%s: event body %q, kind %q and mentions %q, want the newest message's full text, kind %q and the owner's mention", name, ev.Body, ev.Kind, ev.Mentions, KindGroup)
		}
		it.Last = "om_1"
		if ev := inboxExternalUpdate(it); ev.Body != "" || len(ev.Mentions) != 0 {
			t.Fatalf("%s: an event of the earlier message carried the newer message's text %q or mentions %q", name, ev.Body, ev.Mentions)
		}
		fill(it, connector.InboxThing{Thread: "oc_example", Kind: KindGroup, Last: "om_3", Extra: extra})
		if ev := inboxExternalUpdate(it); it.lastText != "" || it.lastMentioned || ev.Body != "" || len(ev.Mentions) != 0 {
			t.Fatalf("%s: a thing without last_text or mentioned kept %q and sent %q with mentions %q", name, it.lastText, ev.Body, ev.Mentions)
		}
	}
}
