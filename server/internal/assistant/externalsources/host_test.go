package externalsources

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeHost is the component's Host in its tests: the platform's fake, with no main conversation, no direction book,
// no to-dos and no tracks behind it, unless a test sets the field that says otherwise.
type fakeHost struct {
	*platformtest.FakeBase
	main       [2]string // the main conversation's machine and session
	directions map[string]string
	unloaded   bool // the direction book cannot be read
	leaders    []string
	named      []string // the tool names ToolsNamed was asked for
}

func (*fakeHost) AuditFleetAutonomy(context.Context, string, string, string, string, string, string, json.RawMessage, json.RawMessage, string, json.RawMessage, proto.DecisionClass, func(context.Context) error) error {
	return nil
}

func (*fakeHost) CardWait() time.Duration { return time.Minute }

func (h *fakeHost) Direction(_ context.Context, id string) (string, bool, bool) {
	if h.unloaded {
		return "", false, false
	}
	name, ok := h.directions[id]
	return name, ok, true
}

func (*fakeHost) DispatchScheduleGuard(context.Context, string, string) error { return nil }

func (*fakeHost) EnsureTodosLoaded(context.Context) error { return nil }

func (*fakeHost) InternalFleetAutonomyCallerOK(context.Context, string, string) bool { return false }

func (*fakeHost) IsGuest(context.Context, string, string) bool { return false }

func (*fakeHost) IsPageRoutineConversation(context.Context, string, string) bool { return false }

func (*fakeHost) KnownSpace(context.Context, string) (string, error) { return "", nil }

func (h *fakeHost) Leaders(context.Context) ([]string, bool) { return h.leaders, true }

func (h *fakeHost) MainOn(_ context.Context, machine, session string) bool {
	return h.main == [2]string{machine, session}
}

func (*fakeHost) OwnerTurnTexts(context.Context, string, string) ([]string, bool) { return nil, false }

func (*fakeHost) TodoTitle(string) (string, bool) { return "", false }

func (*fakeHost) TodosChanged(context.Context) {}

func (h *fakeHost) ToolsNamed(_ context.Context, names ...string) []proto.Tool {
	h.named = append(h.named, names...)
	tools := make([]proto.Tool, 0, len(names))
	for _, n := range names {
		tools = append(tools, proto.Tool{Name: n})
	}
	return tools
}

func (*fakeHost) TrackTitle(context.Context, string) (string, bool) { return "", false }

func (*fakeHost) WaitPreparedCard(context.Context, proto.Interaction, approval.Operation) (approval.Outcome, error) {
	return approval.Outcome{}, nil
}

func (*fakeHost) WatchesChanged(context.Context) {}

var _ Host = (*fakeHost)(nil)

// The component is made from a Host alone: it keeps the Host it was given, names its two route modules as the root
// registered them, and offers the external source tools to the main conversation on its machine alone.
func TestNewTakesNoService(t *testing.T) {
	h := &fakeHost{FakeBase: platformtest.NewBase(t), main: [2]string{"server", "main"}}
	c := New(h)
	if c.host.Store() == nil {
		t.Fatal("the component's Host hands it no store")
	}
	if got, want := c.SourceRoutes().Name(), seam.NewModuleName("external-sources"); got != want {
		t.Fatalf("source routes module %v, want %v", got, want)
	}
	if got, want := c.WatchRoutes().Name(), seam.NewModuleName("external-watches"); got != want {
		t.Fatalf("watch routes module %v, want %v", got, want)
	}
	for _, tc := range []struct {
		machine, session string
		want             bool
	}{{"server", "main", true}, {"server", "side", false}, {"other", "main", false}, {"", "main", false}, {"server", "", false}} {
		if got := c.ToolCaller(t.Context(), tc.machine, tc.session); got != tc.want {
			t.Errorf("ToolCaller(%q, %q) = %v, want %v", tc.machine, tc.session, got, tc.want)
		}
		if got := len(c.SourceTools(t.Context(), tc.machine, tc.session)) == 2; got != tc.want {
			t.Errorf("SourceTools(%q, %q) offered: %v, want %v", tc.machine, tc.session, got, tc.want)
		}
	}
	if !slices.Equal(h.named, []string{ReadTool, WriteTool}) {
		t.Fatalf("tools asked of the Host: %v", h.named)
	}
	if !IsSourceTool(ReadTool) || !IsSourceTool(WriteTool) || IsSourceTool(WatchTool) || !IsWatchTool(WatchTool) || IsWatchTool(ReadTool) {
		t.Fatal("the tool predicates do not match the tools' names")
	}
	// The platform's MemStore keeps no watch rules, so no conversation gets watch_source.
	if tools := c.WatchTools(t.Context(), "server", "main"); tools != nil {
		t.Fatalf("watch tools without a watch store: %v", tools)
	}
}

// A binding's direction exists when the direction book has it, or when the saved settings already name it a leader;
// an unreadable book is an error, not a missing direction.
func TestDirectionExistsReadsTheBookThenTheLeaders(t *testing.T) {
	h := &fakeHost{FakeBase: platformtest.NewBase(t), directions: map[string]string{"dir_a": "Release"}, leaders: []string{"dir_b"}}
	c := New(h)
	for id, want := range map[assistantwire.ExternalTargetID]bool{"dir_a": true, "dir_b": true, "dir_c": false} {
		if got, err := c.DirectionExists(t.Context(), id); err != nil || got != want {
			t.Errorf("DirectionExists(%s) = %v, %v; want %v", id, got, err, want)
		}
	}
	h.unloaded = true
	if _, err := c.DirectionExists(t.Context(), "dir_a"); err == nil {
		t.Fatal("an unreadable direction book reads as a direction that exists or not")
	}
}

// The summary route's paging: no limit and no offset is the whole summary; a limit of 0, above 100, negative, repeated
// or not a number is refused, as is an offset past a million.
func TestExternalSummaryWindow(t *testing.T) {
	for _, tc := range []struct {
		query  string
		window *assistantwire.ExternalSummaryWindow
		valid  bool
	}{
		{"", nil, true},
		{"limit=10", &assistantwire.ExternalSummaryWindow{Limit: 10}, true},
		{"offset=20", &assistantwire.ExternalSummaryWindow{Limit: externalSummaryDefaultLimit, Offset: 20}, true},
		{"limit=100&offset=1000000", &assistantwire.ExternalSummaryWindow{Limit: 100, Offset: 1_000_000}, true},
		{"limit=0", nil, false},
		{"limit=101", nil, false},
		{"limit=-1", nil, false},
		{"limit=1&limit=2", nil, false},
		{"limit=ten", nil, false},
		{"offset=1000001", nil, false},
	} {
		q, err := url.ParseQuery(tc.query)
		if err != nil {
			t.Fatal(err)
		}
		window, valid := externalSummaryWindow(q)
		if valid != tc.valid || (window == nil) != (tc.window == nil) || (window != nil && *window != *tc.window) {
			t.Errorf("%q: %+v, %v; want %+v, %v", tc.query, window, valid, tc.window, tc.valid)
		}
	}
}

// A watch's plain view hides opaque ids (chat, user and message ids, UUIDs, long digit runs and tokens) and keeps what
// a person reads: a name, an address, a domain.
func TestWatchViewHidesOpaqueIDs(t *testing.T) {
	for raw, opaque := range map[string]bool{
		"oc_8f2a91": true, "OU_abc": true, "123456": true, "12345": false,
		"3f2504e0-4f89-11d3-9a0c-0305e82c3301": true, "a1b2c3d4e5f6g7h8": true,
		"Release team": false, "me@example.com": false, "example.com": false, "": true,
	} {
		if got := isOpaqueWatchID(raw); got != opaque {
			t.Errorf("isOpaqueWatchID(%q) = %v, want %v", raw, got, opaque)
		}
	}
	if got := formatWatchMentions(i18n.Lang("en"), []string{" alice ", "@bob", "ou_123", ""}); !slices.Equal(got, []string{"@alice", "@bob"}) {
		t.Fatalf("mentions %v", got)
	}
	if got := humanizeWatchSlug("health_and-fitness"); got != "Health and fitness" {
		t.Fatalf("slug %q", got)
	}
}

func TestWatchViewNamesDirectMessagesInPlainWords(t *testing.T) {
	en := i18n.Lang("en")
	label := i18n.T(en, "assistant-external_watches.mention_direct_messages")
	got := formatWatchMentions(en, []string{"me", "dm", "@DM", " Dm ", "@alice"})
	if want := []string{"@me", label, label, label, "@alice"}; !slices.Equal(got, want) {
		t.Fatalf("mentions %q, want %q", got, want)
	}
	if label != "direct messages" {
		t.Fatalf("English label %q", label)
	}
	if summary := externalWatchMatchSummary(en, "Lark chat", nil, nil, nil, formatWatchMentions(en, []string{"me", "dm"})); summary != "Lark chat · Mentions @me, direct messages" {
		t.Fatalf("match summary %q", summary)
	}
	for _, l := range []i18n.Lang{"zh-Hans", "ja"} {
		if got := formatWatchMentions(l, []string{"dm"}); len(got) != 1 || got[0] == "" || strings.Contains(got[0], "@") || got[0] == label {
			t.Errorf("%s: dm shown as %q", l, got)
		}
	}
}
