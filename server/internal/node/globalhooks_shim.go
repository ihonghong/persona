package node

import (
	"encoding/json"
	"os"
	"strings"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// Opt-in report-only hooks for the claude sessions Persona did not start (hub.json machines[].claude_global_hooks,
// docs/integrations/claude-integration.md "Global report-only hooks"). Sessions Persona starts load the persona-hooks plugin for that
// session alone (hooksplugin.go); the ones the user starts in a herdr pane themselves have no hooks, so the node reads
// the screen and the transcript for them. These entries go into the user's own settings.json, where hooks of every
// tool add up, so they differ from the plugin's in two ways that matter:
//
//   - They never block. Other tools already put synchronous PermissionRequest hooks there; one more would stack the
//     approvals, and one that waits for the phone for 24 hours would leave the person at the computer unable to answer
//     in the terminal (the reason docs/integrations/codex.md rejects Codex's PermissionRequest hook). Every entry is async with a
//     short timeout, and there is no PermissionRequest, Elicitation or blocking PreToolUse among them: answers from
//     the phone for these sessions keep going through the screen card.
//   - Every entry is tagged, so install and uninstall touch nothing else. The tag is the command itself: it ends in
//     `hook --persona-global`, which no other tool's command has.
//
// CLAUDE_CODE_PLUGIN_DIRS (a list of absolute folders, separated like PATH) is the other way in and was not chosen:
// it is one variable, and a machine that already has another tool's folder in it (in the settings `env` block, which
// is where such tools put it) would need that tool's value edited.

// globalHookFlag is the argument that makes `personad hook` report only; it is also what marks an entry as Persona's.
const globalHookFlag = nodeclient.GlobalHookFlag

// globalHookTimeout is how long Claude Code lets a report-only hook run (seconds); the hook itself gives up sooner.
const globalHookTimeout = 10

// hookEntry and hookGroup are one settings.json hook and the matcher group around it, in the order Claude Code's own
// documentation writes them.
type hookEntry struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	Timeout int    `json:"timeout"`
	Async   bool   `json:"async"`
}

type hookGroup struct {
	Matcher string      `json:"matcher,omitempty"`
	Hooks   []hookEntry `json:"hooks"`
}

// globalHookEvents are the events that are reported, in the order they are written. AskUserQuestion and ExitPlanMode
// before and after tell the hub a card is up or answered; nothing else about tools is reported.
var globalHookEvents = []struct{ Event, Matcher string }{
	{"SessionStart", ""},
	{"UserPromptSubmit", ""},
	{"Stop", ""},
	{"Notification", ""},
	{"PreToolUse", "AskUserQuestion"},
	{"PostToolUse", "AskUserQuestion"},
	{"PreToolUse", "ExitPlanMode"},
	{"PostToolUse", "ExitPlanMode"},
}

// globalHookCommand is the command of every entry: the node's own binary in report-only mode.
func globalHookCommand(bin string) string { return shellQuote(bin) + " hook " + globalHookFlag }

// isGlobalHookCommand says whether a hook command is one of Persona's report-only entries.
func isGlobalHookCommand(cmd string) bool {
	f := strings.Fields(cmd)
	return len(f) >= 3 && f[len(f)-2] == "hook" && f[len(f)-1] == globalHookFlag
}

// applyGlobalHooks makes the machine's user Claude config directories match the hub's word: on installs the entries,
// off removes the ones Persona put there (and does nothing, not even a write, when there are none).
func (n *Node) applyGlobalHooks(on bool) {
	if n.sessionScope != nil {
		return
	}
	dirs := claudePluginDirs(n.home, n.dir, os.Getenv("CLAUDE_CONFIG_DIR"))
	if !on {
		if def := n.defaultClaudeDir(); def != "" {
			seen := false
			for _, d := range dirs {
				if sameDir(d, def) {
					seen = true
					break
				}
			}
			if !seen {
				dirs = append(dirs, def)
			}
		}
	}
	for _, dir := range dirs {
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			continue
		}
		path := settingsFile(dir)
		var changed bool
		var err error
		if on {
			changed, err = installGlobalHooks(path, globalHookCommand(n.bin))
		} else {
			changed, err = uninstallGlobalHooks(path)
		}
		switch {
		case err != nil:
			n.logf("claude global hooks (%s): %v", path, err)
		case changed:
			n.logf("claude global hooks %s in %s", map[bool]string{true: "installed", false: "removed"}[on], path)
		}
	}
}

// installGlobalHooks adds Persona's entries to the settings file at path (created when missing), replacing the ones it
// added before, and returns whether the file changed. Nothing else moves: other keys and other tools' hooks keep their
// order and values; only the layout is normalised (one indent unit, taken from the file) because the file is written
// back through a JSON encoder. A copy of the old file is kept first. A file that is not a JSON object is left alone.
func installGlobalHooks(path, cmd string) (bool, error) {
	return editSettings(path, true, func(top *jsonObject) (bool, error) {
		hooks, err := hooksMember(top, true)
		if err != nil {
			return false, err
		}
		changed := false
		done := map[string]bool{}
		for _, e := range globalHookEvents {
			if done[e.Event] {
				continue
			}
			done[e.Event] = true
			var want []json.RawMessage
			for _, g := range globalHookEvents {
				if g.Event != e.Event {
					continue
				}
				b, err := marshalPlain(hookGroup{Matcher: g.Matcher, Hooks: []hookEntry{{Type: "command", Command: cmd, Timeout: globalHookTimeout, Async: true}}})
				if err != nil {
					return false, err
				}
				want = append(want, b)
			}
			groups, err := hooks.groups(e.Event)
			if err != nil {
				return false, err
			}
			rest, owned, stripped := splitOwned(groups)
			if !stripped && sameGroups(owned, want) {
				continue // already as it should be: leave the file's layout alone too
			}
			hooks.set(e.Event, append(rest, want...))
			changed = true
		}
		if changed {
			if err := setHooksMember(top, hooks); err != nil {
				return false, err
			}
		}
		return changed, nil
	})
}

// uninstallGlobalHooks removes the entries Persona added and returns whether it did; a file without them is not
// rewritten. Events and the "hooks" key that end up empty because of it go too.
func uninstallGlobalHooks(path string) (bool, error) {
	return editSettings(path, false, func(top *jsonObject) (bool, error) {
		hooks, err := hooksMember(top, false)
		if err != nil || hooks == nil {
			return false, err
		}
		changed := false
		for _, m := range append(jsonObject(nil), *hooks...) {
			groups, err := hooks.groups(m.Key)
			if err != nil {
				continue // an event written in a shape that is not a list is not ours
			}
			rest, owned, stripped := splitOwned(groups)
			if len(owned) == 0 && !stripped {
				continue
			}
			changed = true
			if len(rest) == 0 {
				hooks.remove(m.Key)
			} else {
				hooks.set(m.Key, rest)
			}
		}
		if !changed {
			return false, nil
		}
		if len(*hooks) == 0 {
			top.remove("hooks")
			return true, nil
		}
		return true, setHooksMember(top, hooks)
	})
}

// splitOwned sorts an event's groups: rest are the ones that are not Persona's (a group the user added to Persona's
// own, with a hook of theirs beside ours, stays without ours: stripped), owned are Persona's alone.
func splitOwned(groups []json.RawMessage) (rest, owned []json.RawMessage, stripped bool) {
	for _, g := range groups {
		kept, mine, ok := stripGroup(g)
		switch {
		case !ok || mine == 0:
			rest = append(rest, g)
		case kept == nil:
			owned = append(owned, g)
		default:
			rest = append(rest, kept)
			stripped = true
		}
	}
	return rest, owned, stripped
}

// stripGroup takes Persona's hooks out of one matcher group: mine is how many it had, kept the group without them
// (nil when nothing else was in it). ok is false for a group that does not look like one.
func stripGroup(g json.RawMessage) (kept json.RawMessage, mine int, ok bool) {
	var obj jsonObject
	if json.Unmarshal(g, &obj) != nil {
		return nil, 0, false
	}
	raw, found := obj.get("hooks")
	if !found {
		return nil, 0, true
	}
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) != nil {
		return nil, 0, false
	}
	var left []json.RawMessage
	for _, h := range list {
		var e struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(h, &e) == nil && isGlobalHookCommand(e.Command) {
			mine++
			continue
		}
		left = append(left, h)
	}
	if mine == 0 {
		return nil, 0, true
	}
	if len(left) == 0 {
		return nil, mine, true
	}
	b, err := marshalPlain(left)
	if err != nil {
		return nil, 0, false
	}
	obj.set("hooks", json.RawMessage(b))
	out, err := marshalPlain(obj)
	if err != nil {
		return nil, 0, false
	}
	return out, mine, true
}

// The ordered JSON object, settings-file edit/indent/encoding machinery and
// group comparison live in agentexec/codex/codexhooks. The node writers
// (global/claude, cursor, agy and the desktop MCP settings) keep using the
// historical unexported names, so jsonObject is a node-defined slice with thin
// delegating methods; jsonMember is a direct alias. A plain type alias to
// codexhooks.JSONObject could not expose the leaf's exported methods under the
// lowercase names the untouched call sites use (#33387, Wave 4).

type jsonMember = codexhooks.Member

type jsonObject codexhooks.JSONObject

func (o *jsonObject) UnmarshalJSON(b []byte) error {
	return (*codexhooks.JSONObject)(o).UnmarshalJSON(b)
}

func (o jsonObject) MarshalJSON() ([]byte, error) {
	return codexhooks.JSONObject(o).MarshalJSON()
}

func (o jsonObject) get(key string) (json.RawMessage, bool) {
	return codexhooks.JSONObject(o).Get(key)
}

func (o *jsonObject) set(key string, val any) {
	(*codexhooks.JSONObject)(o).Set(key, val)
}

func (o *jsonObject) remove(key string) {
	(*codexhooks.JSONObject)(o).Remove(key)
}

func (o jsonObject) groups(event string) ([]json.RawMessage, error) {
	return codexhooks.JSONObject(o).Groups(event)
}

// sameGroups says whether two lists of groups are the same JSON, whatever their whitespace.
func sameGroups(a, b []json.RawMessage) bool { return codexhooks.SameGroups(a, b) }

// editSettings reads the settings file at path and writes it back through the
// codexhooks ordered-JSON editor.
func editSettings(path string, create bool, edit func(top *jsonObject) (bool, error)) (bool, error) {
	return codexhooks.EditSettings(path, create, func(top *codexhooks.JSONObject) (bool, error) {
		return edit((*jsonObject)(top))
	})
}

// indentOf is the file's own indent unit; retained as the node name for callers.
func indentOf(b []byte) string { return codexhooks.IndentOf(b) }

// marshalPlain encodes without HTML escaping, as the settings writers require.
func marshalPlain(v any) ([]byte, error) { return codexhooks.MarshalPlain(v) }

// hooksMember is the settings' "hooks" object.
func hooksMember(top *jsonObject, create bool) (*jsonObject, error) {
	hooks, err := codexhooks.HooksMember((*codexhooks.JSONObject)(top), create)
	if err != nil || hooks == nil {
		return nil, err
	}
	return (*jsonObject)(hooks), nil
}

func setHooksMember(top *jsonObject, hooks *jsonObject) error {
	b, err := marshalPlain(hooks)
	if err != nil {
		return err
	}
	top.set("hooks", json.RawMessage(b))
	return nil
}
