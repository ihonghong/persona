// Package actionbatch binds inspectable external actions to their exact HTTP requests.
//
//persona:layer library
package actionbatch

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	Tool        = "propose_external_actions"
	MaxItems    = 8
	Lifetime    = 10 * time.Minute
	MaxLifetime = 15 * time.Minute
	Lark        = "lark"
)

// Adapter accepts only requests it can display in full. The result identifies
// the recipient, optional reply target and exact outgoing text.
type Adapter interface {
	Inspect(proto.ExternalAction) (recipient, reply, text string, ok bool)
}

type larkMessages struct{}

func For(connector string) (Adapter, bool) {
	if connector == Lark {
		return larkMessages{}, true
	}
	return nil, false
}

var (
	segment = lazyre.New(`^[a-zA-Z0-9_-]{1,128}$`)
	account = lazyre.New(`^[1-9][0-9]{0,8}$`)
)

// Only the Agent API's account selector is understood. Unknown query
// parameters might change the recipient, message type or delivery mode.
func normalize(a proto.ExternalAction) (proto.ExternalAction, bool) {
	q, err := url.ParseQuery(a.Query)
	if err != nil || len(q) > 1 || a.Query != "" && (len(q["ol_account"]) != 1 || q.Get("ol_account") != a.Account || strings.Contains(a.Query, "&")) {
		return a, false
	}
	a.Query = q.Encode()
	return a, true
}

func (larkMessages) Inspect(a proto.ExternalAction) (recipient, reply, text string, ok bool) {
	if a.Connector != Lark || a.Method != "POST" || !segment.MatchString(a.Command) || a.Command == "lark-cli" || !account.MatchString(a.Account) {
		return
	}
	if _, valid := normalize(a); !valid {
		return
	}
	p := strings.Split(a.Path, "/")
	switch {
	case len(p) == 4 && p[1] == "conversations" && p[3] == "messages":
		recipient = p[2]
	case len(p) == 6 && p[1] == "conversations" && p[3] == "messages" && p[5] == "replies":
		recipient, reply = p[2], p[4]
	case len(p) == 4 && p[1] == "messages" && p[3] == "replies":
		reply = p[2]
	default:
		return
	}
	if p[0] != "" || p[1] == "conversations" && !segment.MatchString(recipient) || (len(p) == 6 || p[1] == "messages") && !segment.MatchString(reply) {
		return
	}
	v, valid := DecodeJSON([]byte(a.Body))
	fields, _ := v.(map[string]any)
	text, _ = fields["text"].(string)
	ok = valid && len(fields) == 1 && strings.TrimSpace(text) != "" && utf8.RuneCountInString(text) <= 4000 && strings.IndexFunc(text, unsafeRune) < 0
	return
}

func unsafeRune(r rune) bool {
	return unicode.IsControl(r) && r != '\n' && r != '\t' || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029'
}

// Fingerprint has no unbound state. An absent body hashes differently from
// JSON null, an empty object, or a string containing a shell variable.
func Fingerprint(a proto.ExternalAction) ([32]byte, bool) {
	a, ok := normalize(a)
	if !ok {
		return [32]byte{}, false
	}
	if a.Body != "" {
		v, valid := DecodeJSON([]byte(a.Body))
		if !valid {
			return [32]byte{}, false
		}
		canonical, err := json.Marshal(v)
		if err != nil {
			return [32]byte{}, false
		}
		a.Body = string(canonical)
	}
	raw, err := json.Marshal(a)
	return sha256.Sum256(raw), err == nil
}

// Parse accepts only the model-facing schema. In particular no session,
// deadline, approval identifier or user-supplied preview can be passed in.
func Parse(raw []byte) ([]proto.ExternalAction, error) {
	invalid := errors.New("expected 1-8 distinct, fully inspectable Lark HTTP messages with exact account, path and text")
	if len(raw) > 64<<10 {
		return nil, invalid
	}
	v, valid := DecodeJSON(raw)
	obj, _ := v.(map[string]any)
	items, _ := obj["items"].([]any)
	if !valid || len(obj) != 1 || len(items) < 1 || len(items) > MaxItems {
		return nil, invalid
	}
	seen := make(map[[32]byte]bool)
	var actions []proto.ExternalAction
	for _, item := range items {
		m, _ := item.(map[string]any)
		for k, v := range m {
			if _, ok := v.(string); !ok {
				return nil, invalid
			}
			switch k {
			case "connector", "command", "account", "path", "query", "text":
			default:
				return nil, invalid
			}
		}
		field := func(k string) string { s, _ := m[k].(string); return s }
		body, _ := json.Marshal(map[string]string{"text": field("text")})
		a, ok := normalize(proto.ExternalAction{Connector: field("connector"), Command: field("command"), Account: field("account"), Method: "POST", Path: field("path"), Query: field("query"), Body: string(body)})
		adapter, known := For(a.Connector)
		if !known || !ok {
			return nil, invalid
		}
		_, _, _, valid := adapter.Inspect(a)
		key, bound := Fingerprint(a)
		if !valid || !bound || seen[key] {
			return nil, invalid
		}
		seen[key] = true
		actions = append(actions, a)
	}
	return actions, nil
}
