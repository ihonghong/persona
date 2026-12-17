package prompts

import (
	"strings"
	"testing"
	"unicode"
)

func TestOutboundDocBriefPromptGoldens(t *testing.T) {
	systemCases := []struct {
		name string
		data OutboundDocBriefSystem
	}{
		{name: "outbound_doc_brief.executive", data: OutboundDocBriefSystem{Executive: true, HasPrecheckConstraints: false}},
		{name: "outbound_doc_brief.with_constraints", data: OutboundDocBriefSystem{Executive: true, HasPrecheckConstraints: true}},
		{name: "outbound_doc_brief.engineer", data: OutboundDocBriefSystem{Executive: false, HasPrecheckConstraints: true}},
	}
	for _, tc := range systemCases {
		t.Run(tc.name, func(t *testing.T) {
			got := RenderOutboundDocBriefSystem(tc.data)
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
			for _, req := range []string{"### Problem", "### Status & Done", "### Pending Decisions", "### Sections you can skip", "Cost of Wrong Choice"} {
				if !strings.Contains(got, req) {
					t.Fatalf("%s missing required section guidance %q", tc.name, req)
				}
			}
		})
	}

	inputCases := []struct {
		name string
		data OutboundDocBriefInput
	}{
		{
			name: "outbound_doc_brief_input.full",
			data: OutboundDocBriefInput{
				AudienceRegister:    "executive",
				DocTitle:            "Settlement Window Migration Proposal",
				Ask:                 "Approve rollout window and fallback policy before Friday",
				Truncated:           true,
				FlaggedBareIDs:      []string{"73829104"},
				UndefinedCodenames:  []string{"Chain 1"},
				HasMissingRationale: true,
				StaleAgentDoc:       true,
				Snippets: []OutboundComposeSnippet{
					{Source: "project_summary", Text: "Chain 1 is the legacy daily billing reconciliation pipeline."},
				},
				DocExcerpt: "# Settlement Window Migration Proposal\n\n## Background\nResolve reconciliation mismatch on 73829104.",
			},
		},
		{
			name: "outbound_doc_brief_input.minimal",
			data: OutboundDocBriefInput{
				AudienceRegister: "executive",
				Truncated:        false,
				DocExcerpt:       "# Quota Cap Proposal\n\n## Background\nPrevent runaway partner retries.",
			},
		},
	}
	for _, tc := range inputCases {
		t.Run(tc.name, func(t *testing.T) {
			got := RenderOutboundDocBriefInput(tc.data)
			checkOutboundComposeGolden(t, tc.name+".golden", got)
			if strings.Contains(strings.ToLower(got), "voicelint") {
				t.Fatalf("%s must never reference voicelint", tc.name)
			}
		})
	}
}

func TestOutboundDocBriefInputPreservesRawCharactersWithoutHTMLEscaping(t *testing.T) {
	got := RenderOutboundDocBriefInput(OutboundDocBriefInput{
		AudienceRegister:   "executive",
		DocTitle:           `Review "Option<u64>" & a && b`,
		Ask:                `Confirm Option<u64> when a && b without <at>`,
		Truncated:          false,
		UndefinedCodenames: []string{`Option<u64>`, `a && b`},
		Snippets: []OutboundComposeSnippet{
			{Source: "thread_history", Text: `Check Option<u64> && <at> & "quoted"`},
		},
		DocExcerpt: `Option<u64> failed when a && b < 0; never emit raw <at> or "escaped" tags.`,
	})
	for _, want := range []string{`<`, `>`, `&`, `"`, `Option<u64>`, `a && b`, `<at>`, `"quoted"`} {
		if !strings.Contains(got, want) {
			t.Errorf("rendered doc brief input missing verbatim token %q:\n%s", want, got)
		}
	}
	for _, escaped := range []string{`&lt;`, `&gt;`, `&amp;`, `&quot;`, `&#34;`} {
		if strings.Contains(got, escaped) {
			t.Errorf("rendered doc brief input unexpectedly HTML-escaped content (%q):\n%s", escaped, got)
		}
	}
}
