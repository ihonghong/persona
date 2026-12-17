package schedule

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestExternalWatchApprovalSummaryShowsTheAutoReply(t *testing.T) {
	spec := w.ExternalWatchInput{
		Title:     "Alice",
		PreFilter: w.ExternalPreFilter{Senders: []string{"Alice"}},
		OnMatch:   w.ExternalWatchActionNotify,
		AckText:   "Thanks, I will look at this today.",
	}
	got := ExternalWatchApprovalSummary(i18n.Lang("en"), false, "Lark", spec)
	lines := strings.Split(got, "\n")
	want := []string{
		`Create watch "Alice" on Lark.`,
		"Senders: Alice.",
		"When matched: send a direct notification (no model run).",
		`Auto-reply: sends "Thanks, I will look at this today." exactly as written, as you, into the Lark chat or topic that matched.`,
		"Auto-reply limits: at most once per chat or topic per hour and at most 10 times per hour for this rule; messages without a sender are skipped.",
		"Stays active until you pause or delete it.",
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("summary:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
	for _, l := range []i18n.Lang{"zh-Hans", "ja"} {
		if s := ExternalWatchApprovalSummary(l, true, "Lark", spec); !strings.Contains(s, spec.AckText) || strings.Count(s, "\n") != len(want)-1 {
			t.Errorf("%s summary lacks the text or a line:\n%s", l, s)
		}
	}
	spec.AckText = ""
	if s := ExternalWatchApprovalSummary(i18n.Lang("en"), false, "Lark", spec); strings.Contains(s, "Auto-reply") || strings.Count(s, "\n") != len(want)-3 {
		t.Fatalf("a rule without ack_text shows auto-reply lines:\n%s", s)
	}
}

func TestExternalWatchApprovalSummaryNamesDirectMessages(t *testing.T) {
	spec := w.ExternalWatchInput{
		Title:     "Billing",
		PreFilter: w.ExternalPreFilter{Keywords: []string{"billing"}, Mentions: []string{"me", "@DM"}},
		OnMatch:   w.ExternalWatchActionNotify,
	}
	got := ExternalWatchApprovalSummary(i18n.Lang("en"), false, "Lark", spec)
	if !strings.Contains(got, "\nMentions: me, direct messages.\n") || strings.Contains(strings.ToLower(got), "dm") {
		t.Fatalf("summary:\n%s", got)
	}
	for _, l := range []i18n.Lang{"zh-Hans", "ja"} {
		label, ok := inboxview.WatchMentionDirectMessagesLabel(l, "dm")
		if s := ExternalWatchApprovalSummary(l, false, "Lark", spec); !ok || label == "" || !strings.Contains(s, label) || strings.Contains(strings.ToLower(s), "dm") {
			t.Errorf("%s summary does not name direct messages as %q:\n%s", l, label, s)
		}
	}
}
