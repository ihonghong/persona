package node

import (
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/node/readonlyguard"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// generatedFile is a file the node writes for the sessions it starts: Group is the unit the doctor reports on, Rel
// the path under the node's directory.
type generatedFile struct {
	Group   string
	Rel     string
	Content []byte
}

// generatedGroups are the groups of generatedFiles, then the skills plugin (agent-plugin, assistantskills).
var generatedGroups = []string{"claude-settings.json", "claude-hooks", "assistant-settings.json", "assistant-hooks", "mcp.json"}

const agentPluginGroup = "agent-plugin"

// cuaMCPMatcher is the PreToolUse matcher of Cua Driver's MCP tools, under whatever name with "cua" in it the
// user gave the server (cuaToolOf decides).
const cuaMCPMatcher = "mcp__.*cua.*__.*"

// hookSettings is the settings with Persona's hooks for a claude whose program is bin, of the node whose directory is
// dir: the agents' (assistant false) or the assistant's, which add the Feishu gate on Bash (larkgate.go). The hook
// names dir itself (rootAssign): Claude Code runs it with the claude's environment, which is its pane's (agentenv.go).
func hookSettings(bin, dir string, assistant bool) map[string]any {
	return hookSettingsForOS(runtime.GOOS, bin, dir, assistant)
}

func hookSettingsForOS(goos, bin, dir string, assistant bool) map[string]any {
	cmd := shellQuote(bin) + " hook"
	if dir != "" {
		cmd = rootAssign(dir, shellQuote) + cmd
	}
	hook := func(timeout int) map[string]any { return claudeNodeHook(goos, bin, dir, cmd, timeout) }
	blocking := func(matcher string) map[string]any {
		h := hook(86400)
		return map[string]any{"matcher": matcher, "hooks": []any{h}}
	}
	notify := map[string]any{"hooks": []any{hook(10)}}
	permission := hook(86400)
	if args, ok := permission["args"].([]string); ok {
		permission["args"] = append(args, nodeclient.ResultContextFlag)
	} else {
		permission["command"] = cmd + " " + nodeclient.ResultContextFlag
	}
	// Route every Bash call and mutating built-ins through PreToolUse for readonly pre-execution enforcement (Y1).
	pre := []any{blocking("AskUserQuestion"), blocking("Bash"), blocking(readonlyguard.ToolMatcher)}
	if goos == "darwin" {
		quick := func(matcher, command string) map[string]any {
			h := hook(60)
			h["command"] = command
			return map[string]any{"matcher": matcher, "hooks": []any{h}}
		}
		pre = append(pre, quick(cuaMCPMatcher, cmd))
	}
	settings := map[string]any{"hooks": map[string]any{
		"PreToolUse":         pre,
		"PostToolUse":        []any{notify},
		"PostToolUseFailure": []any{notify},
		"PermissionRequest":  []any{map[string]any{"matcher": "*", "hooks": []any{permission}}},
		"Elicitation":        []any{blocking("*")},
		"Notification":       []any{notify},
		"Stop":               []any{notify},
		"SubagentStop":       []any{notify},
		"UserPromptSubmit":   []any{notify},
		"PreCompact":         []any{map[string]any{"hooks": []any{hook(2)}}},
		"SessionStart":       []any{notify},
	}}
	if goos == "windows" {
		settings["env"] = map[string]any{claudePowerShellToolEnv: "1"}
		settings["defaultShell"] = "powershell"
	}
	return settings
}

func claudeNodeHook(goos, bin, dir, command string, timeout int) map[string]any {
	h := map[string]any{"type": "command", "command": command, "timeout": timeout}
	if goos == "windows" {
		// Native hook argv keeps Git Bash from consuming the quotes around Windows paths.
		args := []string{"hook"}
		if dir != "" {
			args = append(args, nodeclient.HomeFlag, dir)
		}
		h["command"], h["args"] = bin, args
	}
	return h
}

// displayHooks is the MessageDisplay hook of the Agents Persona starts, the live replies plugin's (hooksplugin.go,
// livereply.go, #1309), for the node whose directory is dir: Claude Code hands it each batch of whole lines of a reply
// as it shows them. It shows the lines only once the hook is done, whatever "async" says (2.1.319), so the hook just
// passes them to the node and prints nothing (nodeclient.Display, at most 150 ms after it started); the timeout
// (seconds, the shortest whole one) bounds one that hangs, after which Claude shows the lines as they are. It is in
// exec form ("command" the program, "args" its arguments): Claude Code starts it directly instead of through /bin/sh -c,
// which costs every batch 6–8 ms more on a Mac (docs/integrations/claude-integration.md "What the terminal pays").
// Every Claude Code with the event takes exec form (2.1.150 has exec form and not the event; 2.1.200 has both). With
// no shell to put PERSONA_HOME in front (hookSettings), the hook is told dir as an argument (nodeclient.HomeFlag).
// The headless assistant streams its replies itself and has none.
func displayHooks(bin, dir string) []any {
	args := []string{"hook"}
	if dir != "" {
		args = append(args, nodeclient.HomeFlag, dir)
	}
	return []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": bin, "args": args, "async": true, "timeout": 1}}}}
}

// generatedFiles is every file writeGeneratedConfig writes under the node's directory dir (but the skills plugin),
// computed without writing. Each set of hooks is there twice: as a plugin for a claude that loads plugins, in a
// settings file for one that does not (hooksplugin.go). The hooks and the MCP server are told dir, as PERSONA_HOME.
// The Agents' live replies plugin is part of their hooks (claude-hooks), written whatever the setting says: a start
// loads it or not (liveRepliesPlugin).
//
// legacy selects the namespace policy of the shared mcp.json: true keeps both the canonical "persona" namespace and
// the historical compat.MCPServer alias (an old hub, an unknown hub, or a connection whose hub capabilities have not arrived
// yet); false registers only "persona" after the hub announced persona_contracts_v1. Callers pass the same
// connection snapshot Node.hubSupportsPersonaContracts uses for the Agent --allowedTools list, so the registered
// namespaces and the permission list never diverge (MCP tool folding; issue #23568).
func generatedFiles(bin, dir string, legacy bool) ([]generatedFile, error) {
	var out []generatedFile
	for _, kind := range []string{"claude", "assistant"} {
		settings := hookSettings(bin, dir, kind == "assistant")
		b, err := marshalJSON(settings)
		if err != nil {
			return nil, err
		}
		out = append(out, generatedFile{Group: kind + "-settings.json", Rel: kind + "-settings.json", Content: b})
		files, err := hooksPluginFiles(settings["hooks"])
		if err != nil {
			return nil, err
		}
		for _, rel := range slices.Sorted(maps.Keys(files)) {
			out = append(out, generatedFile{Group: kind + "-hooks", Rel: filepath.Join(kind+"-hooks", rel), Content: files[rel]})
		}
		if kind != "claude" {
			continue
		}
		live, err := liveRepliesPluginFiles(bin, dir)
		if err != nil {
			return nil, err
		}
		for _, rel := range slices.Sorted(maps.Keys(live)) {
			out = append(out, generatedFile{Group: kind + "-hooks", Rel: filepath.Join(liveRepliesDir, rel), Content: live[rel]})
		}
	}
	mcpFile, err := agentMCPGeneratedFile(bin, dir, legacy)
	if err != nil {
		return nil, err
	}
	return append(out, mcpFile), nil
}

// agentMCPGeneratedFile builds the shared mcp.json the Claude Agent start and herdr resume commands pass with
// --mcp-config (Node.agentMCPConfig), and the same file the Paseo bridge reads beside the runtime socket. The
// namespace set follows the negotiated snapshot: a capable hub gets the single canonical persona registration;
// the legacy policy keeps the same built-in handler under both persona and compat.MCPServer so old hubs and automatic
// resumes stay compatible, and the alias entry's env carries PERSONA_MCP_ALIAS=1 so that process advertises only the
// two fold meta-tools instead of duplicating the catalog (#23568). The file path is unchanged by the policy.
func agentMCPGeneratedFile(bin, dir string, legacy bool) (generatedFile, error) {
	server := map[string]any{"command": bin, "args": []string{"mcp"}}
	if dir != "" {
		server["env"] = map[string]string{"PERSONA_HOME": dir}
	}
	mcp, err := marshalJSON(map[string]any{"mcpServers": compat.MCPRegistrationServers(map[string]any{"persona": server}, legacy)})
	if err != nil {
		return generatedFile{}, err
	}
	return generatedFile{Group: "mcp.json", Rel: "mcp.json", Content: mcp}, nil
}

// writeAgentMCPConfig rewrites only the shared mcp.json from the node's current hub-capability snapshot. Every
// Claude Agent start and resume command builds call it at the command boundary, so the file Claude Code loads and
// the permission list in the same command line then agree on one namespace policy; the hub-feature configuration
// handler also calls it when the snapshot arrives. It deliberately does not rewrite the reusable settings, hooks
// or the skills plugin, which node startup (writeClaudeConfig) and doctor own. A Node without an absolute
// directory is a test-only command-line fixture and has no shared file to write.
func (n *Node) writeAgentMCPConfig() error {
	if n.dir == "" || !filepath.IsAbs(n.dir) {
		return nil
	}
	f, err := agentMCPGeneratedFile(n.bin, n.dir, !n.hubSupportsPersonaContracts())
	if err != nil {
		return err
	}
	path := filepath.Join(n.dir, f.Rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return writeFileAtomic(path, f.Content)
}

// writeGeneratedConfig writes the hooks, MCP config and skills plugin that sessions Persona starts load into dir,
// for a claude whose hook program is bin, at node startup.
// legacy is the MCP namespace policy passed to generatedFiles (see its doc).
func writeGeneratedConfig(dir, bin string, legacy bool) error {
	files, err := generatedFiles(bin, dir, legacy)
	if err != nil {
		return err
	}
	return writeGeneratedFiles(dir, files)
}

// writeGeneratedFiles writes the supplied config files, the op guard and the skills plugin.
func writeGeneratedFiles(dir string, files []generatedFile) error {
	for _, f := range files {
		path := filepath.Join(dir, f.Rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		if err := writeFileAtomic(path, f.Content); err != nil {
			return err
		}
	}
	if err := ensureOpGuard(dir); err != nil {
		return err
	}
	// The skills the agents Persona starts load, by version (agentplugin.go): the current one is written beside the
	// previous, which sessions started before keep using.
	return assistantskills.WritePlugin(filepath.Join(dir, agentPluginGroup))
}

// writeClaudeConfig writes the files the sessions Persona starts load (hooks, MCP, skills; generatedFiles).
// The shared mcp.json follows the connection's current hub-capability snapshot: until the authenticated hub's
// features arrive (and for an old hub that does not announce persona_contracts_v1) it keeps the dual legacy
// registration, exactly as agentAllowedToolsWith reads the same snapshot for the Agent --allowedTools list.
func (n *Node) writeClaudeConfig() error {
	return writeGeneratedConfig(n.dir, n.bin, !n.hubSupportsPersonaContracts())
}
