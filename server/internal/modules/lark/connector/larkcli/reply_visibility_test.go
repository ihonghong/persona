package larkcli

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/connectorwire"
	adapter "github.com/nwverse/persona/server/internal/modules/lark/larkcli"
)

func setReplyVisibility(t *testing.T, c *Connector, raw string) {
	t.Helper()
	if err := c.SetOptions(json.RawMessage(raw)); err != nil {
		t.Fatal(err)
	}
}

func fakeReplyCalls(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestReplyVisibilityOptionsRoundTrip(t *testing.T) {
	c := testConnector(t, "success")
	setReplyVisibility(t, c, `{"inbox_exclude_chats":["oc_example_dm"],"inbox_exclude_direct_chats":true}`)
	var options InboxOptions
	if err := json.Unmarshal(c.Options(), &options); err != nil {
		t.Fatal(err)
	}
	if len(options.InboxExcludeChats) != 1 || options.InboxExcludeChats[0] != "oc_example_dm" || !options.InboxExcludeDirectChats {
		t.Fatalf("visibility options did not round-trip: %+v", options)
	}
	if err := c.SetOptions(json.RawMessage(`{"inbox_exclude_chats":["duplicate","duplicate"]}`)); err == nil {
		t.Fatal("duplicate excluded chat ids were accepted")
	}
}

func TestReplyVisibilityMessagesVetoBeforeBodyRead(t *testing.T) {
	log := t.TempDir() + "/calls.log"
	t.Setenv("LARKCLI_FAKE_LOG", log)
	c := testConnector(t, "success")
	setReplyVisibility(t, c, `{"inbox_exclude_chats":["oc_example_dm"]}`)
	if _, err := c.Call(context.Background(), "larkcli_messages", json.RawMessage(`{"chat_id":"oc_example_dm"}`)); err == nil {
		t.Fatal("an explicitly excluded chat was read")
	}
	if calls := fakeReplyCalls(t, log); calls != "" {
		t.Fatalf("explicit veto made downstream calls: %s", calls)
	}
	if _, err := c.Call(context.Background(), "larkcli_messages", json.RawMessage(`{"thread":"synthetic-thread"}`)); err == nil {
		t.Fatal("an unverifiable thread was read with visibility controls enabled")
	}
	if calls := fakeReplyCalls(t, log); calls != "" {
		t.Fatalf("thread veto made downstream calls: %s", calls)
	}
	out, err := c.Call(context.Background(), "larkcli_search", json.RawMessage(`{"query":"synthetic"}`))
	if err != nil || !strings.Contains(out, "Example Group") {
		t.Fatalf("visible search result was refused: %s, %v", out, err)
	}
	if calls := fakeReplyCalls(t, log); !strings.Contains(calls, "+messages-search") {
		t.Fatalf("filtered search did not reach the provider: %s", calls)
	}

	setReplyVisibility(t, c, `{"inbox_exclude_direct_chats":true}`)
	if _, err := c.Call(context.Background(), "larkcli_messages", json.RawMessage(`{"chat_id":"oc_example_dm"}`)); err == nil {
		t.Fatal("a direct chat was read with the direct-chat switch on")
	}
	calls := fakeReplyCalls(t, log)
	if !strings.Contains(calls, "chats get") || strings.Contains(calls, "+chat-messages-list") {
		t.Fatalf("direct-chat veto did not stop after metadata: %s", calls)
	}
	if _, err := c.Call(context.Background(), "larkcli_messages", json.RawMessage(`{"chat_id":"oc_example_group"}`)); err != nil {
		t.Fatalf("ordinary group remained readable: %v", err)
	}
	out, err = c.Call(context.Background(), "larkcli_chats", json.RawMessage(`{"filter":"recent"}`))
	if err != nil || strings.Contains(out, "Example User") || !strings.Contains(out, "Example Group") {
		t.Fatalf("filtered chat list = %s, %v", out, err)
	}

	setReplyVisibility(t, c, `{}`)
	out, err = c.Call(context.Background(), "larkcli_messages", json.RawMessage(`{"chat_id":"oc_example_dm"}`))
	if err != nil || !strings.Contains(out, "Example question") {
		t.Fatalf("default configuration changed direct-chat reads: %s, %v", out, err)
	}
}

func TestReplyVisibilityDirectSweepAndSearch(t *testing.T) {
	t.Run("explicit list skips direct history body", func(t *testing.T) {
		log := t.TempDir() + "/calls.log"
		t.Setenv("LARKCLI_FAKE_LOG", log)
		c := testConnector(t, "inbox_lag")
		setReplyVisibility(t, c, `{"inbox_exclude_chats":["oc_lag_dm"]}`)
		messages, err := c.sweepDirectChats(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(messages)
		if strings.Contains(string(raw), "oc_lag_dm") {
			t.Fatalf("excluded direct history was returned: %s", raw)
		}
		calls := fakeReplyCalls(t, log)
		for _, line := range strings.Split(calls, "\n") {
			if strings.Contains(line, "+chat-messages-list") && strings.Contains(line, "oc_lag_dm") {
				t.Fatalf("excluded direct history had a body read: %s", calls)
			}
		}
	})

	t.Run("all direct switch skips the sweep entirely", func(t *testing.T) {
		log := t.TempDir() + "/calls.log"
		t.Setenv("LARKCLI_FAKE_LOG", log)
		c := testConnector(t, "inbox_lag")
		setReplyVisibility(t, c, `{"inbox_exclude_direct_chats":true}`)
		messages, err := c.sweepDirectChats(context.Background())
		if err != nil || len(messages) != 0 {
			t.Fatalf("all-direct sweep = %+v, %v", messages, err)
		}
		if calls := fakeReplyCalls(t, log); calls != "" {
			t.Fatalf("all-direct sweep made downstream calls: %s", calls)
		}
	})

	for _, tc := range []struct {
		name string
		cfg  string
		want bool
	}{
		{name: "default keeps direct chats", cfg: `{}`, want: true},
		{name: "explicit list filters search", cfg: `{"inbox_exclude_chats":["oc_example_dm"]}`},
		{name: "all direct filters search", cfg: `{"inbox_exclude_direct_chats":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testConnector(t, "inbox_p2p")
			setReplyVisibility(t, c, tc.cfg)
			if _, err := c.pollChat(context.Background()); err != nil {
				t.Fatal(err)
			}
			things, err := c.Collect(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(things)
			visible := strings.Contains(string(raw), "Direct question")
			if visible != tc.want {
				t.Fatalf("direct-chat visibility = %v, want %v: %s", visible, tc.want, raw)
			}
		})
	}
}

func TestReplyVisibilityPollSkipsBodySearch(t *testing.T) {
	for _, tc := range []struct {
		name       string
		cfg        string
		wantSearch bool
	}{
		{name: "legacy configuration keeps search", cfg: `{}`, wantSearch: true},
		{name: "explicit list disables body-returning search", cfg: `{"inbox_exclude_chats":["oc_example_dm"]}`},
		{name: "all-direct switch disables body-returning search", cfg: `{"inbox_exclude_direct_chats":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := t.TempDir() + "/calls.log"
			t.Setenv("LARKCLI_FAKE_LOG", log)
			c := testConnector(t, "inbox_p2p")
			setReplyVisibility(t, c, tc.cfg)
			if _, err := c.pollChat(context.Background()); err != nil {
				t.Fatal(err)
			}
			calls := fakeReplyCalls(t, log)
			if got := strings.Contains(calls, "+messages-search"); got != tc.wantSearch {
				t.Fatalf("body-returning search called=%v, want %v: %s", got, tc.wantSearch, calls)
			}
		})
	}
}

func TestReplyVisibilityPollPreservesLegacySearchState(t *testing.T) {
	c := testConnector(t, "inbox_p2p")
	c.inboxState.PageToken = "saved-search-page"
	c.inboxState.TopicsSeeded = false
	setReplyVisibility(t, c, `{"inbox_exclude_chats":["oc_example_dm"]}`)
	if _, err := c.pollChat(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c.inboxState.PageToken != "saved-search-page" || c.inboxState.TopicsSeeded {
		t.Fatalf("visibility-only round changed legacy search progress: %+v", c.inboxState)
	}
	setReplyVisibility(t, c, `{}`)
	if _, err := c.pollChat(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !c.inboxState.TopicsSeeded {
		t.Fatal("legacy polling never performed its historical topic seed after visibility was disabled")
	}
}

func TestReplyVisibilityAtMeFiltersBodySearch(t *testing.T) {
	log := t.TempDir() + "/calls.log"
	t.Setenv("LARKCLI_FAKE_LOG", log)
	c := testConnector(t, "success")
	setReplyVisibility(t, c, `{"inbox_exclude_chats":["oc_example_dm"]}`)
	out, err := c.Call(context.Background(), "larkcli_chats", json.RawMessage(`{"filter":"at_me"}`))
	if err != nil || !strings.Contains(out, "Example Group") || strings.Contains(out, "Example User") {
		t.Fatalf("filtered at_me chats = %s, %v", out, err)
	}
	if calls := fakeReplyCalls(t, log); !strings.Contains(calls, "+messages-search") {
		t.Fatalf("at_me filtering did not reach the provider: %s", calls)
	}
}

func TestManagedReplyVisibilitySurvivesConnectorOptions(t *testing.T) {
	c := testConnector(t, "success")
	if err := c.SetManagedInboxVisibility([]string{"oc_manager_private"}, true); err != nil {
		t.Fatal(err)
	}
	// A connector options update cannot clear the manager's central authorization boundary.
	setReplyVisibility(t, c, `{}`)
	if !c.replyChatExcluded("oc_manager_private", "group", "") || !c.replyChatExcluded("oc_work_dm", "p2p", "") {
		t.Fatal("connector options cleared the manager's visibility boundary")
	}
	if err := c.SetManagedInboxVisibility([]string{"duplicate", "duplicate"}, false); err == nil {
		t.Fatal("invalid managed visibility was accepted")
	}
	if !c.replyChatExcluded("oc_ordinary_group", "group", "") {
		t.Fatal("invalid managed visibility did not fail the source closed")
	}
}

func TestReplyVisibilityFiltersRetainedThings(t *testing.T) {
	c := testConnector(t, "success")
	c.inboxCollecting = true
	c.inboxThings = map[string]connectorwire.InboxThing{
		"private": {Thread: "private", Kind: "dm", Context: "SECRET-DM", Tags: []connectorwire.Tag{{Key: connectorwire.TagChat, Value: "oc_example_dm"}}},
		"group":   {Thread: "group", Kind: "group", Context: "ORDINARY-OK", Tags: []connectorwire.Tag{{Key: connectorwire.TagChat, Value: "oc_example_group"}}},
	}
	setReplyVisibility(t, c, `{"inbox_exclude_chats":["oc_example_dm"]}`)
	things, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(things)
	if strings.Contains(string(raw), "SECRET-DM") || !strings.Contains(string(raw), "ORDINARY-OK") {
		t.Fatalf("retained things were not filtered: %s", raw)
	}
}

func TestReplyVisibilityMixedChatAndThreadVetoBeforeBodyRead(t *testing.T) {
	log := t.TempDir() + "/calls.log"
	t.Setenv("LARKCLI_FAKE_LOG", log)
	c := testConnector(t, "success")
	setReplyVisibility(t, c, `{"inbox_exclude_chats":["oc_example_dm"]}`)
	args := json.RawMessage(`{"chat_id":"oc_example_group","thread":"synthetic-private-thread"}`)
	if _, err := c.Call(context.Background(), "larkcli_messages", args); err == nil {
		t.Fatal("an allowed group chat_id authorized a different, unverifiable thread")
	}
	if calls := fakeReplyCalls(t, log); calls != "" {
		t.Fatalf("mixed chat/thread veto made downstream calls: %s", calls)
	}

	// Empty visibility configuration retains the legacy thread-precedence behavior.
	setReplyVisibility(t, c, `{}`)
	out, err := c.Call(context.Background(), "larkcli_messages", args)
	if err != nil || !strings.Contains(out, "Newer example message") {
		t.Fatalf("legacy mixed chat/thread read = %s, %v", out, err)
	}
	if calls := fakeReplyCalls(t, log); !strings.Contains(calls, "+threads-messages-list --thread synthetic-private-thread") {
		t.Fatalf("legacy read did not use its thread: %s", calls)
	}
}

func TestReplyVisibilityChatTotalLegacyAndFiltered(t *testing.T) {
	c := testConnector(t, "success")
	page := adapter.ChatList{Total: 120, Chats: []adapter.Chat{
		{ChatID: "oc_example_group", ChatType: "group"},
		{ChatID: "oc_example_dm", ChatType: "p2p"},
	}}
	got := c.filterReplyChats(t.Context(), page)
	if got.Total != 120 || len(got.Chats) != 2 {
		t.Fatalf("empty visibility changed the legacy upstream total: %+v", got)
	}

	setReplyVisibility(t, c, `{"inbox_exclude_direct_chats":true}`)
	got = c.filterReplyChats(t.Context(), page)
	if got.Total != 1 || len(got.Chats) != 1 || got.Chats[0].ChatID != "oc_example_group" {
		t.Fatalf("enabled visibility did not report the visible rows: %+v", got)
	}
	if !c.Manifest().Has(connectorwire.CapInboxVisibility) {
		t.Fatal("the connector does not declare its implemented visibility preflight")
	}
}

func TestReplyVisibilityRequiresPositiveGroupMetadata(t *testing.T) {
	for _, tc := range []struct {
		name       string
		chatType   string
		chatMode   string
		wantDirect bool
		wantKnown  bool
	}{
		{name: "private type alone", chatType: "private", wantKnown: false},
		{name: "public type alone", chatType: "public", wantKnown: false},
		{name: "private mode alone", chatMode: "private", wantKnown: false},
		{name: "public mode with unknown type", chatType: "unrecognized", chatMode: "public", wantKnown: false},
		{name: "explicit group mode", chatType: "private", chatMode: "group", wantKnown: true},
		{name: "explicit topic mode", chatMode: "topic", wantKnown: true},
		{name: "explicit group type", chatType: "group", wantKnown: true},
		{name: "direct metadata still wins", chatType: "private", chatMode: "p2p", wantDirect: true, wantKnown: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			direct, known := directChatType(tc.chatType, tc.chatMode)
			if direct != tc.wantDirect || known != tc.wantKnown {
				t.Errorf("directChatType(%q, %q) = (%v, %v), want (%v, %v)", tc.chatType, tc.chatMode, direct, known, tc.wantDirect, tc.wantKnown)
			}
		})
	}

	c := testConnector(t, "success")
	setReplyVisibility(t, c, `{"inbox_exclude_direct_chats":true}`)
	if !c.replyChatExcluded("synthetic-private", "private", "") {
		t.Error("chat_type private without group/topic metadata passed the all-direct-chats boundary")
	}
	if c.replyChatExcluded("synthetic-group", "private", "group") {
		t.Error("explicit positive group metadata was rejected")
	}
}

func TestDelegatedGroupReadWithDefaultSettings(t *testing.T) {
	log := t.TempDir() + "/calls.log"
	t.Setenv("LARKCLI_FAKE_LOG", log)
	c := testConnector(t, "success")
	ctx := connectorwire.WithGroupRead(t.Context())
	if _, err := c.Call(ctx, "larkcli_messages", json.RawMessage(`{"chat_id":"oc_example_dm"}`)); err == nil || strings.Contains(fakeReplyCalls(t, log), "+chat-messages-list") {
		t.Fatal("direct chat reached body read")
	}
	if _, err := c.Call(ctx, "larkcli_messages", json.RawMessage(`{"chat_id":"oc_example_group"}`)); err != nil {
		t.Fatal(err)
	}
}

func TestDelegatedListsAndSearchFilterAtProvider(t *testing.T) {
	ctx := connectorwire.WithGroupRead(t.Context())
	c := testConnector(t, "success")
	for _, name := range []string{"larkcli_chats", "larkcli_search"} {
		args := json.RawMessage(`{"query":"example"}`)
		if name == "larkcli_chats" {
			args = json.RawMessage(`{}`)
		}
		got, err := c.Call(ctx, name, args)
		if err != nil || !strings.Contains(got, "oc_example_group") || strings.Contains(got, "oc_example_dm") {
			t.Fatalf("%s group read: %s, %v", name, got, err)
		}
		if name == "larkcli_search" {
			t.Setenv("LARKCLI_FAKE_SCENARIO", "inbox_p2p")
		}
		got, err = c.Call(ctx, name, args)
		if err != nil || strings.Contains(got, "oc_example_dm") {
			t.Fatalf("%s private read: %s, %v", name, got, err)
		}
		got, err = c.Call(t.Context(), name, args)
		if err != nil || !strings.Contains(got, "oc_example_dm") {
			t.Fatalf("%s changed unscoped results: %s, %v", name, got, err)
		}
	}
	if _, err := c.Call(ctx, "larkcli_search", json.RawMessage(`{"query":"example","kind":"docs"}`)); err == nil {
		t.Fatal("unexpected document search")
	}
}
