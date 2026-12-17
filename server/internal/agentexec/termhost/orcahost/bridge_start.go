package orcahost

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
)

// Starting an Orca chat from Persona (#17047, docs/integrations/orca.md "Structured sessions"). The bridge offers
// a launcher for each provider Orca runs as a chat and found installed ("orca-claude", "orca-codex"…), on an Orca that
// starts chats (agent.launch's chat surface); none while Orca is not running, and none on a computer whose Orca host is
// off (the bridge does not run there). A provider whose chat Orca refused to open for a missing chat runtime is not
// offered until Orca shows that may have changed (#17684, chatsOffered). A start goes to the deepest local Orca
// worktree holding the folder (a Git repository not in Orca yet is added, as a terminal start adds it), never to an
// unrelated one, and the chat starts at that worktree's root. Its Orca session id is "persona-<the id the hub named>"
// (orcaStartPrefix), so a start the hub asks for again after losing the answer finds the chat it made instead of
// making another.

const (
	// orcaLauncherPrefix starts the name of each of the bridge's launchers; the rest is Orca's provider id.
	orcaLauncherPrefix = "orca-"
	// orcaAgentsMaxAge: the agents Orca found installed are read again at most this often.
	orcaAgentsMaxAge = time.Minute
	// orcaStartKeep: a started chat's row stands until Orca lists the chat, at most this long (its tab shows within
	// orcaTabsPoll); then the book lists it, not running, if Orca never did.
	orcaStartKeep = time.Minute
)

// orcaChatProviders are the providers Orca 1.4.277 runs as chats (its structured agents), in its order.
var orcaChatProviders = []string{"claude", "codex", "grok", "opencode", "opencode2", "omp", "copilot", "cursor", "kimi",
	"kiro", "pi", "antigravity", "hermes", "goose", "aug", "kilo", "mimo-code", "gemini", "droid", "qwen-code", "cline",
	"devin", "codebuddy"}

// orcaSessionIDRe is what Orca takes as a session id.
var orcaSessionIDRe = lazyre.New(`^[A-Za-z0-9_-]{8,128}$`)

// launcherRow is one runtime.launchers row: a chat launcher Orca runs for a provider.
type launcherRow struct {
	Name            string             `json:"name"`
	Agent           string             `json:"agent"`
	DisplayName     string             `json:"display_name"`
	PermissionModes []string           `json:"permission_modes,omitempty"`
	Models          []proto.AgentModel `json:"models,omitempty"`
}

// launchersPush is the runtime.launchers notification envelope.
type launchersPush struct {
	Launchers []launcherRow `json:"launchers"`
}

// startSessionReply is session.start's answer: the started chat's row.
type startSessionReply struct {
	Session *orcawire.SessionRow `json:"session"`
}

// orcaStarted is a chat Persona started that Orca does not list yet: its row, until when it stands.
type orcaStarted struct {
	row   *orcawire.SessionRow
	until time.Time
}

// orcaProviderName is what the apps call a provider: Claude Code and Codex as everywhere, the rest by Orca's name.
func orcaProviderName(agent string) string {
	switch agent {
	case "claude":
		return "Claude Code"
	case "codex":
		return "Codex"
	}
	return firstOf(orcaAgentNames[agent], agent)
}

// installed is the agents Orca found installed (preflight.installedAgents) that it runs as chats on this computer
// (agentSession.agents; every one while that can't be read, as on an Orca without it), read again at most every
// orcaAgentsMaxAge; the last ones while the installed agents can't be read, none from an Orca without the method.
func (b *Bridge) installed(ctx context.Context) []string {
	b.mu.Lock()
	agents, at := b.agents, b.agentsAt
	b.mu.Unlock()
	if !at.IsZero() && time.Since(at) < orcaAgentsMaxAge {
		return agents
	}
	got, err := b.c.InstalledAgents(ctx)
	if err == nil {
		if chats, cerr := b.c.ChatAgents(ctx); cerr == nil {
			got = slices.DeleteFunc(got, func(a string) bool { return !slices.Contains(chats, a) })
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.agentsAt = time.Now()
	switch {
	case err == nil:
		b.agents = got
	case orcaNoMethod(err):
		b.agents = nil
	}
	return b.agents
}

// orcaNoMethod: err is Orca not having the method (an older Orca).
func orcaNoMethod(err error) bool {
	return orcart.IsCode(err, "method_not_found") || orcart.IsCode(err, "method_not_supported")
}

// chatsOffered are the providers of agents (installed) whose chats the bridge offers to start: all but those Orca
// refused to open as a chat for a missing chat runtime (noteNoChat). Orca tells whether it can open one only to streaming
// clients (orcart.ChatAgents), so a refusal is how the bridge learns it, and it offers the provider again when that may
// have changed: Orca shows a chat of it that was not open then, or one of those changes (the person installed the
// runtime from a new chat tab in Orca, as the refusal says, and used it), and every one once Orca is not running (it may
// come back updated, or with the runtime installed). It keeps the open chats (chats) by provider for noteNoChat.
func (b *Bridge) chatsOffered(running bool, agents []string, chats []orcaChat) []string {
	revs := map[string]map[string]int64{}
	for _, c := range chats {
		if revs[c.agent] == nil {
			revs[c.agent] = map[string]int64{}
		}
		revs[c.agent][c.orca] = c.rev
	}
	var again []string
	b.mu.Lock()
	b.openRevs = revs
	if !running {
		b.noChat = nil
	}
	for agent, then := range b.noChat {
		for orca, rev := range revs[agent] {
			if was, ok := then[orca]; !ok || rev > was {
				delete(b.noChat, agent)
				again = append(again, agent)
				break
			}
		}
	}
	offered := slices.DeleteFunc(slices.Clone(agents), func(a string) bool { _, no := b.noChat[a]; return no })
	b.mu.Unlock()
	for _, agent := range again {
		b.logf("orca bridge: Orca shows a %s chat it had not before; its chat launcher is offered again", agent)
	}
	return offered
}

// noteNoChat withdraws the provider's chat launcher: Orca refused to open its chat for a missing chat runtime. The
// chats of it open now are kept, so that a new one, or one of them changing, offers it again (chatsOffered); the next
// refresh pushes the launchers without it, and New Agent's default start stays in a terminal (#17650 routes only to an
// offered launcher).
func (b *Bridge) noteNoChat(agent string) {
	b.mu.Lock()
	if b.noChat == nil {
		b.noChat = map[string]map[string]int64{}
	}
	b.noChat[agent] = maps.Clone(b.openRevs[agent])
	b.mu.Unlock()
	b.logf("orca bridge: Orca can't open %s as a chat here, its chat runtime isn't installed; its chat launcher is withdrawn", agent)
}

// orcaLaunchers are the bridge's launchers (runtimes.md "launchers"): one per provider of agents (those Orca runs as a
// chat, found installed, and has not refused for a missing chat runtime: chatsOffered), on an Orca whose agent.launch
// takes the chat surface; none on any other. A provider that is not Claude Code's lists the permission modes a start
// takes (plan aside: the bridge promises no read-only start), and each lists the models its open chats' options name
// (opts: the options of each provider's open chats), with the efforts Persona can send.
func orcaLaunchers(agents []string, st *orcart.Status, opts map[string][]*orcart.Options, maxModels int) []launcherRow {
	if !st.Has(orcart.CapChatLaunch) {
		return nil
	}
	var out []launcherRow
	for _, agent := range orcaChatProviders {
		if !slices.Contains(agents, agent) {
			continue
		}
		l := launcherRow{Name: orcaLauncherPrefix + agent, Agent: agent,
			DisplayName: "Orca chat · " + orcaProviderName(agent)}
		if agent != "claude" {
			var modes []string
			for _, mode := range proto.PermissionModes {
				if mode != "plan" && orcaTakes(agent, orcaModes[mode]) {
					modes = append(modes, mode)
				}
			}
			if len(modes) > 0 {
				l.PermissionModes = modes
			}
		}
		if models := orcaLauncherModels(opts[agent], maxModels); len(models) > 0 {
			l.Models = models
		}
		out = append(out, l)
	}
	return out
}

// orcaLauncherModels are the models a provider's open chats list (each once, in the order they come, the first one a
// chat runs when none is picked as the default), with the efforts among Persona's levels (proto.EffortLevels).
func orcaLauncherModels(opts []*orcart.Options, maxModels int) []proto.AgentModel {
	var out []proto.AgentModel
	seen, def := map[string]bool{}, false
	for _, o := range opts {
		if o == nil {
			continue
		}
		for _, id := range o.Models {
			if seen[id] || len(out) >= maxModels {
				continue
			}
			seen[id] = true
			m := proto.AgentModel{ID: id, Name: firstOf(o.ModelNames[id], id), Default: !def && id == o.DefaultModel}
			def = def || m.Default
			for _, e := range o.Efforts[id] {
				if slices.Contains(proto.EffortLevels, e) {
					m.Efforts = append(m.Efforts, e)
				}
			}
			out = append(out, m)
		}
	}
	return out
}

// pushLaunchers tells the node the bridge's launchers when they changed (runtime.launchers).
func (b *Bridge) pushLaunchers(launchers []launcherRow) {
	raw, err := json.Marshal(launchers)
	if err != nil || string(raw) == b.launches {
		return
	}
	if launchers == nil {
		launchers = []launcherRow{}
	}
	if b.peer.Notify("runtime.launchers", launchersPush{Launchers: launchers}) == nil {
		b.launches = string(raw)
	}
}

// orcaStartParams are session.start's params (runtimes.md "What to implement").
type orcaStartParams struct {
	Cwd            string        `json:"cwd"`
	Prompt         string        `json:"prompt"`
	Images         []proto.Image `json:"images"`
	ClientMsgID    string        `json:"client_msg_id"`
	Launcher       string        `json:"launcher"`
	Model          string        `json:"model"`
	PermissionMode string        `json:"permission_mode"`
	Effort         string        `json:"effort"`
	SessionID      string        `json:"session_id"`
}

// start is session.start: a chat of the launcher's provider in the Orca worktree holding cwd, with the first message
// and the form's model, effort and permission mode, through agent.launch's chat surface (in the background, as
// Orca's own New chat), or agentSession.create for a first message with pictures or on an Orca whose agent.launch
// has no chat surface. A chat Orca already has under the id (a start asked for again) is answered with, not made
// again. Its answer is the chat's row, listed until Orca lists the chat.
func (b *Bridge) start(ctx context.Context, params json.RawMessage) (any, error) {
	var p orcaStartParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	none := func() *chatErrorData { return &chatErrorData{Delivered: "none"} }
	agent, ok := strings.CutPrefix(p.Launcher, orcaLauncherPrefix)
	if !ok || !slices.Contains(orcaChatProviders, agent) {
		return nil, orcaChatErr("unsupported", "orca_start_launcher", none(), p.Launcher)
	}
	options := map[string]string{}
	switch mode := p.PermissionMode; {
	case mode == "plan":
		return nil, b.local.ReadonlyStartUnsupported() // the node refuses it first: the bridge declares no caps.readonly
	case mode != "":
		if !orcaTakes(agent, orcaModes[mode]) {
			return nil, orcaChatErr("unsupported", "orca_mode_unsupported", none(), mode)
		}
		options["permissionMode"] = orcaModes[mode]
	}
	if p.Model != "" {
		options["model"] = p.Model
	}
	if p.Effort != "" {
		options["effort"] = p.Effort
	}
	persona := b.local.StartID(p.SessionID)
	orca := b.local.StartPrefix() + persona
	if row := b.startedRow(orca); row != nil {
		return startSessionReply{Session: row}, nil // asked for again before Orca lists it
	}
	tree, err := b.chatWorktree(ctx, p.Cwd)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	row := orcaStartRow(persona, agent, p, tree, now)
	if _, err := b.c.Head(ctx, orca); err == nil {
		// Orca has it already: a start asked for again after its answer was lost. The row is the chat's own
		// once Orca lists it; meanwhile the one it was started with, idle, since its first message already went.
		row.Status = proto.StatusIdle
		b.noteStarted(orca, agent, row, tree, now)
		return startSessionReply{Session: row}, nil
	}
	selector := "id:" + tree.WorktreeID
	if len(p.Images) == 0 && b.status(ctx).Has(orcart.CapChatLaunch) {
		err = b.c.LaunchChat(ctx, orca, orcart.OperationID(now, "launch:"+orca), selector, agent, p.Prompt, options)
	} else {
		var paths []string
		if paths, err = b.local.Images(p.Images); err == nil {
			err = b.c.CreateChat(ctx, orca, p.ClientMsgID, selector, agent, p.Prompt, paths, options)
		}
	}
	if err != nil {
		if _, herr := b.c.Head(ctx, orca); herr != nil { // made all the same (Orca had it, or answered too late)
			if orcart.ChatRuntimeMissing(err) {
				b.noteNoChat(agent)
			}
			return nil, orcaStartErr(err, agent)
		}
	}
	b.noteStarted(orca, agent, row, tree, now)
	return startSessionReply{Session: row}, nil
}

// orcaStartErr is a failed start of agent's chat in the user's words, nothing started: Orca can't open that provider as
// a chat here, its chat runtime not installed (orca_chat_runtime_missing) or for another reason in its words
// (orca_chat_unavailable), either naming the provider (program); an Orca with no way to start a chat; else as for any
// write.
func orcaStartErr(err error, agent string) error {
	none := &chatErrorData{Delivered: "none"}
	var e *orcart.Error
	switch {
	case orcart.ChatSurfaceUnavailable(err) && errors.As(err, &e):
		none.Program = orcaProviderName(agent)
		reason := "orca_chat_unavailable"
		if orcart.ChatRuntimeMissing(err) {
			reason = "orca_chat_runtime_missing"
		}
		return orcaChatErr("unsupported", reason, none, e.Message)
	case orcaNoMethod(err) || orcart.IsCode(err, "agent_launch_unsupported"):
		return orcaChatErr("unsupported", "orca_start_unsupported", none, "")
	}
	return orcaWriteErr(err)
}

// orcaStartRow is the row of a chat Persona starts, as it stands until Orca lists it.
func orcaStartRow(persona, agent string, p orcaStartParams, tree *orcart.Worktree, now time.Time) *orcawire.SessionRow {
	status := proto.StatusIdle
	if strings.TrimSpace(p.Prompt) != "" || len(p.Images) > 0 {
		status = proto.StatusWorking
	}
	row := &orcawire.SessionRow{SessionID: orcawire.SessionID(persona), Title: firstOf(firstLine(p.Prompt), filepath.Base(tree.Path)),
		Cwd: tree.Path, Status: status, UpdatedAt: now.UTC(), Rev: now.UnixMilli(), SpaceID: orcawire.SpaceID(tree.WorktreeID),
		SpaceName: SpaceLabel(tree.Branch, tree.Path), Launcher: p.Launcher, StartedByPersona: true}
	if parent := Parent(tree.WorktreeID, tree.ParentWorktreeID); parent != "" {
		row.ParentSpaceID = orcawire.SpaceID(parent)
	}
	AgentFields(row, agent, "")
	if p.Model != "" {
		row.Model = p.Model
	}
	if p.PermissionMode != "" {
		row.PermissionMode = p.PermissionMode
	}
	if p.Effort != "" {
		row.Effort = p.Effort
	}
	return row
}

// noteStarted keeps a started chat's row listed until Orca lists the chat (orcaStartKeep), puts it in the book under
// its id, and has the next refresh read the chat tabs (where Orca shows it first).
func (b *Bridge) noteStarted(orca, agent string, row *orcawire.SessionRow, tree *orcart.Worktree, now time.Time) {
	b.local.NoteChat(orca, agent, "", firstLine(row.Title), *tree, now.UnixMilli(), now)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.starts == nil {
		b.starts = map[string]orcaStarted{}
	}
	b.starts[orca] = orcaStarted{row: row, until: now.Add(orcaStartKeep)}
	b.tabsAt, b.repush = time.Time{}, true
}

// startedRow is the row of a chat Persona started that Orca does not list yet; nil for any other. The rows go to the
// node again on the next refresh: the answer stands in for the chat's listed row until then.
func (b *Bridge) startedRow(orca string) *orcawire.SessionRow {
	b.mu.Lock()
	defer b.mu.Unlock()
	if s, ok := b.starts[orca]; ok && time.Now().Before(s.until) {
		b.repush = true
		return s.row
	}
	return nil
}

// startedRows are the rows of the chats Persona started that the bridge does not list yet from Orca (taken: the
// Persona ids it lists); the ones it lists now, or that stood orcaStartKeep, go.
func (b *Bridge) startedRows(taken map[string]string, now time.Time) (rows []*orcawire.SessionRow, orcas []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for orca, s := range b.starts {
		persona := string(s.row.SessionID)
		if !now.Before(s.until) || taken[persona] != "" {
			delete(b.starts, orca)
			continue
		}
		rows, orcas = append(rows, s.row), append(orcas, orca)
	}
	return rows, orcas
}

// chatWorktree is the Orca worktree a chat for folder cwd starts in: the deepest local one holding it; else, for a
// folder in a Git repository Orca does not have (not the home folder, the root or a temporary folder), the repository
// added to Orca (repo.add), as a terminal start adds it. Never an unrelated one: a folder no worktree holds is refused.
func (b *Bridge) chatWorktree(ctx context.Context, cwd string) (*orcart.Worktree, error) {
	trees, _, _, err := b.c.Worktrees(ctx, "")
	if err != nil {
		return nil, orcaWriteErr(err)
	}
	path := LaunchPath(cwd)
	if w := orcaDeepest(trees, path); w != nil {
		return w, nil
	}
	if strings.TrimSpace(cwd) != "" && CanAutoRegister(path, b.local.RealPath) {
		if root, err := FindGitRoot(path); err == nil && root != "" && b.c.RepoAdd(ctx, root, "git") == nil {
			if trees, _, _, err = b.c.Worktrees(ctx, ""); err == nil {
				if w := orcaDeepest(trees, path); w != nil {
					return w, nil
				}
			}
		}
	}
	return nil, orcaChatErr("unsupported", "orca_start_folder", &chatErrorData{Delivered: "none"}, "")
}

// orcaDeepest is the deepest of this computer's worktrees holding path; nil when none does.
func orcaDeepest(trees []orcart.Worktree, path string) *orcart.Worktree {
	var best *orcart.Worktree
	for i := range trees {
		w := &trees[i]
		if w.HostID != "" && w.HostID != "local" || w.Removing || w.Path == "" {
			continue
		}
		if wp := LaunchPath(w.Path); IsInsideOrEqual(path, wp) && (best == nil || len(wp) > len(LaunchPath(best.Path))) {
			best = w
		}
	}
	return best
}

func ValidChatID(id string) bool { return orcaSessionIDRe.MatchString(id) }
