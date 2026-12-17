package readonlyguard

import "strings"

// CheckGitBlame validates read-only `git blame` / `git annotate` options, file flags,
// revisions, and pathspecs.
func CheckGitBlame(args []string, fileAllowed, pathspecAllowed, operandAllowed func(string) bool) bool {
	if fileAllowed == nil || pathspecAllowed == nil || operandAllowed == nil {
		return false
	}
	afterEnd := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			key, val, inline := strings.Cut(arg, "=")
			switch key {
			case "--contents", "--ignore-revs-file":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if !fileAllowed(val) {
					return false
				}
			case "--porcelain", "--line-porcelain", "--incremental", "--show-email", "--show-name",
				"--show-number", "--show-stats", "--root", "--long", "--suppress", "--first-parent",
				"--reverse", "--color-lines", "--color-by-age", "--score-debug", "--abbrev":
			case "--progress", "--no-progress", "--no-abbrev", "--no-color-lines", "--no-color-by-age",
				"--no-show-email", "--no-show-name", "--no-show-number", "--no-show-stats",
				"--no-root", "--no-porcelain", "--no-line-porcelain", "--no-incremental", "--no-score-debug":
				if inline {
					return false
				}
			case "--diff-algorithm":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				switch val {
				case "default", "myers", "minimal", "patience", "histogram":
				default:
					return false
				}
			case "--ignore-rev", "--date", "--since", "--after", "--until", "--before":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'b', 'c', 'e', 'f', 'l', 'n', 'p', 's', 't', 'w':
				case 'M', 'C':
					// -M[<num>%] and -C[<num>%] accept an optional inline similarity threshold (including `%`),
					// and -CC/-CCC repeat the flag; never consume the following argv element.
					if j+1 < len(arg) && arg[j+1] >= '0' && arg[j+1] <= '9' {
						if !gitSimPctRe.MatchString(arg[j+1:]) {
							return false
						}
						j = len(arg)
					}
				case 'L':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				default:
					return false
				}
			}
			continue
		}
		if afterEnd {
			if !pathspecAllowed(arg) {
				return false
			}
		} else {
			if !operandAllowed(arg) {
				return false
			}
		}
	}
	return true
}

// CheckGitCatFile strictly allowlists single-object read-only cat-file queries (-t, -s, -e, -p, or
// "<type> <object>") and rejects batch/filter modes (--batch, --batch-check, --batch-all-objects,
// --batch-command, --textconv, --filters, --follow-symlinks).
func CheckGitCatFile(args []string, operandAllowed func(string) bool) bool {
	if operandAllowed == nil {
		return false
	}
	hasModeFlag := false
	afterEnd := false
	var positionals []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") {
			switch arg {
			case "-t", "-s", "-e", "-p":
				if hasModeFlag {
					return false
				}
				hasModeFlag = true
			default:
				return false
			}
			continue
		}
		positionals = append(positionals, arg)
	}
	if hasModeFlag {
		if len(positionals) != 1 {
			return false
		}
		return operandAllowed(positionals[0])
	}
	if len(positionals) != 2 {
		return false
	}
	switch positionals[0] {
	case "blob", "tree", "commit", "tag":
	default:
		return false
	}
	return operandAllowed(positionals[1])
}

// CheckGitLsTree validates read-only `git ls-tree` options, tree-ish operands, and pathspecs.
func CheckGitLsTree(args []string, pathspecAllowed, operandAllowed func(string) bool) bool {
	if pathspecAllowed == nil || operandAllowed == nil {
		return false
	}
	afterEnd := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			key, _, inline := strings.Cut(arg, "=")
			switch key {
			case "--long", "--name-only", "--name-status", "--object-only",
				"--full-name", "--full-tree", "--abbrev":
			case "--no-abbrev":
				if inline {
					return false
				}
			case "--format":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'd', 'r', 't', 'l', 'z':
				default:
					return false
				}
			}
			continue
		}
		if afterEnd {
			if !pathspecAllowed(arg) {
				return false
			}
		} else {
			if !operandAllowed(arg) {
				return false
			}
		}
	}
	return true
}

// CheckGitLsFiles validates read-only `git ls-files` options and pathspecs.
func CheckGitLsFiles(args []string, pathspecAllowed func(string) bool) bool {
	if pathspecAllowed == nil {
		return false
	}
	afterEnd := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			key, _, inline := strings.Cut(arg, "=")
			switch key {
			case "--cached", "--deleted", "--others", "--ignored", "--stage", "--unmerged",
				"--killed", "--modified", "--full-name", "--directory", "--no-empty-directory",
				"--exclude-standard", "--deduplicate", "--eol", "--abbrev":
			case "--error-unmatch":
				if inline {
					return false
				}
			case "--format", "--exclude":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'c', 'd', 'o', 'i', 's', 'u', 'k', 'm', 't', 'v', 'f', 'z':
				case 'x':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				default:
					return false
				}
			}
			continue
		}
		if !pathspecAllowed(arg) {
			return false
		}
	}
	return true
}

// CheckGitReadOnlyPlumbing validates read-only git rev-parse, rev-list, describe,
// merge-base, name-rev, for-each-ref, show-ref, and cherry options and operands.
func CheckGitReadOnlyPlumbing(sub string, args []string, pathspecAllowed, operandAllowed func(string) bool) bool {
	if pathspecAllowed == nil || operandAllowed == nil {
		return false
	}
	var (
		longBool   map[string]bool // true = inline "=val" permitted (optional value), false = no inline value
		longNum    map[string]bool // requires plain digits (inline or next arg)
		longString map[string]bool // requires arbitrary string value (inline or next arg)
		shortBool  string
		shortNum   string // short flags taking plain digits (inline or next arg)
		shortCount bool   // allow -<N> such as -5
	)
	switch sub {
	case "rev-parse":
		longBool = map[string]bool{
			"--show-toplevel": false, "--show-superproject-working-tree": false,
			"--show-prefix": false, "--show-cdup": false, "--show-object-format": true, "--show-ref-format": false,
			"--git-dir": false, "--absolute-git-dir": false, "--git-common-dir": false,
			"--is-inside-git-dir": false, "--is-inside-work-tree": false,
			"--is-bare-repository": false, "--is-shallow-repository": false,
			"--abbrev-ref": true, "--short": true, "--symbolic": false,
			"--symbolic-full-name": false, "--verify": false, "--quiet": false,
			"--revs-only": false, "--no-revs": false, "--flags": false, "--no-flags": false,
			"--all": false, "--branches": true, "--tags": true, "--remotes": true,
			"--HEAD": false, "--not": false,
		}
		shortBool = "q"
	case "rev-list":
		longBool = map[string]bool{
			"--count": false, "--all": false, "--branches": true, "--tags": true, "--remotes": true,
			"--first-parent": false, "--merges": false, "--no-merges": false,
			"--min-parents": true, "--max-parents": true, "--no-min-parents": false, "--no-max-parents": false,
			"--reverse":    false,
			"--left-right": false, "--left-only": false, "--right-only": false,
			"--cherry-pick": false, "--cherry-mark": false, "--cherry": false, "--boundary": false,
			"--topo-order": false, "--date-order": false, "--author-date-order": false,
			"--ancestry-path": true, "--simplify-by-decoration": false, "--full-history": false,
			"--dense": false, "--sparse": false, "--oneline": false,
			"--abbrev-commit": false, "--no-abbrev-commit": false, "--abbrev": true,
			"--pretty": true, "--header": false, "--parents": false, "--children": false,
			"--timestamp": false, "--objects": false, "--objects-edge": false,
			"--regexp-ignore-case": false, "--extended-regexp": false, "--fixed-strings": false,
			"--invert-grep": false, "--all-match": false,
			"--no-walk": true, "--quiet": false, "--not": false,
		}
		longNum = map[string]bool{"--max-count": true, "--skip": true}
		longString = map[string]bool{
			"--since": true, "--after": true, "--until": true, "--before": true,
			"--author": true, "--committer": true, "--grep": true, "--format": true,
			"--exclude": true, "--date": true,
		}
		shortBool = "qiEF"
		shortNum = "n"
		shortCount = true
	case "describe":
		longBool = map[string]bool{
			"--dirty": true, "--broken": true, "--all": false, "--tags": false,
			"--contains": false, "--exact-match": false, "--always": false,
			"--first-parent": false, "--long": false, "--abbrev": true,
			"--candidates": true, "--debug": false,
		}
		longString = map[string]bool{"--match": true, "--exclude": true}
	case "merge-base":
		longBool = map[string]bool{
			"--all": false, "--octopus": false, "--is-ancestor": false,
			"--independent": false, "--fork-point": false,
		}
		shortBool = "a"
	case "name-rev":
		longBool = map[string]bool{
			"--tags": false, "--all": false, "--name-only": false,
			"--no-undefined": false, "--always": false,
		}
		longString = map[string]bool{"--refs": true, "--exclude": true}
	case "for-each-ref":
		longBool = map[string]bool{
			"--merged": true, "--no-merged": true, "--ignore-case": false,
			"--omit-empty": false, "--color": true, "--no-color": false,
		}
		longNum = map[string]bool{"--count": true}
		longString = map[string]bool{
			"--format": true, "--sort": true, "--contains": true,
			"--no-contains": true, "--points-at": true, "--exclude": true,
		}
	case "show-ref":
		longBool = map[string]bool{
			"--head": false, "--heads": false, "--branches": false, "--tags": false, "--dereference": false,
			"--hash": true, "--verify": false, "--abbrev": true, "--quiet": false, "--exists": false,
		}
		shortBool = "hdsq"
	case "cherry":
		longBool = map[string]bool{
			"--abbrev": true, "--no-abbrev": false, "--verbose": false,
		}
		shortBool = "v"
	default:
		return false
	}

	afterEnd := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			key, val, inline := strings.Cut(arg, "=")
			switch {
			case sub == "rev-parse" && key == "--exclude":
				if !inline || val == "" {
					return false
				}
			case sub == "rev-parse" && key == "--path-format":
				if !inline || (val != "absolute" && val != "relative") {
					return false
				}
			case longNum[key]:
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if !gitPlainDigitsRe.MatchString(val) {
					return false
				}
			case longString[key]:
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			default:
				allowInline, ok := longBool[key]
				if !ok || (inline && !allowInline) {
					return false
				}
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if shortCount && gitShortNumRe.MatchString(arg) {
				continue
			}
			for j := 1; j < len(arg); j++ {
				ch := rune(arg[j])
				switch {
				case strings.ContainsRune(shortBool, ch):
				case strings.ContainsRune(shortNum, ch):
					var num string
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
						num = args[i]
					} else {
						num = arg[j+1:]
					}
					if !gitPlainDigitsRe.MatchString(num) {
						return false
					}
					j = len(arg)
				default:
					return false
				}
			}
			continue
		}
		if afterEnd {
			if !pathspecAllowed(arg) {
				return false
			}
		} else {
			if !operandAllowed(arg) {
				return false
			}
		}
	}
	return true
}
