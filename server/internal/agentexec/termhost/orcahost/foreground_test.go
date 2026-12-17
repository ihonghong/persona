package orcahost

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
)

// The Orca host names what runs in a terminal with terminal.inspectProcess, fenced to the terminal's incarnation: the
// program in front, the terminal's shell when nothing is, and nothing at all (an error) when Orca marks its answer
// unverifiable or names nothing although something other than the shell is in front.
func TestOrcaPaneForeground(t *testing.T) {
	o, h, _ := plainHost(t)
	pane := host.PaneRef{Kind: host.Orca, ID: "tab1:leaf1"}
	for _, tc := range []struct {
		name    string
		process map[string]any
		want    []string
	}{
		{"shell at rest", orcarttest.ShellAtRest(orcaShellPID), []string{"-zsh"}},
		{"shell with a job behind it", orcarttest.ShellWithJobs(orcaShellPID), []string{"-zsh"}},
		{"a program in front", orcarttest.Running("vi", orcaShellPID), []string{"vi"}},
		{"unverifiable", orcarttest.Unverifiable("incarnation_mismatch"), nil},
		{"unnamed child", map[string]any{"foregroundProcess": nil, "hasChildProcesses": true,
			"foregroundProcessEvidence": map[string]any{"verdict": "live"}}, nil},
		{"evidence without a verdict", map[string]any{"foregroundProcess": nil, "hasChildProcesses": false,
			"foregroundProcessEvidence": map[string]any{}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o.SetProcess("term_1", tc.process)
			got, err := h.PaneForeground(t.Context(), pane)
			if tc.want == nil {
				if err == nil {
					t.Fatalf("named %q, want an error", got)
				}
				return
			}
			if err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("PaneForeground = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
	for _, p := range o.Params("terminal.inspectProcess") {
		if p["terminal"] != "term_1" || p["expectedIncarnationId"] != "inc-term_1" {
			t.Errorf("inspectProcess %v: not fenced to the terminal's incarnation", p)
		}
	}
	if inv := o.Invalid(); len(inv) != 0 {
		t.Errorf("params Orca would refuse: %v", inv)
	}
	// A shell whose process cannot be read is the user's shell, which Orca opens by default.
	o.SetProcess("term_1", orcarttest.ShellAtRest(orcaShellPID+1))
	if got, err := h.PaneForeground(t.Context(), pane); err != nil || !slices.Equal(got, []string{"/bin/sh"}) {
		t.Errorf("unreadable shell: %q, %v", got, err)
	}
}

// An Orca without terminal.inspectProcess: the process scan names a supported agent in front, and nothing else can be
// told (a shell and a dev server look the same to it), so the rest is an error, never "only a shell".
func TestOrcaPaneForegroundWithoutInspect(t *testing.T) {
	o, h, procs := plainHost(t)
	pane := host.PaneRef{Kind: host.Orca, ID: "tab1:leaf1"}
	if got, err := h.PaneForeground(t.Context(), pane); err == nil || !errors.Is(err, host.ErrUnsupported) {
		t.Errorf("no agent, no inspectProcess: %q, %v", got, err)
	}
	if rest, err := h.PaneShellAtRest(t.Context(), pane); rest || !errors.Is(err, host.ErrUnsupported) {
		t.Errorf("at rest without inspectProcess: %v, %v", rest, err)
	}
	procs.table = map[string][]Process{"tab1:leaf1": {{pid: 4242, agent: "claude"}}}
	if got, err := h.PaneForeground(t.Context(), pane); err != nil || !slices.Equal(got, []string{"claude"}) {
		t.Errorf("claude in front: %q, %v", got, err)
	}
	if c := o.Count("terminal.inspectProcess"); c == 0 {
		t.Error("inspectProcess not asked first")
	}
}

// Only Orca's proof of an idle shell is "at rest": a job behind the shell, a program in front or an answer Orca cannot
// verify is not.
func TestOrcaPaneShellAtRest(t *testing.T) {
	o, h, _ := plainHost(t)
	pane := host.PaneRef{Kind: host.Orca, ID: "tab1:leaf1"}
	for _, tc := range []struct {
		name    string
		process map[string]any
		rest    bool
		err     bool
	}{
		{"idle shell", orcarttest.ShellAtRest(orcaShellPID), true, false},
		{"job behind the shell", orcarttest.ShellWithJobs(orcaShellPID), false, false},
		{"program in front", orcarttest.Running("npm", orcaShellPID), false, false},
		{"unverifiable", orcarttest.Unverifiable("process_table_unreadable"), false, true},
	} {
		o.SetProcess("term_1", tc.process)
		rest, err := h.PaneShellAtRest(t.Context(), pane)
		if rest != tc.rest || (err != nil) != tc.err {
			t.Errorf("%s: %v, %v", tc.name, rest, err)
		}
	}
}

// An adopted terminal (Run Agent Here, the kept shell) takes one command, and only while Orca reads the same process
// with just its shell in front: a program in front, an answer Orca cannot verify, an older Orca and a second Run are
// refused with nothing typed.
func TestOrcaAdoptedRunIsGuarded(t *testing.T) {
	ctx := context.Background()
	pane := host.PaneRef{Kind: host.Orca, ID: "tab1:leaf1"}
	for _, tc := range []struct {
		name    string
		process map[string]any
		types   bool
	}{
		{"shell at rest", orcarttest.ShellAtRest(orcaShellPID), true},
		{"shell with a job", orcarttest.ShellWithJobs(orcaShellPID), true},
		{"program in front", orcarttest.Running("vi", orcaShellPID), false},
		{"unverifiable", orcarttest.Unverifiable("incarnation_mismatch"), false},
		{"older Orca", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, h, _ := plainHost(t)
			if tc.process != nil {
				o.SetProcess("term_1", tc.process)
			}
			if err := h.AdoptPane(ctx, pane, orcaCwd); err != nil {
				t.Fatal(err)
			}
			if h.Launchable(pane) {
				t.Error("an adopted terminal counts as a fresh one's unused launch")
			}
			err := h.Run(ctx, pane, "claude")
			if tc.types != (err == nil) || err != nil && !errors.Is(err, host.ErrNotDelivered) {
				t.Fatalf("Run: %v", err)
			}
			want := 0
			if tc.types {
				want = 1
			}
			wantLine := "cd -- " + shellQuote(orcaCwd) + " && claude\r"
			if h.onWindows() {
				wantLine = (&testLocal{}).DirectoryCommand(orcaCwd, "claude") + "\r"
			}
			if w := o.Writes(); len(w) != want || want == 1 && w[0].Text != wantLine {
				t.Fatalf("typed %v, want %q", w, wantLine)
			}
			if err := h.Run(ctx, pane, "claude"); err == nil || len(o.Writes()) != want {
				t.Fatalf("a second Run: %v, %v", err, o.Writes())
			}
		})
	}
	// A terminal that is not writable, or runs another process now, gets no grant / no command.
	o, h, _ := plainHost(t)
	o.SetProcess("term_1", orcarttest.ShellAtRest(orcaShellPID))
	if err := h.AdoptPane(ctx, pane, orcaCwd); err != nil {
		t.Fatal(err)
	}
	o.Update("term_1", map[string]any{"incarnationId": "inc-other"})
	if err := h.Run(ctx, pane, "claude"); err == nil || len(o.Writes()) != 0 {
		t.Fatalf("new incarnation: %v, %v", err, o.Writes())
	}
	o.Update("term_1", map[string]any{"writable": false})
	if err := h.AdoptPane(ctx, pane, orcaCwd); err == nil || !errors.Is(err, host.ErrNotDelivered) {
		t.Fatalf("not writable: %v", err)
	}
	if err := h.AdoptPane(ctx, pane, orcaCwd+"/a\tb"); refusalCode(err) != proto.CodeDirectoryUntypable {
		t.Fatalf("untypable directory: %v", err)
	}
}
