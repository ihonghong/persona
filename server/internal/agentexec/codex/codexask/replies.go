package codexask

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// PermissionsDecision builds the item/permissions reply. A cancel or missing
// allow decision means no reply (ok=false); a denial keeps scope "turn" with an
// empty permission set.
func PermissionsDecision(raw json.RawMessage, res proto.Resolution) (PermissionsReply, bool) {
	if res.Cancel || res.Allow == nil {
		return PermissionsReply{}, false
	}
	scope := "turn"
	p := map[string]json.RawMessage{}
	if *res.Allow {
		_ = json.Unmarshal(raw, &p)
		for key, value := range p {
			if string(value) == "null" {
				delete(p, key)
			}
		}
		if res.Always {
			scope = "session"
		}
	}
	if p == nil {
		p = map[string]json.RawMessage{}
	}
	return PermissionsReply{Permissions: p, Scope: scope}, true
}

// UserInputDecision builds the item/tool/requestUserInput answers reply and
// reports whether the answer is valid enough to send.
func UserInputDecision(r *RemoteRequest, kind string, res proto.Resolution) (UserInputAnswers, bool) {
	answers := map[string]AnswerValues{}
	if res.Cancel || res.Action == "cancel" || res.Action == "decline" ||
		(kind == proto.IxPermission && res.Allow != nil && !*res.Allow) {
		return UserInputAnswers{Answers: answers}, true
	}
	if kind == proto.IxElicitation && res.Action != "accept" {
		return UserInputAnswers{}, false
	}
	for _, q := range r.Questions {
		a := res.Values[q.ID]
		if !q.IsSecret {
			if kind == proto.IxElicitation {
				a, _ = res.Content[q.ID].(string)
			} else if kind == proto.IxQuestion {
				a = firstNonEmpty(a, res.Answers[q.ID], res.Answers[q.Question.Question])
			}
		}
		values := []string{a}
		switch {
		case len(r.Questions) == 1 && len(q.Options) > 0 && !q.IsSecret && len(res.Options) > 0:
			values = res.Options
		case a == "":
			if q.IsOther && (q.IsSecret || len(q.Options) == 0) {
				continue
			}
			return UserInputAnswers{}, false
		case !q.IsSecret && (q.MultiSelect || q.Question.MultiSelect) &&
			!slices.ContainsFunc(q.Options, func(o proto.QuestionOption) bool { return o.Label == a }):
			values = strings.FieldsFunc(a, func(ch rune) bool { return ch == ',' || ch == '\n' })
			for i := range values {
				values[i] = strings.TrimSpace(values[i])
			}
		}
		answers[q.ID] = AnswerValues{Answers: values}
	}
	return UserInputAnswers{Answers: answers},
		len(answers) > 0 || res.Action == "accept" || (res.Allow != nil && *res.Allow)
}

// ElicitationDecision builds the mcpServer/elicitation reply. An action other
// than accept/decline/cancel is invalid (ok=false).
func ElicitationDecision(res proto.Resolution) (ElicitationReply, bool) {
	action := res.Action
	switch {
	case res.Cancel:
		action = "cancel"
	case action == "" && res.Allow != nil && *res.Allow:
		action = "accept"
	case action == "" && res.Allow != nil:
		action = "decline"
	}
	var content json.RawMessage
	if action == "accept" {
		if res.Content == nil {
			content = json.RawMessage(`{}`)
		} else {
			content, _ = json.Marshal(res.Content)
		}
	} else if action != "decline" && action != "cancel" {
		return ElicitationReply{}, false
	}
	return ElicitationReply{Meta: nil, Action: action, Content: content}, true
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
