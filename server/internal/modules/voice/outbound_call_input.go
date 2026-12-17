package voice

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
)

// The tool inputs classifyCallApproval lets a spoken answer approve. One parser (parseToolInput) reads every input the
// call tiers and the spoken read-back look at, and one table (toolInputFields) names the keys they know, so the command
// or path a tier checked is the one the read-back speaks (extractToolCommand, extractToolPath). Every key of the input
// is read, and a key the table does not name keeps the request on screen, so a field the read-back does not name cannot
// change what runs or reads.

// toolInputFields maps each key spelling the call tiers know to the field it names: Claude Code's keys, opencode's
// filePath, and the shell aliases runtimes use (cmd, cwd, working_directory, timeout_ms). Keys are compared exactly, as
// the runtimes read them: any other spelling ("Command", "CMD", "c_m_d") names no field, keeps the request on screen and
// is never what the read-back speaks. Every field's own name is one of its spellings.
var toolInputFields = map[string]string{
	"command": "command", "cmd": "command",
	"workdir": "workdir", "cwd": "workdir", "working_directory": "workdir",
	"description": "description",
	"timeout":     "timeout", "timeout_ms": "timeout",
	"run_in_background": "run_in_background",
	"file_path":         "file_path", "filePath": "file_path",
	"path":          "path",
	"notebook_path": "notebook_path",
	"pattern":       "pattern",
	"glob":          "glob",
	"include":       "include",
	"type":          "type",
	"output_mode":   "output_mode",
	"-i":            "-i", "-n": "-n", "-A": "-A", "-B": "-B", "-C": "-C",
	"context":    "context",
	"multiline":  "multiline",
	"head_limit": "head_limit",
	"offset":     "offset",
	"limit":      "limit",
	"pages":      "pages",
}

// toolInput is a tool input parseToolInput read: the value of each field toolInputFields names, and whether the input
// also had a key that names no field.
type toolInput struct {
	fields  map[string]json.RawMessage
	unknown bool
}

// parseToolInput reads raw token by token, as shellread.InputCommand does: false unless raw is a single JSON object
// (not empty, null, an array or a scalar) in which no field appears twice, comparing keys once their escapes are decoded
// ("\u0063ommand" is "command") and spellings of one field as that field ("command" and "cmd", "cwd" and "workdir",
// "file_path" and "filePath"). A runtime may honour either copy of a repeated key, so neither can be checked alone.
func parseToolInput(raw json.RawMessage) (toolInput, bool) {
	if !json.Valid(raw) {
		return toolInput{}, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return toolInput{}, false
	}
	in := toolInput{fields: map[string]json.RawMessage{}}
	seen := map[string]bool{}
	for d.More() {
		tok, err := d.Token()
		key, isKey := tok.(string)
		if err != nil || !isKey {
			return toolInput{}, false
		}
		var val json.RawMessage
		if d.Decode(&val) != nil {
			return toolInput{}, false
		}
		field, known := toolInputFields[key]
		if !known {
			field = key // never a field's name: every field's name is one of its spellings
		}
		if seen[field] {
			return toolInput{}, false
		}
		seen[field] = true
		if known {
			in.fields[field] = val
		} else {
			in.unknown = true
		}
	}
	return in, true
}

// text is a field's string value, trimmed: "" when the field is absent or null, and false when it holds anything but a
// string.
func (in toolInput) text(field string) (string, bool) {
	val, there := in.fields[field]
	if !there {
		return "", true
	}
	var s string
	if json.Unmarshal(val, &s) != nil {
		return "", false
	}
	return strings.TrimSpace(s), true
}

// extractToolCommand is the command the spoken read-back names: the field shellToolCommand checks.
func extractToolCommand(raw json.RawMessage) string {
	in, ok := parseToolInput(raw)
	if !ok {
		return ""
	}
	command, _ := in.text("command")
	return command
}

// extractToolPath is the file or directory the spoken read-back names: the first of the path fields
// isSafeReadOnlyToolInput checks that holds one.
func extractToolPath(raw json.RawMessage) string {
	in, ok := parseToolInput(raw)
	if !ok {
		return ""
	}
	for _, field := range []string{"file_path", "path", "notebook_path"} {
		if p, _ := in.text(field); p != "" {
			return p
		}
	}
	return ""
}

// What one field of a read-only tool's input holds.
const (
	readInputUnknown = iota // a field read-only tools do not take: it may name a file or change what runs
	readInputPath           // a file or directory: inside the workspace, no dot-prefixed segment
	readInputGlob           // a glob of names: every expansion inside the workspace, naming no hidden file
	readInputRegex          // Grep's pattern, a regular expression: only the outside-the-workspace checks
	readInputOption         // a flag, a count or a mode: names no file
)

// Bounds on the globs the hub expands (expandGlobBraces); a glob past any of them stays on screen.
const (
	maxGlobBytes       = 1024 // the glob's own length
	maxGlobBraceGroups = 8    // brace groups, "{a}" included
	maxGlobExpansions  = 64   // the names its braces expand to
)

// readOnlyInputField says what a field of a read-only tool's input holds (toolInputFields): Claude Code's Read, Grep,
// Glob and LS, and opencode's filePath and include.
func readOnlyInputField(tool, field string) int {
	switch field {
	case "file_path", "path", "notebook_path":
		return readInputPath
	case "glob", "include":
		return readInputGlob
	case "pattern":
		if tool == "grep" {
			return readInputRegex
		}
		return readInputGlob
	case "type", "output_mode", "-i", "-n", "-A", "-B", "-C", "context", "multiline", "head_limit", "offset", "limit", "pages":
		return readInputOption
	default:
		return readInputUnknown
	}
}

// isSafeReadOnlyToolInput ensures read-only tools (Read, Grep, Glob, LS) stay inside cwd, never traverse outside via a
// glob or pattern (L-6), and never name a hidden file such as .env or .git/config, whichever field holds it: every path
// field is checked, not only the first ({"file_path":"README.md","path":".env"}), and an input parseToolInput refuses,
// or with a field a read-only tool does not take, is not safe. tool is the lower-case tool name: Grep's pattern is a
// regular expression, not a path, so only the outside-the-workspace checks see it.
func isSafeReadOnlyToolInput(cwd, tool string, raw json.RawMessage) bool {
	in, ok := parseToolInput(raw)
	if !ok || in.unknown {
		return false
	}
	for field, val := range in.fields {
		kind := readOnlyInputField(tool, field)
		switch kind {
		case readInputUnknown:
			return false
		case readInputOption:
			if !jsonScalar(val) {
				return false
			}
			continue
		}
		s, ok := in.text(field)
		if !ok {
			return false
		}
		if s == "" {
			continue
		}
		switch kind {
		case readInputPath:
			if !pathWithinWorkspace(cwd, s) || hasDotSegment(cwd, s) || windowsSpelled(s) {
				return false
			}
		case readInputGlob:
			if globLeavesWorkspace(s) || globNamesHidden(s) {
				return false
			}
		case readInputRegex:
			if namesOutsideWorkspace(s) {
				return false
			}
		}
	}
	return true
}

// jsonScalar: raw is a string, number, boolean or null, not an object or array.
func jsonScalar(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) > 0 && raw[0] != '{' && raw[0] != '['
}

// namesOutsideWorkspace: a name or pattern that may reach past the workspace: absolute ("/etc/passwd"), in the home
// directory ("~/notes"), climbing out (".."), or holding a NUL. Leading spaces do not hide it (" /etc/passwd").
func namesOutsideWorkspace(s string) bool {
	s = strings.TrimSpace(s)
	return strings.HasPrefix(s, "/") || strings.HasPrefix(s, "~") || filepath.IsAbs(s) ||
		strings.Contains(s, "..") || strings.ContainsRune(s, '\x00')
}

// windowsSpelled: a path or glob written for a Windows computer, with a backslash or a drive ("C:\Users\me\.ssh",
// "C:/Windows"). The hub runs on macOS or Linux and cannot tell where such a name points or whether it is hidden.
func windowsSpelled(s string) bool {
	s = strings.TrimSpace(s)
	if strings.ContainsRune(s, '\\') {
		return true
	}
	return len(s) >= 2 && s[1] == ':' && (asciiAlnumRun(s[0]) == 1 || asciiAlnumRun(s[0]) == 2)
}

// globLeavesWorkspace: a brace expansion of the glob is outside the workspace (namesOutsideWorkspace) or spelled for
// Windows (windowsSpelled): "{/etc/passwd,README.md}", "{,/}etc/passwd" and "{,~}/secrets.txt" each expand to one. A
// glob the hub does not expand (globExpansions) counts as well.
func globLeavesWorkspace(pattern string) bool {
	expansions, ok := globExpansions(pattern)
	return !ok || slices.ContainsFunc(expansions, func(p string) bool { return namesOutsideWorkspace(p) || windowsSpelled(p) })
}

// globNamesHidden reports whether a glob may name a hidden (dot-prefixed) file or directory, failing closed. Braces are
// expanded first ("{,}.env" is ".env", "**/*.{ts,tsx}" is "**/*.ts" and "**/*.tsx"), and a segment of an expansion
// counts when it starts with a dot (".env", "**/.env*", ".git/**"; "." alone is the current directory, and ".." is
// refused by globLeavesWorkspace) or uses what the hub would have to evaluate the way the matcher does: a character
// class other than letters, digits and ranges within a-z, A-Z or 0-9 ("[.]env", "*[.]env", "[].]env", "[,-0]env",
// "[^a-z]env"), an escape ("\.env"), negation or extended-glob syntax ("[!a-z]env", "@(.env)"), or braces it does not
// expand (globExpansions).
//
// Wildcards do not count: "*" and "?" match a leading dot only as they match any character ("*.go"). A search with no
// glob reaches hidden files as well when the runtime includes them (Claude Code's Grep and Glob do), so this keeps on
// screen a request that names a hidden file, not every search that could reach one.
func globNamesHidden(pattern string) bool {
	expansions, ok := globExpansions(pattern)
	return !ok || slices.ContainsFunc(expansions, func(p string) bool {
		return slices.ContainsFunc(strings.Split(p, "/"), globSegmentHidden)
	})
}

// globExpansions is the names a glob's braces expand to (expandGlobBraces); false for a glob with an escape, negation
// or extended-glob syntax, or with braces and character classes inside each other (classesTangleBraces), which the
// hub does not evaluate.
func globExpansions(pattern string) ([]string, bool) {
	if strings.ContainsAny(pattern, `\!()|`) || classesTangleBraces(pattern) {
		return nil, false
	}
	return expandGlobBraces(pattern)
}

// classesTangleBraces: a brace inside a character class ("[a{,-}z]env"), a class inside a brace group ("{[.],a}env"),
// or a class left open. Matchers (ripgrep's globset, fnmatch, filepath.Match) read a brace inside a class as a plain
// character, so "[a{,-}z]" holds the range from "," to "}", which takes in "." and "/": expanding the braces first
// would check "[az]" and "[a-z]" instead, neither of which matches ".env". The scan reads the first "]" as the class's
// end; a class that starts with "]" is not plain anyway (plainGlobClass).
func classesTangleBraces(pattern string) bool {
	inClass, inBraces := false, false
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; {
		case inClass:
			if c == ']' {
				inClass = false
			} else if c == '{' || c == '}' {
				return true
			}
		case c == '[' || c == ']':
			if inBraces {
				return true
			}
			inClass = c == '['
		case c == '{':
			inBraces = true
		case c == '}':
			inBraces = false
		}
	}
	return inClass
}

// expandGlobBraces expands a glob's brace alternatives, which may hold "/" and may be empty; false when a brace is
// unbalanced or nested (ripgrep refuses nested ones) or the glob passes a bound: longer than maxGlobBytes, more than
// maxGlobBraceGroups groups or more than maxGlobExpansions names. The bounds are checked before any name is built, and
// names are built left to right, so the work is at most maxGlobExpansions names of at most maxGlobBytes per part.
func expandGlobBraces(pattern string) ([]string, bool) {
	if len(pattern) > maxGlobBytes {
		return nil, false
	}
	var parts [][]string // each part's alternatives; a literal is a part with one
	groups, names := 0, 1
	for rest := pattern; ; {
		open, closing := strings.IndexByte(rest, '{'), strings.IndexByte(rest, '}')
		if open < 0 {
			if closing >= 0 {
				return nil, false
			}
			parts = append(parts, []string{rest})
			break
		}
		if closing < open || strings.IndexByte(rest[open+1:closing], '{') >= 0 {
			return nil, false
		}
		groups++
		names *= strings.Count(rest[open+1:closing], ",") + 1
		if groups > maxGlobBraceGroups || names > maxGlobExpansions {
			return nil, false
		}
		parts = append(parts, []string{rest[:open]}, strings.Split(rest[open+1:closing], ","))
		rest = rest[closing+1:]
	}
	out := []string{""}
	for _, alts := range parts {
		next := make([]string, 0, len(out)*len(alts))
		for _, prefix := range out {
			for _, alt := range alts {
				next = append(next, prefix+alt)
			}
		}
		out = next
	}
	return out, true
}

// globSegmentHidden: one segment of a brace-free glob may match a dot-prefixed name (globNamesHidden).
func globSegmentHidden(seg string) bool {
	if seg == "" || seg == "." || seg == "**" {
		return false
	}
	if strings.HasPrefix(seg, ".") {
		return true
	}
	for i := 0; i < len(seg); i++ {
		switch seg[i] {
		case '[':
			end := strings.IndexByte(seg[i+1:], ']')
			if end < 0 || !plainGlobClass(seg[i+1:i+1+end]) {
				return true
			}
			i += 1 + end
		case ']', '{', '}':
			return true
		}
	}
	return false
}

// plainGlobClass: the inside of a character class is letters, digits and ranges within a-z, A-Z or 0-9 ("a-z0-9"),
// which never match a dot; a leading "^" (negation), "]" or any other character is not plain.
func plainGlobClass(class string) bool {
	if class == "" {
		return false
	}
	for i := 0; i < len(class); i++ {
		lo := class[i]
		if asciiAlnumRun(lo) == 0 {
			return false
		}
		if i+2 < len(class) && class[i+1] == '-' {
			hi := class[i+2]
			if asciiAlnumRun(hi) != asciiAlnumRun(lo) || hi < lo {
				return false
			}
			i += 2
		}
	}
	return true
}

// asciiAlnumRun: 1 for a-z, 2 for A-Z, 3 for 0-9, 0 for any other byte.
func asciiAlnumRun(c byte) int {
	switch {
	case c >= 'a' && c <= 'z':
		return 1
	case c >= 'A' && c <= 'Z':
		return 2
	case c >= '0' && c <= '9':
		return 3
	default:
		return 0
	}
}

// shellToolCommand is the one command a shell permission's input runs, and false when the input could make it run
// anything else or anywhere else than the read-back says (extractToolCommand reads the same field): an input
// parseToolInput refuses (so not both "command" and "cmd"), no command, a working directory other than the session's
// (cwd), or any field other than a description, a timeout or running in the background (an environment, a shell).
func shellToolCommand(cwd string, raw json.RawMessage) (string, bool) {
	in, ok := parseToolInput(raw)
	if !ok || in.unknown {
		return "", false
	}
	command, ok := in.text("command")
	if !ok || command == "" {
		return "", false
	}
	for field, val := range in.fields {
		switch field {
		case "command":
		case "workdir":
			dir, ok := in.text(field)
			if !ok || dir != "" && (cwd == "" || filepath.Clean(dir) != filepath.Clean(cwd)) {
				return "", false
			}
		case "description", "timeout", "run_in_background":
			if !jsonScalar(val) {
				return "", false
			}
		default:
			return "", false
		}
	}
	return command, true
}
