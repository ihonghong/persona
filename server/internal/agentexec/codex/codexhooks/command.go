package codexhooks

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// Command is the node subcommand the Codex hook invokes (nodecmd routes it to
// RunCodexHook).
const Command = "codex-hook"

// legacyNodeBinary and legacyDaemonBinary are the pre-Persona binary spellings
// (compat.NodeUpgrade / compat.DaemonBinary); old installs still carry them.
const (
	legacyNodeBinary   = "jarvis-node"
	legacyDaemonBinary = "jarvisd"
)

// Binary reports whether path is a Persona node or daemon binary, including the
// legacy spellings old installs still use.
func Binary(path string) bool {
	name := strings.TrimSuffix(strings.ToLower(codexdiscovery.CrossBaseName(path)), ".exe")
	return name == "persona-node" || name == "personad" || name == legacyNodeBinary || name == legacyDaemonBinary
}

// CommandLine is the hook command line for the Persona node at dir/bin with the
// codex-hook subcommand.
func CommandLine(dir, bin string) string {
	return CommandLineFor(dir, bin, Command)
}

// CommandLineFor builds the hook command line for the given subcommand. The
// Windows branch keeps the cmd.exe quoting and drops the POSIX "exec " prefix;
// the POSIX branch keeps it so Codex is the hook's parent shell-wise.
func CommandLineFor(dir, bin, command string) string {
	name := "persona-node"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	resolved := filepath.Join(dir, "bin", name)
	if st, err := os.Stat(resolved); err != nil || !st.Mode().IsRegular() {
		resolved = bin // selfProgram supplies the stable spelling of monolithic installs too.
	}
	quote := shellQuote
	prefix := "exec " // Keep Codex as the hook's parent when its command shell is POSIX.
	if runtime.GOOS == "windows" {
		quote = func(arg string) string { return `"` + arg + `"` } // Codex uses cmd.exe /C on Windows.
		prefix = ""
	}
	return prefix + quote(resolved) + " " + command + " " + nodeclient.HomeFlag + " " + quote(dir)
}

// shellQuote makes s one word that reads back as s in the shells a node runs
// commands in (the sh family and fish). It is the leaf-local copy of
// osproc.ShellQuote, kept identical so hook command bytes do not change.
func shellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r == '/' || r == '.' || r == '-' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z')
	}) < 0 {
		return s
	}
	return "'" + shellQuoteEscapes.Replace(s) + "'"
}

// shellQuoteEscapes closes shellQuote's quotes around each quote and backslash.
var shellQuoteEscapes = strings.NewReplacer(`'`, `'\''`, `\`, `'\\'`)

// shellWords splits s into words as a POSIX shell would before expanding anything: blanks separate, quotes and
// backslashes are removed, and an unquoted ; & | && || is a word of its own. Nothing is expanded or run. It is the
// leaf-local copy of the node package's shellWords.
func shellWords(s string) []string {
	var words []string
	var cur strings.Builder
	in := false
	flush := func() {
		if in {
			words = append(words, cur.String())
			cur.Reset()
			in = false
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n':
			flush()
		case c == '\'':
			in = true
			j := strings.IndexByte(s[i+1:], '\'')
			if j < 0 {
				cur.WriteString(s[i+1:])
				i = len(s)
				continue
			}
			cur.WriteString(s[i+1 : i+1+j])
			i += j + 1
		case c == '"':
			in = true
			for i++; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' && i+1 < len(s) && strings.IndexByte("\"\\$`", s[i+1]) >= 0 {
					i++
				}
				cur.WriteByte(s[i])
			}
		case c == '\\':
			in = true
			if i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
			}
		case c == ';' || c == '&' || c == '|':
			flush()
			op := string(c)
			if c != ';' && i+1 < len(s) && s[i+1] == c {
				op += string(c)
				i++
			}
			words = append(words, op)
		default:
			in = true
			cur.WriteByte(c)
		}
	}
	flush()
	return words
}
