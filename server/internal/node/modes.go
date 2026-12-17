package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

// Permission mode and effort level of a Claude session, chosen from the app (docs/apple/ios.md "Effort and permission modes").
//
// Shown: the transcript records the mode on every prompt and the effort on every reply; a value set from the app
// wins until the transcript shows a newer one (a TUI only writes the mode down with the next prompt). An assistant
// conversation's explicit choice is persisted with its session state and wins over transcript/default history;
// an inherited or legacy value follows the manager's current default on the next stopped-process resume.
// Set: at start as --permission-mode / --effort; later, headless conversations take control requests on stdin and
// TUI sessions are driven like a person would: shift+tab cycles the mode, and the /effort picker advertises the
// confirmation key (`/effort <level>` would also save the level as the default for new sessions).

// "auto" is the model's own default level (Claude Code 2.1.316). It is not a level Claude Code takes everywhere:
// --effort rejects it (with a warning, falling back to the default), settings.json ignores it, and the /effort
// picker has no slot for it; only `/effort auto` knows it, and that also clears the model's saved default. So
// auto starts a session without --effort, is `effortLevel: null` for a headless one, and in a TUI is the picker's
// slot marked as the model's default. Transcripts record the level replies actually ran at, never "auto".

const effortAuto = "auto"

var effortLevels = append([]string{effortAuto}, proto.EffortLevels...)

// effortPickerLevels are the slots of the /effort picker, left to right.
var effortPickerLevels = proto.EffortLevels

// effortPickerDefault is the hint under the picker's marker when it is on the model's default level.
const effortPickerDefault = "The default effort for this model"

var errEffortPickerNotOpen = errors.New("没打开思考强度的选择器（这个 Claude Code 版本可能不支持 /effort）")

var permissionModes = proto.PermissionModes

// tuiModeCycle is the order shift+tab walks through (Claude Code 2.1.x); bypassPermissions is only in the cycle
// of sessions started with it.
var tuiModeCycle = []string{"default", "acceptEdits", "plan", "auto", "bypassPermissions"}

// processArgv reads a process' arguments without running anything (kern.procargs2, /proc/<pid>/cmdline); tests stub it.
var processArgv = updateProcessArgv

// claudeCanBypass: the claude process pid was started with a flag that puts bypassPermissions in its shift+tab cycle,
// so tuiSetMode can reach Allow All while it runs (#1379). False when its arguments cannot be read.
func claudeCanBypass(pid int) bool {
	if pid <= 0 {
		return false
	}
	args, err := processArgv(pid)
	return err == nil && argsCanBypass(args)
}

// argsCanBypass: --dangerously-skip-permissions, --allow-dangerously-skip-permissions or --permission-mode
// bypassPermissions among a claude's arguments, before a "--" (what follows it is the prompt).
func argsCanBypass(args []string) bool {
	for i, a := range args {
		switch {
		case a == "--":
			return false
		case a == "--dangerously-skip-permissions", a == "--allow-dangerously-skip-permissions", a == "--permission-mode="+proto.ModeBypass:
			return true
		case a == "--permission-mode" && i+1 < len(args) && args[i+1] == proto.ModeBypass:
			return true
		}
	}
	return false
}

// argsPermissionMode returns the starting permission mode passed before "--" in a claude process's arguments, or "".
// Explicit --permission-mode takes precedence over --dangerously-skip-permissions; --allow-dangerously-skip-permissions
// only enables bypass in the shift+tab cycle and does not imply starting in bypassPermissions.
func argsPermissionMode(args []string) string {
	mode := ""
	skip := false
	for i, a := range args {
		switch {
		case a == "--":
			if mode != "" {
				return mode
			}
			if skip {
				return proto.ModeBypass
			}
			return ""
		case a == "--dangerously-skip-permissions":
			skip = true
		case strings.HasPrefix(a, "--permission-mode="):
			mode = strings.TrimPrefix(a, "--permission-mode=")
		case a == "--permission-mode" && i+1 < len(args):
			mode = args[i+1]
		}
	}
	if mode != "" {
		return mode
	}
	if skip {
		return proto.ModeBypass
	}
	return ""
}

// sessionModes is a mode / effort the app set, with when, until the transcript catches up.
type sessionModes struct {
	Mode, Effort     string
	ModeAt, EffortAt time.Time
	// agyEffortModel scopes a terminal agy Effort override to the model it was confirmed for.
	agyEffortModel string
	// ack: the mode an Antigravity runtime confirmed it applies to this assistant conversation, as against Mode, which
	// is the mode asked for (source_permission.go runtimeAssistantEvidence, #25843).
	ack             runtimeModeAck
	AutoDegraded    bool
	AutoDegradedSet bool
	// Codex: an effort waiting for the phone's next turn/start on a Codex thread whose app-server has no
	// thread/settings/update (codex_effort.go); nil none. Apart from Mode / Effort, which are Claude's.
	Codex *codexPending
	// App: the effort the phone set for the next turn of a chat of the Codex App (codex_desktop_effort.go); nil none.
	App *codexAppPick
	// Model: the model the app switched a Claude Code session to, shown until its transcript shows another (model_switch.go).
	Model *pendingModel
	// Awaited: a model switch typed into Claude Code and not confirmed in time, taken up as Model once Claude Code's
	// own record of it shows in the transcript (model_switch.go).
	Awaited   *awaitedModel
	Ultracode *ultracodeState // independent, session-only workflow switch (ultracode.go)
}

func validModes(mode, effort string) error {
	if mode != "" && !slices.Contains(permissionModes, mode) {
		return refusal("bad_request", fmt.Sprintf("unknown permission mode %q", mode), map[string]any{"delivered": "none"})
	}
	if effort != "" && !slices.Contains(effortLevels, effort) {
		return refusal("bad_request", fmt.Sprintf("unknown effort level %q", effort), map[string]any{"delivered": "none"})
	}
	return nil
}

// validModesFor validates a start's mode / effort against the launcher it runs on: a Codex start takes Codex's own
// effort list (ultra included, proto.CodexEffortLevels). TRAE CLI uses the same vocabulary without auto.
func validModesFor(launcher, mode, effort string) error {
	if mode != "" && !slices.Contains(permissionModes, mode) {
		return fmt.Errorf("unknown permission mode %q", mode)
	}
	if !proto.ValidModelRunEffort(launcherAgentType(launcher), effort) {
		return fmt.Errorf("unknown effort level %q", effort)
	}
	return nil
}

// An assistant's custom launcher name does not identify its agent. Only resolve the launcher for levels that need
// Codex: ordinary Claude levels remain a cheap check, and unknown levels never become valid through a probe.
func (n *Node) validAssistantModes(ctx context.Context, launcher, mode, effort string) error {
	if err := validModes(mode, ""); err != nil {
		return err
	}
	if effort == "" || slices.Contains(effortLevels, effort) {
		return nil
	}
	if !slices.Contains(proto.CodexEffortLevels, effort) {
		return validModes(mode, effort)
	}
	agent, err := n.assistantAgent(ctx, launcherOr(launcher, "claude"))
	if err != nil {
		return err
	}
	return validModesFor(agent, mode, effort)
}

func (n *Node) validAssistantSessionModes(ctx context.Context, id, mode, effort string) error {
	if err := validModes(mode, ""); err != nil {
		return err
	}
	if effort == "" || slices.Contains(effortLevels, effort) {
		return nil
	}
	if !slices.Contains(proto.CodexEffortLevels, effort) {
		return validModes(mode, effort)
	}
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	if p != nil && p.alive() {
		if p.agent == "codex" || p.agent == traexAgent {
			return nil
		}
		return validModes(mode, effort)
	}
	var launcher string
	if n.state != nil {
		if st, ok := n.state.get(id); ok {
			launcher = st.Launcher
		}
	}
	if launcher == "" {
		if agent := n.conversationAgent(id); agent == "codex" || agent == traexAgent {
			return nil
		}
	}
	if err := n.validAssistantModes(ctx, launcher, mode, effort); err != nil {
		if strings.Contains(err.Error(), "unknown effort level") {
			return validModes(mode, effort)
		}
		return err
	}
	return nil
}

func (n *Node) setProcModelEffort(p *assistantProc, effort string, setProcEffort bool) {
	if p == nil {
		return
	}
	p.mu.Lock()
	if setProcEffort {
		p.effort = effort
	}
	next := p.model
	next.Effort = effort
	if sameTurn(p.model, next) {
		// auto after the model's default ("" from the hub, effortLevel null on the wire) is the same turn: the
		// execution and its fingerprint stay what the hub sent, or the next send of it would read as a switch.
		p.mu.Unlock()
		return
	}
	p.model.Effort = effort
	launcher, model, hasFP := p.launcher, p.model, p.fingerprint != ""
	p.mu.Unlock()
	if hasFP && launcher != "" {
		fp := n.executionFingerprint(launcher, model)
		p.mu.Lock()
		if p.model.Effort == effort {
			p.fingerprint = fp
		}
		p.mu.Unlock()
	}
}

// modeFlags are the claude flags starting a session with a mode / effort (values already validated).
func modeFlags(mode, effort string) string {
	var b strings.Builder
	if mode != "" {
		b.WriteString(" --permission-mode " + mode)
	}
	if effort != "" && effort != effortAuto { // no flag is the model's default
		b.WriteString(" --effort " + effort)
	}
	return b.String()
}

const autoModeServerEnv = "CLAUDE_CODE_AUTO_MODE_SERVER"

// claudeGatewayDefaultMode returns proto.ModeDefault when a fresh Claude Code start with no explicit permission mode
// talks to a non-Anthropic gateway without a configured auto-mode classifier server and without a non-auto
// permissions.defaultMode. Newer Claude Code releases otherwise default to auto mode, where every tool call fails with
// no classifier verdict behind a model gateway.
func (n *Node) claudeGatewayDefaultMode(ctx context.Context, launcher, cwd, configDir string, managed proto.ManagedLauncher, managedHere bool) string {
	var args []string
	var ownSettings string
	var endpoint string
	var autoServer string
	var p Probe
	if configDir == "" {
		if dir := n.claudeStartDir.Load(); dir != nil && *dir != "" {
			configDir = proto.ExpandHome(*dir, n.home)
		}
	}
	if managedHere {
		if managed.AgentType() != "claude" {
			return ""
		}
		args = managed.Args
		if argsPermissionMode(args) != "" {
			return ""
		}
		endpoint = managedBaseURL(managed)
		if anthropicEndpoint(endpoint) {
			return ""
		}
		ownSettings = settingsArg(args)
		if configDir == "" {
			configDir = managedSettingsEnv(managed)["CLAUDE_CONFIG_DIR"]
		}
		if configDir == "" && n.home != "" {
			configDir = filepath.Join(n.home, ".claude")
		}
		envHasAutoServer := false
		for _, kv := range launcherEnvVars(managed.Env) {
			if kv[0] == autoModeServerEnv {
				autoServer, envHasAutoServer = strings.TrimSpace(kv[1]), true
			}
		}
		if !envHasAutoServer {
			autoServer = claudeEffectiveEnv(Probe{}, ownSettings, configDir, cwd, n.home, autoModeServerEnv)
		}
	} else {
		if launcher != "" && launcher != "claude" {
			if agent := launcherAgentType(launcher); agent != "" && agent != "claude" {
				return ""
			}
			if probed, err := n.keptProbe(ctx, launcher); err == nil {
				p = probed
				args = p.Args
				ownSettings = settingsArg(args)
				if configDir == "" {
					configDir = p.Env["CLAUDE_CONFIG_DIR"]
				}
			}
		}
		if argsPermissionMode(args) != "" {
			return ""
		}
		if configDir == "" {
			configDir = os.Getenv("CLAUDE_CONFIG_DIR")
		}
		if configDir == "" && n.home != "" {
			configDir = filepath.Join(n.home, ".claude")
		}
		endpoint, _ = claudeEndpoint(p, ownSettings, configDir, cwd, n.home)
		if anthropicEndpoint(endpoint) {
			return ""
		}
		autoServer = claudeEffectiveEnv(p, ownSettings, configDir, cwd, n.home, autoModeServerEnv)
	}
	if strings.TrimSpace(autoServer) != "" {
		return ""
	}
	if cfgMode := claudeSettingsDefaultMode(args, cwd, configDir, n.home); cfgMode != "" && cfgMode != "auto" {
		return ""
	}
	return proto.ModeDefault
}

// setAutoDegraded records whether session id degraded from an explicit "auto" request into bypassPermissions.
// Persists to an existing sessionState record (without fabricating one for external sessions) and updates n.modes.
func (n *Node) setAutoDegraded(id string, degraded bool) {
	if id == "" {
		return
	}
	n.mu.Lock()
	if n.modes == nil {
		n.modes = map[string]sessionModes{}
	}
	m := n.modes[id]
	m.AutoDegraded, m.AutoDegradedSet = degraded, true
	n.modes[id] = m
	n.mu.Unlock()
	if n.state != nil {
		n.state.update(id, func(st *sessionState) bool {
			if st.AutoDegraded == degraded {
				return false
			}
			st.AutoDegraded = degraded
			return true
		})
	}
}

// autoDegradedOf reports whether session id is currently marked as degraded from "auto" to bypassPermissions.
func (n *Node) autoDegradedOf(id string) bool {
	if id == "" {
		return false
	}
	n.mu.Lock()
	m, ok := n.modes[id]
	n.mu.Unlock()
	if ok && m.AutoDegradedSet {
		return m.AutoDegraded
	}
	if n.state != nil {
		if st, found := n.state.get(id); found {
			return st.AutoDegraded
		}
	}
	return false
}

// runtimeModeAck is the permission mode a runtime confirmed it applies to one of its assistant conversations (a
// session.modes or session.send it answered without error, a plan approval it reported), and the runtime connection
// that confirmed it. The zero value confirms nothing: a switch or a turn that may change the mode clears it until the
// runtime answers, and a failure leaves it clear (#25843).
type runtimeModeAck struct {
	mode string
	host *runtimeConn
}

// setRuntimeModeAck records what runtime h confirmed for conversation id; mode "" clears it.
func (n *Node) setRuntimeModeAck(id string, h *runtimeConn, mode string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.modes == nil {
		n.modes = map[string]sessionModes{}
	}
	m := n.modes[id]
	m.ack = runtimeModeAck{}
	if mode != "" && h != nil {
		m.ack = runtimeModeAck{mode: mode, host: h}
	}
	n.modes[id] = m
}

// runtimeModeAckOf is what a runtime last confirmed for conversation id (setRuntimeModeAck).
func (n *Node) runtimeModeAckOf(id string) runtimeModeAck {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.modes[id].ack
}

func (n *Node) noteModes(id, mode, effort string) {
	now := time.Now()
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.modes == nil {
		n.modes = map[string]sessionModes{}
	}
	m := n.modes[id]
	if mode != "" {
		m.Mode, m.ModeAt = mode, now
	}
	if effort != "" {
		m.Effort, m.EffortAt = effort, now
	}
	n.modes[id] = m
}

// persistModes keeps an assistant conversation's mode / effort in its session state (the hub's Postgres), so they
// outlive the node. The optional explicit flag marks a deliberate mode choice without a second state write.
func (n *Node) persistModes(id, mode, effort string, explicit ...bool) {
	n.persistModesIn(id, "", mode, effort, explicit...)
}

func (n *Node) persistModesIn(id, cwd, mode, effort string, explicit ...bool) {
	n.writeModes(id, cwd, mode, effort, len(explicit) > 0 && explicit[0], false)
}

// persistModesWithModelEffort is persistModesIn that also makes effort the session's ModelEffort, the effort its next
// start runs with (#27730), in the same state write: one change of modes is one write.
func (n *Node) persistModesWithModelEffort(id, cwd, mode, effort string, explicit bool) {
	n.writeModes(id, cwd, mode, effort, explicit, true)
}

func (n *Node) writeModes(id, cwd, mode, effort string, explicit, modelEffort bool) {
	if n.state == nil || id == "" || (mode == "" && effort == "") {
		return
	}
	markExplicit := explicit && mode != ""
	if cwd == "" {
		if _, ok := n.state.get(id); !ok {
			cwd = n.sessionCwd(id)
		}
	}
	n.state.updateOrCreate(id, sessionState{Cwd: cwd}, func(st *sessionState) bool {
		changed := false
		if st.Cwd == "" && cwd != "" {
			st.Cwd, changed = cwd, true
		}
		if mode != "" && st.AppMode != mode {
			st.AppMode, changed = mode, true
		}
		if markExplicit && !st.AppModeExplicit {
			st.AppModeExplicit, changed = true, true
		}
		if effort != "" && st.AppEffort != effort {
			st.AppEffort, changed = effort, true
		}
		if modelEffort && effort != "" && st.ModelEffort != effort {
			st.ModelEffort, changed = effort, true
		}
		return changed
	})
}

// claudeResumeRecord: st is a terminal Claude Agent's record whose AppMode is the explicit mode it resumes in
// (backfillMode, #18250), or an external stopped Claude session that saved a next-start mode pick.
func claudeResumeRecord(st sessionState) bool {
	return st.AppModeExplicit && ((st.Pane != "" && st.Launcher != "" && launcherAgentType(st.Launcher) == "claude") || (st.ExternalResume && st.Launcher == ""))
}

// currentModes is the session's mode and effort: from its transcript, or what the app set since.
func (n *Node) currentModes(id string, m quickMeta) (mode, effort string) {
	return n.currentModesWithEffort(id, m, "", time.Time{})
}

func (n *Node) currentModesWithEffort(id string, m quickMeta, confirmed string, observedAt time.Time) (mode, effort string) {
	mode, effort = m.mode, m.effort
	if mode != "" && !slices.Contains(permissionModes, mode) && (m.sandbox != "" || n.isAssistantSession(id)) {
		mode = modeFromCodex(mode, m.sandbox) // Codex rollouts record the approval policy and sandbox for both session routes
	}
	// An assistant conversation's mode and effort set from the app (persisted, persistModes) win over its transcript:
	// only the node changes them, and a transcript keeps recording the mode it was started in until the next prompt.
	if n.state != nil {
		if st, ok := n.state.get(id); ok {
			// A terminal Claude Agent's AppMode is only its resume mode (backfillMode, #18250): what its transcript
			// records since is newer, unless an explicit mode pick was recorded after the transcript's last entry
			// (for example switching a stopped session's permission mode to apply on next Resume).
			if st.AppMode != "" && (mode == "" || !claudeResumeRecord(st) || n.isAssistantSession(id) || (st.AppModeAt > 0 && time.Unix(0, st.AppModeAt).After(m.modeAt))) {
				mode = st.AppMode
			}
			if st.AppEffort != "" {
				effort = st.AppEffort
			}
		}
	}
	n.mu.Lock()
	set, ok := n.modes[id]
	n.mu.Unlock()
	if ok {
		if set.Mode != "" && set.ModeAt.After(m.modeAt) {
			mode = set.Mode
		}
		if set.Effort != "" && set.EffortAt.After(m.effortAt) {
			effort, m.effortAt = set.Effort, set.EffortAt
		}
	}
	if observedAt.After(m.effortAt) {
		effort = confirmed
	}
	return mode, effort
}

// modeFromCodex reads the app's mode back from what an assistant's Codex turn ran with (codexPolicy in reverse), so
// it survives a node restart. acceptEdits runs like default and reads back as default.
func modeFromCodex(approval, sandbox string) string {
	// Older assistant turns used node-approved untrusted requests for full access and read-only plan mode.
	if approval == "untrusted" && sandbox == "danger-full-access" {
		return proto.ModeBypass
	}
	if approval == "untrusted" && sandbox == "read-only" {
		return proto.ModePlan
	}
	for _, mode := range []string{"default", "auto", "plan", proto.ModeBypass} {
		if a, s := codexPolicy(mode); a == approval && s == sandbox {
			return mode
		}
	}
	return ""
}

// modesOf is currentModes for a session id, reading its transcript meta when there is one.
func (n *Node) modesOf(id string) (mode, effort string) {
	var m quickMeta
	if p := n.transcriptPath(id); p != "" {
		if st, err := os.Stat(p); err == nil {
			m = n.meta(p, st)
		}
	}
	n.mu.Lock()
	a := n.agents[id]
	n.mu.Unlock()
	if a.Agent == "claude" && a.PaneID != "" {
		_, confirmed := n.switches().terminalEfforts(id)
		if confirmed.pane == a.PaneID {
			return n.currentModesWithEffort(id, m, confirmed.value, confirmed.at)
		}
		return n.currentModes(id, m)
	}
	if observed, pid := n.ccPlugins.observedEffort(id); pid != 0 {
		if c, ok := n.outsideClaude(id); ok && c.pid == pid && n.outsideSource(c) == proto.SourceClaudeDesktop {
			return n.currentModesWithEffort(id, m, observed.Level, time.UnixMilli(observed.AtMS))
		}
	}
	return n.currentModes(id, m)
}

// setModes changes a running session's permission mode and / or effort level ("" leaves one as it is).
func (n *Node) setModes(ctx context.Context, id, mode, effort string) error {
	return n.updateModes(ctx, id, mode, effort, nil, nil, nil)
}

func (n *Node) updateModes(ctx context.Context, id, mode, effort string, pending, changed *bool, appliedKind *string) error {
	markChanged := func() {
		if changed != nil {
			*changed = true
		}
	}
	if mode == "" && effort == "" {
		return nil
	}
	if err := n.awaitStateLoaded(ctx); err != nil {
		return err
	}
	isGuest, isRoom, guestKind, guestTools, guestCwd := n.guestSessionInfo(id, "")
	if isGuest {
		if strings.Contains(id, subagentSep) {
			return fmt.Errorf("guest subagent sessions do not support mode changes")
		}
		if checkGuestToolsForKind(guestKind, guestTools) != nil {
			if isRoom {
				return errRoomRecord
			}
			return errGuestAgent
		}
		if mode != "" && mode != proto.ModeDefault {
			return fmt.Errorf("guest sessions only support default permission mode")
		}
	}
	if !n.isAssistantSession(id) && !isGuest {
		if err := n.switchingRefusal(id); err != nil { // a launcher switch, maybe on the last connection's Node
			return err
		}
		// A Codex thread on its app-server takes Codex's efforts, checked against its model (codex_effort.go).
		if c, t, ok := n.codexEffortThread(id); ok {
			if mode != "" {
				return refusal(proto.CodeModesUnsupported, "Codex 的会话在手机上只能改思考强度和模型，权限模式要在电脑上改", map[string]any{"delivered": "none"})
			}
			if effort == "" {
				return nil
			}
			if err := n.setCodexEffort(ctx, id, c, t, effort); err != nil {
				return err
			}
			markChanged()
			return nil
		}
	}
	if n.isAssistantSession(id) || isGuest {
		if err := n.validAssistantSessionModes(ctx, id, mode, effort); err != nil {
			return err
		}
		isInbox := n.assistantOrigin(id) == originInbox && !isGuest
		if isInbox && mode == proto.ModePlan && n.conversationAgent(id) == traexAgent {
			return refusal(proto.CodeModesUnsupported, "TRAE CLI Inbox does not support plan mode", map[string]any{"delivered": "none"})
		}
		if isInbox && (mode == proto.ModePlan || mode == "auto") && (n.runtimeAssistant(id) || n.conversationAgent(id) == agyAgent) {
			return fmt.Errorf("Antigravity Inbox does not support %s mode", mode)
		}
		n.mu.Lock()
		p := n.processes.Session(id)
		n.mu.Unlock()
		if p != nil && p.alive() && p.agent == "claude" {
			p.settingsMu.Lock()
			defer p.settingsMu.Unlock()
			p.mu.Lock()
			effortRestart := p.effortNeedsRestartLocked(effort) // an interactive process's effort (assistant_tui.go)
			p.mu.Unlock()
			if effortRestart && !p.needsRestartFor(mode) {
				n.noteModes(id, mode, effort)
				n.persistModesWithModelEffort(id, "", mode, effort, true)
				n.stopIdleForModeRestart(id, p)
				n.notifySessions()
				markChanged()
				return nil // an active one restarts with it at the next idle message
			}
			if p.needsRestartFor(mode) {
				// bypassPermissions requires a new process, as does any mode for interactive Claude Code. Record the
				// choice while holding the same lock as ordinary changes, so an older ACK cannot overwrite it.
				n.noteModes(id, mode, "")
				n.persistModes(id, mode, "", true)
				p.mu.Lock()
				tui := p.tui && p.tuiNote == ""
				p.mu.Unlock()
				stopped, replaced := n.stopIdleForModeRestart(id, p)
				if stopped || replaced || tui {
					n.noteModes(id, "", effort)
					n.persistModesWithModelEffort(id, "", "", effort, false)
					n.notifySessions()
					markChanged()
					return nil // an active or replaced process restarts with it at the next idle message
				}
				mode = "" // Keep the active turn; the next idle message restarts it in bypass mode.
			}
			if err := n.applyAssistantModes(ctx, p, mode, effort); err != nil {
				return err
			}
			markChanged()
			return nil
		}
		requestedMode := mode
		autoDegraded := false
		if n.runtimeAssistant(id) || (isGuest && (runtimeSessionID(id) || (n.runtimes != nil && n.runtimes.ownerOf(id) != nil))) {
			h, label, _ := n.runtimes.belongs(id)
			if (isInbox || isGuest) && h == nil {
				var st sessionState
				if n.state != nil {
					st, _ = n.state.get(id)
				}
				if label == "" {
					label = st.Launcher
				}
				return errRuntimeAway(label)
			}
			if h != nil {
				if isGuest && !n.runtimeSupportsGuest(h) {
					return errGuestAgent
				}
				if isInbox && !n.runtimeSupportsInbox(h) {
					return refusal(
						proto.CodeLauncherIncompatible,
						i18n.T(i18n.From(ctx), "rpc-errors.inbox_launcher_unsupported"),
						map[string]any{"retryable": false, "reason": "inbox_launcher_unsupported"},
					)
				}
				var st sessionState
				if n.state != nil {
					st, _ = n.state.get(id)
				}
				if isGuest {
					if err := n.validateGuestRuntimePolicy(isRoom, guestKind, guestTools, guestCwd); err != nil {
						return err
					}
					guestKind = guestRuntimeKind(guestKind)
				}
				cwd := guestCwd
				if !isGuest {
					cwd = n.runtimeAssistantCwd(id, "", st)
				}
				sendMode := mode
				if isGuest {
					sendMode = proto.ModeDefault
				}
				params := map[string]any{"session_id": id, "permission_mode": sendMode, "effort": effort, "assistant": true}
				if isGuest {
					if env := n.guestEnvForRuntime(h); env != nil {
						params["env"] = env
					}
				} else if env := n.assistantEnvForRuntime(h, cwd, id); env != nil {
					params["env"] = env
				}
				if h.agent() == agyAgent && st.Launcher != "" {
					ch, err := n.agyChannelForRuntime(ctx, h, st.Launcher)
					if err != nil {
						return err
					}
					if ch != nil {
						params["channel"] = ch
					}
				}
				if isInbox {
					modeToken := randHex(16)
					pendingOrigin := n.runtimes.beginOriginStart(h, modeToken, originInbox, st.Launcher, cwd, id)
					defer n.runtimes.abortOriginStart(pendingOrigin)
					params["origin"] = originInbox
					params["origin_token"] = modeToken
					params["inbox_policy"] = n.inboxRuntimePolicy(cwd)
				}
				var pendingGuest *pendingGuestStart
				if isGuest {
					modeGuestToken := randHex(16)
					pendingGuest = n.runtimes.beginGuestStart(h, modeGuestToken, guestKind, guestTools, st.Launcher, cwd, st.GuestRoomID, id)
					defer n.runtimes.abortGuestStart(pendingGuest)
					params["guest_policy"] = guestRuntimePolicy{
						Kind:              guestKind,
						Tools:             slices.Clone(guestTools),
						Cwd:               cwd,
						StripBuiltinTools: true,
						IsolateOwnerSetup: true,
					}
					params["guest_token"] = modeGuestToken
				}
				var res struct {
					PermissionMode string `json:"permission_mode"`
				}
				if mode != "" {
					n.setRuntimeModeAck(id, h, "") // a switch in flight confirms nothing until the runtime answers (#25843)
				}
				cctx, cancel := context.WithTimeout(ctx, runtimeSendCallTimeout(h))
				err := h.peer.Call(cctx, "session.modes", params, &res)
				cancel()
				if err != nil && !isInbox && !isGuest && mode == "auto" && h.agent() == agyAgent && isAgyAutoModeUnavailableErr(err) {
					params["permission_mode"] = proto.ModeBypass
					rctx, rcancel := context.WithTimeout(ctx, runtimeSendCallTimeout(h))
					err = h.peer.Call(rctx, "session.modes", params, &res)
					if err == nil && res.PermissionMode == "" {
						res.PermissionMode = proto.ModeBypass
					}
					rcancel()
				}
				if isGuest && err != nil {
					if attestedID, ok := n.runtimes.abortGuestStartIfUnattested(pendingGuest); ok && attestedID != "" {
						n.closeUnattestedRuntimeSession(ctx, h, attestedID)
					}
					return err
				}
				if isInbox && err != nil {
					return err
				}
				if err == nil && isGuest && res.PermissionMode != "" && res.PermissionMode != proto.ModeDefault {
					n.state.revokeGuest(id, guestKind)
					n.closeUnattestedRuntimeSession(ctx, h, id)
					return errors.New("guest runtime session escalated permission mode")
				}
				if err == nil && res.PermissionMode != "" && res.PermissionMode != mode && slices.Contains(permissionModes, res.PermissionMode) {
					if isInbox && (res.PermissionMode == "auto" || res.PermissionMode == proto.ModePlan || (requestedMode != proto.ModeBypass && res.PermissionMode == proto.ModeBypass)) {
						res.PermissionMode = ""
					}
				}
				if err == nil && res.PermissionMode != "" && res.PermissionMode != mode && slices.Contains(permissionModes, res.PermissionMode) {
					if !isInbox && !isGuest && requestedMode == "auto" && res.PermissionMode == proto.ModeBypass {
						autoDegraded = true
					}
					mode = res.PermissionMode
				}
				if err == nil && mode != "" {
					h.clearPendingPlanMode(id)
					if !isGuest {
						n.setRuntimeModeAck(id, h, mode) // what the runtime answered it applies (#25843)
					}
				}
			}
		}
		n.noteModes(id, mode, effort)
		n.persistModesWithModelEffort(id, "", mode, effort, true)
		if autoDegraded {
			n.setAutoDegraded(id, true)
		} else if requestedMode != "" {
			n.setAutoDegraded(id, false)
		}
		if effort != "" && p != nil && p.alive() {
			n.setProcModelEffort(p, effort, false)
		}
		n.notifySessions()
		markChanged()
		return nil
	}
	if err := validModes(mode, effort); err != nil {
		return err
	}
	if n.codexPath(id) != "" || n.traexPath(id) != "" { // not driven through an app-server: no way to set either
		return refusal(proto.CodeModesUnsupported, "Codex / TRAE CLI 的会话不支持在手机上改权限模式和思考强度", map[string]any{"delivered": "none"})
	}
	if mode == "" && effort != "" {
		if handled, err := n.ccPluginSetSettings(ctx, id, "", effort); handled {
			if err != nil {
				return err
			}
			n.noteModes(id, "", effort)
			n.notifySessions()
			markChanged()
			return nil
		}
	}
	applied := false
	if mode != "" {
		// Allow All for a claude that has no bypass flag: no key reaches it, so it is restarted in it once its turn is
		// over (mode_restart.go, #6476). Any other pick drops such a restart that waits.
		if mode == proto.ModeBypass {
			canBypass, procKnown := n.canBypassKnown(nil, id)
			if !canBypass {
				if restartErr := n.restartable(ctx, id); restartErr == nil {
					if !procKnown {
						canBypass, procKnown = n.canBypassKnown(ctx, id)
					}
					if !canBypass {
						if err := n.queueModeRestart(ctx, id, mode); err != nil {
							if errors.Is(err, errRestartProcessUnknown) {
								if pane, pErr := n.paneFor(ctx, id); pErr == nil && n.paneProcessStopped(ctx, id, pane) {
									if saved, changedAny, saveErr := n.saveStoppedClaudeSettings(ctx, id, "", mode, effort); saveErr != nil {
										return saveErr
									} else if saved {
										if appliedKind != nil {
											*appliedKind = "resume"
										}
										if changedAny {
											markChanged()
										}
										return nil
									}
								}
							}
							return err
						}
						applied = true
						mode = ""
						if effort == "" {
							markChanged()
							return nil
						}
					}
				} else {
					var re *rpc.Error
					switch {
					case errors.As(restartErr, &re) && re.Code == proto.CodeModesOnComputer:
						return restartErr
					case errors.As(restartErr, &re) && re.Code == proto.CodeModesNotRunning:
						// Not running: fall through so stopped-session handling below can save for resume or refuse with modes_not_running.
					case procKnown:
						// We confirmed the running claude process has no bypass flag and cannot be restarted automatically;
						// do not press shift+tab blindly through the cycle.
						return refusal(proto.CodeModesBypassUnavailable, "「全部放行」只能在新开 Agent 时选，运行中切不过去", map[string]any{"delivered": "none"})
					}
				}
			}
		} else {
			if n.dropModeRestart(id, mode) {
				applied = true
			}
		}
	}
	if effort != "" {
		unlock, err := n.inputTurn(ctx, id)
		if err != nil {
			if applied {
				return partialModesErr(err)
			}
			return err
		}
		defer unlock()
	}
	unlockModes := n.switches().modesInput.Take(id)
	defer unlockModes()
	pane, err := n.paneFor(ctx, id)
	if err != nil {
		if !applied {
			if saved, changedAny, saveErr := n.saveStoppedClaudeSettings(ctx, id, "", mode, effort); saveErr != nil {
				return saveErr
			} else if saved {
				if appliedKind != nil {
					*appliedKind = "resume"
				}
				if changedAny {
					markChanged()
				}
				return nil
			}
		}
		if applied {
			return partialModesErr(n.noPaneForModes(id))
		}
		return n.noPaneForModes(id)
	}
	if !applied && n.paneProcessStopped(ctx, id, pane) {
		if saved, changedAny, saveErr := n.saveStoppedClaudeSettings(ctx, id, "", mode, effort); saveErr != nil {
			return saveErr
		} else if saved {
			if appliedKind != nil {
				*appliedKind = "resume"
			}
			if changedAny {
				markChanged()
			}
			return nil
		}
	}
	if mode != "" {
		stopDriving := n.driveModes(id)
		modeChanged, err := n.tuiSetMode(ctx, id, pane, mode)
		stopDriving()
		if err != nil {
			if applied || modeChanged {
				return partialModesErr(err)
			}
			return err
		}
		n.noteModes(id, mode, "")
		n.followClaudeResumeMode(id, mode, true) // a herdr restore resumes it in the owner's pick (#18250)
		if modeChanged {
			applied = true
		}
	}
	if effort != "" {
		if c, ok := n.outsideClaude(id); ok && (c.Status == "busy" || c.Status == "waiting") {
			err := refusal("agent_busy", "Agent 正在工作，这一轮结束后再改思考强度", map[string]any{"delivered": "none"})
			if c.Status == "waiting" { // a dialog holds it, not a turn (as a send to it is refused)
				err = refusal(screen.DialogOpen, dialogMessage, map[string]any{"delivered": "none"})
			}
			if applied {
				return partialModesErr(err)
			}
			return err
		}
		if err := n.setTerminalEffort(ctx, id, pane, effort, pending); err != nil {
			if applied {
				return partialModesErr(err)
			}
			return err
		}
		applied = true
	}
	if applied {
		markChanged()
	}
	n.notifySessions()
	return nil
}

// saveStoppedClaudeMode records a permission mode pick on a stopped Claude Code terminal session so
// it takes effect on its next Resume.
func (n *Node) saveStoppedClaudeMode(ctx context.Context, id, mode string) (saved, changed bool, err error) {
	return n.saveStoppedClaudeSettings(ctx, id, "", mode, "")
}

func (n *Node) stoppedClaudeLauncherOK(launcher string) bool {
	if launcher == "" {
		return true
	}
	if isDesktopLauncher(launcher) {
		return false
	}
	if h, _ := n.startRuntime(launcher); h != nil {
		return false
	}
	if l, ok := n.managedLauncher(launcher); ok {
		a := l.AgentType()
		return a == "" || a == "claude"
	}
	return launcherAgentType(launcher) == "claude"
}

// saveStoppedClaudeSettings records permission_mode, model, and/or effort picks on a stopped Claude Code
// terminal session (either Persona-started or discovered from a Claude transcript on disk) so they take
// effect on its next Resume or send-triggered start.
func (n *Node) saveStoppedClaudeSettings(ctx context.Context, id, model, mode, effort string) (saved, changed bool, err error) {
	model = strings.TrimSpace(model)
	if !validID(id) || (model == "" && mode == "" && effort == "") || n.isAssistantSession(id) || n.runtimeAssistant(id) {
		return false, false, nil
	}
	if isGuest, _, _, _, _ := n.guestSessionInfo(id, ""); isGuest {
		return false, false, nil
	}
	if _, outside := n.outsideClaude(id); outside {
		return false, false, nil
	}
	if n.externalCodex(id) || n.codexPath(id) != "" || n.traexPath(id) != "" {
		return false, false, nil
	}
	if h, _, known := n.runtimes.belongs(id); h != nil || known {
		return false, false, nil
	}
	if err := n.switchingRefusal(id); err != nil {
		return false, false, err
	}
	if n.state == nil {
		return false, false, nil
	}
	if err := n.awaitStateLoaded(ctx); err != nil {
		return false, false, err
	}
	if n.isAssistantSession(id) || n.runtimeAssistant(id) {
		return false, false, nil
	}
	if isGuest, _, _, _, _ := n.guestSessionInfo(id, ""); isGuest {
		return false, false, nil
	}
	st, had := n.state.get(id)
	if had {
		if !n.stoppedClaudeLauncherOK(st.Launcher) {
			return false, false, nil
		}
		if st.Launcher == "" && n.transcriptPath(id) == "" {
			return false, false, nil
		}
	} else {
		if n.transcriptPath(id) == "" {
			return false, false, nil
		}
	}
	if mode != "" || effort != "" {
		if err := validModes(mode, effort); err != nil {
			return false, false, err
		}
	}
	storedModel := ""
	if model != "" {
		if _, err := modelCommand(model); err != nil {
			return false, false, err
		}
		if !isDefaultAlias(model) {
			if had && st.Launcher != "" {
				resolved, err := n.resolveClaudeModelArg(ctx, st.Launcher, model)
				if err != nil {
					return false, false, err
				}
				if resolved != "" {
					if _, err := modelCommand(resolved); err != nil {
						return false, false, err
					}
					storedModel = resolved
				}
			} else {
				storedModel = model
			}
		}
	}
	prevMode, prevEffort := n.modesOf(id)
	prevModel := st.Model
	if picked := n.pickedModel(id); picked != "" {
		prevModel = picked
	}
	now := time.Now().UnixNano()
	mutate := func(v *sessionState) bool {
		if mode != "" {
			v.AppMode, v.AppModeExplicit, v.AppModeAt = mode, true, now
		}
		if effort != "" {
			v.AppEffort, v.ModelEffort = effort, effort
		}
		if model != "" {
			v.Model, v.ModelFingerprint = storedModel, ""
		}
		return true
	}
	if had {
		if !n.state.update(id, mutate) {
			return false, false, nil
		}
	} else {
		cwd := n.sessionCwd(id)
		if cwd == "" {
			if p := n.transcriptPath(id); p != "" {
				if fi, statErr := os.Stat(p); statErr == nil {
					cwd = n.meta(p, fi).cwd
				}
			}
		}
		n.state.updateOrCreate(id, sessionState{Cwd: cwd, ExternalResume: true}, mutate)
	}
	n.switches().setRestart(id, "", time.Time{}, 0, "")
	if mode != "" || effort != "" {
		n.noteModes(id, mode, effort)
	}
	if model != "" {
		if storedModel == "" {
			n.mu.Lock()
			if m, ok := n.modes[id]; ok {
				m.Model, m.Awaited = nil, nil
				n.modes[id] = m
			}
			n.mu.Unlock()
		} else {
			n.noteModel(id, storedModel, n.transcriptModel(id))
		}
	}
	if mode != "" && had {
		n.followClaudeResumeMode(id, mode, true)
	}
	forgetOfflineScan()
	n.notifySessions()
	changedAny := (mode != "" && mode != prevMode) || (effort != "" && effort != prevEffort) || (model != "" && storedModel != prevModel)
	n.logf("session %s: not running; recorded mode=%q effort=%q model=%q to apply on next start", id, mode, effort, model)
	return true, changedAny, nil
}

// partialModesErr preserves an error's code and details while marking delivered="unknown", partial=true and
// retryable=false (with a partial-change summary) when an earlier change in the same session.modes request (model,
// launcher cancellation or permission mode) already took effect, so clients reconcile current settings while
// client_ops records the partial request as "unknown" instead of "failed".
func partialModesErr(err error) error {
	if err == nil {
		return nil
	}
	var re *rpc.Error
	code := ""
	origMsg := err.Error()
	var data map[string]any
	if errors.As(err, &re) {
		code = re.Code
		origMsg = re.Message
		if len(re.Data) > 0 {
			_ = json.Unmarshal(re.Data, &data)
		}
	}
	if data == nil {
		data = map[string]any{}
	}
	data["delivered"] = deliveredUnknown
	data["partial"] = true
	data["retryable"] = false
	partialKey := "rpc-errors.modes_partial_failed"
	switch code {
	case notDelivered:
		if reason, _ := data["reason"].(string); reason == "terminal_finished" {
			partialKey = "rpc-errors.modes_partial_terminal_finished"
		} else {
			partialKey = "rpc-errors.modes_partial_not_delivered"
		}
	case screen.DialogOpen:
		partialKey = "rpc-errors.modes_partial_dialog_open"
	case proto.CodeModesBypassUnavailable:
		partialKey = "rpc-errors.modes_bypass_unavailable"
	}
	if _, hasDetail := data["detail"]; !hasDetail && origMsg != "" {
		data["detail"] = origMsg
	}
	msg := i18n.T(i18n.Default, partialKey)
	if code == "" && origMsg != "" {
		msg += "：" + origMsg
	}
	b, _ := json.Marshal(data)
	return &rpc.Error{Code: code, Message: msg, Data: b}
}

// noPaneForModes is the refusal of a mode, effort, model or ultracode change for a session with no pane to drive. A
// Claude running in Claude's desktop app or a terminal Persona does not drive is told to change it there: its peer
// inbox carries messages only and a message never gives it a pane, so "send a message first" would not help (#1843).
func (n *Node) noPaneForModes(id string) error {
	if _, outside := n.outsideClaude(id); outside {
		return refusal(proto.CodeModesOnComputer, i18n.T(i18n.Default, "rpc-errors.modes_on_computer"), nil)
	}
	return refusal(proto.CodeModesNotRunning, i18n.T(i18n.Default, "rpc-errors.modes_not_running"), nil)
}

// tuiFooterLines returns the lines under a real input box's bottom rule, or nil when no composer is visible. Two
// rules alone are not enough: question and permission dialogs draw them too, and their hints are not permission modes.
func tuiFooterLines(text string) []string {
	if screen.ParseDialog(text) != nil {
		return nil
	}
	lines := strings.Split(text, "\n")
	var rules []int
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "──") {
			rules = append(rules, i)
		}
	}
	for r := len(rules) - 1; r >= 1; r-- {
		end := rules[r]
		start := rules[r-1]
		if start+1 >= end {
			continue
		}
		prompt := strings.TrimSpace(lines[start+1])
		if strings.HasPrefix(prompt, "❯") || strings.HasPrefix(prompt, "!") {
			return lines[end+1:]
		}
	}
	return nil
}

// tuiComposerVisible reports whether the input box's bottom rule is visible, even when a draft or dialog hides the
// idle hint that would identify a specific mode.
func tuiComposerVisible(screen string) bool {
	return tuiFooterLines(screen) != nil
}

// tuiPromptingScreen reports a visible composer without a recognized bypass or plan mode. Other screens, including a
// status panel that exposes no current mode, do not override transcript evidence.
func tuiPromptingScreen(text string) bool {
	return tuiComposerVisible(text)
}

// tuiMode reads the permission mode off the TUI's footer: the lines under the input box's bottom rule.
func tuiMode(screen string) string {
	footer := tuiFooterLines(screen)
	if len(footer) == 0 {
		return ""
	}
	for _, l := range footer {
		switch {
		case strings.Contains(l, "accept edits on"):
			return "acceptEdits"
		case strings.Contains(l, "plan mode on"):
			return "plan"
		case strings.Contains(l, "auto mode on"):
			return "auto"
		case strings.Contains(l, "don't ask"):
			return "dontAsk"
		case strings.Contains(l, "bypass permissions on"):
			return "bypassPermissions"
		}
	}
	for _, l := range footer {
		if strings.Contains(l, "manual mode on") || strings.Contains(l, "? for shortcuts") || strings.Contains(l, "← for agents") {
			return "default"
		}
	}
	return ""
}

// tuiSetMode presses shift+tab until the footer shows the wanted mode, reporting whether any key was pressed.
func (n *Node) tuiSetMode(ctx context.Context, id, pane, mode string) (bool, error) {
	changed := false
	for range len(tuiModeCycle) + 1 {
		text, err := n.readPane(ctx, pane, "visible", 60)
		if err != nil {
			if herdr.IsPaneNotFound(err) || errors.Is(err, errTerminalFinished) || errors.Is(err, host.ErrNotRunning) {
				return changed, n.noPaneForModes(id)
			}
			return changed, err
		}
		cur := tuiMode(text)
		if cur == mode {
			return changed, nil
		}
		if cur == "" {
			if screen.ParseDialog(text) != nil || screen.Choosing(text) {
				data := map[string]any{"delivered": "none"}
				if head := screen.DialogHead(text); head != "" {
					data["dialog"] = head
				}
				return changed, refusal(screen.DialogOpen, "终端里没看到 Claude Code 的输入框（可能有对话框挡着）", data)
			}
			return changed, refusal(proto.CodeModesNoComposer, "终端里没看到 Claude Code 的输入框（可能有对话框挡着）", map[string]any{"delivered": "none", "retryable": true})
		}
		if err := n.sendKeys(ctx, pane, "shift+tab"); err != nil {
			if herdr.IsPaneNotFound(err) || errors.Is(err, errTerminalFinished) || errors.Is(err, host.ErrNotRunning) {
				return changed, n.noPaneForModes(id)
			}
			if r := deliveryRefusal(err); r != nil {
				return changed, r
			}
			return changed, err
		}
		changed = true
		time.Sleep(350 * time.Millisecond)
	}
	if mode == proto.ModeBypass {
		return changed, refusal(proto.CodeModesBypassUnavailable, "「全部放行」只能在新开 Agent 时选，运行中切不过去", map[string]any{"delivered": "none"})
	}
	return changed, refusal(proto.CodeModesTUIFailed, fmt.Sprintf("切换权限模式没成功：终端里循环一圈也没出现 %s", mode), map[string]any{"mode": mode, "retryable": true})
}

// tuiPromptEmpty reports whether nothing is typed in the TUI's input box (the hint text on a fresh session counts as
// empty), so the /effort command is not appended to someone's draft.
func tuiPromptEmpty(screen string) bool {
	text, ok := tuiPromptText(screen)
	return ok && promptTextEmpty(text)
}

// promptTextEmpty: the box's text (tuiPromptText) is nothing typed: no text, or the new-session tip.
func promptTextEmpty(text string) bool { return text == "" || strings.HasPrefix(text, `Try "`) }

// tuiPromptText is the text of the last `❯` row of a plain screen, with the rows under it when a rule closes them (the
// box's bottom rule: a draft that wraps or has several lines), trimmed; ok is false when no row starts with `❯`.
func tuiPromptText(screen string) (string, bool) {
	lines := strings.Split(screen, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		rest, ok := strings.CutPrefix(strings.TrimSpace(lines[i]), "❯")
		if !ok {
			continue
		}
		rows := []string{strings.TrimSpace(rest)}
		for j, l := range lines[i+1:] {
			if strings.HasPrefix(strings.TrimSpace(l), "──") {
				for _, r := range lines[i+1 : i+1+j] {
					rows = append(rows, strings.TrimSpace(r))
				}
				break
			}
		}
		return strings.TrimSpace(strings.Join(rows, "\n")), true
	}
	return "", false
}

// boxState is Claude's input box before a command goes into it.
type boxState struct {
	text  string // the box's text as shown ("" for none)
	draft bool   // nothing may be typed into the box: its text is typed, or may be
	seen  bool   // the box was found on a read with colors (nothing hides it)
	// How a draft was judged: plain, read without colors and not probed (any text counts, Claude's grey suggestion
	// too, and the refusal says so); unclear, the probe could not tell. Neither: seen typed (colors, or the probe).
	plain, unclear bool
}

// claudeBox reads Claude's input box. With colors the grey suggestion and the new-session tip are told from typed
// text by their style. A plain screen (host.PlainScreen: Orca) has no colors: the tip is told apart by its words,
// and any other text, which may be the grey suggestion (Orca's screen read gives the box's text without saying which
// part is grey, orcart.Screen.Draft), is probed when probe is set and the host can (boxprobe.go), else counts as typed.
func (n *Node) claudeBox(ctx context.Context, pane string, probe bool) (boxState, error) {
	if !n.plainScreen(pane) {
		if s, err := n.readPaneANSI(ctx, pane, "visible", 60); err == nil {
			if in := screen.ClaudeInput(s); in.Box {
				return boxState{text: in.Text, draft: in.Draft, seen: true}, nil
			}
		}
	}
	plain, err := n.readPane(ctx, pane, "visible", 60)
	if err != nil {
		return boxState{}, err
	}
	text, _ := tuiPromptText(plain)
	if tuiPromptEmpty(plain) {
		return boxState{text: text}, nil
	}
	if !probe {
		return boxState{text: text, draft: true, plain: true}, nil
	}
	b, _ := n.probedBox(ctx, pane, text)
	return b, nil
}

// probedBox is the state of Claude's box on a plain screen showing text (not empty), told by the box probe where the
// pane's host can probe (probeClaudeBox, whose err it passes on: the box is then unclear).
func (n *Node) probedBox(ctx context.Context, pane, text string) (boxState, error) {
	switch v, probed, err := n.probeClaudeBox(ctx, pane, text); {
	case !probed:
		return boxState{text: text, draft: true, plain: true}, nil
	case err != nil:
		return boxState{text: text, draft: true, unclear: true}, err
	case v == boxSuggestion():
		return boxState{text: text}, nil
	case v == boxDraft():
		return boxState{text: text, draft: true}, nil
	}
	return boxState{text: text, draft: true, unclear: true}, nil
}

// inputDraftRefusal refuses an effort or speed change while the box holds text, the change not made: the text is
// named so the user can find it. Key rpc-errors.<what>_input_draft; _plain when the box was read without colors and
// not probed (Claude's grey suggestion counts too, nothing was typed); unclearBoxRefusal when the probe could not tell.
func inputDraftRefusal(what string, b boxState) error {
	if b.unclear {
		return unclearBoxRefusal(b.text)
	}
	key := "rpc-errors." + what + "_input_draft"
	if b.plain {
		key += "_plain"
	}
	text := clipDraft(b.text)
	return refusal(screen.InputDraft, i18n.T(i18n.Default, key, i18n.Args{"draft": text}), map[string]any{"draft": text})
}

// unclearBoxRefusal refuses a command whose box probe could not tell a draft from Claude's suggestion (boxprobe.go):
// the command was not typed. Same code as a draft (input_draft), with the box's text.
func unclearBoxRefusal(text string) error {
	text = clipDraft(text)
	return refusal(screen.InputDraft, i18n.T(i18n.Default, "rpc-errors.input_box_unclear", i18n.Args{"draft": text}),
		map[string]any{"draft": text})
}

// clipDraft is a box's text as a refusal names it: its first 200 characters.
func clipDraft(text string) string {
	if r := []rune(text); len(r) > 200 {
		return string(r[:200]) + "…"
	}
	return text
}

// tuiSetEffort opens /effort, moves to the requested level and follows the picker's confirmation hints. A picker left
// open on the screen (an earlier change, or one opened at the computer) is closed first; once /effort is typed, every
// way out that leaves the picker on the screen closes it (closeEffortPicker), so it never holds the terminal.
func (n *Node) tuiSetEffort(ctx context.Context, pane, effort string) (err error) {
	box, err := n.claudeBox(ctx, pane, true)
	if err != nil || box.draft && !box.seen {
		// No box seen with colors: a picker left open may hide it. Closed, the box is read again.
		if closed, cerr := n.strayEffortPicker(ctx, pane); cerr != nil {
			return cerr
		} else if closed {
			box, err = n.claudeBox(ctx, pane, true)
		}
	}
	if err != nil {
		return err
	}
	if box.draft {
		return inputDraftRefusal("effort", box)
	}
	if !n.canTypeText(pane) { // a host that types only whole submissions (herdr-core): the command is one
		if err := n.hostPrompt(ctx, pane, "/effort"); err != nil {
			if r := deliveryRefusal(err); r != nil {
				return r
			}
			return err
		}
	} else {
		if err := n.sendText(ctx, pane, "/effort"); err != nil {
			return err
		}
		time.Sleep(300 * time.Millisecond)
		if err := n.sendKeys(ctx, pane, "enter"); err != nil {
			return err
		}
	}
	// From here the picker may be on the screen, or come up late: whatever went wrong, it is not left there.
	pickerGone := false // seen closed after the confirm: what went wrong came after it
	defer func() {
		if err == nil || pickerGone {
			return
		}
		if cerr := n.closeEffortPicker(ctx, pane); cerr != nil {
			n.logf("pane %s: the /effort picker may still be open after %v: %v", pane, err, cerr)
		}
	}()
	var picker string
	var refreshConfirmKey bool
	for range 15 {
		time.Sleep(200 * time.Millisecond)
		if s, err := n.readPane(ctx, pane, "visible", 60); err == nil {
			if picker = effortPicker(s); picker != "" {
				refreshConfirmKey = effortSliderConfirmKey(s) != ""
				break
			}
		}
	}
	if picker == "" {
		_ = n.sendKeys(ctx, pane, "esc") // as before; the picker may still come up, and is watched for below
		return errEffortPickerNotOpen
	}
	if effort == effortAuto {
		if err := n.tuiPickDefaultEffort(ctx, pane); err != nil {
			return err
		}
	} else if err := n.sendKeys(ctx, pane, effortPickerKeys(effort)...); err != nil {
		return err
	}
	time.Sleep(150 * time.Millisecond)
	confirm := "s"
	switch {
	case refreshConfirmKey:
		// The binding can change with the selected level in Claude Code 2.1.330 and later.
		s, err := n.readPane(ctx, pane, "visible", 60)
		if err != nil {
			return err
		}
		confirm = effortSliderConfirmKey(s)
		if confirm == "" {
			return errEffortPickerNotOpen
		}
	case picker == "slider":
		confirm = "enter"
	}
	if err := n.sendKeys(ctx, pane, confirm); err != nil {
		return err
	}
	for range 15 {
		time.Sleep(200 * time.Millisecond)
		s, err := n.readPane(ctx, pane, "visible", 60)
		if err == nil && effortPicker(s) == "" {
			pickerGone = true
			return effortOutcome(s, effort)
		}
	}
	return errEffortPickerStuck
}

// effortPickerKeys moves the /effort picker from wherever it opened to a level: all the way left, then right.
// From the left end (low) one stop right per level; the slider has stops past max (ultracode), so 6 lefts reach low.
func effortPickerKeys(effort string) []string {
	keys := []string{"left", "left", "left", "left", "left", "left"}
	for range slices.Index(effortPickerLevels, effort) {
		keys = append(keys, "right")
	}
	return keys
}

// tuiPickDefaultEffort walks the open /effort picker from the left until its marker is on the model's default level
// (the picker shows effortPickerDefault under it). That is auto for this session, without `/effort auto` clearing
// the saved default for new sessions; it stays at that level if the session later switches models.
func (n *Node) tuiPickDefaultEffort(ctx context.Context, pane string) error {
	if err := n.sendKeys(ctx, pane, effortPickerKeys(effortPickerLevels[0])...); err != nil {
		return err
	}
	for i := range effortPickerLevels {
		if i > 0 {
			if err := n.sendKeys(ctx, pane, "right"); err != nil {
				return err
			}
		}
		time.Sleep(200 * time.Millisecond)
		s, err := n.readPane(ctx, pane, "visible", 60)
		if err != nil {
			return err
		}
		if strings.Contains(s, effortPickerDefault) {
			return nil
		}
	}
	return fmt.Errorf("思考强度的选择器里没找到模型的默认档位（可能被组织设置覆盖了），已取消")
}

// effortPicker says which /effort picker is on screen: "list" and "session-slider" confirm for this session with "s",
// "slider" with Enter; "" is none. Claude Code 2.1.330's slider footer says "s to use this session only" where Enter
// would save the level as the default, and Enter itself says "use this session only" when that is all it does (no
// "s" then). A narrow pane wraps the footer, so it is read with the lines joined.
func effortPicker(screen string) string {
	switch effortSliderConfirmKey(screen) {
	case "s":
		return "session-slider"
	case "enter":
		return "slider"
	}

	flat := strings.Join(strings.Fields(screen), " ")
	switch {
	case strings.Contains(flat, "for this session only"):
		return "list"
	case strings.Contains(flat, "Effort") && strings.Contains(flat, "adjust") && strings.Contains(flat, "Enter to confirm"):
		return "slider"
	}
	return ""
}

var (
	effortSliderTitle  = lazyre.New(`(?m)^[\t ]*Effort[\t ]*\r?$`)
	effortSliderFooter = lazyre.New(`(?i)^←/→ (?:to )?adjust · (?:(s) (?:to )?use this session only · enter (?:to )?save|enter (?:to )?use this session only) · esc(?:ape)? (?:to )?cancel$`)
)

// effortSliderConfirmKey returns the session-only key from the active slider footer introduced in 2.1.330.
// It returns an empty string when the heading or footer is missing. Joining fields handles narrow panes.
func effortSliderConfirmKey(screen string) string {
	start := strings.LastIndex(screen, "←/→")
	if start < 0 || !effortSliderTitle.MatchString(screen[:start]) {
		return ""
	}
	match := effortSliderFooter.FindStringSubmatch(strings.Join(strings.Fields(screen[start:]), " "))
	if match == nil {
		return ""
	}
	if match[1] != "" {
		return "s"
	}
	return "enter"
}

// effortStatus matches Claude's effort indicator above the input box, even if the result text scrolled off.
var effortStatus = lazyre.New(`(?m)^[\t ]*[○◐●◉◈][\t ]+(low|medium|high|xhigh|max)[\t ]+·[\t ]+/effort[\t ]*\r?$`)

// effortOutcome reads what Claude Code printed once the picker closed. An effort set in the environment
// (CLAUDE_CODE_EFFORT_LEVEL: the env block of Claude's settings.json, or a launcher) wins over the session's: say so
// instead of claiming it changed. Auto lands on whichever level is the model's default, so any level counts.
func effortOutcome(screen, effort string) error {
	flat := strings.Join(strings.Fields(screen), " ")
	if i := strings.LastIndex(flat, "CLAUDE_CODE_EFFORT_LEVEL="); i >= 0 {
		v := strings.TrimRight(strings.Fields(flat[i+len("CLAUDE_CODE_EFFORT_LEVEL="):] + " ")[0], ".,;:")
		if v != effort && strings.Contains(flat[i:], "overrides") {
			return fmt.Errorf("这台电脑设了 CLAUDE_CODE_EFFORT_LEVEL=%s（Claude 的 settings.json 的 env 或启动器里），它优先于会话里改的值，要改得先去掉它", v)
		}
	}
	if status := effortStatus.FindStringSubmatch(screen); status != nil && (effort == effortAuto || status[1] == effort) {
		return nil
	}
	if effort == effortAuto {
		if strings.Contains(flat, "effort level to ") {
			return nil
		}
	} else if strings.Contains(flat, "effort level to "+effort) || strings.Contains(flat, "● "+effort+" ") || strings.Contains(flat, "◈ "+effort+" ") {
		return nil
	}
	return fmt.Errorf("思考强度可能没改成 %s，请在终端里确认", effort)
}

// syncAssistantModes applies the settings for a new or resumed process before its next message.
func (n *Node) syncAssistantModes(ctx context.Context, p *assistantProc) error {
	if p.cx != nil {
		return nil // App-server launchers get their settings with each turn (codexPolicy).
	}
	p.settingsMu.Lock()
	defer p.settingsMu.Unlock()
	n = p.ownerOr(n)
	mode, effort := n.modesOf(p.id)
	if isGuest, _, _, _, _ := n.guestSessionInfo(p.id, p.cwd); isGuest {
		p.mu.Lock()
		curMode := p.mode
		p.mu.Unlock()
		if curMode != "" && curMode != proto.ModeDefault {
			mode = proto.ModeDefault
		} else {
			mode = ""
		}
	}
	n.mu.Lock()
	if n.modes[p.id].Effort == effortAuto {
		// The concrete level in the transcript is what auto resolved to, not a new choice.
		effort = effortAuto
	}
	n.mu.Unlock()
	p.mu.Lock()
	if p.model.UseEffort {
		effort = p.model.Effort
		if effort == "" && p.effort != "" && p.effort != effortAuto &&
			(p.model.Exec == nil || p.model.Exec.Spec.Effort == "") {
			// A running Claude process keeps its prior apply_flag_settings effortLevel
			// until cleared back to auto (effortLevel: null). Folded-suffix models carry
			// effort in WireModel (Exec.Spec.Effort != "") and skip wire control.
			effort = effortAuto
		}
	}
	p.mu.Unlock()
	return n.setAssistantModes(ctx, p, mode, effort)
}

// stopIdleForModeRestart stops p only if no operation holds assistantLife and p is still the registered, idle process
// for id. It reports whether p was stopped and whether the process directory[id] already moved on from p.
func (n *Node) stopIdleForModeRestart(id string, p *assistantProc) (stopped, replaced bool) {
	unlock, ok := n.assistantExec().Life().TryTake(id)
	if !ok {
		n.mu.Lock()
		replaced = n.processes.Session(id) != p
		n.mu.Unlock()
		return false, replaced
	}
	defer unlock()
	if n.stopIdleAssistant(id, p) {
		n.forgetCacheWarm(id)
		return true, false
	}
	n.mu.Lock()
	replaced = n.processes.Session(id) != p
	n.mu.Unlock()
	return false, replaced
}

// applyAssistantModes is setAssistantModes for a change made in the app: the list goes out with it at once.
func (n *Node) applyAssistantModes(ctx context.Context, p *assistantProc, mode, effort string) error {
	defer func() { p.ownerOr(n).notifySessions() }()
	return n.setAssistantModes(ctx, p, mode, effort, true)
}

// setAssistantModes commits each field only after Claude acknowledges it. A refused startup setting also
// restores the previously recorded choice, so the next message does not silently retry it. settingsMu is held.
// It pushes no list: the message it runs for (syncAssistantModes) has one pushed once its line is written, and
// building one here held every send up for as long as a list takes on a busy computer.
func (n *Node) setAssistantModes(ctx context.Context, p *assistantProc, mode, effort string, explicit ...bool) error {
	if isGuest, _, _, _, _ := n.guestSessionInfo(p.id, p.cwd); isGuest && mode != "" && mode != proto.ModeDefault {
		return errGuestAgent
	}
	for _, field := range []string{"mode", "effort"} {
		p.mu.Lock()
		want, previous := mode, p.mode
		if field == "effort" {
			want, previous = effort, p.effort
		}
		restart := field == "mode" && p.needsRestartForLocked(want) || field == "effort" && p.effortNeedsRestartLocked(want)
		p.mu.Unlock()
		if want == "" || restart {
			continue
		}
		var err error
		if want != previous {
			req := map[string]any{"subtype": "set_permission_mode", "mode": want}
			if field == "effort" {
				var level any = want
				if want == effortAuto {
					level = nil
				}
				req = map[string]any{"subtype": "apply_flag_settings", "settings": map[string]any{"effortLevel": level}}
			}
			err = p.control(ctx, req)
		}
		if err != nil {
			// Startup may already have recorded both requested values. Restore every field that was not
			// accepted, including an effort request we never reached after a refused mode.
			n.recordAssistantMode(p, field, previous)
			if field == "mode" && effort != "" {
				p.mu.Lock()
				previousEffort := p.effort
				p.mu.Unlock()
				n.recordAssistantMode(p, "effort", previousEffort)
			}
			var refused *rpc.Error
			if !errors.As(err, &refused) {
				// An unconfirmed request might still apply later. Retire this process so a late response
				// cannot leave the conversation running with a setting the client was told had failed.
				var timeout *assistantControlTimeoutError
				if errors.As(err, &timeout) {
					n.logf("assistant %s: control_timeout stage=%s wait_ms=%d", short(p.id), timeout.stage, timeout.wait.Milliseconds())
				}
				p.mu.Lock()
				p.stopReason = err.Error()
				p.mu.Unlock()
				n.logf("assistant %s: control request %s failed after startup elapsed_ms=%d: %v; stopping process from node", short(p.id), field, time.Since(p.born).Milliseconds(), err)
				p.stop()
				message := i18n.T(i18n.Default, "node-assistant-start.stopped_by_node", i18n.Args{"reason": err.Error()})
				return &assistantControlUnconfirmed{error: refusal("assistant_control_failed", message, nil), cause: err}
			}
			return err
		}
		n.recordAssistantMode(p, field, want, field == "mode" && len(explicit) > 0 && explicit[0])
	}
	return nil
}

func (n *Node) recordAssistantMode(p *assistantProc, field, value string, explicit ...bool) {
	if value == "" {
		value = "default"
		if field == "effort" {
			value = effortAuto
		}
	}
	n = p.ownerOr(n)
	if field == "mode" {
		p.mu.Lock()
		p.mode = value
		p.mu.Unlock()
		n.noteModes(p.id, value, "")
		n.persistModesIn(p.id, p.cwd, value, "", explicit...)
	} else {
		n.setProcModelEffort(p, value, true)
		n.noteModes(p.id, "", value)
		n.persistModesWithModelEffort(p.id, p.cwd, "", value, false)
	}
}
