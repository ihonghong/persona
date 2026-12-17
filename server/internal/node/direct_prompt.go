package node

import (
	"path/filepath"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
)

// The manager's direct prompt profile (assistant.orchestration_policy autonomous, docs/assistant/assistant.md "Prompt
// profiles") as this node applies it to the roles nodekit.DirectRole names: the complete supervision
// policy is kept beside the instructions (nodekit.WriteSupervisionReference), their Claude process gets Claude Code's whole
// built-in tool set and bundled skills (claudeAssistantMCPFlags, assistantCompactionSettings), and the command gate
// leaves a program name only an expansion supplies to the usual permission flow when nothing in the command names a
// gate or lark-cli (directDynamicName). Hooks, MCP servers, allow rules, the health directory's denials, credential and
// privacy refusals and every other conversation stay as they are. Only the manager says which profile a directory has:
// a directory it has not prepared since this node started is standard.

// directBuiltinTools is --tools under the direct profile: every Claude Code built-in tool.
const directBuiltinTools = "default"

// preparedPrompt reads the last assistant.prepare for this directory.
func (n *Node) preparedPrompt(cwd string) assistantPrepareState {
	key := assistantPrepareDir(cwd)
	if key == "" {
		return assistantPrepareState{}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.assistantPrepared[key]
}

// Shorten only the copy used to launch a local main conversation.
func (n *Node) localSystemLayer(cwd string, m modelExecution) string {
	if m.IsMain && m.Origin != originInbox && m.External == nil {
		m.SupervisionInstructions = nodekit.GuidedMainPolicy(cwd, n.preparedPrompt(cwd).guidedReference, m.SupervisionRole, m.SupervisionInstructions)
	}
	return m.systemLayer()
}

// directSession reports whether session runs a process started with the direct launch (assistantProc.direct: the roles
// nodekit.DirectRole names, never a guest's or a supervision round's) in a directory the manager still prepares as direct.
func (n *Node) directSession(session string) bool {
	if session == "" {
		return false
	}
	n.mu.Lock()
	p := n.processes.Session(session)
	n.mu.Unlock()
	if p == nil || !p.direct {
		return false
	}
	p.mu.Lock()
	cwd := p.cwd
	p.mu.Unlock()
	return n.preparedPrompt(cwd).direct
}

// directDynamicName reports a command whose only reason for a card is a bare program name an expansion supplies ($TOOL,
// "$DIR/run"): nothing in it names a gate or lark-cli, it holds no gated or CLI call, no command or process
// substitution (so no command supplies its program name), no indirect execution wrapper (eval, source/., sh -c, ssh,
// env, sudo, exec, xargs, timeout, command, builtin, nohup, nice, stdbuf, time, setsid, busybox, …), and it sets no
// executable-loading environment. Such a command is no different from a script whose code it does not show, which the
// gate leaves to the usual permission flow; under the direct launch the dynamic name is treated the same way. held
// covers what always asks: a gate write, a call past its boundary, the gateway's owner approval, a space, remote or
// guest conversation, and the Inbox.
func directDynamicName(cfg proto.AssistantLark, v larkVerdict, command string, held bool) bool {
	return !held && v.Dynamic && v.Deny == "" && !v.Unparsed && !v.Unsure && !v.CliWrite && !v.SuspectOutbound &&
		len(v.Calls) == 0 && len(v.Unread) == 0 && !v.NonCallMentionsGateOrCLI && !v.ExecutableEnv &&
		!textMentionsGateOrCLI(cfg.Gates, command) && !shellDisallowsDirectDynamic(command)
}

// shellDisallowsDirectDynamic reports whether command holds anything directDynamicName must leave on the standard gate:
// unparsable shell syntax, a command or process substitution ($(…), `…`, <(…), >(…)), a time clause, or indirect
// execution through a command wrapper (env, sudo, exec, xargs, timeout, command, builtin, nohup, nice, stdbuf, setsid,
// busybox, …), eval, source/., a shell's -c/--command script, or ssh's remote command.
func shellDisallowsDirectDynamic(command string) bool {
	return shellDisallowsDirectDynamicAt(command, 0, false)
}

// shellDisallowsDirectDynamicAt walks command's shell AST. When disallowBareDynamic is true (inside a nested shell -c or
// ssh remote command), even a bare expanded program name is disallowed so indirect shell execution always keeps the
// standard gate.
func shellDisallowsDirectDynamicAt(command string, depth int, disallowBareDynamic bool) bool {
	if depth > 8 {
		return true
	}
	tree, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return true
	}
	disallowed := false
	syntax.Walk(tree, func(node syntax.Node) bool {
		if disallowed {
			return false
		}
		switch n := node.(type) {
		case *syntax.CmdSubst, *syntax.ProcSubst, *syntax.TimeClause:
			disallowed = true
		case *syntax.CallExpr:
			if len(n.Args) == 0 {
				return true
			}
			words := make([]string, len(n.Args))
			dyn := make([]bool, len(n.Args))
			for i, word := range n.Args {
				words[i], dyn[i] = executionWord(word)
			}
			rest := words
			wrapped := false
			for len(rest) > 0 {
				rest[0] = strings.TrimPrefix(rest[0], "=")
				if _, ok := commandWrappers[filepath.Base(rest[0])]; !ok {
					break
				}
				wrapped = true
				var parsed bool
				rest, parsed = unwrapCommand(rest)
				if !parsed {
					// Unknown wrapper flag (such as env -S "$C" or env --unknown "$C"): keep the gate card.
					disallowed = true
					return false
				}
			}
			if len(rest) == 0 {
				return true // e.g. `command -v "$C"` (lookup only, runs nothing)
			}
			offset := len(words) - len(rest)
			if (wrapped || disallowBareDynamic) && (dyn[offset] || dynamicCommandName(rest[0])) {
				disallowed = true
				return false
			}
			base := filepath.Base(rest[0])
			switch {
			case base == "eval":
				disallowed = true
			case base == "source" || base == ".":
				for i, arg := range rest[1:] {
					if dyn[offset+1+i] || dynamicCommandName(arg) {
						disallowed = true
						break
					}
				}
			case shellScriptIndex(rest) >= 0:
				idx := shellScriptIndex(rest)
				if dyn[offset+idx] || shellDisallowsDirectDynamicAt(rest[idx], depth+1, true) {
					disallowed = true
				}
			case base == "ssh":
				if remote, ok := sshRemoteCommand(rest[1:]); ok && remote != "" {
					for i := 1; i < len(rest); i++ {
						if dyn[offset+i] || dynamicCommandName(rest[i]) {
							disallowed = true
							break
						}
					}
					if !disallowed && shellDisallowsDirectDynamicAt(remote, depth+1, true) {
						disallowed = true
					}
				}
			}
		}
		return !disallowed
	})
	return disallowed
}
