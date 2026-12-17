package externalbindingadapt_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/externalbinding/externalbindingadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestWatchInputValidationAndNormalization(t *testing.T) {
	got, err := externalbindingadapt.WatchInput(assistantwire.ExternalWatchInput{
		Title:       "  Alice billing  ",
		ExternalRef: assistantwire.ExternalRef{Provider: "Feishu", Container: assistantwire.ExternalRefNode{Kind: "CHAT", ID: "oc_group"}},
		PreFilter:   assistantwire.ExternalPreFilter{Kinds: []string{"Review_Requested", "comment"}, Keywords: []string{"Billing", "billing"}, Senders: []string{"Alice"}, Mentions: []string{"me"}},
		OnMatch:     "NOTIFY",
		Instruction: "  Check due date\nNotify if urgent  ",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.ExternalRef.Provider != "lark" || got.ExternalRef.Container.Kind != "chat" || got.OnMatch != assistantwire.ExternalWatchActionNotify {
		t.Fatalf("normalized watch: %+v", got)
	}
	if !slices.Equal(got.PreFilter.Keywords, []string{"billing"}) || got.Title != "Alice billing" {
		t.Fatalf("normalized filter/title: %+v", got)
	}
	if !slices.Equal(got.PreFilter.Kinds, []string{"Review_Requested", "comment"}) {
		t.Fatalf("normalized kinds: %+v", got.PreFilter.Kinds)
	}
	if kind, err := externalbindingadapt.TargetKind("WATCH"); err != nil || kind != assistantwire.ExternalTargetWatch {
		t.Fatalf("watch target kind: %q, %v", kind, err)
	}

	// Missing or invalid on_match must fail (no implicit default).
	for _, action := range []assistantwire.ExternalWatchAction{"", "push", "ignore"} {
		if _, err := externalbindingadapt.WatchInput(assistantwire.ExternalWatchInput{
			ExternalRef: assistantwire.ExternalRef{Provider: "lark"},
			OnMatch:     action,
		}); err == nil {
			t.Fatalf("accepted invalid on_match %q", action)
		}
	}
}
