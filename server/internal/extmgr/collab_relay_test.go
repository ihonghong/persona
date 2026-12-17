package extmgr

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/agents"
)

// Deliberately no Messages implementation. A newer message in a private chat
// cannot establish an answer to a group turn.
type relayDraftSource struct {
	agents.Source
	mu    sync.Mutex
	calls []string
}

func (*relayDraftSource) Name() string { return "local" }

func (s *relayDraftSource) Sessions(context.Context) ([]agents.Session, error) {
	return []agents.Session{agents.Wrap(s.Name(), agents.AgentSession{SessionKey: "editor", CanSend: true}, "")}, nil
}

func (s *relayDraftSource) Send(_ context.Context, key, id, text string) (json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, key+" "+text)
	return json.RawMessage("{}"), nil
}

func TestCollabOwnerRelayIsScopedAndIdempotent(t *testing.T) {
	store := newMemStore()
	source := &relayDraftSource{}
	open := func() http.Handler {
		h := newTestManager(t)
		h.store = store
		h.agents = agents.NewService(store, nil, t.Logf, source)
		t.Cleanup(h.stopCollab)
		return h.routes()
	}
	mux := open()
	tok := deviceToken("owner-phone", roleFull)
	if code, _ := call(t, mux, "PUT", "/api/v1/settings/collab", tok, `{"enabled":true}`); code != 200 {
		t.Fatal("enable")
	}
	const seat = `{"participant_id":"editor","display_name":"Editor","kind":"personal_agent","role":"member","binding":{"endpoint_kind":"ensemble_relay","conversation_id":"local:editor"}}`
	const create = "/api/v1/collab/groups"
	for _, forged := range []string{
		strings.Replace(seat, `"local:editor"`, `"local:editor","capabilities":["structured_reply","non_impersonating_send"]`, 1),
		strings.Replace(seat, "personal_agent", "coding_agent", 1),
		strings.Replace(seat, "personal_agent", "persona_agent", 1),
		strings.Replace(seat, "member", "chair", 1),
		strings.Replace(seat, "editor", "system", 1),
	} {
		if code, _ := call(t, mux, "POST", create, tok, `{"name":"Editorial","members":[`+forged+`]}`); code != 400 {
			t.Fatalf("forged seat: %d %s", code, forged)
		}
	}
	code, detail := call(t, mux, "POST", create, tok, `{"name":"Editorial","members":[`+seat+`]}`)
	if code != 201 {
		t.Fatalf("create: %d %v", code, detail)
	}
	id := detail["group"].(map[string]any)["id"].(string)
	path := create + "/" + id
	if code, _ := call(t, mux, "POST", "/api/v1/messaging/collab/conversations/"+id+"/messages", tok, `{"client_id":"one","text":"@editor private context"}`); code != 200 {
		t.Fatal(code)
	}
	_, detail = call(t, mux, "GET", path, tok, "")
	messages := detail["messages"].([]any)
	if len(messages) != 2 || messages[1].(map[string]any)["kind"] != "relay_draft" || len(source.calls) != 0 || len(detail["runs"].([]any)) != 0 {
		t.Fatalf("mention dispatched: %v", detail)
	}
	if code, _ := call(t, mux, "POST", path+"/members", tok, strings.Replace(seat, "local:editor", "local:other", 1)); code != 400 {
		t.Fatalf("seat redirected: %d", code)
	}
	relay := path + "/messages/" + messages[1].(map[string]any)["id"].(string) + "/relay"
	const approved = `{"text":"only this reviewed summary"}`
	for i := range 2 {
		if i == 1 {
			mux = open()
		}
		code, result := call(t, mux, "POST", relay, tok, approved)
		if code != 200 || result["sent"] != true || (result["duplicate"] == true) != (i == 1) {
			t.Fatalf("relay %d: %d %+v", i, code, result)
		}
	}
	if code, _ := call(t, mux, "POST", relay, tok, `{"text":"changed"}`); code == 200 {
		t.Fatal("replayed another text")
	}
	if code, _ := call(t, mux, "POST", path+"/takeover", tok, ""); code != 200 {
		t.Fatal(code)
	}
	if code, _ := call(t, mux, "POST", relay, tok, approved); code != 409 {
		t.Fatalf("stale draft: %d", code)
	}
	source.mu.Lock()
	defer source.mu.Unlock()
	if len(source.calls) != 1 || source.calls[0] != "editor only this reviewed summary" {
		t.Fatal(source.calls)
	}
}
