package inboxvisibility

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDelegatedReadBoundary(t *testing.T) {
	c, h := newFake(t, nil)
	h.notInbox = true
	const name = "chat_search"
	h.sources[name] = "chat"
	ctx := connector.WithDelegatedRead(t.Context(), name, "connector:chat", true, []string{"one", "two"}, nil)
	args := json.RawMessage(`{"query":"topic"}`)
	if _, stop := c.ToolRefusal(ctx, "node", "worker", "", name, args); !stop {
		t.Fatal("unchecked provider")
	}
	h.preflight[name] = true
	for _, raw := range []string{`{"chat":"other"}`, `{"chat_id":"one","feed_id":"two"}`, `{"chat_id":"one","thread":"other"}`, `{"feed_id":"other"}`, `{"chat_id":"other","chat_id":"one"}`, `{"kind":"files"}`,
		`{"query":"x","KIND":"messages","Kind":"docs"}`, `{"query":"x","Kind":"messages"}`, `{"kind":"people","kind":"messages"}`,
		`{"kind":"messages "}`, `{"kind":null}`, `{"kind":"docs"}`, `{"kind":"people"}`,
	} {
		if _, stop := c.ToolRefusal(ctx, "node", "worker", "", name, []byte(raw)); !stop {
			t.Errorf("allowed %s", raw)
		}
	}
	if _, stop := c.ToolRefusal(ctx, "node", "worker", "", name, args); stop {
		t.Fatal("refused search")
	}
	h.cfg.Visibility = &assistantwire.InboxVisibilityConfig{Sources: []string{"chat"}, Chats: []string{"two"}}
	if _, stop := c.ToolRefusal(ctx, "node", "worker", "", name, []byte(`{"chat_id":"two"}`)); !stop {
		t.Fatal("global veto ignored")
	}
	result := proto.TextResult(`{"summary":"hidden","messages":[{"chat_id":"one","chat_type":"group","body":"ok"},{"chat_id":"one","chat_type":"p2p","body":"hidden"},{"chat_id":"two","is_group":true,"body":"hidden"},{"chat_id":"other","chat_type":"group","body":"hidden"},{"chat_id":"one","body":"hidden"}]}`, false)
	got := c.ToolResult(ctx, "node", "worker", "", name, args, result)
	if got.IsError || strings.Contains(got.Content[0].Text, "hidden") || !strings.Contains(got.Content[0].Text, `"total":1`) {
		t.Fatalf("filtered: %+v", got)
	}
	h.cfg.Visibility.Sources = nil
	if _, stop := c.EnforceReadBoundary(ctx, name, []byte(`{"chat_id":"two"}`)); !stop {
		t.Fatal("unscoped global veto ignored")
	}
	h.preflight[name] = false
	if !c.ToolResult(ctx, "node", "worker", "", name, args, result).IsError {
		t.Fatal("provider dropped preflight")
	}
}

func TestDelegatedEmptyChatArguments(t *testing.T) {
	c, h := newFake(t, nil)
	const name = "chat_chats"
	h.sources[name], h.preflight[name] = "chat", true
	ctx := connector.WithDelegatedRead(t.Context(), name, "connector:chat", true, nil, nil)
	for _, args := range []json.RawMessage{nil, {}, []byte("  \n"), []byte("{}")} {
		if _, stop := c.EnforceReadBoundary(ctx, name, args); stop {
			t.Errorf("blocked list with %q", args)
		}
	}
}
