package traex

import (
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/nodeclient"
)

// Agent is the TRAE CLI runtime/agent identity.
const Agent = "traex"

// ForegroundSource / MultiWriterSource label where a traex session observation
// came from (foreground argv vs the shared multi-writer).
const (
	ForegroundSource  = "traex:foreground"
	MultiWriterSource = "traex:multi-writer"
)

// ResumeSource is the node's synthetic source for a custom:persona resume.
const ResumeSource = "custom:persona"

// AppServerName reports whether a process/image name looks like a TRAE app-server.
func AppServerName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	return strings.Contains(lower, "app-server") ||
		strings.Contains(lower, "app_server") ||
		strings.Contains(lower, "appserver")
}

// AppServerArgs reports whether argv runs a TRAE app-server subcommand.
func AppServerArgs(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	if AppServerName(filepath.Base(argv[0])) {
		return true
	}
	args := UnwrapRunner(argv)
	if len(args) == 0 {
		return false
	}
	if AppServerName(filepath.Base(args[0])) {
		return true
	}
	for i := 1; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return false
		}
		if strings.HasPrefix(arg, "-") {
			if !strings.Contains(arg, "=") && FlagTakesValue(arg) && i+1 < len(args) {
				i++
			}
			continue
		}
		lower := strings.ToLower(arg)
		return lower == "app-server" || lower == "app_server" || lower == "appserver"
	}
	return false
}

// UnwrapRunner strips leading `env` or script-runtime wrappers so subcommand
// parsing sees the CLI itself.
func UnwrapRunner(argv []string) []string {
	args := argv
	for len(args) > 0 {
		base := strings.ToLower(strings.TrimSuffix(filepath.Base(args[0]), ".exe"))
		switch base {
		case "env":
			i := 1
			for i < len(args) {
				a := args[i]
				if a == "--" {
					i++
					break
				}
				if strings.HasPrefix(a, "-") {
					if (a == "-u" || a == "-C" || a == "-S") && i+1 < len(args) {
						i += 2
						continue
					}
					i++
					continue
				}
				if strings.Contains(a, "=") {
					i++
					continue
				}
				break
			}
			if i >= len(args) {
				return nil
			}
			args = args[i:]
		case "node", "bun", "deno", "python", "python3":
			i := 1
			for i < len(args) {
				a := args[i]
				if a == "--" {
					i++
					break
				}
				if strings.HasPrefix(a, "-") {
					if (a == "-r" || a == "--require" || a == "--import" || a == "-e" || a == "-c" || a == "-m") && i+1 < len(args) {
						i += 2
						continue
					}
					i++
					continue
				}
				break
			}
			if i >= len(args) {
				return nil
			}
			args = args[i:]
		default:
			return args
		}
	}
	return args
}

// IsProgram reports whether name is a TRAE CLI program (any shipped alias/ext).
func IsProgram(name string) bool {
	base := strings.ToLower(filepath.Base(name))
	base = strings.TrimSuffix(base, ".exe")
	for _, ext := range []string{".js", ".mjs", ".cjs", ".sh", ".cmd", ".bat"} {
		base = strings.TrimSuffix(base, ext)
	}
	switch base {
	case "traex", "traecli", "trae-cli", "trae_cli":
		return true
	}
	return false
}

// FlagTakesValue reports whether a TRAE CLI flag consumes the next argument.
func FlagTakesValue(flag string) bool {
	switch flag {
	case "-c", "--config", "-C", "--cd", "--cwd", "-m", "--model", "-p", "--profile",
		"-s", "--sandbox", "--sandbox-mode", "-a", "--ask-for-approval", "--approval-policy",
		"-i", "--image", "--add-dir", "--color", "-o", "--output-last-message", "--output-schema",
		"--local-provider", "--enable", "--disable", "--remote", "--remote-auth-token-env",
		"--listen", "--reasoning-effort":
		return true
	}
	return false
}

// ResumeFlag parses one resume flag at *i, advancing *i when it takes a value.
func ResumeFlag(args []string, i *int, inResume bool) (string, bool) {
	arg := args[*i]
	prefixes := []string{"--resume=", "--resume-session-id="}
	flags := []string{"--resume", "--resume-session-id"}
	if inResume {
		prefixes = append(prefixes, "--session-id=", "--thread-id=", "--conversation-id=")
		flags = append(flags, "--session-id", "--thread-id", "--conversation-id")
	}
	for _, p := range prefixes {
		if strings.HasPrefix(arg, p) {
			val := strings.TrimPrefix(arg, p)
			if nodeclient.ValidSessionID(val) {
				return val, true
			}
			return "", true
		}
	}
	for _, f := range flags {
		if arg == f {
			if *i+1 < len(args) {
				*i++
				if nodeclient.ValidSessionID(args[*i]) {
					return args[*i], true
				}
			}
			return "", true
		}
	}
	return "", false
}

// ResumedIDFromArgs extracts an explicitly resumed conversation ID from a TRAE
// CLI command line. Non-resume commands and UUIDs inside prompts are ignored.
// isManaged identifies a managed launcher by argv0; isShell identifies shell
// programs (used to relax the program check when allowAnyProgram is false).
func ResumedIDFromArgs(argv []string, allowAnyProgram bool, isManaged, isShell func(string) bool) string {
	args := UnwrapRunner(argv)
	if len(args) == 0 {
		return ""
	}
	prog := args[0]
	if !IsProgram(prog) && (isManaged == nil || !isManaged(prog)) {
		// Reject unless any non-shell program is allowed; a shell is always the
		// wrapper, never the CLI itself.
		if !allowAnyProgram || (isShell != nil && isShell(prog)) {
			return ""
		}
	}
	inResume := false
	afterDoubleDash := false
	for i := 1; i < len(args); i++ {
		arg := args[i]
		if !afterDoubleDash && arg == "--" {
			afterDoubleDash = true
			continue
		}
		if !afterDoubleDash {
			if id, handled := ResumeFlag(args, &i, inResume); handled {
				return id
			}
			if !inResume {
				if arg == "resume" {
					inResume = true
					continue
				}
				if strings.HasPrefix(arg, "-") {
					if !strings.Contains(arg, "=") && FlagTakesValue(arg) && i+1 < len(args) {
						i++
					}
					continue
				}
				return ""
			}
			if strings.HasPrefix(arg, "-") {
				if !strings.Contains(arg, "=") && FlagTakesValue(arg) && i+1 < len(args) {
					i++
				}
				continue
			}
		}
		if inResume && nodeclient.ValidSessionID(arg) {
			return arg
		}
		return ""
	}
	return ""
}
