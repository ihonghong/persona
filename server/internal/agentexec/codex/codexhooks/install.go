package codexhooks

import (
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/nodeclient"
)

// Handler is one entry in a Codex hook group's "hooks" list. Field order is the
// alphabetical key order encoding/json produced for the historical map literal
// (async, command, timeout, type), so hooks.json bytes stay identical.
type Handler = handler

type handler struct {
	Async   bool   `json:"async"`
	Command string `json:"command"`
	Timeout int    `json:"timeout"`
	Type    string `json:"type"`
}

// IsPersonaHook reports whether raw is a Persona-owned Codex hook handler: the
// current "codex-hook" subcommand or the legacy "hook --codex" spelling.
func IsPersonaHook(raw json.RawMessage) bool {
	var hook struct{ Command string }
	if json.Unmarshal(raw, &hook) != nil {
		return false
	}
	words := shellWords(hook.Command)
	if len(words) > 0 && (words[0] == "exec" || words[0] == "&") {
		words = words[1:]
	}
	if len(words) < 2 || !Binary(words[0]) {
		return false
	}
	if words[1] == Command {
		return true
	}
	// Also clean up older entries written like the other Persona hook commands.
	if words[1] != "hook" {
		return false
	}
	args := words[2:]
	if len(args) >= 2 && args[0] == nodeclient.HomeFlag {
		args = args[2:]
	}
	return len(args) > 0 && args[0] == "--codex"
}

// InstallHooks adds/updates Persona's hook groups in the hooks.json file at path
// and reports whether it changed. The ordered object keeps matcher before hooks
// and every pre-existing key/order.
func InstallHooks(path, command string) (bool, error) {
	wanted := make(map[string]json.RawMessage, len(Events))
	for _, event := range Events {
		var group JSONObject
		if event == EventPreTool || event == EventPostTool {
			group.Set("matcher", EventQuestion)
		}
		timeout := 5
		if event == EventInterrupt {
			timeout = 3
		}
		group.Set("hooks", []Handler{{Async: true, Command: command, Timeout: timeout, Type: "command"}})
		want, _ := MarshalPlain(group)
		wanted[event] = want
	}
	return EditSettings(path, true, func(top *JSONObject) (bool, error) {
		original, _ := top.Get("hooks")
		events, err := HooksMember(top, true)
		if err != nil {
			return false, err
		}
		var updatedEvents JSONObject
		for _, event := range *events {
			want := wanted[event.Key]
			delete(wanted, event.Key)
			var groups []json.RawMessage
			if json.Unmarshal(event.Val, &groups) != nil {
				updatedEvents = append(updatedEvents, event)
				continue
			}
			clean := ReplaceHookGroups(groups, want)
			if want != nil || len(clean) != 0 {
				updatedEvents.Set(event.Key, clean)
			} else if len(groups) == 0 {
				updatedEvents = append(updatedEvents, event)
			}
		}
		for _, event := range Events {
			if raw := wanted[event]; raw != nil {
				updatedEvents.Set(event, []json.RawMessage{raw})
			}
		}
		updated, err := MarshalPlain(updatedEvents)
		if err != nil || SameGroups([]json.RawMessage{original}, []json.RawMessage{updated}) {
			return false, err
		}
		top.Set("hooks", json.RawMessage(updated))
		return true, nil
	})
}

// ReplaceHookGroups removes Persona handlers from groups and appends want (the
// canonical group) when it is non-nil. A group reduced to nothing is dropped by
// the caller unless want takes its place.
func ReplaceHookGroups(groups []json.RawMessage, want json.RawMessage) []json.RawMessage {
	clean := make([]json.RawMessage, 0, len(groups))
	for _, raw := range groups {
		var group JSONObject
		_ = json.Unmarshal(raw, &group)
		entries, _ := group.Get("hooks")
		var handlers []json.RawMessage
		if json.Unmarshal(entries, &handlers) == nil {
			kept := slices.DeleteFunc(handlers, IsPersonaHook)
			if len(kept) != len(handlers) {
				_, matcher := group.Get("matcher")
				if len(kept) == 0 && (len(group) == 1 || len(group) == 2 && matcher) {
					if want != nil {
						clean, want = append(clean, want), nil
					}
					continue
				}
				group.Set("hooks", kept)
				raw, _ = MarshalPlain(group)
			}
		}
		clean = append(clean, raw)
	}
	if want != nil {
		clean = append(clean, want)
	}
	return clean
}
