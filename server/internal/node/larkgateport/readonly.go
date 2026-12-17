package larkgateport

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

const MissingCommand = "missing"

var larkRiskRe = lazyre.New(`(?m)^\s*Risk:\s*([a-z-]+)`)

// RiskOf reads lark-cli's `<words…> --help`: the level its Risk: line gives; MissingCommand when the help is the
// group's above the command instead, which is what lark-cli prints for a command it does not have (lark-cli 1.0.98:
// `lark-cli im messages get --help` prints `im messages`, whose methods do not include get); "" otherwise. It is the
// group's when every Usage line names exactly lark-cli and the words without the last, the help lists the group's
// Available Commands, and the last word is not one of them. A command that exists but has no Risk: line stays "".
func RiskOf(out []byte, words []string) string {
	if m := larkRiskRe.FindSubmatch(out); m != nil {
		return string(m[1])
	}
	if len(words) == 0 {
		return ""
	}
	parent := strings.Join(append([]string{"lark-cli"}, words[:len(words)-1]...), " ")
	usage := larkHelpSection(out, "Usage:")
	if len(usage) == 0 {
		return ""
	}
	for _, line := range usage {
		// cobra's two forms: the group's own use line and its `<path> [command]` line.
		if strings.TrimSuffix(strings.TrimSuffix(strings.Join(strings.Fields(line), " "), " [command]"), " [flags]") != parent {
			return ""
		}
	}
	commands := larkHelpSection(out, "Available Commands:")
	if len(commands) == 0 {
		return ""
	}
	for _, line := range commands {
		if strings.Fields(line)[0] == words[len(words)-1] {
			return ""
		}
	}
	return MissingCommand
}

// larkHelpSection is the indented lines under a heading of cobra's help (`Usage:`, `Available Commands:`), up to the
// first blank or unindented line; nil without the heading.
func larkHelpSection(out []byte, heading string) []string {
	var lines []string
	in := false
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimRight(line, " \r")
		switch {
		case !in:
			in = line == heading
		case line == "" || !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t"):
			return lines
		default:
			lines = append(lines, line)
		}
	}
	return lines
}

// ReadonlyRisk adds local side effects to the upstream service risk. Only
// established in-memory reads can accept optional file flags in their help,
// and ReadonlyArgs still refuses those flags on the actual invocation.
func ReadonlyRisk(help []byte, risk string, err error, knownRead bool) string {
	if err != nil || risk != "read" {
		return "unknown"
	}
	if !knownRead {
		for _, token := range strings.Fields(string(help)) {
			key, _, _ := strings.Cut(strings.Trim(token, "[],()"), "=")
			if fileOption(key) {
				return "write"
			}
		}
	}
	return risk
}

func fileOption(key string) bool {
	switch key {
	case "-o", "--download-resources", "--overwrite", "--allow-overwrite", "--if-exists", "--transcript",
		"--local-dir", "--file-name", "--config", "--file", "--data", "--input", "--path", "--stdin",
		"--body-file", "--patch-file", "--force", "--upload", "--save", "--export":
		return true
	}
	return strings.HasPrefix(key, "--output") || strings.HasSuffix(key, "-file") || strings.HasSuffix(key, "-path")
}

// ReadonlyArgs shares Cobra's argument boundaries with the route parser.
// This is a veto only. A positive result still needs the node's read proof.
func ReadonlyArgs(args []string, switches, values, printOnly map[string]bool) bool {
	words, flags, unknown := SplitCLIArgs(args, switches, values)
	if unknown || len(args) == 0 {
		return false
	}
	top := len(words) > 0 && printOnly[words[0]]
	if top && len(words) > 1 {
		switch words[0] {
		case "skills":
			if !(words[1] == "list" && len(words) == 2 || words[1] == "read" && len(words) == 3) {
				return false
			}
		case "schema":
			if len(words) != 2 || !strings.Contains(words[1], ".") {
				return false
			}
		case "completion":
			if len(words) != 2 || !slices.Contains([]string{"bash", "zsh", "fish", "powershell"}, words[1]) {
				return false
			}
		default:
			return false
		}
	}
	if len(words) > 0 && words[0] == "api" && (len(words) != 3 || words[1] != "GET" && words[1] != "HEAD") {
		return false
	}
	for _, word := range words {
		if fileValue(word) {
			return false
		}
		lower := strings.ToLower(word)
		for _, marker := range []string{"download", "export", "pull", "screenshot", "transcript"} {
			if strings.Contains(lower, marker) {
				return false
			}
		}
		switch lower {
		case "+version-get", "+cover", "+preview", "+media-preview", "+xml-get":
			return false
		}
	}
	for i := 0; i < len(flags); i++ {
		if flags[i] == "--" {
			return !slices.ContainsFunc(flags[i+1:], fileValue)
		}
		key, value, inline := strings.Cut(flags[i], "=")
		if !switches[key] && !values[key] || fileOption(key) || key == "--profile" || key == "--dry-run" {
			return false
		}
		if top {
			switch key {
			case "--help", "-h", "--version", "-v", "--json", "--format", "--as":
			default:
				return false
			}
		}
		if !inline && !cliSwitch(words, key, switches) {
			i++
			if i == len(flags) {
				return false
			}
			value = flags[i]
		}
		if fileValue(value) {
			return false
		}
	}
	return true
}

func fileValue(value string) bool {
	value = strings.TrimSpace(value)
	return value == "-" || strings.HasPrefix(value, "@")
}

// StaticReadRequest limits proxy reads to GET or HEAD with a closed set of
// options. Reject file inputs before the request parser can open them.
func StaticReadRequest(args []string) bool {
	if len(args) < 2 {
		return false
	}
	method := strings.ToUpper(args[0])
	if method != "GET" && method != "HEAD" {
		return false
	}
	if !strings.HasPrefix(args[1], "/") {
		return false
	}
	for i := 2; i < len(args); i++ {
		arg := args[i]
		if strings.HasPrefix(arg, "--") {
			key, val, inline := strings.Cut(arg, "=")
			switch key {
			case "--silent", "--show-error", "--include":
				if inline {
					return false
				}
			case "--max-time", "--url-query", "--header":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if strings.HasPrefix(val, "@") {
					return false
				}
			default:
				return false
			}
			continue
		}
		if !strings.HasPrefix(arg, "-") || len(arg) < 2 {
			return false
		}
		for j := 1; j < len(arg); j++ {
			switch arg[j] {
			case 's', 'S', 'i':
			case 'm', 'H':
				val := arg[j+1:]
				if val == "" {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if strings.HasPrefix(val, "@") || strings.HasPrefix(strings.TrimPrefix(val, "="), "@") {
					return false
				}
				j = len(arg)
			default:
				return false
			}
		}
	}
	return true
}
