// Package decisionformat builds the message the hub relays to a task's agent when
// the owner answers a decision / acceptance card.
//
// The bare "user picked the recommended option: X - go on with it" wording used
// to reach agents without the card's question or the option's consequence, so a
// compacted agent could mistake an acceptance answer for a new write
// authorization. The builders render the existing assistant-reports *_to_agent
// templates with the card question, the chosen label, its leads_to and an
// explicit authorization boundary. Keeping the message as one catalog template
// also lets the owner-words source classifier recognize it as hub-relayed text
// rather than the owner's own typing. It holds no state and runs nothing.
//
//persona:layer library
package decisionformat

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// WhyAcceptance is the task_review why_owner value for acceptance / closeout
// cards (mirrors the root package constant; this package must not import root).
const WhyAcceptance = "acceptance"

// QuestionMaxRunes bounds the card question quoted in a relay message.
const QuestionMaxRunes = 2000

const (
	kindRecommended = iota
	kindChosen
	kindDefault
	kindFreeText
)

// RelayRecommended renders the recommendation-answer relay (the plain OK path),
// or the deadline default when byDefault.
func RelayRecommended(l i18n.Lang, question, choice, whyOwner string, options []assistantwire.TodoDecisionOption, full []string, byDefault bool) string {
	kind := kindRecommended
	if byDefault {
		kind = kindDefault
	}
	return relay(l, kind, question, choice, options, full, whyOwner)
}

// RelayChosen renders an explicit non-recommended option answer.
func RelayChosen(l i18n.Lang, question, choice, whyOwner string, options []assistantwire.TodoDecisionOption, full []string) string {
	return relay(l, kindChosen, question, choice, options, full, whyOwner)
}

// RelayFreeText renders the owner's own words.
func RelayFreeText(l i18n.Lang, question, choice string) string {
	return relay(l, kindFreeText, question, choice, nil, nil, "")
}

func relay(l i18n.Lang, kind int, question, choice string, options []assistantwire.TodoDecisionOption, full []string, whyOwner string) string {
	q := textfmt.Clip(textfmt.OneLine(strings.TrimSpace(question)), QuestionMaxRunes)
	if q == "" {
		q = i18n.T(l, "assistant-reports.verdict_decide")
	}
	c := strings.TrimSpace(choice)
	if c == "" {
		c = i18n.T(l, "assistant-reports.decision_relay_unknown_choice")
	}
	leads, grants := resolveChoice(options, full, c)
	block := c
	if leads = strings.TrimSpace(leads); leads != "" {
		block += "\n" + i18n.T(l, "assistant-reports.decision_relay_leads_line", i18n.Args{"leads_to": leads})
	}
	boundary := Boundary(l, whyOwner, grants)
	switch kind {
	case kindDefault:
		block += "\n" + i18n.T(l, "assistant-reports.decision_relay_default_line")
		return i18n.T(l, "assistant-reports.verdict_default_to_agent", i18n.Args{"question": q, "option": block, "boundary": boundary})
	case kindChosen:
		return i18n.T(l, "assistant-reports.decision_card_chosen_to_agent", i18n.Args{"question": q, "option": block, "boundary": boundary})
	case kindFreeText:
		// The free-text template carries the fixed non-grant boundary itself.
		return i18n.T(l, "assistant-reports.verdict_decided_to_agent", i18n.Args{"question": q, "decision": block})
	default:
		return i18n.T(l, "assistant-reports.verdict_take_to_agent", i18n.Args{"question": q, "option": block, "boundary": boundary})
	}
}

// resolveChoice finds the selected option's full leads_to (the separately stored
// overflow wording wins, as in FullOptionLeadsToSlice) and grant flag.
func resolveChoice(options []assistantwire.TodoDecisionOption, full []string, choice string) (string, bool) {
	for i, o := range options {
		if strings.TrimSpace(o.Label) != choice {
			continue
		}
		leads := strings.TrimSpace(o.LeadsTo)
		if i < len(full) && strings.TrimSpace(full[i]) != "" {
			leads = strings.TrimSpace(full[i])
		}
		return leads, o.GrantsExecute
	}
	return "", false
}

// Boundary renders the authorization-boundary statement for one answer. A
// grants_execute option carries execution authorization; every other answer,
// and acceptance/closeout answers in particular, is only a confirmation and
// must not be read as authorization for new external writes.
func Boundary(l i18n.Lang, whyOwner string, grantsExecute bool) string {
	switch {
	case grantsExecute:
		return i18n.T(l, "assistant-reports.decision_relay_boundary_grant")
	case strings.TrimSpace(whyOwner) == WhyAcceptance:
		return i18n.T(l, "assistant-reports.decision_relay_boundary_acceptance")
	default:
		return i18n.T(l, "assistant-reports.decision_relay_boundary_answer")
	}
}
