package codexstart

import (
	"crypto/rand"
	"strconv"
)

// DaemonCommand is the planned POSIX shell invocation that starts the
// app-server daemon after the launcher's interactive rc files have run. The
// shell restores the selected environment from carrier variables so rc-file
// exports cannot override the chosen Codex home or guard settings.
type DaemonCommand struct {
	program  string
	args     []string
	extraEnv []string
}

// Program is the shell executable to run.
func (d DaemonCommand) Program() string { return d.program }

// Args are the shell arguments (flag, restore script, label, daemon dir,
// carrier names, "--" separator and the real executable).
func (d DaemonCommand) Args() []string { return d.args }

// ExtraEnv are the carrier NAME=value assignments to append to the process
// environment.
func (d DaemonCommand) ExtraEnv() []string { return d.extraEnv }

// PlanDaemonCommand builds the non-Windows daemon start command. restoreScript
// and guardSnippet are the shell fragments the node owns; restore is the
// ordered NAME=value assignments the script must restore.
func PlanDaemonCommand(shell, flag, restoreScript, guardSnippet, label, daemonDir, exe string, restore []string) DaemonCommand {
	script := `builtin cd -- "$1" || exit; shift; ` + restoreScript + guardSnippet + `exec "$1" app-server daemon start`
	carriers, extraEnv := ShellEnvCarriers(restore)
	args := make([]string, 0, 6+len(carriers))
	args = append(args, flag, script, label, daemonDir)
	args = append(args, carriers...)
	args = append(args, exe)
	return DaemonCommand{program: shell, args: args, extraEnv: extraEnv}
}

// ShellEnvCarriers encodes assignments as positional carrier names plus the
// matching environment entries. Each carrier holds the whole NAME=value
// assignment (even an explicitly empty value). The returned args end with "--".
func ShellEnvCarriers(assignments []string) (args, env []string) {
	prefix := "__PERSONA_CODEX_START_" + rand.Text() + "_"
	for i, assignment := range assignments {
		name := prefix + strconv.Itoa(i)
		args = append(args, name)
		env = append(env, name+"="+assignment)
	}
	return append(args, "--"), env
}
