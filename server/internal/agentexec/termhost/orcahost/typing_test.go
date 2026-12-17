package orcahost

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

// orcaWrites are the texts that went into handle so far (no closes), one per write.
func orcaWrites(o *orcarttest.Fake, handle string) []string {
	var out []string
	for _, w := range o.Writes() {
		if w.Handle == handle && !w.Close {
			out = append(out, w.Text)
		}
	}
	return out
}

// Text goes into an Orca terminal only where something reads it as typing: a program other than a shell that Orca
// names in front (pi, opencode, an editor). A shell in front, an answer Orca cannot verify and an Orca without
// terminal.inspectProcess get nothing, and keys that type nothing (Enter, Ctrl-C) still go to whatever is there.
func TestOrcaTypesIntoACLIInFront(t *testing.T) {
	ctx := context.Background()
	pane := host.PaneRef{Kind: host.Orca, ID: "tab1:leaf1"}
	for _, tc := range []struct {
		name    string
		process map[string]any // nil: an Orca without terminal.inspectProcess
		types   bool
	}{
		{"pi in front", orcarttest.Running("pi", orcaShellPID), true},
		{"opencode in front", orcarttest.Running("opencode", orcaShellPID), true},
		{"a shell at rest", orcarttest.ShellAtRest(orcaShellPID), false},
		{"a shell with a job", orcarttest.ShellWithJobs(orcaShellPID), false},
		{"a shell Orca names", orcarttest.Running("zsh", orcaShellPID), false},
		{"unverifiable", orcarttest.Unverifiable("incarnation_mismatch"), false},
		{"older Orca", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, h, _ := plainHost(t)
			if tc.process != nil {
				o.SetProcess("term_1", tc.process)
			}
			errText := h.SendText(ctx, pane, "hello")
			errKey := h.SendKeys(ctx, pane, "y")
			if tc.types != (errText == nil) || tc.types != (errKey == nil) {
				t.Fatalf("SendText: %v, SendKeys y: %v", errText, errKey)
			}
			for _, err := range []error{errText, errKey} {
				if err != nil && !errors.Is(err, host.ErrNotDelivered) {
					t.Errorf("a refusal not marked as nothing typed: %v", err)
				}
			}
			want := []string{}
			if tc.types {
				want = []string{"hello", "y"}
			}
			if got := orcaWrites(o, "term_1"); !slices.Equal(got, want) && !(len(got) == 0 && len(want) == 0) {
				t.Fatalf("typed %q, want %q", got, want)
			}
			if err := h.SendKeys(ctx, pane, "enter"); err != nil {
				t.Errorf("enter: %v", err)
			}
			if inv := o.Invalid(); len(inv) != 0 {
				t.Errorf("params Orca would refuse: %v", inv)
			}
		})
	}
}

// A failed start's kept tab on Orca takes the owner's answer to its shell's question (start.keys / start.continue,
// withStartTyping), letters included, though no agent runs there: only in a terminal this host opened that still runs
// the same process, and only for typing that names that tab. Any other pane, or the same pane typed into without the
// start's answer, gets nothing.
func TestOrcaStartTypingOnlyInItsOwnTab(t *testing.T) {
	ctx := context.Background()
	o, h, _ := plainHost(t)
	o.SetWorktrees(orcarttest.Worktree("repo::"+orcaCwd, orcaCwd, "refs/heads/feature-x"))
	created, err := h.CreateSlot(ctx, "repo::"+orcaCwd, orcaCwd, "agent")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.terminals(ctx); err != nil {
		t.Fatal(err)
	}
	handle := "term_fake_2" // the fake's second terminal (term_1 is listed already)
	o.SetProcess(handle, orcarttest.ShellAtRest(orcaShellPID))
	o.SetProcess("term_1", orcarttest.ShellAtRest(orcaShellPID))
	own := withStartTyping(ctx, created.Pane.String())
	if err := h.SendKeys(ctx, created.Pane, "n"); err == nil {
		t.Fatal("a shell got a letter without the start's answer")
	}
	if err := h.SendKeys(own, created.Pane, "n"); err != nil {
		t.Fatalf("the start's answer: %v", err)
	}
	if err := h.SendText(own, created.Pane, "no"); err != nil {
		t.Fatalf("the start's typed answer: %v", err)
	}
	if got := orcaWrites(o, handle); !slices.Equal(got, []string{"n", "no"}) {
		t.Fatalf("typed %q", got)
	}
	// The start's answer names its own tab: a terminal the user opened in Orca gets nothing from it.
	if err := h.SendKeys(withStartTyping(ctx, "orca:tab1:leaf1"), host.PaneRef{Kind: host.Orca, ID: "tab1:leaf1"}, "n"); err == nil {
		t.Fatal("typed into a terminal this host did not open")
	}
	// The same tab under another process: nothing.
	o.Update(handle, map[string]any{"incarnationId": "inc-other"})
	if _, _, err := h.terminals(ctx); err != nil {
		t.Fatal(err)
	}
	if err := h.SendKeys(own, created.Pane, "n"); err == nil || !errors.Is(err, host.ErrNotDelivered) {
		t.Fatalf("typed into a new process: %v", err)
	}
	if got := orcaWrites(o, "term_1"); len(got) != 0 {
		t.Fatalf("typed %q into the user's terminal", got)
	}
	if got := orcaWrites(o, handle); len(got) != 2 {
		t.Fatalf("typed %q", got)
	}
}
