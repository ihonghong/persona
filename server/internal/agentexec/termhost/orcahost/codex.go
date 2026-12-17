package orcahost

import (
	"context"
	"slices"
	"strings"

	"github.com/anmitsu/go-shlex"
	"github.com/nwverse/persona/server/internal/orcart"
)

// CodexLaunchDefaults follows Orca's stock Codex launch profile. Configured launchers and explicit
// Persona modes do not call this: their own complete launch configuration stays authoritative.
func (h *Host) CodexLaunchDefaults(ctx context.Context, argv []string, shellWords func(string) []string, reject func(string) error) ([]string, error) {
	if len(argv) != 1 || argv[0] != "codex" {
		return argv, nil
	}
	var res struct {
		Settings *struct {
			Commands map[string]string   `json:"agentCmdOverrides"`
			Args     map[string]string   `json:"agentDefaultArgs"`
			Env      map[string][]string `json:"environmentNames"`
		} `json:"settings"`
	}
	if err := h.c.Call(ctx, orcart.CallTimeout, "settings.getAgentLaunch", nil, &res); err != nil || res.Settings == nil {
		// No fallback: an old or unavailable host cannot confirm which preferences it would use.
		return nil, reject("unreadable")
	}
	settings := res.Settings
	if command := settings.Commands["codex"]; (command != "" && command != "codex") || len(settings.Env["codex"]) > 0 {
		return nil, reject("custom")
	}
	raw := settings.Args["codex"]
	if strings.ContainsAny(raw, "\n\r") {
		return nil, reject("shell")
	}
	if _, err := shlex.Split(raw, true); err != nil {
		return nil, reject("quoting")
	}
	args := shellWords(raw)
	// Execute literal argv, never evaluate shell operators, substitutions or variables.
	for _, arg := range args {
		if strings.ContainsAny(arg, "$`<>\x00~*?[") || slices.Contains([]string{";", "&", "&&", "|", "||", ">", "<"}, arg) {
			return nil, reject("shell")
		}
	}
	// A cached launcher's slice belongs to every later start; never append to it directly.
	return append(slices.Clone(argv), args...), nil
}
