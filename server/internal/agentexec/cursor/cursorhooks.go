package cursor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/update"
)

const cursorHookTimeout = 5

const cursorHooksOffFile = "cursor-hooks.off"

func cursorHookCommand(bin, dir, home, event string) string {
	cmd := shellQuote(bin) + " hook "
	if dir != "" && dir != identity.DataDir(home) {
		cmd += nodeclient.HomeFlag + " " + shellQuote(dir) + " "
	}
	return cmd + nodeclient.CursorFlag + " " + event
}

func isCursorPersonaEntry(raw json.RawMessage) bool {
	var e struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(raw, &e) != nil {
		return false
	}
	return strings.Contains(e.Command, " hook ") && strings.Contains(e.Command, " "+nodeclient.CursorFlag+" ")
}

var cursorHookBuild = update.BuildOf

func cursorHookBin(bin, dir, home string) string {
	stable := stableAgyHookBinIn(bin, dir, home)
	if stable == bin || bin == "" {
		return stable
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	theirs, err := cursorHookBuild(ctx, stable)
	if err != nil || theirs == "" {
		return bin
	}
	if mine, err := cursorHookBuild(ctx, bin); err != nil || mine != theirs {
		return bin
	}
	return stable
}

func cursorHooksWanted(bin, dir, home string) map[string]json.RawMessage {
	bin = cursorHookBin(bin, dir, home)
	out := make(map[string]json.RawMessage, len(nodeclient.CursorEvents))
	for _, ev := range nodeclient.CursorEvents {
		b, err := marshalPlain(struct {
			Command string `json:"command"`
			Timeout int    `json:"timeout"`
		}{cursorHookCommand(bin, dir, home, ev), cursorHookTimeout})
		if err == nil {
			out[ev] = b
		}
	}
	return out
}

func cursorEventEntries(hooks jsonObject, event string) ([]json.RawMessage, error) {
	raw, ok := hooks.get(event)
	if !ok || string(bytes.TrimSpace(raw)) == "null" {
		return nil, nil
	}
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("hooks.%s is not a list, left alone", event)
	}
	return list, nil
}

func editCursorHooks(path string, want map[string]json.RawMessage) (bool, error) {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real // keep a dotfiles repository's link
	}
	return editSettings(path, want != nil, func(top *jsonObject) (bool, error) {
		var hooks jsonObject
		if raw, ok := top.get("hooks"); ok && string(bytes.TrimSpace(raw)) != "null" {
			if err := json.Unmarshal(raw, &hooks); err != nil {
				return false, fmt.Errorf("hooks is not an object, left alone: %w", err)
			}
		} else if want == nil {
			return false, nil
		}
		changed := false
		events := make([]string, 0, len(hooks)+len(want))
		for _, m := range hooks {
			events = append(events, m.Key)
		}
		for _, ev := range nodeclient.CursorEvents {
			if _, ok := hooks.get(ev); !ok && want[ev] != nil {
				events = append(events, ev)
			}
		}
		for _, ev := range events {
			list, err := cursorEventEntries(hooks, ev)
			if err != nil {
				return false, err
			}
			mine := want[ev]
			next := make([]json.RawMessage, 0, len(list)+1)
			placed := mine == nil
			for _, e := range list {
				if !isCursorPersonaEntry(e) {
					next = append(next, e)
					continue
				}
				if !placed {
					next = append(next, mine)
					placed = true
				}
			}
			if !placed {
				next = append(next, mine)
			}
			if _, had := hooks.get(ev); had && sameGroups(list, next) {
				continue
			}
			if len(next) == 0 {
				hooks.remove(ev)
			} else {
				hooks.set(ev, next)
			}
			changed = true
		}
		if !changed {
			return false, nil
		}
		if _, ok := top.get("version"); !ok {
			*top = append(jsonObject{{Key: "version", Val: json.RawMessage("1")}}, *top...)
		}
		body, err := marshalPlain(hooks)
		if err != nil {
			return false, err
		}
		top.set("hooks", json.RawMessage(body))
		return true, nil
	})
}

func cursorHooksState(path string, want map[string]json.RawMessage) (string, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "missing", nil
	}
	if err != nil {
		return "", err
	}
	var top jsonObject
	if err := json.Unmarshal(b, &top); err != nil {
		return "", fmt.Errorf("not a JSON object: %w", err)
	}
	var hooks jsonObject
	if raw, ok := top.get("hooks"); ok {
		_ = json.Unmarshal(raw, &hooks)
	}
	found, same := 0, true
	for _, ev := range nodeclient.CursorEvents {
		list, _ := cursorEventEntries(hooks, ev)
		var mine []json.RawMessage
		for _, e := range list {
			if isCursorPersonaEntry(e) {
				mine = append(mine, e)
			}
		}
		if len(mine) > 0 {
			found++
		}
		same = same && sameGroups(mine, []json.RawMessage{want[ev]})
	}
	switch {
	case found == 0:
		return "missing", nil
	case same:
		return "installed", nil
	}
	return "stale", nil
}
