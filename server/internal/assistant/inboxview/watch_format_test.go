package inboxview_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestWatchMentionDirectMessagesLabelReadsOnlyTheDirectMessagesTerm(t *testing.T) {
	for _, term := range []string{"dm", "@DM", " Dm "} {
		if label, ok := inboxview.WatchMentionDirectMessagesLabel(i18n.Lang("en"), term); !ok || label != "direct messages" {
			t.Errorf("%q = %q/%v, want direct messages/true", term, label, ok)
		}
	}
	for _, term := range []string{"me", "all", "@alice", "dms", "direct", ""} {
		if label, ok := inboxview.WatchMentionDirectMessagesLabel(i18n.Lang("en"), term); ok {
			t.Errorf("%q read as the direct messages term %q", term, label)
		}
	}
	for _, l := range []i18n.Lang{"zh-Hans", "ja"} {
		if label, ok := inboxview.WatchMentionDirectMessagesLabel(l, "dm"); !ok || label == "" || label == "direct messages" {
			t.Errorf("%s label = %q/%v, want a localized label", l, label, ok)
		}
	}
}
