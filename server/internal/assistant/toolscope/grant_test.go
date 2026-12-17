package toolscope

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type fixture struct {
	offers                 map[string]assistantwire.ReadOffer
	rows                   map[string]*db.CustodyRow
	peer                   db.A2ARow
	failed, closed, hidden bool
}

func (f *fixture) ReadOffers(context.Context) map[string]assistantwire.ReadOffer { return f.offers }
func (f *fixture) ToolAccess(name string) (bool, bool)                           { _, ok := f.offers[name]; return ok, ok }
func (f *fixture) Custody(_ context.Context, _, id string) (*db.CustodyRow, error) {
	if f.failed {
		return nil, errors.New("unavailable")
	}
	return f.rows[id], nil
}
func (f *fixture) A2AGet(context.Context, string) (*db.A2ARow, error) { return &f.peer, nil }
func (f *fixture) save(id, todo, peer string, g *assistantwire.DelegatedReadScopes) {
	r := assistantwire.ResolvedLaunchWire{DelegatedReadScopes: g}
	Bind(&r, todo, peer)
	raw, _ := json.Marshal(r)
	f.rows[id] = &db.CustodyRow{ChildMachine: "node", ChildSession: id, TodoID: todo, A2ATaskID: peer, ResolvedLaunch: raw}
}
func setup() (Access, *fixture) {
	f := &fixture{rows: map[string]*db.CustodyRow{}, offers: map[string]assistantwire.ReadOffer{}}
	for name, source := range map[string]string{"chat_messages": "connector:chat", "docs_find": "ext:docs", "hidden_read": "ext:docs", "chat_search": "connector:chat"} {
		f.offers[name] = assistantwire.ReadOffer{Source: source, Tool: proto.Tool{Name: name}, Chat: source == "connector:chat"}
	}
	return New(f, f, func(context.Context, string, string, bool, bool) ([]proto.Tool, error) {
		return []proto.Tool{{Name: "chat_messages"}, {Name: "docs_find"}, {Name: "chat_search"}, {Name: "chat_send"}}, nil
	}, func(context.Context, string, string, string) bool { return !f.hidden }, func(context.Context, string, string, string) bool { return !f.closed }), f
}

func TestDelegatedIntersection(t *testing.T) {
	ctx := t.Context()
	a, f := setup()
	if g, err := a.Grant(ctx, "", "", false, nil); err != nil || g != nil {
		t.Fatal("legacy dispatch changed")
	}
	for _, raw := range []string{`{}`, `{"tools":[]}`, `{"tools":["hidden_read"]}`, `{"tools":["chat_send"]}`, `{"tools":["docs_find"],"sources":["connector:chat"]}`, `{"sources":["ext:docs"],"bindings":{}}`, `{"tools":["docs_find"],"chat_scope":{"exclude_direct_chats":false}}`, `{"tools":["docs_find"],"tools":["chat_messages"]}`} {
		if _, err := a.Grant(ctx, "node", "main", true, []byte(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	g, err := a.Grant(ctx, "node", "main", true, []byte(`{"sources":["group:chat","ext:docs"],"tools":["docs_find","hidden_read","chat_messages","chat_send"],"chat_scope":{"allowed_chats":["one","two"]}}`))
	if err != nil || !slices.Equal(g.Tools, []string{"chat_messages", "docs_find"}) || !g.ChatScope.ExcludeDirectChats {
		t.Fatalf("grant=%+v err=%v", g, err)
	}
	f.save("worker", "task", "", g)
	if got := a.Append(ctx, "node", "worker", []proto.Tool{{Name: "docs_find"}}); len(got) != 2 {
		t.Fatalf("catalog: %+v", got)
	}
	for _, raw := range []string{`{"tools":["chat_search"]}`, `{"tools":["chat_messages"],"chat_scope":{"allowed_chats":["other"]}}`} {
		if _, err := a.Grant(ctx, "node", "worker", false, []byte(raw)); err == nil {
			t.Fatal("widened parent grant")
		}
	}
	child, err := a.Grant(ctx, "node", "worker", false, []byte(`{"sources":["connector:chat"],"chat_scope":{"allowed_chats":["two","other"]}}`))
	if err != nil || !slices.Equal(child.ChatScope.AllowedChats, []string{"two"}) || len(child.Tools) != 1 {
		t.Fatalf("child=%+v err=%v", child, err)
	}
	f.save("child", "work", "", child)
	call, ok := a.ForCall(connector.WithOwnerCaller(ctx), "node", "child", "chat_messages", false)
	if !ok || connector.OwnerCallerOf(call) {
		t.Fatal("expected a non-owner read")
	}
	if !connector.VerifyDelegation(call, "node", "child", "chat_messages") || connector.VerifyDelegation(call, "node", "other", "chat_messages") {
		t.Fatal("misbound proof")
	}
	delete(f.rows, "worker")
	if connector.VerifyDelegation(call, "node", "child", "chat_messages") {
		t.Fatal("dispatch raced revocation")
	}
	if _, ok := a.ForCall(ctx, "node", "child", "chat_messages", false); ok {
		t.Fatal("revoked parent retained")
	}
}

func TestReadLeaseRevalidation(t *testing.T) {
	ctx := t.Context()
	for _, change := range []string{"store", "closed", "reassigned", "provider", "disabled", "space", "peer"} {
		t.Run(change, func(t *testing.T) {
			a, f := setup()
			g, err := a.Grant(ctx, "node", "main", true, []byte(`{"tools":["docs_find"]}`))
			if err != nil {
				t.Fatal(err)
			}
			f.save("worker", "task", "", g)
			if change == "peer" {
				f.save("worker", "", "peer", g)
				f.peer = db.A2ARow{ID: "peer", TargetMachine: "node", TargetSession: "worker", State: "working"}
			}
			if _, ok := a.ForCall(ctx, "node", "worker", "docs_find", false); !ok {
				t.Fatal("live lease refused")
			}
			switch change {
			case "store":
				f.failed = true
			case "closed":
				f.closed = true
			case "reassigned":
				f.rows["worker"].TodoID = "other"
			case "provider":
				f.offers["docs_find"] = assistantwire.ReadOffer{Source: "ext:other"}
			case "disabled":
				delete(f.offers, "docs_find")
			case "space":
				f.hidden = true
			case "peer":
				f.peer.State = "completed"
			}
			if _, ok := a.ForCall(ctx, "node", "worker", "docs_find", false); ok || len(a.Append(ctx, "node", "worker", nil)) != 0 {
				t.Fatal("stale grant")
			}
		})
	}
	if InSpace("ext:x", "team", false, false) || InSpace("connector:x", "team", true, false) || InSpace("connector:x", "team", false, true) {
		t.Fatal("protected space admitted")
	}
}
func TestPlanSelectors(t *testing.T) {
	raw := json.RawMessage(`{"sources":["ext:docs"],"tools":["docs_find"]}`)
	if !SameRequest(Select(raw, nil), Select(nil, raw)) || Select(nil, nil) != nil {
		t.Fatal("scope crossed tasks")
	}
	if !SameRequest(raw, []byte(`{"tools": ["docs_find"], "sources": ["ext:docs"]}`)) || SameRequest(raw, nil) {
		t.Fatal("retry scope mismatch")
	}
	a, _ := setup()
	if _, err := a.Grant(t.Context(), "node", "main", true, Select(raw, raw)); err == nil {
		t.Fatal("ambiguous selector")
	}
}
