package node

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexlivetools"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
)

// Display and tracking wiring (#23568): the three node name-resolution
// sites named in the design (Codex live tools, tool-view correlation, runtime
// permission interactions) must map a folded meta-call to the real inner tool.

func TestCodexLiveNameCanonicalizesFoldCall(t *testing.T) {
	envelope := func(inner string) json.RawMessage {
		raw, _ := json.Marshal(map[string]any{"name": inner, "arguments": map[string]any{}})
		return raw
	}
	foldItem := func(typ, server, tool string, args json.RawMessage) codexlivetools.Item {
		return codexlivetools.NewItem("", typ, "", server, tool, "", "", args, false)
	}
	cases := []struct {
		name string
		item codexlivetools.Item
		want string
	}{
		{
			name: "canonical persona meta call shows inner",
			item: foldItem("McpToolCall", "persona", compat.FoldCallTool, envelope("mail_send")),
			want: "mcp__persona__mail_send",
		},
		{
			name: "legacy pre-rename persona_call alias shows inner with legacy namespace",
			item: foldItem("McpToolCall", compat.MCPServer, compat.FoldCallAlias, envelope("todo_create")),
			want: "mcp__" + compat.MCPServer + "__todo_create",
		},
		{
			name: "malformed arguments fall back to the qualified meta name",
			item: foldItem("McpToolCall", "persona", compat.FoldCallTool, json.RawMessage(`{"name":"mail_send","arguments":"bad"}`)),
			want: "mcp__persona__" + compat.FoldCallTool,
		},
		{
			name: "missing arguments fall back to the qualified meta name",
			item: foldItem("McpToolCall", "persona", compat.FoldCallTool, nil),
			want: "mcp__persona__" + compat.FoldCallTool,
		},
		{
			name: "ordinary MCP tool name unchanged",
			item: foldItem("McpToolCall", "persona", "kb_search", envelope("kb_search")),
			want: "mcp__persona__kb_search",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.item.LiveName(); got != tc.want {
				t.Fatalf("liveName() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPendingMatchesUseCorrelatesFoldEnvelope(t *testing.T) {
	envelope := func(inner string) json.RawMessage {
		raw, _ := json.Marshal(map[string]any{"name": inner, "arguments": map[string]any{}})
		return raw
	}
	p := pendingToolView{tool: "mail_send"}

	// The transcript use is the qualified meta call; the recorded view is under
	// the unpacked original mcp.call name.
	use := proto.Item{ToolName: "mcp__persona__" + compat.FoldCallTool, ToolInput: envelope("mail_send")}
	if !pendingMatchesUse(p, use) {
		t.Fatal("fold meta use must correlate with the inner tool's pending view")
	}
	// A different inner name must not match.
	other := proto.Item{ToolName: "mcp__persona__" + compat.FoldCallTool, ToolInput: envelope("todo_list")}
	if pendingMatchesUse(p, other) {
		t.Fatal("a different folded inner name must not correlate")
	}
	// The historical alias namespace works too.
	aliasUse := proto.Item{ToolName: "mcp__" + compat.MCPServer + "__" + compat.FoldCallAlias, ToolInput: envelope("mail_send")}
	if !pendingMatchesUse(p, aliasUse) {
		t.Fatal("persona_call alias envelope must correlate")
	}
	// Ordinary qualified uses keep the existing stripping match.
	direct := proto.Item{ToolName: "mcp__persona__mail_send"}
	if !pendingMatchesUse(p, direct) {
		t.Fatal("direct qualified tool use must still match")
	}
	// A pending view recorded under a qualified name also matches the bare inner.
	if !pendingMatchesUse(pendingToolView{tool: "mcp__persona__mail_send"}, use) {
		t.Fatal("qualified pending tool name must match the fold inner")
	}
}

func TestCanonicalizeFoldInteraction(t *testing.T) {
	envelope := func(inner string, args map[string]any) json.RawMessage {
		raw, _ := json.Marshal(map[string]any{"name": inner, "arguments": args})
		return raw
	}
	ix := &proto.Interaction{
		Kind:      proto.IxPermission,
		ToolName:  "mcp__persona__" + compat.FoldCallTool,
		ToolInput: envelope("todo_list", map[string]any{}),
	}
	canonicalizeFoldInteraction(ix)
	if ix.ToolName != "mcp__persona__todo_list" {
		t.Fatalf("ToolName = %q", ix.ToolName)
	}
	if string(ix.ToolInput) != `{}` {
		t.Fatalf("ToolInput = %s", ix.ToolInput)
	}
	if ix.Summary != "todo_list" {
		t.Fatalf("Summary = %q, want the original tool name", ix.Summary)
	}

	// An existing runtime summary is preserved.
	ix2 := &proto.Interaction{Kind: proto.IxPermission, ToolName: compat.FoldCallAlias,
		ToolInput: envelope("mail_send", map[string]any{"to": "a@example.com"}), Summary: "runtime summary"}
	canonicalizeFoldInteraction(ix2)
	if ix2.ToolName != "mail_send" || ix2.Summary != "runtime summary" {
		t.Fatalf("existing summary must be preserved: %+v", ix2)
	}

	// Non-fold and malformed interactions are untouched.
	plain := &proto.Interaction{Kind: proto.IxPermission, ToolName: "mcp__persona__kb_search", ToolInput: json.RawMessage(`{}`)}
	canonicalizeFoldInteraction(plain)
	if plain.ToolName != "mcp__persona__kb_search" {
		t.Fatalf("plain interaction changed: %+v", plain)
	}
	bad := &proto.Interaction{Kind: proto.IxPermission, ToolName: compat.FoldCallTool, ToolInput: json.RawMessage(`{"name":"","arguments":{}}`)}
	canonicalizeFoldInteraction(bad)
	if bad.ToolName != compat.FoldCallTool {
		t.Fatalf("malformed fold interaction must stay on the meta name: %+v", bad)
	}
	var nilIX *proto.Interaction
	canonicalizeFoldInteraction(nilIX) // must not panic
}
