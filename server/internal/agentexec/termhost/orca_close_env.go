package termhost

import (
	"strings"

	"github.com/nwverse/persona/server/internal/nodeclient"
)

// OrcaPaneEnv is the environment variable naming the Orca pane a process belongs to.
const OrcaPaneEnv = nodeclient.OrcaPaneEnv

// OrcaCloseEnvMatches reports whether the process environment names the
// Persona Orca agent and the pane being closed.
func OrcaCloseEnvMatches(env, pane string) bool {
	var agent, key string
	for entry := range strings.SplitSeq(env, "\x00") {
		name, value, _ := strings.Cut(entry, "=")
		switch name {
		case "PERSONA_AGENT":
			agent = value
		case OrcaPaneEnv:
			key = value
		}
	}
	return agent == "1" && key == pane
}

// OrcaProcInFront reads a /proc/<pid>/stat remainder: not stopped, and its
// process group is the terminal's foreground group.
func OrcaProcInFront(stat string) bool {
	i := strings.LastIndexByte(stat, ')')
	if i < 0 {
		return false
	}
	f := strings.Fields(stat[i+1:]) // state ppid pgrp session tty_nr tpgid …
	if len(f) < 6 || f[0] == "T" || f[0] == "t" {
		return false
	}
	return f[2] == f[5]
}
