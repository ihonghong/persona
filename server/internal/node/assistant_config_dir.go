package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
)

// "default" records Claude's unset-directory behavior (~/.claude/projects but
// ~/.claude.json). An absolute ~/.claude is not equivalent: its global config
// is ~/.claude/.claude.json. "legacy" is an input only, resolved once and saved.
func (n *Node) assistantProfileSelection(ctx context.Context, id, launcher, asked string, resume bool) (string, error) {
	normalize := func(dir string) (string, error) {
		if dir == "legacy" {
			var err error
			dir, err = n.legacyAssistantProfile(ctx, launcher)
			if err != nil {
				return "", err
			}
		}
		if dir == "default" {
			return dir, nil
		}
		dir = proto.ExpandHome(dir, n.home)
		if !filepath.IsAbs(dir) {
			return "", errors.New("config_dir must be absolute, start with ~/, or be default or legacy")
		}
		return filepath.Clean(dir), nil
	}
	if n.sessionScope != nil {
		if asked == "legacy" {
			var err error
			asked, err = n.legacyAssistantProfile(ctx, launcher) // the dedicated node's own existing profile
			if err != nil {
				return "", err
			}
		}
		if asked != "" && asked != n.sessionScope.claude {
			return "", errors.New("config_dir must stay in the node's session scope")
		}
		return n.sessionScope.claude, nil
	}
	itself := resume && n.claudeItself(id, launcher) // the Agent SDK started it: no launcher's profile applies
	// The launcher's own profile when it sets one (a wrapper), normalized; "" when any profile goes.
	ownProfile := func() (string, error) {
		if _, managed := n.managedLauncher(launcher); managed || itself {
			return "", nil
		}
		own, err := n.assistantLauncherProfile(ctx, launcher)
		if err != nil {
			return "", err
		}
		if own != "" {
			return normalize(own)
		}
		return "", nil
	}
	selected := ""
	held := false // a live process has the conversation: runs it on this launcher, or works in it (signedInResume)
	if resume {
		st, _ := n.state.get(id)
		selected = st.ConfigDir
		n.mu.Lock()
		p := n.processes.Session(id)
		n.mu.Unlock()
		running := false
		if p != nil {
			p.mu.Lock()
			if selected == "" {
				selected = p.model.ConfigDir
			}
			running = p.alive() && p.launcher == launcher && sameAssistantProfile(p.model.ConfigDir, selected)
			held = running || p.alive() && p.workingLocked()
			p.mu.Unlock()
		}
		// When one id has several copies, the newest is the conversation (transcriptPath).
		// A recorded profile holding no copy (a launcher switch) would make Claude answer
		// "No conversation found": resume where the newest copy is. One holding only an
		// older copy (a rollback continued the conversation elsewhere) would resume from
		// the old point and drop the later turns, so it moves too, unless:
		//   - a live process of the conversation runs in it: the next message goes to
		//     that process, and the record keeps naming the profile it writes to;
		//   - the launcher sets its own profile and would refuse the newest copy's: an
		//     older copy in that profile resumes, whichever profile was recorded, as a
		//     conflict would refuse every message. With no copy there, nothing this
		//     launcher can open holds the conversation and the conflict stays.
		// A profile whose copy is the newest, its projects/ shared through a symlink
		// included, keeps the conversation. Copies with the same modification time are
		// a tie the recorded profile keeps.
		if path := n.transcriptPath(id); path != "" {
			project := filepath.Dir(path)
			projects := filepath.Dir(project)
			mine := filepath.Join(n.assistantConfigPath(selected), "projects", filepath.Base(project), filepath.Base(path))
			copied := selected != "" && fileExists(mine)
			if filepath.Base(projects) == "projects" && (!copied || !running && !holdsNewestCopy(mine, path)) {
				newest := filepath.Dir(projects)
				// The pre-change resolution keeps the conversation when its
				// projects/ holds the transcript by real path. The path found
				// need not name it: ~/.claude/projects (or ~/.claude) may be
				// a symlink to a wrapper's profile, which is the one in use.
				legacy, err := n.legacyAssistantProfile(ctx, launcher)
				if err != nil {
					return "", err
				}
				if sameScopePath(projects, filepath.Join(n.assistantConfigPath(legacy), "projects")) {
					newest = legacy
				} else if sameScopePath(newest, filepath.Join(n.home, ".claude")) {
					// Preserve the old unset-profile global config.
					newest = "default"
				}
				own, err := ownProfile()
				if err != nil {
					return "", err
				}
				selected = newest
				if to, err := normalize(newest); own != "" && (err != nil || !sameAssistantProfile(to, own)) &&
					fileExists(filepath.Join(n.assistantConfigPath(own), "projects", filepath.Base(project), filepath.Base(path))) {
					// The wrapper's own profile holds an older copy: the only one it can resume. With no copy
					// there, every copy is where the wrapper cannot go, and the conflict below says so (#4310).
					selected = own
				}
			}
		}
		if selected == "" {
			var err error
			selected, err = n.legacyAssistantProfile(ctx, launcher)
			if err != nil {
				return "", err
			}
		}
	} else if asked != "" {
		selected = asked
	} else {
		var err error
		selected, err = n.assistantLauncherProfile(ctx, launcher)
		if err != nil {
			return "", err
		}
		if selected == "" {
			root := n.dir
			if root == "" {
				root = identity.DataDir(n.home)
			}
			selected = filepath.Join(root, "profiles", launcher)
		}
	}
	selected, err := normalize(selected)
	if err != nil {
		return "", err
	}
	// Another launcher's private profile this one is signed out of: resume where it is signed in (#11694). Not for a
	// start that names this very profile (a spawn after the send resolved it), nor for a launcher with a profile of its own.
	if resume && !itself && !held {
		if pinned, err := normalize(asked); asked == "" || err == nil && !sameAssistantProfile(pinned, selected) {
			if own, err := ownProfile(); err == nil && own == "" {
				selected = n.signedInResume(ctx, id, launcher, selected)
			}
		}
	}
	if resume {
		profile := n.assistantConfigPath(selected)
		owner := filepath.Base(profile)
		// A managed connection's private profile is not another launcher's sign-in. Refuse before stopping the old
		// process or delivering input, including a provider-only model — except when both the profile owner and the
		// target launcher are managed API-key Claude gateways whose credentials travel purely in providerEnv and do not
		// rely on OAuth sign-in state in the profile directory. Reusing the transcript's configDir then lets
		// `claude --resume` continue the full conversation across same-protocol managed channels with zero compaction
		// or handoff while `personad launch` injects only the target channel's base URL and key in memory.
		if _, managed := n.managedCatalog(owner); managed && owner != launcher &&
			n.privateProfile(profile) && sameScopePath(profile, filepath.Join(n.assistantProfilesRoot(), owner)) {
			if !n.canResumeAcrossManagedClaudeProfile(owner, launcher, profile) {
				return "", refusal("assistant_launcher_profile_switch", i18n.T(i18n.From(ctx), "rpc-errors.assistant_launcher_profile_switch"), nil)
			}
		}
	}
	if resume && asked != "" {
		explicit, err := normalize(asked)
		if err != nil {
			return "", err
		}
		if !sameAssistantProfile(selected, explicit) {
			return "", errors.New("config_dir cannot move an existing conversation; start a new conversation instead")
		}
	}
	// A wrapper can override a prefix assignment. Refuse a conflicting wrapper
	// rather than claim to resume one profile while actually opening another.
	own, err := ownProfile()
	if err != nil {
		return "", err
	}
	if own != "" && !sameAssistantProfile(selected, own) {
		return "", errors.New("config_dir conflicts with the launcher's own profile; restore that profile or use a compatible launcher")
	}
	return selected, nil
}

// assistantAuthProfile resolves the Claude profile claude.auth_status checks for an assistant launcher without
// creating directories, copying transcripts, or mutating state (#14424). It follows assistantProfileSelection:
//   - a scoped node always stays in its sessionScope.claude;
//   - a non-managed wrapper launcher that sets its own CLAUDE_CONFIG_DIR runs there (unless an Agent-SDK-started
//     conversation keeps running `command claude`);
//   - an existing conversation checks its recorded, live, or transcript profile unless that profile is another
//     launcher's private profile (<data dir>/profiles/<other>), in which case launcher checks its own new-conversation
//     profile;
//   - otherwise (or when conversation has no recorded or transcript profile), it resolves the new-conversation profile:
//     asked (e.g. "legacy"), else the launcher's own profile, else Persona's private profile (<data dir>/profiles/<launcher>).
func (n *Node) assistantAuthProfile(ctx context.Context, launcher, conversation, asked string) (string, bool, error) {
	normalize := func(dir string) (string, error) {
		if dir == "legacy" {
			var err error
			dir, err = n.legacyAssistantProfile(ctx, launcher)
			if err != nil {
				return "", err
			}
		}
		if dir == "default" {
			return dir, nil
		}
		dir = proto.ExpandHome(dir, n.home)
		if !filepath.IsAbs(dir) {
			return "", errors.New("config_dir must be absolute, start with ~/, or be default or legacy")
		}
		return filepath.Clean(dir), nil
	}
	if n.sessionScope != nil {
		if asked == "" || asked == "legacy" {
			return n.sessionScope.claude, false, nil
		}
		dir, err := normalize(asked)
		if err != nil {
			return "", false, err
		}
		if dir == "default" || !sameScopePath(dir, n.sessionScope.claude) {
			return "", false, errors.New("config_dir must stay in the node's session scope")
		}
		return n.sessionScope.claude, false, nil
	}
	itself := conversation != "" && n.claudeItself(conversation, launcher)
	own := ""
	if _, managed := n.managedLauncher(launcher); !managed && !itself {
		raw, err := n.assistantLauncherProfile(ctx, launcher)
		if err != nil {
			return "", false, err
		}
		if raw != "" {
			var err error
			own, err = normalize(raw)
			if err != nil {
				return "", false, err
			}
		}
	}
	newProfile := func() (string, error) {
		sel := asked
		if sel == "" {
			if own != "" {
				return own, nil
			}
			var err error
			sel, err = n.assistantLauncherProfile(ctx, launcher)
			if err != nil {
				return "", err
			}
			if sel == "" {
				sel = filepath.Join(n.assistantProfilesRoot(), launcher)
			}
		}
		sel, err := normalize(sel)
		if err != nil {
			return "", err
		}
		if own != "" && !sameAssistantProfile(sel, own) {
			return "", errors.New("config_dir conflicts with the launcher's own profile; restore that profile or use a compatible launcher")
		}
		return sel, nil
	}
	if own != "" {
		sel, err := newProfile()
		return sel, false, err
	}
	selected := ""
	if conversation != "" {
		if n.state != nil {
			st, _ := n.state.get(conversation)
			selected = st.ConfigDir
		}
		n.mu.Lock()
		p := n.processes.Session(conversation)
		n.mu.Unlock()
		running := false
		if p != nil {
			p.mu.Lock()
			if selected == "" {
				selected = p.model.ConfigDir
			}
			running = p.alive() && p.launcher == launcher && sameAssistantProfile(p.model.ConfigDir, selected)
			p.mu.Unlock()
		}
		if path := n.transcriptPath(conversation); path != "" && isClaudeTranscript(path, conversation) {
			project := filepath.Dir(path)
			projects := filepath.Dir(project)
			mine := filepath.Join(n.assistantConfigPath(selected), "projects", filepath.Base(project), filepath.Base(path))
			copied := selected != "" && fileExists(mine)
			if filepath.Base(projects) == "projects" && (!copied || !running && !holdsNewestCopy(mine, path)) {
				newest := filepath.Dir(projects)
				st, lerr := os.Lstat(projects)
				if !n.privateProfile(newest) || (lerr == nil && st.Mode()&os.ModeSymlink != 0) {
					legacy, err := n.legacyAssistantProfile(ctx, launcher)
					if err != nil {
						return "", false, err
					}
					if sameScopePath(projects, filepath.Join(n.assistantConfigPath(legacy), "projects")) {
						newest = legacy
					} else if sameScopePath(newest, filepath.Join(n.home, ".claude")) {
						newest = "default"
					}
				}
				selected = newest
			}
		}
	}
	if selected == "" {
		sel, err := newProfile()
		return sel, false, err
	}
	selected, err := normalize(selected)
	if err != nil {
		return "", false, err
	}
	if selected != "default" {
		profile := n.assistantConfigPath(selected)
		owner := filepath.Base(profile)
		if owner != launcher && n.privateProfile(profile) && sameScopePath(profile, filepath.Join(n.assistantProfilesRoot(), owner)) {
			sel, err := newProfile()
			return sel, false, err
		}
	}
	return selected, itself, nil
}

// An assistant conversation an older node started on the Agent SDK with the plain claude launcher ran Claude Code's
// executable itself, never a `claude` alias or shell function, in the profile the node chose for it (Persona's own,
// <data>/profiles/claude, unless one was asked for). Through such an alias or function that sets a profile of its own,
// claude would open that profile instead and not find the conversation, or the profile check would refuse it on every
// message. So the conversation keeps running claude as the SDK did: the executable past the alias (`command claude`,
// assistantCLICommand) in the profile it recorded, resuming it there, with no launcher's own profile applied. A
// conversation the CLI started keeps the launcher's rules (#4310).
//
// The hub never kept which runtime ran a conversation; its transcript says so. Claude Code writes the entrypoint it was
// started through on its lines: "sdk-ts" under the Agent SDK, "sdk-cli" for claude -p. The first one is the start's,
// and stays the SDK's once the CLI goes on with the conversation.

// claudeItself says whether conversation id, resumed on launcher, runs Claude Code's executable itself (above).
func (n *Node) claudeItself(id, launcher string) bool {
	if id == "" || launcher != "claude" || n.sessionScope != nil {
		return false
	}
	if _, managed := n.managedLauncher(launcher); managed {
		return false
	}
	return startedOnAgentSDK(n.transcriptPath(id))
}

// startedOnAgentSDK says whether the first entrypoint on the transcript at path is the Agent SDK's.
func startedOnAgentSDK(path string) bool {
	if path == "" {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	return readFirstEntrypoint(f, firstEntrypointReach) == "sdk-ts"
}

// holdsNewestCopy reports whether copy exists and is no older than newest: the same file reached through a symlink, or
// an equally recent copy. Comparing times rather than paths also holds when newest came from a stale remembered path.
func holdsNewestCopy(copy, newest string) bool {
	c, err := os.Stat(copy)
	if err != nil {
		return false
	}
	m, err := os.Stat(newest)
	return err != nil || !m.ModTime().After(c.ModTime())
}

func sameAssistantProfile(a, b string) bool {
	if a == "default" || b == "default" {
		return a == b
	}
	return sameScopePath(a, b)
}

func (n *Node) assistantLauncherProfile(ctx context.Context, launcher string) (string, error) {
	if proto.IsExternalLauncher(launcher) {
		return "", nil // the adapter owns startup; no local shell launcher runs
	}
	var env map[string]string
	if l, managed := n.managedLauncher(launcher); managed {
		env = providerEnv(l, "", "", true)
	} else {
		var err error
		env, err = n.launcherProfileEnv(ctx, launcher)
		if err != nil {
			return "", err
		}
	}
	if dir, set := env["CLAUDE_CONFIG_DIR"]; set {
		if launcher == "claude" {
			if d := n.claudeStartDir.Load(); d != nil && proto.ExpandHome(*d, n.home) == dir {
				return "", nil // the probe's machine assignment is not a launcher-owned profile
			}
		}
		if dir == "" {
			return "default", nil
		}
		return dir, nil
	}
	return "", nil
}

// Capture the pre-change rules, only for a pre-existing unrecorded session (or
// an explicit new-session "legacy" request). Never guess the new private path.
func (n *Node) legacyAssistantProfile(ctx context.Context, launcher string) (string, error) {
	if own, err := n.assistantLauncherProfile(ctx, launcher); err != nil || own != "" {
		return own, err
	}
	if launcher == "claude" {
		if d := n.claudeStartDir.Load(); d != nil && *d != "" {
			return proto.ExpandHome(*d, n.home), nil
		}
	}
	// Neither names one: the service's CLAUDE_CONFIG_DIR, or the one a login shell sets.
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := loginShell(ctx, localEnvironmentRead("CLAUDE_CONFIG_DIR", "__PERSONA_LEGACY_PROFILE__"))
	killGroupOnCancel(cmd)
	if out, err := cmd.Output(); err == nil {
		if value, ok := markedLine(string(out), "__PERSONA_LEGACY_PROFILE__"); ok {
			dir = value
		}
	} else if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if dir == "" {
		return "default", nil
	}
	return proto.ExpandHome(dir, n.home), nil
}

func markedLine(out, marker string) (string, bool) { return nodekit.MarkedLine(out, marker) }

func (n *Node) assistantConfigDir(launcher, selected string) string {
	if n.sessionScope != nil {
		return n.sessionScope.claude
	}
	if selected == "" {
		root := n.dir
		if root == "" {
			root = identity.DataDir(n.home)
		}
		selected = filepath.Join(root, "profiles", launcher)
	}
	if selected == "default" {
		return ""
	}
	return proto.ExpandHome(selected, n.home)
}

func (n *Node) assistantConfigPath(selected string) string {
	if selected == "default" {
		return filepath.Join(n.home, ".claude")
	}
	return proto.ExpandHome(selected, n.home)
}

func (n *Node) claudeProcessEnv(base []string, dir string) []string {
	if n.sessionScope != nil {
		dir = n.sessionScope.claude
	}
	if dir == "" {
		// "default" is Claude's unset directory. Claude takes an empty CLAUDE_CONFIG_DIR as a directory of its own (a
		// resume then finds no conversation), so the variable is removed, not set empty.
		out := make([]string, 0, len(base))
		for _, entry := range base {
			if !strings.HasPrefix(entry, "CLAUDE_CONFIG_DIR=") {
				out = append(out, entry)
			}
		}
		return out
	}
	return identity.Environment(base, "CLAUDE_CONFIG_DIR="+dir)
}

// launcherCommandIn overrides the shell's profile for an assistant start or a terminal resuming a pinned profile.
func (n *Node) launcherCommandIn(name, dir string, q func(string) string) string {
	if runtime.GOOS == "windows" {
		command := "& " + powerShellQuote(name)
		if _, managed := n.managedLauncher(name); managed {
			command = "& " + powerShellQuote(n.bin) + " launch " + powerShellQuote(name)
		}
		return commandInProfile(command, dir, powerShellQuote)
	}
	if proto.IsExternalLauncher(name) {
		return "false" // external starts bypass shell command construction entirely
	}
	cmd := name
	if _, managed := n.managedLauncher(name); managed {
		cmd = q(n.bin) + " launch " + name
	}
	return commandInProfile(cmd, dir, q)
}

// canResumeAcrossManagedClaudeProfile reports whether target launcher may resume a conversation whose transcript lives
// in managed owner's private profile directory. Allowed only when both owner and target are managed Anthropic Messages
// Claude launchers authenticated by env-injected API keys / bearer tokens (not profile-bound OAuth sign-in state).
func (n *Node) canResumeAcrossManagedClaudeProfile(owner, launcher, profile string) bool {
	target, ok := n.managedLauncher(launcher)
	if !ok || target.Withheld || !isManagedAPIKeyClaude(target) {
		return false
	}
	if ownerFull, ok := n.managedLauncher(owner); ok && !ownerFull.Withheld {
		return isManagedAPIKeyClaude(ownerFull) && !profileHasOAuthLogin(profile)
	}
	ownerCat, ok := n.managedCatalog(owner)
	if !ok || ownerCat.AgentType() != "claude" || !ownerCat.MessagesBase() || strings.TrimSpace(ownerCat.BaseURL) == "" {
		return false
	}
	return !profileHasOAuthLogin(profile)
}

// isManagedAPIKeyClaude reports whether l is a managed Claude Messages gateway launcher whose credentials come
// exclusively from providerEnv (ANTHROPIC_API_KEY or ANTHROPIC_AUTH_TOKEN) without pinning a custom config/OAuth dir.
func isManagedAPIKeyClaude(l proto.ManagedLauncher) bool {
	if l.AgentType() != "claude" || !l.MessagesBase() {
		return false
	}
	env := providerEnv(l, "", "", true)
	if env["ANTHROPIC_API_KEY"] == "" && env["ANTHROPIC_AUTH_TOKEN"] == "" {
		return false
	}
	if _, hasDir := env["CLAUDE_CONFIG_DIR"]; hasDir {
		return false
	}
	if strings.TrimSpace(env["CLAUDE_CODE_CUSTOM_OAUTH_URL"]) != "" {
		return false
	}
	return true
}

// profileHasOAuthLogin reports whether Claude profile dir holds OAuth sign-in state that must stay isolated to its
// owning launcher.
func profileHasOAuthLogin(profile string) bool {
	if profile == "" {
		return false
	}
	for _, name := range []string{".credentials.json", ".claude-custom-oauth.json"} {
		if fileExists(filepath.Join(profile, name)) {
			return true
		}
	}
	raw, err := os.ReadFile(filepath.Join(profile, ".claude.json"))
	if err != nil {
		return false
	}
	var cfg map[string]any
	if json.Unmarshal(raw, &cfg) != nil {
		return false
	}
	if acct, ok := cfg["oauthAccount"]; ok && acct != nil {
		return true
	}
	return false
}

// commandInProfile is shell command cmd run in Claude profile dir ("" for "default").
func commandInProfile(cmd, dir string, q func(string) string) string {
	if runtime.GOOS == "windows" {
		if dir == "" {
			return localUnset("CLAUDE_CONFIG_DIR", cmd)
		}
		return localEnvironment("CLAUDE_CONFIG_DIR", dir, cmd)
	}
	if dir == "" {
		// "default": unset after the shell's rc files, not an empty value (claudeProcessEnv)
		return "unset CLAUDE_CONFIG_DIR; " + cmd
	}
	return "CLAUDE_CONFIG_DIR=" + q(dir) + " " + cmd
}
