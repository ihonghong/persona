package decisionformat

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

var acceptanceOptions = []assistantwire.TodoDecisionOption{{
	Label:   "Approve and close",
	LeadsTo: "Close the task",
}}

func TestRelayRecommendedCarriesCardContextAndAcceptanceBoundary(t *testing.T) {
	for _, l := range i18n.Langs {
		text := RelayRecommended(l, "Can we close this out?", "Approve and close", WhyAcceptance, acceptanceOptions, nil, false)
		for _, want := range []string{"Can we close this out?", "Approve and close", "Close the task"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s relay missing %q:\n%s", l, want, text)
			}
		}
		if !strings.Contains(text, Boundary(l, WhyAcceptance, false)) {
			t.Errorf("%s relay missing acceptance boundary:\n%s", l, text)
		}
	}
}

func TestRelayChosenNonGrantingStatesNoExternalWrite(t *testing.T) {
	l := i18n.En
	text := RelayChosen(l, "Roll out now or later?", "Later", "priority",
		[]assistantwire.TodoDecisionOption{{Label: "Later", LeadsTo: "Wait a day"}}, nil)
	if strings.Contains(text, "Go on with it.") {
		t.Fatalf("bare misleading sentence returned: %q", text)
	}
	if !strings.Contains(text, Boundary(l, "priority", false)) {
		t.Fatalf("generic answer boundary missing:\n%s", text)
	}
}

func TestRelayGrantOptionStatesGrant(t *testing.T) {
	l := i18n.En
	text := RelayRecommended(l, "Continue writable rollout?", "Continue", "priority",
		[]assistantwire.TodoDecisionOption{{Label: "Continue", GrantsExecute: true}}, nil, false)
	if !strings.Contains(text, Boundary(l, "priority", true)) {
		t.Fatalf("grant boundary missing:\n%s", text)
	}
	if strings.Contains(text, Boundary(l, WhyAcceptance, false)) {
		t.Fatalf("grant answer must not carry acceptance-only boundary:\n%s", text)
	}
}

func TestRelayFreeTextAndDefault(t *testing.T) {
	l := i18n.ZhHans
	free := RelayFreeText(l, "What should we do?", "先观察一天")
	if !strings.Contains(free, "先观察一天") || !strings.Contains(free, "不是新的外部写操作授权") {
		t.Fatalf("free-text relay incomplete:\n%s", free)
	}
	def := RelayRecommended(l, "Q?", "推荐项", "", []assistantwire.TodoDecisionOption{{Label: "推荐项"}}, nil, true)
	if !strings.Contains(def, i18n.T(l, "assistant-reports.decision_relay_default_line")) {
		t.Fatalf("default note missing:\n%s", def)
	}
}

func TestRelayIsReverseMatchableAsRelay(t *testing.T) {
	m := i18n.NewCatalogMatcher(func(key string) bool {
		return strings.HasPrefix(key, "assistant-reports.") && strings.HasSuffix(key, "_to_agent")
	})
	cases := []struct {
		name string
		text func(i18n.Lang) string
		want string
	}{
		{"recommended", func(l i18n.Lang) string {
			return RelayRecommended(l, "Q {x}", "Approve and close", WhyAcceptance, acceptanceOptions, nil, false)
		}, "assistant-reports.verdict_take_to_agent"},
		{"chosen", func(l i18n.Lang) string {
			return RelayChosen(l, "Q", "Approve and close", WhyAcceptance, acceptanceOptions, nil)
		}, "assistant-reports.decision_card_chosen_to_agent"},
		{"default", func(l i18n.Lang) string {
			return RelayRecommended(l, "Q", "Approve and close", "", acceptanceOptions, nil, true)
		}, "assistant-reports.verdict_default_to_agent"},
		{"freetext", func(l i18n.Lang) string {
			return RelayFreeText(l, "Q", "whatever")
		}, "assistant-reports.verdict_decided_to_agent"},
	}
	for _, tc := range cases {
		for _, l := range i18n.Langs {
			if got := m.Key(tc.text(l)); got != tc.want {
				t.Errorf("%s/%s reverse match = %q, want %q\n%s", tc.name, l, got, tc.want, tc.text(l))
			}
		}
	}
}
