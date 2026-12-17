package actionbatch

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestExactBody(t *testing.T) {
	a := proto.ExternalAction{Body: `{"n":9007199254740993,"text":"$5"}`}
	key, ok := Fingerprint(a)
	if !ok {
		t.Fatal("valid JSON refused")
	}
	a.Body = `{ "text" : "\u00245", "n":9007199254740993 }`
	if other, ok := Fingerprint(a); !ok || other != key {
		t.Fatal("canonical equivalent failed")
	}
	for _, body := range []string{`{"n":9007199254740992,"text":"$5"}`, `{"text":"x","Text":"y"}`, `{"text":"\ud800"}`, "$5", `{}{}`, string([]byte{255})} {
		a.Body = body
		if other, ok := Fingerprint(a); ok && other == key {
			t.Fatalf("matched %q", body)
		}
	}
	empty, ok := Fingerprint(proto.ExternalAction{})
	if !ok {
		t.Fatal("missing explicit empty binding")
	}
	for _, body := range []string{" ", "null", "{}", `""`, `{"text":"$value"}`} {
		if k, ok := Fingerprint(proto.ExternalAction{Body: body}); ok && k == empty {
			t.Fatal(body)
		}
	}
}

func TestProposalSchema(t *testing.T) {
	const item = `{"connector":"lark","command":"ex","account":"2","path":"/conversations/abc/messages","query":"ol_account=2","text":"review this"}`
	parse := func(items string) bool { _, err := Parse([]byte(`{"items":[` + items + `]}`)); return err == nil }
	var items []string
	for i := range 9 {
		items = append(items, strings.Replace(item, "abc", fmt.Sprint(i), 1))
	}
	if !parse(strings.Join(items[:8], ",")) || parse(strings.Join(items, ",")) || parse("") || parse(item+","+item) {
		t.Fatal("count or uniqueness")
	}
	for _, v := range []string{"lark-cli", "ex --as bot", "$dynamic"} {
		if parse(strings.Replace(item, `"ex"`, `"`+v+`"`, 1)) {
			t.Fatal(v)
		}
	}
	for _, v := range []string{"/agent/v1/conversations/abc/messages", "/conversations//messages", "/conversations/../messages", "/conversations/ab%63/messages", "/conversations/abc/messages/", "/conversations/abc/files", "/messages//replies", "/messages/abc/replies?foo"} {
		if parse(strings.Replace(item, "/conversations/abc/messages", v, 1)) {
			t.Fatal(v)
		}
	}
	for _, v := range []string{"ol_account=1", "ol_account=2&ol_account=2", "redirect=x", "%zz", "ol_account=2;extra=yes"} {
		if parse(strings.Replace(item, "ol_account=2", v, 1)) {
			t.Fatal(v)
		}
	}
	for _, v := range []string{`"text":"other"`, `"TeXt":"other"`, `"proof":"x"`, `"expires_at":"tomorrow"`, `"session_id":"other"`, `"body":{}`, `"method":"POST"`} {
		if parse(item[:len(item)-1] + "," + v + "}") {
			t.Fatal(v)
		}
	}
	for _, v := range []string{`\ud800`, `\u202e`, "", "    "} {
		if parse(strings.Replace(item, "review this", v, 1)) {
			t.Fatal(v)
		}
	}
}
