//go:build linux || darwin

package orcahost

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/orcart"
)

// Prefer the incarnation-fenced native socket. An SSH terminal can instead carry
// its host's CLI bridge in the selected writer's own environment, not the node's.
func PrepareCodexQuit(ctx context.Context, pid int, pane string, ready func(string) bool, sameWriter func() bool, refuse func(string) error) (func() error, error) {
	c := orcart.New()
	if list, err := c.Terminals(ctx, false); err == nil {
		for _, t := range list.Terminals {
			if t.PaneKey() == pane && t.Local() {
				target := t.Target()
				check := func() error {
					s, err := c.Read(ctx, target)
					if err != nil || !ready(s.Text()) {
						return refuse("unavailable")
					}
					return nil
				}
				if err := check(); err != nil {
					return nil, err
				}
				return func() error {
					if err := check(); err != nil {
						return err
					}
					if !sameWriter() {
						return refuse("changed")
					}
					return c.Send(ctx, target, "\x04")
				}, nil
			}
		}
	}
	if runtime.GOOS != "linux" {
		return nil, refuse("unavailable")
	}
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
	if err != nil || len(raw) > 1<<20 {
		return nil, refuse("unavailable")
	}
	env := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
	value := func(name string) string {
		for _, entry := range env {
			if v, ok := strings.CutPrefix(entry, name+"="); ok {
				return v
			}
		}
		return ""
	}
	command, handle := value("ORCA_CLI_COMMAND"), value("ORCA_TERMINAL_HANDLE")
	if !filepath.IsAbs(command) || handle == "" || value(orcaPaneEnv) != pane {
		return nil, refuse("unavailable")
	}
	type terminalInfo struct {
		Handle, IncarnationID, TabID, LeafID string
		Writable                             bool
	}
	inspect := func() (terminalInfo, error) {
		var out struct {
			OK     bool `json:"ok"`
			Result struct {
				Terminal struct {
					Handle        string `json:"handle"`
					IncarnationID string `json:"incarnationId"`
					TabID         string `json:"tabId"`
					LeafID        string `json:"leafId"`
					Writable      bool   `json:"writable"`
				} `json:"terminal"`
			} `json:"result"`
		}
		call := exec.CommandContext(ctx, command, "terminal", "show", "--terminal", handle, "--json")
		call.Env = env
		b, err := call.Output()
		if err != nil || len(b) > 1<<20 || json.Unmarshal(b, &out) != nil || !out.OK {
			return terminalInfo{}, refuse("unavailable")
		}
		t := out.Result.Terminal
		if t.Handle != handle || t.TabID+":"+t.LeafID != pane || t.IncarnationID == "" || !t.Writable {
			return terminalInfo{}, refuse("changed")
		}
		return terminalInfo{t.Handle, t.IncarnationID, t.TabID, t.LeafID, t.Writable}, nil
	}
	before, err := inspect()
	if err != nil {
		return nil, err
	}
	checkComposer := func() error {
		var out struct {
			OK     bool `json:"ok"`
			Result struct {
				Terminal struct {
					Tail  []string `json:"tail"`
					Draft *string  `json:"draft"`
				} `json:"terminal"`
			} `json:"result"`
		}
		call := exec.CommandContext(ctx, command, "terminal", "read", "--terminal", handle, "--limit", "120", "--json")
		call.Env = env
		b, err := call.Output()
		if err != nil || len(b) > 1<<20 || json.Unmarshal(b, &out) != nil || !out.OK {
			return refuse("unavailable")
		}
		s := out.Result.Terminal
		if s.Draft != nil && strings.TrimSpace(*s.Draft) != "" || !ready(strings.Join(s.Tail, "\n")) {
			return refuse("unavailable")
		}
		return nil
	}
	if err := checkComposer(); err != nil {
		return nil, err
	}
	return func() error {
		now, err := inspect()
		if err != nil || now != before || !sameWriter() {
			return refuse("changed")
		}
		if err := checkComposer(); err != nil {
			return err
		}
		if !sameWriter() {
			return refuse("changed")
		}
		call := exec.CommandContext(ctx, command, "terminal", "send", "--terminal", handle, "--text", "\x04", "--json")
		call.Env = env
		if err := call.Run(); err != nil {
			return refuse("unavailable")
		}
		return nil
	}, nil
}
