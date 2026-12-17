package shellread

import "strings"

// plainReaders only read and print to standard output (cd only changes where later commands read), whatever their
// arguments are.
var plainReaders = map[string]bool{
	"b2sum": true, "basename": true, "cat": true, "cd": true, "cksum": true, "cmp": true, "column": true, "comm": true, "cut": true,
	"df": true, "diff": true, "dirname": true, "du": true, "echo": true, "egrep": true, "expand": true, "fgrep": true,
	"fmt": true, "fold": true, "free": true, "grep": true, "head": true, "hexdump": true, "id": true, "jq": true, "ls": true, "md5": true,
	"md5sum": true, "nl": true, "nproc": true, "od": true, "paste": true, "printenv": true, "pwd": true, "readlink": true,
	"realpath": true, "rev": true, "sha1sum": true, "sha224sum": true, "sha256sum": true, "sha384sum": true, "sha512sum": true, "shasum": true, "stat": true,
	"strings": true, "tac": true, "tail": true, "tr": true, "type": true, "uname": true, "unexpand": true, "uptime": true,
	"wc": true, "whereis": true, "which": true, "whoami": true,
}

// findWrites are the find primaries that delete, write a file or run a program.
var findWrites = map[string]bool{
	"-delete": true, "-exec": true, "-execdir": true, "-ok": true, "-okdir": true,
	"-fprint": true, "-fprint0": true, "-fprintf": true, "-fls": true,
}

// programReads reports whether running name with args only reads. A name with a path could be any program.
func programReads(name string, args []string) bool {
	if name == "" || strings.ContainsAny(name, `/\`) {
		return false
	}
	if name == "gh" {
		return GitHubQuery(args)
	}
	words := append([]string{name}, args...)
	switch name {
	case "sed":
		return SedReads(args)
	case "awk":
		return AwkReads(args)
	case "docker":
		return ContainerQuery(words)
	case "kubectl":
		return KubeQuery(words)
	case "lsof":
		return LsofQuery(words)
	case "yq":
		return YqReads(args)
	}
	if name == "ps" {
		return ProcessQuery(append([]string{name}, args...))
	}
	if plainReaders[name] {
		return true
	}
	switch name {
	case "find":
		for _, a := range args {
			if findWrites[a] {
				return false
			}
		}
		return true
	case "fd", "fdfind":
		return FdReads(args)
	case "sort":
		// -o FILE and --output write; --compress-program runs a program.
		const sortShortBool = "bdfgiMhnRrVcCmsuz"
		const sortShortVal = "kStTo"
		return shortOptionsAvoid(args, 'o', sortShortVal, sortShortBool, sortLongBool) &&
			!anyLongOption(args, sortShortBool, sortShortVal, sortLongBool, "--output", "--compress-program")
	case "rg":
		// --pre and --hostname-bin run a program (ripgrep takes no abbreviations).
		return rgReads(args)
	case "file":
		const fileShortBool = "biILhszkN0"
		const fileShortVal = "eFfmP"
		return shortOptionsAvoid(args, 'C', fileShortVal, fileShortBool, fileLongBool) &&
			!anyLongOption(args, fileShortBool, fileShortVal, fileLongBool, "--compile")
	case "tree":
		// -o FILE writes; -R writes an index file into every directory.
		const treeShortBool = "adlfspugDhxNCncrQvqFJtUiAS"
		const treeShortVal = "LPI"
		return shortOptionsAvoid(args, 'l', treeShortVal, treeShortBool, treeLongBool) && shortOptionsAvoid(args, 'o', treeShortVal, treeShortBool, treeLongBool) &&
			shortOptionsAvoid(args, 'R', treeShortVal, treeShortBool, treeLongBool) &&
			!anyLongOption(args, treeShortBool, treeShortVal, treeLongBool, "--output")
	case "uniq":
		return uniqReads(args)
	case "printf":
		return len(args) == 0 || !strings.HasPrefix(args[0], "-v") // the builtin's -v assigns a variable
	case "date":
		return dateReads(args)
	case "hostname":
		// Any operand or -F/--file sets the name.
		return HostnameReads(args)
	case "env":
		return len(args) == 0 // with arguments it runs a program
	case "command":
		return commandReads(args) // without -v/-V it runs a command
	}
	return false
}

// Known strictly boolean (no-argument) long flags whose presence before `--` (or `rg -e`) cannot consume it as a value.
var (
	sortLongBool = map[string]bool{
		"--ignore-leading-blanks": true, "--dictionary-order": true, "--ignore-case": true,
		"--general-numeric-sort": true, "--ignore-nonprinting": true, "--month-sort": true,
		"--human-numeric-sort": true, "--numeric-sort": true, "--random-sort": true,
		"--reverse": true, "--version-sort": true, "--check": true, "--merge": true,
		"--stable": true, "--unique": true, "--zero-terminated": true, "--debug": true,
	}
	fileLongBool = map[string]bool{
		"--brief": true, "--dereference": true, "--no-dereference": true, "--mime": true,
		"--mime-type": true, "--mime-encoding": true, "--keep-going": true, "--special-files": true,
		"--uncompress": true, "--uncompress-norestore": true, "--preserve-date": true, "--raw": true,
		"--no-pad": true, "--print0": true, "--apple": true, "--extension": true, "--list": true,
		"--no-sandbox": true,
	}
	treeLongBool = map[string]bool{
		"--dirsfirst": true, "--filesfirst": true, "--noreport": true, "--prune": true,
		"--gitignore": true, "--matchdirs": true, "--ignore-case": true, "--du": true,
		"--inodes": true, "--device": true, "--si": true, "--nolinks": true,
	}
	rgLongBool = map[string]bool{
		"--line-number": true, "--no-line-number": true, "--with-filename": true, "--no-filename": true,
		"--ignore-case": true, "--case-sensitive": true, "--smart-case": true, "--fixed-strings": true,
		"--invert-match": true, "--word-regexp": true, "--line-regexp": true, "--count": true,
		"--count-matches": true, "--files-with-matches": true, "--files-without-match": true,
		"--only-matching": true, "--quiet": true, "--no-messages": true, "--hidden": true,
		"--no-ignore": true, "--no-ignore-vcs": true, "--no-ignore-dot": true, "--no-ignore-global": true,
		"--no-ignore-parent": true, "--no-require-git": true, "--multiline": true, "--multiline-dotall": true,
		"--pcre2": true, "--heading": true, "--no-heading": true, "--column": true, "--vimgrep": true,
		"--json": true, "--stats": true, "--null": true, "--null-data": true, "--trim": true,
		"--text": true, "--binary": true, "--no-config": true, "--one-file-system": true,
		"--passthrough": true, "--passthru": true, "--glob-case-insensitive": true, "--include-zero": true,
		"--byte-offset": true, "--pretty": true, "--max-columns-preview": true,
		"--no-context-separator": true, "--line-buffered": true, "--block-buffered": true,
		"--files": true, "--follow": true, "--no-follow": true, "--search-zip": true, "--unrestricted": true,
		"--unicode": true, "--no-unicode": true, "--crlf": true, "--no-crlf": true, "--mmap": true, "--no-mmap": true,
		"--no-column": true, "--stop-on-nonmatch": true, "--no-stats": true, "--type-list": true,
		"--no-ignore-messages": true, "--no-ignore-files": true, "--no-ignore-exclude": true,
	}
)

// commandReads accepts POSIX `command` lookup forms (-v/-V with optional -p and `--`) that only describe commands.
func commandReads(args []string) bool {
	hasLookup := false
	i := 0
	for i < len(args) {
		a := args[i]
		if a == "--" {
			i++
			break
		}
		if strings.HasPrefix(a, "--") {
			return false
		}
		if len(a) < 2 || a[0] != '-' {
			break
		}
		for j := 1; j < len(a); j++ {
			switch a[j] {
			case 'v', 'V':
				hasLookup = true
			case 'p':
			default:
				return false
			}
		}
		i++
	}
	return hasLookup && i < len(args)
}

// canEndOptions reports whether args[i] ("--") cannot have been consumed as the value of args[i-1].
func canEndOptions(args []string, i int, shortBool, shortVal string, longBool map[string]bool) bool {
	if i == 0 {
		return true
	}
	prev := args[i-1]
	if !strings.HasPrefix(prev, "-") || prev == "-" {
		return true
	}
	if strings.HasPrefix(prev, "--") {
		return strings.Contains(prev, "=") || longBool[prev]
	}
	if len(prev) <= 1 {
		return false
	}
	for j := 1; j < len(prev); j++ {
		if strings.IndexByte(shortBool, prev[j]) >= 0 {
			continue
		}
		if strings.IndexByte(shortVal, prev[j]) >= 0 {
			return j+1 < len(prev)
		}
		return false
	}
	return true
}

// rgReads checks ripgrep options before `--`, skipping the pattern operand of `-e` / `--regexp`.
func rgReads(args []string) bool {
	// Known boolean short flags in ripgrep that may precede a trailing `e` in a short option bundle.
	const rgShortBool = "nNHIisSFvwxcloqUPua0bp.Lhz"
	const rgShortVal = "ABCdeEfgjmMrtT"
	prevConsumed := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		canEnd := prevConsumed || canEndOptions(args, i, rgShortBool, rgShortVal, rgLongBool)
		prevConsumed = false
		if a == "--" && canEnd {
			break
		}
		if (a == "-e" || a == "--regexp") && canEnd {
			i++
			prevConsumed = true
			continue
		}
		if len(a) > 2 && a[0] == '-' && a[1] != '-' && a[len(a)-1] == 'e' && canEnd {
			allBool := true
			for j := 1; j < len(a)-1; j++ {
				if strings.IndexByte(rgShortBool, a[j]) < 0 {
					allBool = false
					break
				}
			}
			if allBool {
				i++
				prevConsumed = true
				continue
			}
		}
		flag, _, _ := strings.Cut(a, "=")
		if flag == "--pre" || flag == "--hostname-bin" {
			return false
		}
	}
	return true
}

// HostnameReads reports whether hostname args only query host information without modifying it.
func HostnameReads(args []string) bool {
	if len(args) == 0 {
		return true
	}
	if len(args) != 1 {
		return false
	}
	switch args[0] {
	case "-s", "-f", "-d", "-i", "-I", "-a",
		"--short", "--fqdn", "--domain", "--ip-address", "--all-ip-addresses", "--alias":
		return true
	default:
		return false
	}
}

var (
	fdLongBool = map[string]bool{
		"--hidden": true, "--no-hidden": true, "--no-ignore": true, "--no-ignore-vcs": true,
		"--no-ignore-parent": true, "--no-ignore-dot": true, "--no-ignore-global": true,
		"--no-require-git": true, "--unrestricted": true, "--case-sensitive": true,
		"--ignore-case": true, "--glob": true, "--regex": true, "--fixed-strings": true, "--absolute-path": true,
		"--list-details": true, "--follow": true, "--no-follow": true, "--full-path": true,
		"--print0": true, "--quiet": true, "--prune": true,
		"--one-file-system": true, "--show-errors": true,
	}
	fdLongValued = map[string]bool{
		"--max-depth": true, "--min-depth": true, "--exact-depth": true, "--type": true,
		"--extension": true, "--exclude": true, "--size": true, "--changed-within": true,
		"--changed-after": true, "--changed-before": true, "--color": true, "--threads": true,
		"--max-results": true, "--format": true, "--path-separator": true, "--ignore-file": true,
		"--ignore-contain": true, "--max-buffer-time": true,
		"--search-path": true, "--base-directory": true, "--and": true,
	}
)

// FdReads reports whether fd/fdfind args only search and list paths without -x/--exec or -X/--exec-batch.
func FdReads(args []string) bool {
	const shortBool = "HIusigFalLp01q"
	const shortValued = "dteEScj"
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return true
		}
		if strings.HasPrefix(a, "--") {
			flag, val, inline := strings.Cut(a, "=")
			if flag == "--strip-cwd-prefix" {
				if inline && val != "auto" && val != "always" && val != "never" {
					return false
				}
				continue
			}
			if fdLongBool[flag] {
				if inline {
					return false
				}
				continue
			}
			if fdLongValued[flag] {
				if inline {
					if val == "" {
						return false
					}
					continue
				}
				if i+1 >= len(args) {
					return false
				}
				i++
				continue
			}
			return false
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			for j := 1; j < len(a); j++ {
				ch := a[j]
				if strings.IndexByte(shortBool, ch) >= 0 {
					continue
				}
				if strings.IndexByte(shortValued, ch) >= 0 {
					if j+1 == len(a) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					break
				}
				return false
			}
		}
	}
	return true
}

// shortOptionsAvoid reports whether no short option cluster in args (before a real `--`) holds option letter bad.
// A letter in valued takes a value, so the rest of its cluster is that value, not more options.
func shortOptionsAvoid(args []string, bad byte, valued, shortBool string, longBool map[string]bool) bool {
	for idx, a := range args {
		if a == "--" && canEndOptions(args, idx, shortBool, valued, longBool) {
			break
		}
		if len(a) < 2 || a[0] != '-' || a[1] == '-' {
			continue
		}
		for i := 1; i < len(a); i++ {
			if a[i] == bad {
				return false
			}
			if strings.IndexByte(valued, a[i]) >= 0 {
				break
			}
		}
	}
	return true
}

// anyLongOption reports whether args (before a real `--`) hold one of the long options, spelled out or abbreviated as
// getopt_long accepts (any prefix of at least three characters, `--o` for `--output`), with or without `=value`.
func anyLongOption(args []string, shortBool, shortVal string, longBool map[string]bool, options ...string) bool {
	for idx, a := range args {
		if a == "--" && canEndOptions(args, idx, shortBool, shortVal, longBool) {
			break
		}
		if !strings.HasPrefix(a, "--") {
			continue
		}
		flag, _, _ := strings.Cut(a, "=")
		for _, o := range options {
			if len(flag) >= 3 && strings.HasPrefix(o, flag) {
				return true
			}
		}
	}
	return false
}

// uniqReads allows at most one operand: uniq writes its second operand.
func uniqReads(args []string) bool {
	operands := 0
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			operands += len(args) - i - 1
			i = len(args)
		case strings.HasPrefix(a, "--") && !strings.Contains(a, "="):
			if anyLongOption([]string{a}, "", "", nil, "--skip-fields", "--skip-chars", "--check-chars") {
				if i+1 >= len(args) {
					return false
				}
				i++ // its value
			}
		case strings.HasPrefix(a, "-") && a != "-" && !strings.HasPrefix(a, "--"):
			for j := 1; j < len(a); j++ {
				if a[j] == 'f' || a[j] == 's' || a[j] == 'w' {
					if j == len(a)-1 {
						if i+1 >= len(args) {
							return false
						}
						i++ // its value
					}
					break
				}
			}
		case strings.HasPrefix(a, "-") && a != "-":
		default:
			operands++
		}
	}
	return operands <= 1
}

// dateReads allows only output formats and options that change how the date is printed: an operand, -s or --set
// sets the clock, and BSD's -d and -f differ from GNU's.
func dateReads(args []string) bool {
	noSet := false
	hasInputFormat := false
	nonFormatPos := 0
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case strings.HasPrefix(a, "+"), a == "-u", a == "-R", a == "--utc", a == "--universal", a == "--rfc-email", a == "--rfc-2822",
			strings.HasPrefix(a, "-I"), strings.HasPrefix(a, "--iso-8601"), strings.HasPrefix(a, "--rfc-3339="):
		case a == "--date":
			if i+1 >= len(args) || args[i+1] == "" {
				return false
			}
			i++
		case strings.HasPrefix(a, "--date="):
			if strings.TrimPrefix(a, "--date=") == "" {
				return false
			}
		case a == "--rfc-3339":
			if i+1 >= len(args) {
				return false
			}
			i++
			if args[i] != "date" && args[i] != "seconds" && args[i] != "ns" {
				return false
			}
		case strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && len(a) > 1:
			for j := 1; j < len(a); j++ {
				switch a[j] {
				case 'u', 'R':
				case 'j':
					noSet = true
				case 'I':
					j = len(a)
				case 'v', 'z', 'f':
					var val string
					if j+1 < len(a) {
						val = a[j+1:]
					} else {
						if i+1 >= len(args) {
							return false
						}
						i++
						val = args[i]
					}
					if val == "" {
						return false
					}
					if a[j] == 'f' {
						hasInputFormat = true
					}
					j = len(a)
				default:
					return false
				}
			}
		case !strings.HasPrefix(a, "-") && a != "":
			nonFormatPos++
		default:
			return false
		}
	}
	if hasInputFormat || nonFormatPos > 0 {
		return noSet && nonFormatPos == 1
	}
	return true
}
