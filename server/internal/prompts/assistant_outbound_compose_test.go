package prompts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"
)

func TestOutboundComposePromptGoldens(t *testing.T) {
	systemCases := []struct {
		name string
		data OutboundComposeSystem
	}{
		{name: "outbound_compose.engineer", data: OutboundComposeSystem{Executive: false}},
		{name: "outbound_compose.executive", data: OutboundComposeSystem{Executive: true}},
		{name: "outbound_compose.engineer_group_review", data: OutboundComposeSystem{Executive: false, GroupReviewRequired: true, GroupReviewPurpose: "review"}},
		{name: "outbound_compose.executive_group_signoff", data: OutboundComposeSystem{Executive: true, GroupReviewRequired: true, GroupReviewPurpose: "signoff"}},
	}
	for _, tc := range systemCases {
		t.Run(tc.name, func(t *testing.T) {
			got := RenderOutboundComposeSystem(tc.data)
			checkOutboundComposeGolden(t, tc.name+".golden", got)
			for _, r := range got {
				if unicode.Is(unicode.Han, r) {
					t.Fatalf("%s contains CJK rune %q", tc.name, r)
				}
			}
			low := strings.ToLower(got)
			if strings.Contains(low, "be concise") {
				t.Fatalf("%s must never instruct 'be concise'", tc.name)
			}
			if strings.Contains(low, "voicelint") {
				t.Fatalf("%s must never reference voicelint", tc.name)
			}
			if !strings.Contains(got, "⟦r1⟧") || !strings.Contains(got, "⟦r2⟧") {
				t.Fatalf("%s missing placeholder preservation rule", tc.name)
			}
		})
	}

	inputCases := []struct {
		name string
		data OutboundComposeInput
	}{
		{
			name: "outbound_compose_input.full",
			data: OutboundComposeInput{
				AudienceRegister: "engineer",
				ColdStart:        true,
				IsGroup:          true,
				RecipientCount:   4,
				Ask:              "Please confirm whether to merge today",
				Slots: []OutboundComposeSlot{
					{Placeholder: "⟦r1⟧", Kind: "mention", Label: "Alex"},
					{Placeholder: "⟦r2⟧", Kind: "link", Label: "docs.example.org/spec"},
				},
				Snippets: []OutboundComposeSnippet{
					{Source: "todo_notes", Text: "SyncWorker clamps negative quotas to zero and exits early"},
				},
				Shorthands: []OutboundComposeShorthand{
					{Term: "zero-clamp", Snippet: "SyncWorker clamps negative quotas to zero and exits early"},
				},
				Draft: "⟦r1⟧ SyncWorker hit zero-clamp at retry_limit=0; see ⟦r2⟧.",
			},
		},
		{
			name: "outbound_compose_input.minimal",
			data: OutboundComposeInput{
				AudienceRegister: "executive",
				ColdStart:        false,
				IsGroup:          false,
				Draft:            "Quota validation is fixed and no longer blocks the main flow.",
			},
		},
		{
			name: "outbound_compose_input.group_unknown_count",
			data: OutboundComposeInput{
				AudienceRegister: "engineer",
				ColdStart:        false,
				IsGroup:          true,
				RecipientCount:   0,
				Draft:            "SyncWorker finished the backfill.",
			},
		},
		{
			name: "outbound_compose_input.group_review",
			data: OutboundComposeInput{
				AudienceRegister:    "engineer",
				ColdStart:           false,
				IsGroup:             true,
				RecipientCount:      8,
				GroupReviewRequired: true,
				GroupReviewPurpose:  "review",
				GroupReviewMembers:  8,
				Ask:                 "Please confirm chunk window (24h) and retry cap (3) before staging rollout.",
				Slots: []OutboundComposeSlot{
					{Placeholder: "⟦r1⟧", Kind: "entity_ref", Label: "Backfill Plan Proposal"},
				},
				Draft: "Please review ⟦r1⟧ before next week.",
			},
		},
	}
	for _, tc := range inputCases {
		t.Run(tc.name, func(t *testing.T) {
			got := RenderOutboundComposeInput(tc.data)
			checkOutboundComposeGolden(t, tc.name+".golden", got)
			if strings.Contains(strings.ToLower(got), "voicelint") {
				t.Fatalf("%s must never reference voicelint", tc.name)
			}
		})
	}
}

func checkOutboundComposeGolden(t *testing.T, filename, got string) {
	t.Helper()
	path := filepath.Join("testdata", filename)
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("differs from %s:\n--- got ---\n%s\n--- want ---\n%s", path, got, string(want))
	}
}

func TestOutboundComposeInputPreservesRawCharactersWithoutHTMLEscaping(t *testing.T) {
	got := RenderOutboundComposeInput(OutboundComposeInput{
		AudienceRegister: "engineer",
		ColdStart:        false,
		IsGroup:          false,
		Ask:              `Confirm "Option<u64>" when a && b`,
		Slots: []OutboundComposeSlot{
			{Placeholder: "⟦r1⟧", Kind: "mention", Label: `Alice <eng> & "ops"`},
		},
		Snippets: []OutboundComposeSnippet{
			{Source: "thread_history", Text: `Check Option<u64> && <at> & "quoted"`},
		},
		Shorthands: []OutboundComposeShorthand{
			{Term: "a && b", Snippet: `Option<u64> returns "ok" when a && b`},
		},
		Draft: `⟦r1⟧ Option<u64> failed when a && b < 0; avoid raw <at> & "quotes".`,
	})
	for _, want := range []string{`<`, `>`, `&`, `"`, `Option<u64>`, `a && b`, `<at>`, `⟦r1⟧`} {
		if !strings.Contains(got, want) {
			t.Errorf("rendered input missing verbatim token %q:\n%s", want, got)
		}
	}
	for _, escaped := range []string{`&lt;`, `&gt;`, `&amp;`, `&quot;`, `&#34;`} {
		if strings.Contains(got, escaped) {
			t.Errorf("rendered input unexpectedly HTML-escaped content (%q):\n%s", escaped, got)
		}
	}
}
