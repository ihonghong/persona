package node

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
)

// A classic herdr workspace refuses to close its only tab. Close must reap the whole workspace via workspace.close so
// the abandoned start does not stay wedged in Node.codexAbandoned (#21297). Without the fallback h.Close returns the
// tab_close_failed error and this test is red.
func TestHerdrCloseLastTabReapsWorkspace(t *testing.T) {
	f := newFakeHerdr(t)
	h := newTestHerdrHost(&herdr.Client{Socket: f.sock}, nil)

	// Exactly one pane in w1:t1 -> Close takes the TabClose branch.
	f.reply("pane.list", map[string]any{"panes": []any{
		map[string]any{"pane_id": "w1:p1", "tab_id": "w1:t1"},
	}})
	f.reply("tab.close", herdrFail{Code: "tab_close_failed", Message: "cannot close the last tab in a workspace"})
	closedWS := ""
	f.handle("workspace.close", func(p map[string]any) any {
		closedWS, _ = p["workspace_id"].(string)
		return map[string]any{"type": "ok"}
	})

	err := h.Close(context.Background(), host.PaneRef{Kind: host.Herdr, ID: "w1:p1"}, "w1", "w1:t1")
	if err != nil {
		t.Fatalf("last-tab close must fall back to workspace.close, got %v", err)
	}
	if closedWS != "w1" {
		t.Fatalf("workspace.close id = %q, want w1", closedWS)
	}
	if got := f.trace("workspace.close"); len(got) != 1 {
		t.Fatalf("workspace.close calls = %v", got)
	}
}

// A split tab's pane.close that hits the same last-tab refusal also reaps the workspace.
func TestHerdrClosePaneLastTabErrorReapsWorkspace(t *testing.T) {
	f := newFakeHerdr(t)
	h := newTestHerdrHost(&herdr.Client{Socket: f.sock}, nil)

	// TabPanes errors -> historical behaviour is PaneClose; make that refuse as the last tab.
	f.reply("pane.list", herdrFail{Code: "internal", Message: "count unavailable"})
	f.reply("pane.close", herdrFail{Code: "tab_close_failed", Message: "cannot close the last tab in a workspace"})
	f.reply("workspace.close", map[string]any{"type": "ok"})

	if err := h.Close(context.Background(), host.PaneRef{Kind: host.Herdr, ID: "w2:p9"}, "w2", "w2:t1"); err != nil {
		t.Fatalf("pane-close last-tab refusal must also reap the workspace: %v", err)
	}
	if got := f.trace("workspace.close"); len(got) != 1 || !strings.Contains(got[0], `"workspace_id":"w2"`) {
		t.Fatalf("workspace.close trace = %v", got)
	}
}

// A different tab_close_failed cause must not be silently converted into closing the whole workspace.
func TestHerdrCloseOtherTabCloseFailureDoesNotReapWorkspace(t *testing.T) {
	f := newFakeHerdr(t)
	h := newTestHerdrHost(&herdr.Client{Socket: f.sock}, nil)
	f.reply("pane.list", map[string]any{"panes": []any{
		map[string]any{"pane_id": "w3:p1", "tab_id": "w3:t1"},
	}})
	f.reply("tab.close", herdrFail{Code: "tab_close_failed", Message: "tab is busy running a confirmation"})
	f.reply("workspace.close", map[string]any{"type": "ok"})

	err := h.Close(context.Background(), host.PaneRef{Kind: host.Herdr, ID: "w3:p1"}, "w3", "w3:t1")
	if err == nil {
		t.Fatal("a non-last-tab close failure must still return an error")
	}
	var he *herdr.Error
	if !errors.As(err, &he) || he.Code != "tab_close_failed" {
		t.Fatalf("want the original tab_close_failed, got %v", err)
	}
	if got := f.trace("workspace.close"); len(got) != 0 {
		t.Fatalf("must not reap the workspace for another cause: %v", got)
	}
}
