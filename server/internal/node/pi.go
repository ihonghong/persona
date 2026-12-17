package node

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	light "github.com/nwverse/persona/server/internal/agentexec/light"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// pi (docs/integrations/pi.md). A pi in a herdr pane is a herdr session, as a Claude there is: the pane, its space and tab, the
// terminal and the keys are herdr's. Its conversation and its control (send, interrupt, cards, live text) come from
// the Persona extension in that same pi process, a runtime (runtimes.go) that lists the session with the pane it runs
// in; the node joins the two into one row. pi run elsewhere — pi-web, a terminal outside herdr — is only the runtime's.
// A pi session that ran in a terminal and has stopped is resumed in the machine's engine, herdr or Orca (`pi --session`,
// the runtime's resume_argv), never in pi-web.

// piResumeWait is how long a resume in the engine waits for the pi it started to list the session (its extension).
var piResumeWait = 30 * time.Second

// validPane: a pane id a runtime may name.
func validPane(p string) bool { return light.ValidPane(p) }

// piNoExtension is the notice a running pi without Persona's extension carries.
const piNoExtension = light.PiNoExtension

// piSession is the session the pi in pane a runs: what herdr's pi integration reported (its session file), else what
// the extension in it said (the pane in its list), else the pane a resume of ours started it in.
func (n *Node) piSession(a host.Agent) string {
	if id := a.SessionID(); id != "" && runtimeIDRe.MatchString(id) {
		return id
	}
	if id := n.runtimes.sessionInPane(a.PaneID, n.ownPane); id != "" {
		return id
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.panes[a.PaneID]
}

// mergePiRow completes a herdr row of the family (pi, omp) with what the extension serving it lists: the title, the
// last thing said, the model, a revision that moves with the conversation, and "needs you" while it waits for the
// phone. Without one the row says what is missing.
func (n *Node) mergePiRow(s *proto.Session) {
	r, _, ok := n.runtimes.rowOf(s.SessionID)
	if !ok {
		s.ReadOnlyReason = piFamilyNoExtension(s.Agent)
		return
	}
	if r.Title != "" {
		s.Title, s.TitleManual, s.TitleSource = r.Title, r.TitleManual, r.TitleSource
	}
	s.SetOutputTokens(int(r.OutputTokensValue()))
	if r.ContextTokens > 0 {
		s.ContextTokens = r.ContextTokens
	}
	if r.ContextWindow > 0 {
		s.ContextWindow = r.ContextWindow
	}
	if bd := r.ContextBreakdown(); bd != nil {
		s.SetContextBreakdown(bd)
	}
	if r.LastText != "" {
		s.LastText = r.LastText
	}
	s.Model, s.UpdatedAt, s.Rev = r.Model, r.UpdatedAt, r.Rev
	if r.Effort != "" {
		s.Effort = r.Effort
	}
	if len(r.Efforts) > 0 {
		s.Efforts = r.Efforts
	}
	if r.Launcher != "" && s.Launcher == "" {
		s.Launcher = r.Launcher
	}
	if r.Status == proto.StatusBlocked {
		s.Status = proto.StatusBlocked
	}
}

// resumeInEngine resumes a session its runtime lists offline with a resume_argv (a pi that ran in herdr) in a new tab
// of the engine, waits for the pi it starts to list the session, and sends the phone's message there. Without an engine
// that can start it: refused, nothing sent (it is not handed to pi-web).
func (n *Node) resumeInEngine(ctx context.Context, h *runtimeConn, id string, argv []string, params json.RawMessage) (any, error) {
	row, _ := h.row(id)
	return n.resumeInTerminal(ctx, row.Cwd, argv, id, params, func(owner *runtimeConn) bool { return owner != h })
}

// resumeInTerminal resumes a stopped session in a new tab of the engine, running argv there, waits until a runtime
// other than isNewOwner's owns the session, and sends the phone's message there. The pi family (pi.go, ompdisk.go)
// uses it: a pi from its runtime's resume_argv, an omp from the session file on disk. The default engine's tab: herdr's,
// or Orca's for a pi (#17044), a new terminal in the Orca worktree holding the directory that `cd`s there and runs argv
// (Orca's Run); an omp is not resumed in Orca (resumeOmp).
func (n *Node) resumeInTerminal(ctx context.Context, cwd string, argv []string, id string, params json.RawMessage, isNewOwner func(*runtimeConn) bool) (any, error) {
	if st, err := os.Stat(cwd); cwd == "" || err != nil || !st.IsDir() {
		return nil, refusal(notRunning, i18n.T(i18n.From(ctx), "rpc-errors.not_running_directory_gone"),
			map[string]any{"reason": notRunningDirectoryGone})
	}
	launch, err := hostCap[host.Launcher](n)
	if err != nil {
		return nil, refusal(engineMissing, i18n.T(i18n.From(ctx), "rpc-errors.engine_resume_unavailable", i18n.Args{"engine": n.defaultEngineName()}),
			map[string]any{"engine": n.defaultKind(), "reason": engineResumeUnavailable})
	}
	ws, err := n.workspaceFor(ctx, launch, cwd)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(n.dir, "tab-start-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "start.json")
	b, _ := json.Marshal(codexStartFile{Argv: argv})
	if err := os.WriteFile(file, b, 0o600); err != nil {
		return nil, err
	}
	var created *host.Created
	if ws == "" { // a start's tab, as newTab's (startenv.go)
		if created, err = createStartSpaceWithDir(ctx, launch, n.dir, cwd, filepath.Base(cwd)); err == nil && created.SlotID != "" {
			_ = renameSlot(ctx, launch, created.SlotID, tabLabel("", nil))
		}
	} else {
		created, err = createStartSlotWithDir(ctx, launch, n.dir, ws, cwd, tabLabel("", n.tabLabels(ctx, launch, ws)))
	}
	if err != nil {
		return nil, hostFailure(ctx, "terminal_open_failed", err)
	}
	pane := created.Pane.String()
	n.forgetPane(pane) // a new tab, as newTab's: no older session's binding of its id stays
	if err := n.settleShell(ctx, pane); err != nil {
		return nil, n.startTabFailed(ctx, launch, created, ws, id, err)
	}
	shells := n.startPaneShells(ctx, launch, created)
	if err := windowsPaneShellError(shells...); err != nil {
		n.closeNewTab(ctx, launch, created, ws)
		return nil, err
	}
	cmd := n.agentStartCommand(localInvocation(n.bin, shellQuote)+" tab-start "+localShellQuote(file), shellQuote, shells...)
	if powerShellPane(shells...) {
		typed, err := n.runAgentCommand(ctx, launch, created, ws, "", cmd, shells...)
		if err != nil {
			return nil, err
		}
		defer typed.done()
	} else if err := launch.Run(ctx, created.Pane, cmd); err != nil {
		n.closeNewTab(ctx, launch, created, ws)
		return nil, fmt.Errorf("run %s: %w", argv[0], err)
	}
	n.bindPane(pane, id) // the pane is this session's before herdr or the extension says so
	deadline := time.Now().Add(piResumeWait)
	for {
		if r, owner, ok := n.runtimes.rowOf(id); ok && isNewOwner(owner) && r.Status != proto.StatusOffline {
			_ = n.refreshHosts(ctx)
			if params == nil { // started to be watched, not sent to
				return nil, nil
			}
			res, err, _ := n.runtimeHandle(ctx, owner, "session.send", params)
			return res, err
		}
		if time.Now().After(deadline) {
			screen, _ := n.readPane(ctx, pane, "recent-unwrapped", 30)
			seconds, tail := int(piResumeWait.Seconds()), lastLines(screen, 12)
			return nil, refusal(notRunning, i18n.T(i18n.From(ctx), "rpc-errors.not_running_resume_timeout", i18n.Args{"seconds": seconds})+"\n"+tail,
				map[string]any{"reason": notRunningResumeTimeout, "seconds": seconds, "detail": tail})
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}
