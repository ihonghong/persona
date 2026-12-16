package shellread

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
)

var (
	gwCmdNameRe = lazyre.New(`^[A-Za-z0-9._-]+$`)
	gwPsColsRe  = lazyre.New(`^[A-Za-z0-9_,=%: -]+$`)
	gwPsPIDsRe  = lazyre.New(`^[0-9]+(?:,[0-9]+)*$`)
)

func isCommandLookupFlag(word string) (lookup, valid bool) {
	if !strings.HasPrefix(word, "-") || len(word) < 2 || strings.HasPrefix(word, "--") {
		return false, false
	}
	for i := 1; i < len(word); i++ {
		switch word[i] {
		case 'p':
		case 'v', 'V':
			lookup = true
		default:
			return false, false
		}
	}
	return lookup, true
}

func proveWhichArgs(args []string) bool {
	if len(args) == 0 || len(args) > 16 {
		return false
	}
	seenName := false
	for _, a := range args {
		if a == "-a" && !seenName {
			continue
		}
		if strings.HasPrefix(a, "-") || !gwCmdNameRe.MatchString(a) {
			return false
		}
		seenName = true
	}
	return seenName
}

func proveCommandVArgs(args []string) bool {
	if len(args) < 2 {
		return false
	}
	i := 0
	lookup := false
	for i < len(args) {
		a := args[i]
		if a == "--" {
			i++
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			break
		}
		isLookup, valid := isCommandLookupFlag(a)
		if !valid {
			return false
		}
		lookup = lookup || isLookup
		i++
	}
	names := args[i:]
	if !lookup || len(names) == 0 || len(names) > 16 {
		return false
	}
	for _, a := range names {
		if strings.HasPrefix(a, "-") || !gwCmdNameRe.MatchString(a) {
			return false
		}
	}
	return true
}

func validPsCols(v string) bool {
	trimmed := strings.TrimSpace(v)
	return trimmed != "" && !strings.HasPrefix(trimmed, "-") && gwPsColsRe.MatchString(v)
}

func provePsArgs(args []string) bool {
	if len(args) == 0 {
		return true
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "--") {
			flag, val, inline := strings.Cut(a, "=")
			switch flag {
			case "--no-headers":
				if inline {
					return false
				}
			case "--format":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if !validPsCols(val) {
					return false
				}
			case "--pid":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if !gwPsPIDsRe.MatchString(val) {
					return false
				}
			default:
				return false
			}
			continue
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			// POSIX dashed flags only: reject macOS/BSD -E (environment dump) and unknown flags.
			for j := 1; j < len(a); j++ {
				switch a[j] {
				case 'e', 'f', 'A', 'a', 'x', 'w':
				case 'o':
					val := a[j+1:]
					if val == "" {
						if i+1 >= len(args) {
							return false
						}
						i++
						val = args[i]
					}
					if !validPsCols(val) {
						return false
					}
					j = len(a)
				case 'p':
					val := a[j+1:]
					if val == "" {
						if i+1 >= len(args) {
							return false
						}
						i++
						val = args[i]
					}
					if !gwPsPIDsRe.MatchString(val) {
						return false
					}
					j = len(a)
				default:
					return false
				}
			}
			continue
		}
		switch a {
		case "aux", "auxw", "auxww", "ax", "axw", "axww":
		case "axo", "axwo", "axwwo":
			if i+1 >= len(args) || !validPsCols(args[i+1]) {
				return false
			}
			i++
		default:
			// Reject BSD `e` (environment dump, e.g., `ps auxe`, `ps eww`, `ps e`) and all other unknown flags.
			return false
		}
	}
	return true
}

var (
	gwJqSafeIdentRe  = lazyre.New(`^[A-Za-z_][A-Za-z0-9_]*$`)
	gwJqSafeBuiltins = map[string]bool{
		"keys": true, "keys_unsorted": true, "length": true, "type": true,
		"values": true, "empty": true, "first": true, "last": true,
		"reverse": true, "sort": true, "unique": true, "add": true,
		"min": true, "max": true, "tonumber": true, "tostring": true,
		"not": true, "ascii_downcase": true, "ascii_upcase": true,
		"flatten": true, "to_entries": true, "from_entries": true,
	}
)

// stdinJq permits jq ONLY as a pure stdin filter with safe output
// formatting flags (no -n/--null-input, no -L/--library-path, no file flags),
// zero file operands, and a strictly allowlisted read-only filter expression.
func stdinJq(args []string) bool {
	// Deliberately excludes -n/--null-input, -L/--library-path, -f/--from-file,
	// --rawfile, --slurpfile, --argfile, --arg, --argjson.
	const shortBool = "rceSMasjCR"
	afterEnd := false
	filterSeen := false
	for _, a := range args {
		if !afterEnd && a == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && !filterSeen && strings.HasPrefix(a, "--") {
			switch a {
			case "--raw-output", "--compact-output", "--exit-status", "--sort-keys",
				"--monochrome-output", "--ascii-output", "--slurp",
				"--join-output", "--color-output", "--raw-input", "--tab", "--raw-output0":
				continue
			default:
				return false
			}
		}
		if !afterEnd && !filterSeen && strings.HasPrefix(a, "-") && len(a) > 1 {
			for j := 1; j < len(a); j++ {
				if !strings.ContainsRune(shortBool, rune(a[j])) {
					return false
				}
			}
			continue
		}
		if !filterSeen {
			if !isSafeJqFilterExpr(a) {
				return false
			}
			filterSeen = true
			continue
		}
		// Any positional argument after the filter is a file operand: rejected for Tier 0.
		return false
	}
	return filterSeen
}

// isSafeJqFilterExpr enforces a strict allowlisted pure read-only jq subset
// (field/index traversal and pure read-only builtins separated by `|`).
// Rejects all module imports/includes (with or without whitespace), quotes,
// semicolons, `::`, `$` variables, and unsafe builtins.
func isSafeJqFilterExpr(expr string) bool {
	expr = strings.TrimSpace(expr)
	if expr == "" || len(expr) > 256 {
		return false
	}
	// Reject quotes, semicolons, module separators, variables, escapes, control chars.
	if strings.ContainsAny(expr, `"'`+";$\\`\n\r\x00") || strings.Contains(expr, "::") {
		return false
	}
	// Every stage must be either an allowlisted pure read-only builtin or a strict
	// `.field` / `[index]` JSON path (where identifiers after `.` are object keys,
	// not jq builtin calls such as `env`, `error`, `debug`, or `input`).
	for _, stage := range strings.Split(expr, "|") {
		stage = strings.TrimSpace(stage)
		if stage == "" {
			return false
		}
		if gwJqSafeBuiltins[stage] {
			continue
		}
		if !isSafeJqFieldPath(stage) {
			return false
		}
	}
	return true
}

func isSafeJqInt(s string) bool {
	if strings.HasPrefix(s, "-") {
		s = s[1:]
	}
	return digits(s)
}

// isSafeJqFieldPath accepts pure JSON path projections such as `.`, `.name`,
// `.data.id`, `.items[]`, `.items[0].name`, `.items[-1]`, `.items[0:5]`, `.a?.b`.
func isSafeJqFieldPath(s string) bool {
	if s == "." {
		return true
	}
	if !strings.HasPrefix(s, ".") {
		return false
	}
	i := 0
	for i < len(s) {
		switch s[i] {
		case '.':
			i++
			if i == len(s) {
				return false
			}
			if s[i] == '[' {
				continue
			}
			start := i
			for i < len(s) && ((s[i] >= 'A' && s[i] <= 'Z') || (s[i] >= 'a' && s[i] <= 'z') || (s[i] >= '0' && s[i] <= '9') || s[i] == '_') {
				i++
			}
			if i == start || !gwJqSafeIdentRe.MatchString(s[start:i]) {
				return false
			}
		case '[':
			closeIdx := strings.IndexByte(s[i+1:], ']')
			if closeIdx < 0 {
				return false
			}
			inner := s[i+1 : i+1+closeIdx]
			if inner != "" {
				if left, right, hasColon := strings.Cut(inner, ":"); hasColon {
					if left == "" && right == "" {
						return false
					}
					if (left != "" && !isSafeJqInt(left)) || (right != "" && !isSafeJqInt(right)) {
						return false
					}
				} else if !isSafeJqInt(inner) {
					return false
				}
			}
			i += closeIdx + 2
		case '?':
			i++
		default:
			return false
		}
	}
	return true
}

func CommandLookup(w []string) bool {
	if len(w) < 2 {
		return false
	}
	switch w[0] {
	case "which", "type":
		return proveWhichArgs(w[1:])
	case "command":
		return proveCommandVArgs(w[1:])
	}
	return false
}
func ProcessQuery(w []string) bool {
	return len(w) > 0 && (w[0] == "ps" && provePsArgs(w[1:]) || w[0] == "docker" && len(w) > 1 && w[1] == "ps" && ContainerQuery(w))
}
func YqQuery(w []string) bool {
	if len(w) < 2 || w[0] != "yq" {
		return false
	}
	a := w[1:]
	if a[0] == "eval" || a[0] == "e" {
		a = a[1:]
	}
	return len(a) == 1 && strings.HasPrefix(a[0], ".") && isSafeJqFilterExpr(a[0])
}

// YqReads reports whether yq args run a safe read-only projection over stdin or file operands.
func YqReads(args []string) bool {
	if len(args) == 0 {
		return false
	}
	if args[0] == "eval" || args[0] == "e" {
		args = args[1:]
	}
	if len(args) == 0 || !strings.HasPrefix(args[0], ".") || !isSafeJqFilterExpr(args[0]) {
		return false
	}
	afterEnd := false
	for _, f := range args[1:] {
		if !afterEnd && f == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(f, "-") && f != "-" {
			return false
		}
		if strings.ContainsRune(f, 0) {
			return false
		}
	}
	return true
}

// Consume a required flag argument exactly once, including the inline form.
// A following option must never disappear into a missing value.
func optionValue(w []string, i *int) (string, string, bool) {
	k, v, inline := strings.Cut(w[*i], "=")
	if !inline {
		if *i+1 >= len(w) {
			return k, "", false
		}
		*i++
		v = w[*i]
	}
	return k, v, v != "" && !strings.HasPrefix(v, "-")
}

func safeSince(s string) bool {
	if digits(s) {
		return true
	}
	if d, err := time.ParseDuration(s); err == nil {
		return d >= 0
	}
	_, err := time.Parse(time.RFC3339, s)
	return err == nil
}

func dockerFilter(v string) bool {
	k, val, ok := strings.Cut(v, "=")
	return ok && BareName(k) && val != ""
}

var dockerProjection = lazyre.New("^[{][{][.][A-Za-z0-9_.]+[}][}]([\\t :|-]+[{][{][.][A-Za-z0-9_.]+[}][}])*$")

func ContainerQuery(w []string) bool {
	if len(w) < 2 || w[0] != "docker" {
		return false
	}
	cmd := w[1]
	switch cmd {
	case "network", "volume":
		return len(w) == 3 && w[2] == "ls"
	case "compose":
		if len(w) < 3 || w[2] != "ps" {
			return false
		}
		for _, arg := range w[3:] {
			switch arg {
			case "-a", "--all", "-q", "--quiet", "-aq", "-qa":
			default:
				return false
			}
		}
		return true
	case "ps", "images", "logs", "inspect", "version", "info", "stats":
	default:
		return false
	}
	formatted, noStream := false, false
	operands := 0
	for i := 2; i < len(w); i++ {
		switch w[i] {
		case "--no-stream":
			if cmd != "stats" {
				return false
			}
			noStream = true
		case "-a", "--all", "-q", "--quiet", "-aq", "-qa", "--no-trunc":
			if cmd != "ps" && cmd != "images" && cmd != "stats" {
				return false
			}
		case "-l", "--latest", "-s", "--size":
			if cmd != "ps" {
				return false
			}
		case "-t", "--timestamps":
			if cmd != "logs" {
				return false
			}
		default:
			if !strings.HasPrefix(w[i], "-") {
				if !BareName(w[i]) {
					return false
				}
				operands++
				continue
			}
			if cmd == "logs" || cmd == "ps" {
				if v, ok := strings.CutPrefix(w[i], "-n"); ok && v != "" && !strings.HasPrefix(v, "=") {
					if !digits(v) {
						return false
					}
					continue
				}
			}
			k, v, ok := optionValue(w, &i)
			if !ok {
				return false
			}
			switch k {
			case "--tail":
				if cmd != "logs" || !digits(v) {
					return false
				}
			case "--last":
				if cmd != "ps" || !digits(v) {
					return false
				}
			case "-n":
				if (cmd != "logs" && cmd != "ps") || !digits(v) {
					return false
				}
			case "--since", "--until":
				if cmd != "logs" || !safeSince(v) {
					return false
				}
			case "--filter":
				if (cmd != "ps" && cmd != "images") || !dockerFilter(v) {
					return false
				}
			case "--format", "-f":
				if k == "-f" && (cmd == "ps" || cmd == "images") {
					if !dockerFilter(v) {
						return false
					}
					continue
				}
				if k == "-f" && cmd != "inspect" {
					return false
				}
				if formatted || cmd == "logs" {
					return false
				}
				formatted = true
				if cmd == "inspect" {
					switch v {
					case "{{.State.Status}}", "{{.State.Health.Status}}", "{{.Name}}", "{{.Image}}":
					default:
						return false
					}
				} else {
					lower := strings.ToLower(v)
					if !dockerProjection.MatchString(v) || strings.Contains(lower, "env") || strings.Contains(lower, "config") || strings.Contains(lower, "mounts") {
						return false
					}
				}
			default:
				return false
			}
		}
	}
	switch cmd {
	case "stats":
		return noStream
	case "inspect":
		return formatted && operands > 0
	case "logs":
		return operands == 1
	}
	return true
}

var kubeSortPathRe = lazyre.New(`^\.[A-Za-z0-9_.\[\]-]+$`)

func KubeQuery(w []string) bool {
	if len(w) < 2 || w[0] != "kubectl" {
		return false
	}
	for _, arg := range w[1:] {
		lower := strings.ToLower(arg)
		if strings.Contains(lower, "secret") || strings.Contains(lower, "template") || strings.Contains(lower, "file") || strings.Contains(arg, "..") {
			return false
		}
		for _, part := range strings.FieldsFunc(lower, func(r rune) bool { return strings.ContainsRune(",./=:", r) }) {
			if strings.TrimSpace(part) == "sec" {
				return false
			}
		}
	}
	subIdx := 1
	for subIdx < len(w) && strings.HasPrefix(w[subIdx], "-") {
		k, v, ok := optionValue(w, &subIdx)
		if !ok || (k != "-n" && k != "--namespace") || !BareName(v) {
			return false
		}
		subIdx++
	}
	if subIdx >= len(w) {
		return false
	}
	sub := w[subIdx]
	switch sub {
	case "get", "describe", "logs", "explain", "version", "top", "api-resources":
	default:
		return false
	}
	for i := subIdx + 1; i < len(w); i++ {
		if !strings.HasPrefix(w[i], "-") {
			continue
		}
		switch w[i] {
		case "-A", "--all-namespaces", "--client", "--no-headers":
			continue
		case "-p", "--previous", "--timestamps", "--all-containers", "--prefix":
			if sub != "logs" {
				return false
			}
			continue
		case "--show-labels":
			if sub != "get" {
				return false
			}
			continue
		case "--ignore-not-found":
			if sub != "get" && sub != "describe" {
				return false
			}
			continue
		case "--containers":
			if sub != "top" {
				return false
			}
			continue
		}
		k, v, ok := optionValue(w, &i)
		if !ok {
			return false
		}
		switch k {
		case "-n", "--namespace", "-c", "--container":
			if !BareName(v) {
				return false
			}
		case "--tail":
			if !digits(v) {
				return false
			}
		case "--since":
			if !safeSince(v) {
				return false
			}
		case "--since-time":
			if sub != "logs" {
				return false
			}
			if _, err := time.Parse(time.RFC3339, v); err != nil {
				return false
			}
		case "--field-selector":
			if sub != "get" {
				return false
			}
		case "--sort-by":
			switch sub {
			case "top":
				if v != "cpu" && v != "memory" {
					return false
				}
			case "get":
				if !kubeSortPathRe.MatchString(v) {
					return false
				}
			default:
				return false
			}
		case "-o", "--output":
			switch v {
			case "wide", "yaml", "json", "name":
			default:
				if !strings.HasPrefix(v, "jsonpath=") {
					return false
				}
			}
		case "-l", "--selector":
		default:
			return false
		}
	}
	return true
}

func validLsofPortRange(s string) bool {
	if s == "" {
		return false
	}
	lo, hi, hasRange := strings.Cut(s, "-")
	if !hasRange {
		return digits(lo)
	}
	return digits(lo) && digits(hi)
}

func validLsofInternetSpec(s string) bool {
	if s == "" {
		return false
	}
	if s[0] == '4' || s[0] == '6' {
		s = s[1:]
	}
	if len(s) >= 3 && (strings.EqualFold(s[:3], "TCP") || strings.EqualFold(s[:3], "UDP")) {
		s = s[3:]
	}
	if s == "" {
		return true
	}
	if s[0] != ':' {
		return false
	}
	return validLsofPortRange(s[1:])
}

func validLsofStateSpec(s string) bool {
	proto, state, ok := strings.Cut(s, ":")
	if !ok || !strings.EqualFold(proto, "TCP") {
		return false
	}
	switch strings.ToUpper(state) {
	case "LISTEN", "ESTABLISHED", "SYN_SENT", "SYN_RECV",
		"FIN_WAIT_1", "FIN_WAIT_2", "TIME_WAIT", "CLOSE",
		"CLOSE_WAIT", "LAST_ACK", "CLOSING", "CLOSED", "BOUND", "IDLE":
		return true
	default:
		return false
	}
}

func validLsofPIDList(s string) bool {
	if s == "" {
		return false
	}
	for _, part := range strings.Split(s, ",") {
		if !digits(part) {
			return false
		}
	}
	return true
}

func LsofQuery(w []string) bool {
	if len(w) < 1 || w[0] != "lsof" {
		return false
	}
	for i := 1; i < len(w); i++ {
		arg := w[i]
		if len(arg) < 2 || arg[0] != '-' {
			return false
		}
		flags := arg[1:]
		for j := 0; j < len(flags); j++ {
			switch flags[j] {
			case 'n', 'P', 'U', 't', 'a':
				continue
			case 'i':
				rest := flags[j+1:]
				if rest == "" {
					if i+1 < len(w) && validLsofInternetSpec(w[i+1]) {
						i++
					}
					j = len(flags)
					continue
				}
				if validLsofInternetSpec(rest) {
					j = len(flags)
					continue
				}
				// Otherwise `-i` has no inline spec and is followed by more short flags (e.g. `-nPiU`).
			case 's':
				val := flags[j+1:]
				if val == "" {
					if i+1 >= len(w) {
						return false
					}
					i++
					val = w[i]
				}
				if !validLsofStateSpec(val) {
					return false
				}
				j = len(flags)
			case 'p':
				val := flags[j+1:]
				if val == "" {
					if i+1 >= len(w) {
						return false
					}
					i++
					val = w[i]
				}
				if !validLsofPIDList(val) {
					return false
				}
				j = len(flags)
			default:
				return false
			}
		}
	}
	return true
}

const treeShortBoolFlags = "adfspugDhxNCncrQvq"

var treeFlag = lazyre.New("^-[" + treeShortBoolFlags + "]+$")

// TreeFlagTakesNext reports whether arg is a single-dash short-flag bundle
// accepted by TreeReads whose final character ('L', 'I', or 'P') consumes the
// following argument.
func TreeFlagTakesNext(arg string) bool {
	return treeShortValueFlag(arg) != 0
}

func treeShortValueFlag(arg string) byte {
	if len(arg) < 2 || arg[0] != '-' || arg[1] == '-' {
		return 0
	}
	last := arg[len(arg)-1]
	if last != 'L' && last != 'I' && last != 'P' {
		return 0
	}
	for i := 1; i < len(arg)-1; i++ {
		if strings.IndexByte(treeShortBoolFlags, arg[i]) < 0 {
			return 0
		}
	}
	return last
}

func TreeReads(w []string) bool {
	if len(w) == 0 || w[0] != "tree" {
		return false
	}
	afterEnd := false
	for i := 1; i < len(w); i++ {
		if afterEnd {
			continue
		}
		if w[i] == "--" {
			afterEnd = true
			continue
		}
		switch treeShortValueFlag(w[i]) {
		case 'L':
			if i+1 >= len(w) || !digits(w[i+1]) {
				return false
			}
			i++
			continue
		case 'I', 'P':
			if i+1 >= len(w) || w[i+1] == "" || strings.HasPrefix(w[i+1], "-") {
				return false
			}
			i++
			continue
		}
		if v, ok := strings.CutPrefix(w[i], "-L"); ok && digits(v) {
			continue
		}
		if strings.HasPrefix(w[i], "--") {
			switch w[i] {
			case "--dirsfirst", "--filesfirst", "--noreport", "--gitignore", "--prune",
				"--si", "--du", "--ignore-case", "--matchdirs":
				continue
			default:
				return false
			}
		}
		if strings.HasPrefix(w[i], "-") && !treeFlag.MatchString(w[i]) {
			return false
		}
	}
	return true
}
