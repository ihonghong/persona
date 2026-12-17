package node

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

type orcaHost struct {
	*orcahost.Host
	c                 *orcahost.Runtime
	scan              func() (map[string][]orcaProc, error)
	inspectCloseShell func(context.Context, orcaTerminalOwner, int) (orcaShell, bool)
	termSize          func(context.Context, int) (int, int, error)
	mu                sync.Mutex
	agentTabs         map[string]orcaStartTerminal
	procs             map[string][]orcahost.Process
	procsAt           time.Time
	procsErr          error
}

type orcaLocal struct{ *orcaHost }

func newOrcaEngineHost(logf engineLog) host.Host {
	return newOrcaHost(orcahost.Client(logf))
}

func newOrcaHost(client *orcahost.Runtime) *orcaHost {
	h := &orcaHost{c: client, scan: orcaScan, inspectCloseShell: inspectOrcaCloseShell}
	h.Host = orcahost.New(client, orcaLocal{h})
	return h
}

func probeOrcaEngine(_ *Node, ctx context.Context) proto.Engine {
	return orcaEngine(ctx, orcaClient())
}

func orcaEngine(ctx context.Context, client *orcahost.Runtime) proto.Engine {
	return orcahost.Probe(ctx, client, orcaInstalled)
}

// orcaClient is the Orca runtime node.info asks; tests point it at a fake one.
var orcaClient = orcahost.NewRuntime

// orcaInstalled says whether Orca is on this machine though it may not run, and the version its install says
// (orcahost.Installed); tests point it elsewhere.
var orcaInstalled = orcahost.Installed

// orcaScan is how a new Orca host lists agent processes (tests swap in a fake process table).
var orcaScan = scanOrcaProcs

// Orca's pane variables in the processes of its terminals: the pane key, and the alias Claude Code does not scrub.
const (
	orcaPaneEnv       = nodeclient.OrcaPaneEnv
	orcaLegacyPaneEnv = nodeclient.OrcaLegacyPaneEnv
)

const orcaProcsMaxAge = orcahost.ProcessesMaxAge

var (
	_                 shellOpener  = (*orcaHost)(nil)
	_                 boxProbeHost = (*orcaHost)(nil)
	errNoOrcaTerminal              = orcahost.ErrNoTerminal
	errBoxUnfenced                 = orcahost.ErrBoxUnfenced
)

func (orcaLocal) Foreground(pid int) bool                        { return orcaCloseForeground(pid) }
func (orcaLocal) ProcessCwd(ctx context.Context, pid int) string { return orcaCloseCwd(ctx, pid) }
func (orcaLocal) PasteGap(text string) time.Duration             { return orcaPasteGap(text) }
func (orcaLocal) Refusal(code, message string, _ *orcawire.RefusalData) error {
	// The historical node refusal stamps delivered=none on every host refusal; the typed builder keeps that wire
	// shape. The incoming RefusalData.Delivered is overridden by that stamp, exactly as refusal did.
	return orca.CodedError(code, message, struct {
		Delivered string `json:"delivered"`
	}{Delivered: "none"})
}
func (orcaLocal) Missing(err error) error { return orcaMissing(err) }

func (h *orcaHost) agentWorktreeAt(ctx context.Context, path string) *orcahost.Worktree {
	return h.AgentWorktreeAt(ctx, path)
}
func (h *orcaHost) orcaProjectRootAt(ctx context.Context, worktree *orcahost.Worktree) string {
	return h.ProjectRootAt(ctx, worktree)
}
func (n *Node) orcaAgentWorktreeRemove(ctx context.Context, h *orcaHost, tree *orcahost.Worktree, deleteBranch, force bool) (proto.WorktreeRemoved, bool, error) {
	return h.RemoveAgentWorktree(ctx, tree, deleteBranch, force, func() { _ = n.refreshHosts(ctx, h) })
}

func orcaUnreachable(err error) bool { return orcahost.Unreachable(err) }
func orcaErr(err error) error        { return orcahost.RuntimeError(err) }

// Processes is a scan of the agent processes no older than maxAge.
func (h *orcaHost) Processes(maxAge time.Duration) (map[string][]orcahost.Process, error) {
	h.mu.Lock()
	if maxAge == 0 || h.procsAt.IsZero() || time.Since(h.procsAt) > maxAge {
		h.mu.Unlock()
		scan, err := h.scan()
		procs := make(map[string][]orcahost.Process, len(scan))
		for key, list := range scan {
			rows := make([]orcahost.Process, len(list))
			for index, process := range list {
				rows[index] = orcahost.NewProcess(process.pid, process.agent, process.cwd, process.start, process.birth)
			}
			procs[key] = rows
		}
		h.mu.Lock()
		h.procs, h.procsErr, h.procsAt = procs, err, time.Now()
	}
	defer h.mu.Unlock()
	return h.procs, h.procsErr
}

// ShellName names a terminal's shell from its process (Orca's evidence fence): its argv[0], "-zsh" for a login
// shell, else the user's shell, which Orca opens by default (as a start into a fresh Orca terminal assumes,
// freshPaneShells); "" when neither is known.
func (orcaLocal) ShellName(pid int) string {
	if pid > 0 {
		if argv, err := processArgv(pid); err == nil && len(argv) > 0 && argv[0] != "" {
			return argv[0]
		}
	}
	return herdrPaneShell()
}

// Bracketed paste markers, and what an ESC inside the text becomes (Orca's own sanitizeAgentPromptText): an ESC in the
// text could end the paste early and turn the rest into keys.
const (
	pasteStart  = "\x1b[200~"
	pasteEnd    = "\x1b[201~"
	inertEscape = "<ESC>"
)

// orcaPasteGap is how long the agent gets to take a paste before the enter that submits it: a base, a little more per
// line, capped.
func orcaPasteGap(text string) time.Duration {
	return min(orcaSubmitGap+time.Duration(strings.Count(text, "\n"))*10*time.Millisecond, time.Second)
}

// orcaSubmitGap is the base of orcaPasteGap.
var orcaSubmitGap = 150 * time.Millisecond
