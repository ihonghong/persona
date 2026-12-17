package taskapp_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

// watchChat is the chat every event and watch rule of these tests is about.
var watchChat = w.ExternalRef{Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: "oc_example"}}

// longMessage is one chat message whose link sits past the first 200 characters, where a connector's preview ends.
func longMessage(tail string) string {
	return strings.Repeat("status update, nothing to do yet. ", 8) + tail
}

func keywordWatch(keyword string) w.ExternalWatch {
	return w.ExternalWatch{ID: "watch_merge_requests", Status: w.ExternalWatchActive,
		ExternalWatchInput: w.ExternalWatchInput{ExternalRef: watchChat, PreFilter: w.ExternalPreFilter{Keywords: []string{keyword}}}}
}

func TestExternalWatchKeywordAfterThePreviewMatchesTheFullText(t *testing.T) {
	message := longMessage("Please review https://git.example.com/group/repo/-/merge_requests/1")
	if i := strings.Index(message, "merge_requests"); i < 200 {
		t.Fatalf("the keyword must sit past the preview, at %d", i)
	}
	ev := w.ExternalInboxEvent{Path: []w.ExternalRef{watchChat}, Title: "Ops chat", Summary: message[:200], Body: message}
	if strings.Contains(ev.Summary, "merge_requests") {
		t.Fatal("the preview must not hold the keyword")
	}
	if got := taskapp.SelectExternalWatches(ev, []w.ExternalWatch{keywordWatch("merge_requests")}); len(got) != 1 {
		t.Fatalf("a keyword in the newest message's full text selected %d watches, want 1", len(got))
	}
}

func TestExternalWatchWithoutFullTextMatchesThePreviewAsBefore(t *testing.T) {
	ev := w.ExternalInboxEvent{Path: []w.ExternalRef{watchChat}, Title: "Ops chat",
		Summary: "Please review https://git.example.com/group/repo/-/merge_requests/1"}
	if got := taskapp.SelectExternalWatches(ev, []w.ExternalWatch{keywordWatch("merge_requests")}); len(got) != 1 {
		t.Fatalf("a keyword in the preview of a source without full text selected %d watches, want 1", len(got))
	}
	ev.Body = " \t\n " // full text that is only whitespace counts as absent: the preview is matched
	if got := taskapp.SelectExternalWatches(ev, []w.ExternalWatch{keywordWatch("merge_requests")}); len(got) != 1 {
		t.Fatalf("a keyword in the preview with whitespace-only full text selected %d watches, want 1", len(got))
	}
	ev.Body = ""
	ev.Summary = longMessage("Please review https://git.example.com/group/repo/-/merge_requests/1")[:200]
	if got := taskapp.SelectExternalWatches(ev, []w.ExternalWatch{keywordWatch("merge_requests")}); len(got) != 0 {
		t.Fatalf("a keyword past the preview of a source without full text selected %d watches, want 0", len(got))
	}
}

func TestExternalWatchNeverMatchesOlderMessagesInThePayload(t *testing.T) {
	older := "Please review https://git.example.com/group/repo/-/merge_requests/1"
	newest := longMessage("Thanks, looks good to me.")
	ev := w.ExternalInboxEvent{Path: []w.ExternalRef{watchChat}, Title: "Ops chat", Summary: newest[:200], Body: newest,
		Payload: older + "\n" + newest}
	if taskapp.ExternalFilterMatches(&w.ExternalPreFilter{Keywords: []string{"merge_requests"}}, ev) {
		t.Fatal("a keyword only in an older message of the conversation matched the newest message's event")
	}
}

func TestExternalWatchMentionAfterThePreviewMatchesTheFullText(t *testing.T) {
	message := longMessage("@reviewer can you take this one?")
	if i := strings.Index(message, "@reviewer"); i < 200 {
		t.Fatalf("the mention must sit past the preview, at %d", i)
	}
	ev := w.ExternalInboxEvent{Path: []w.ExternalRef{watchChat}, Title: "Ops chat", Summary: message[:200], Body: message}
	if !taskapp.ExternalFilterMatches(&w.ExternalPreFilter{Mentions: []string{"@reviewer"}}, ev) {
		t.Fatal("an @ mention in the newest message's full text did not match")
	}
	ev.Body = ""
	if taskapp.ExternalFilterMatches(&w.ExternalPreFilter{Mentions: []string{"@reviewer"}}, ev) {
		t.Fatal("an @ mention past the preview matched without the full text")
	}
}

func TestExternalFilterMentionTermsMatchReportedFlags(t *testing.T) {
	event := func(text string, flags ...string) w.ExternalInboxEvent {
		return w.ExternalInboxEvent{Path: []w.ExternalRef{watchChat}, Title: "Ops chat", Summary: text, Mentions: flags}
	}
	for _, tc := range []struct {
		name   string
		filter w.ExternalPreFilter
		event  w.ExternalInboxEvent
		want   bool
	}{
		{"me from the reported flag", w.ExternalPreFilter{Mentions: []string{"me"}}, event("please review", w.ExternalMentionMe), true},
		{"me without a flag or token", w.ExternalPreFilter{Mentions: []string{"me"}}, event("please review"), false},
		{"me from an @me token", w.ExternalPreFilter{Mentions: []string{"me"}}, event("thanks @me for the notes"), true},
		{"me with only everyone reported", w.ExternalPreFilter{Mentions: []string{"me"}}, event("@all please review", w.ExternalMentionAll), false},
		{"all from the reported flag", w.ExternalPreFilter{Mentions: []string{"all"}}, event("please review", w.ExternalMentionAll), true},
		{"dm from the reported flag", w.ExternalPreFilter{Mentions: []string{"dm"}}, event("lunch today?", w.ExternalMentionDirect), true},
		{"me or dm from the dm flag", w.ExternalPreFilter{Mentions: []string{"me", "dm"}}, event("lunch today?", w.ExternalMentionDirect), true},
		{"me or dm from the me flag", w.ExternalPreFilter{Mentions: []string{"me", "dm"}}, event("please review", w.ExternalMentionMe), true},
		{"me or dm with only everyone reported", w.ExternalPreFilter{Mentions: []string{"me", "dm"}}, event("@all please review", w.ExternalMentionAll), false},
		{"dm never from an @dm token", w.ExternalPreFilter{Mentions: []string{"dm"}}, event("ask @dm or @direct about it"), false},
		{"me or dm never from @dm or @direct tokens", w.ExternalPreFilter{Mentions: []string{"me", "dm"}}, event("ask @dm or @direct about it"), false},
		{"@DM term", w.ExternalPreFilter{Mentions: []string{"@DM"}}, event("lunch today?", w.ExternalMentionDirect), true},
		{"DM term", w.ExternalPreFilter{Mentions: []string{"DM"}}, event("lunch today?", w.ExternalMentionDirect), true},
		{"a handle never from the dm flag", w.ExternalPreFilter{Mentions: []string{"@reviewer"}}, event("lunch today?", w.ExternalMentionDirect), false},
		{"keyword and a direct chat", w.ExternalPreFilter{Keywords: []string{"billing"}, Mentions: []string{"me", "dm"}},
			event("the billing report is ready", w.ExternalMentionDirect), true},
		{"keyword in a plain group", w.ExternalPreFilter{Keywords: []string{"billing"}, Mentions: []string{"me", "dm"}},
			event("the billing report is ready"), false},
		{"direct chat without the keyword", w.ExternalPreFilter{Keywords: []string{"billing"}, Mentions: []string{"me", "dm"}},
			event("lunch today?", w.ExternalMentionDirect), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := taskapp.ExternalFilterMatches(&tc.filter, tc.event); got != tc.want {
				t.Fatalf("matched = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestExternalEventMentionsReportOwnerEveryoneAndDirectChats(t *testing.T) {
	for _, tc := range []struct {
		name                              string
		ownerMentioned, everyoneMentioned bool
		kind                              string
		want                              []string
	}{
		{"a mention kind alone", false, false, "mention", nil},
		{"the owner mentioned", true, false, "mention", []string{w.ExternalMentionMe}},
		{"everyone mentioned", false, true, "mention", []string{w.ExternalMentionAll}},
		{"a direct chat", false, false, "dm", []string{w.ExternalMentionDirect}},
		{"all three", true, true, "dm", []string{w.ExternalMentionMe, w.ExternalMentionAll, w.ExternalMentionDirect}},
		{"a bot chat", false, false, "bot", nil},
		{"a group", false, false, "group", nil},
		{"mail", false, false, "mail", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := taskapp.ExternalEventMentions(tc.ownerMentioned, tc.everyoneMentioned, tc.kind); !slices.Equal(got, tc.want) {
				t.Fatalf("mentions %q, want %q", got, tc.want)
			}
		})
	}
}

func TestExternalFilterKindsMatchExactlyCaseInsensitively(t *testing.T) {
	ev := w.ExternalInboxEvent{Path: []w.ExternalRef{watchChat}, Kind: w.ExternalEventKind("review_requested")}
	filter := &w.ExternalPreFilter{Kinds: []string{"review_requested"}}
	if !taskapp.ExternalFilterMatches(filter, ev) {
		t.Fatal("the exact kind did not match")
	}
	ev.Kind = "Review_Requested"
	if !taskapp.ExternalFilterMatches(filter, ev) {
		t.Fatal("kind matching must be case-insensitive")
	}
	for _, kind := range []w.ExternalEventKind{"comment", "mention", "review", ""} {
		ev.Kind = kind
		if taskapp.ExternalFilterMatches(filter, ev) {
			t.Fatalf("kind %q must not match review_requested", kind)
		}
	}
}

func TestExternalFilterKindsCombineWithOtherConditionsByAnd(t *testing.T) {
	ev := w.ExternalInboxEvent{
		Path:    []w.ExternalRef{watchChat},
		Kind:    "review_requested",
		Title:   "Review requested on the billing PR",
		Senders: []string{"alice@example.com"},
	}
	if !taskapp.ExternalFilterMatches(&w.ExternalPreFilter{
		Kinds: []string{"review_requested"}, Keywords: []string{"billing"}, Senders: []string{"alice@example.com"},
	}, ev) {
		t.Fatal("all conditions matched; the AND filter must admit the event")
	}
	cases := map[string]*w.ExternalPreFilter{
		"wrong kind":    {Kinds: []string{"comment"}, Keywords: []string{"billing"}},
		"wrong keyword": {Kinds: []string{"review_requested"}, Keywords: []string{"deploy"}},
		"wrong sender":  {Kinds: []string{"review_requested"}, Senders: []string{"bob@example.com"}},
	}
	for name, filter := range cases {
		if taskapp.ExternalFilterMatches(filter, ev) {
			t.Fatalf("%s: an AND condition failed but the event matched", name)
		}
	}
}

func TestExternalFilterWithoutKindsKeepsPriorBehavior(t *testing.T) {
	ev := w.ExternalInboxEvent{Path: []w.ExternalRef{watchChat}, Kind: "review_requested", Title: "Please review", Summary: "merge request"}
	if !taskapp.ExternalFilterMatches(&w.ExternalPreFilter{Keywords: []string{"review"}}, ev) {
		t.Fatal("an omitted kinds list must not change keyword matching")
	}
	if !taskapp.ExternalFilterMatches(nil, ev) {
		t.Fatal("a nil filter must match every event")
	}
}
