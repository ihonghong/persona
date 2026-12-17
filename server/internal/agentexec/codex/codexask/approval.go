package codexask

import (
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

// PolicyHost reports whether host is a valid IP literal or a dotted DNS name
// (every label 1..63 chars, alphanumeric/hyphen, no leading/trailing hyphen),
// at most 254 chars total.
func PolicyHost(host string) bool {
	if net.ParseIP(host) != nil {
		return true
	}
	for label := range strings.SplitSeq(strings.TrimSuffix(host, "."), ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") ||
			strings.ContainsFunc(label, func(r rune) bool {
				return r != '-' && !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9')
			}) {
			return false
		}
	}
	return len(host) <= 254
}

// OffersDecision reports whether decision is one of the request's advertised
// available decisions; a request without the list offers every decision.
func (r remoteRequest) OffersDecision(decision any) bool {
	want := string(marshalJSON(decision))
	return len(r.AvailableDecisions) == 0 || slices.ContainsFunc(r.AvailableDecisions, func(option json.RawMessage) bool {
		return CompactJSON(option) == want
	})
}

// OffersAlways reports whether the amendments' "always" decision is offered.
func (r remoteRequest) OffersAlways(a ApprovalAmendments, allow bool) bool {
	return r.OffersDecision(a.Approval(proto.Resolution{Allow: &allow, Always: true}, false))
}

// ApprovalAmendments validates the request's network/exec amendments against
// the advertised decisions and annotates ix with the persistent "always"
// labels and scope reason.
func (r remoteRequest) ApprovalAmendments(ix *proto.Interaction, home string, lang i18n.Lang) ApprovalAmendments {
	var a ApprovalAmendments
	var network []json.RawMessage
	if json.Unmarshal(r.NetworkAmendments, &network) == nil {
		for _, raw := range network {
			var rule NetworkAmendment
			if json.Unmarshal(raw, &rule) != nil || !PolicyHost(rule.Host) {
				continue
			}
			switch {
			case rule.Action == "allow" && a.allow.Host == "" && r.OffersAlways(ApprovalAmendments{allow: rule}, true):
				a.allow = rule
			case rule.Action == "deny" && a.deny.Host == "" && r.OffersAlways(ApprovalAmendments{deny: rule}, false):
				a.deny = rule
			}
		}
	}
	var details []string
	if a.allow.Host != "" {
		ix.AlwaysLabel = i18n.T(lang, "node-codex-approval.network_allow", i18n.Args{"host": a.allow.Host})
		details = append(details, ix.AlwaysLabel)
	} else {
		var prefix []string
		if json.Unmarshal(r.ExecAmendment, &prefix) == nil && len(prefix) != 0 &&
			!slices.ContainsFunc(prefix, func(arg string) bool {
				return strings.TrimSpace(arg) == "" || strings.ContainsFunc(arg, unicode.IsControl)
			}) && r.OffersAlways(ApprovalAmendments{exec: prefix}, true) {
			a.exec = prefix
			quoted := make([]string, len(prefix))
			for i, arg := range prefix {
				quoted[i] = osproc.ShellQuote(arg)
			}
			ix.AlwaysLabel = i18n.T(lang, "node-codex-approval.exec_allow", i18n.Args{"prefix": strings.Join(quoted, " ")})
			details = append(details, ix.AlwaysLabel)
		}
	}
	if a.deny.Host != "" {
		details = append(details, i18n.T(lang, "node-codex-approval.network_deny", i18n.Args{"host": a.deny.Host}))
	}
	if len(details) > 0 {
		details = append(details, i18n.T(lang, "node-codex-approval.rule_scope", i18n.Args{"home": fmt.Sprintf("%q", home)}))
		ix.Reason = strings.TrimSpace(ix.Reason + "\n" + strings.Join(details, "\n"))
	}
	return a
}

// Approval builds the wire decision for a resolution: a bare decision name or
// the typed amendment/deny object. Legacy uses the old Codex decision names
// and snake_case amendment keys.
func (a ApprovalAmendments) Approval(res proto.Resolution, legacy bool) any {
	accept, always, cancel := "accept", "acceptForSession", "cancel"
	var decline any = "decline"
	if legacy {
		accept, always, cancel = "approved", "approved_for_session", "abort"
		decline = LegacyDenyDecision{Denied: LegacyDenyBody{Rejection: res.Message}}
	}
	switch {
	case res.Cancel || (res.Action == "cancel" && res.Allow != nil && !*res.Allow):
		return cancel
	case res.Allow == nil:
		return nil
	}
	if res.Always {
		network := a.deny
		if *res.Allow {
			network = a.allow
		}
		if network.Host != "" {
			if legacy {
				return LegacyNetworkPolicyDecision{NetworkPolicyAmendment: LegacyNetworkPolicyAmendment{NetworkPolicyAmendment: network}}
			}
			return NetworkPolicyDecision{ApplyNetworkPolicyAmendment: NetworkPolicyAmendment{NetworkPolicyAmendment: network}}
		}
		if *res.Allow && len(a.exec) > 0 {
			if legacy {
				return LegacyExecPolicyDecision{ApprovedExecpolicyAmendment: LegacyExecPolicyAmendment{ProposedExecpolicyAmendment: a.exec}}
			}
			return ExecPolicyDecision{AcceptWithExecpolicyAmendment: ExecPolicyAmendment{ExecpolicyAmendment: a.exec}}
		}
		accept = always
	}
	if *res.Allow {
		return accept
	}
	return decline
}

// UserInputCard projects an item/tool/requestUserInput request onto the
// interaction card: a secret field card, a text form schema or native
// questions. It reports false when the request cannot be represented.
func (r remoteRequest) UserInputCard(ix *proto.Interaction) bool {
	ix.ToolName, ix.CanCancel = "request_user_input", true
	hasSecret, hasChoices, hasOptionalText := false, false, false
	ids := make(map[string]bool, len(r.Questions))
	for _, q := range r.Questions {
		if strings.TrimSpace(q.ID) == "" || ids[q.ID] || strings.TrimSpace(q.Question.Question) == "" {
			return false
		}
		ids[q.ID] = true
		hasSecret = hasSecret || q.IsSecret
		hasChoices = hasChoices || len(q.Options) > 0
		hasOptionalText = hasOptionalText || (len(q.Options) == 0 && q.IsOther)
	}
	switch {
	case len(ids) == 0 || hasChoices && (hasSecret || hasOptionalText):
		// No card combines secure fields or skippable text with native question choices.
		return false
	case hasSecret:
		ix.Kind, ix.CanCancel = proto.IxPermission, false
		for _, q := range r.Questions {
			ix.Fields = append(ix.Fields, proto.Field{Key: q.ID, Label: q.Question.Question, Secret: q.IsSecret, Optional: q.IsOther})
		}
	case !hasChoices:
		properties := make(map[string]FormFieldSchema, len(r.Questions))
		var required []string
		for _, q := range r.Questions {
			field := FormFieldSchema{Type: "string", Title: q.Question.Question}
			if !q.IsOther {
				field.MinLength = 1
				required = append(required, q.ID)
			}
			properties[q.ID] = field
		}
		schema := FormSchema{Type: "object", Properties: properties, Required: required}
		raw, _ := json.Marshal(schema)
		ix.Kind, ix.Elicitation = proto.IxElicitation, &proto.Elicitation{Mode: "form", RequestedSchema: raw}
	default:
		ix.Kind = proto.IxQuestion
		for _, q := range r.Questions {
			q.Question.MultiSelect = q.MultiSelect || q.Question.MultiSelect
			ix.Questions = append(ix.Questions, q.Question)
		}
		return !proto.HasDuplicateQuestionText(ix.Questions)
	}
	return true
}

// ElicitationObject reports whether raw is an object schema with at least one
// object-valued property and no required key missing from the properties.
func ElicitationObject(raw json.RawMessage) bool {
	var schema struct {
		Type       string                     `json:"type"`
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	if json.Unmarshal(raw, &schema) != nil || schema.Type != "object" || len(schema.Properties) == 0 {
		return false
	}
	for _, property := range schema.Properties {
		var object map[string]json.RawMessage
		if json.Unmarshal(property, &object) != nil || object == nil {
			return false
		}
	}
	return !slices.ContainsFunc(schema.Required, func(key string) bool { return schema.Properties[key] == nil })
}

// CompactJSON is a raw JSON value on one line ("" for none or invalid JSON).
func CompactJSON(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func marshalJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}
