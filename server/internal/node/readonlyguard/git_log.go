package readonlyguard

import (
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

var (
	gitShortNumRe     = lazyre.New(`^-[0-9]+$`)
	gitPlainDigitsRe  = lazyre.New(`^[0-9]+$`)
	gitSimPctRe       = lazyre.New(`^[0-9]+%?$`)
	gitShortlogWrapRe = lazyre.New(`^[0-9]+(?:,[0-9]+(?:,[0-9]+)?)?$`)
)

// IsReadOnlyGitGlobalFlag reports whether arg is a value-less read-only global git option
// accepted before a subcommand by the inbox read-only Bash classifier.
func IsReadOnlyGitGlobalFlag(arg string) bool {
	switch arg {
	case "--no-pager", "-P", "--literal-pathspecs", "--no-literal-pathspecs",
		"--glob-pathspecs", "--noglob-pathspecs", "--icase-pathspecs",
		"--no-optional-locks", "--bare", "--no-replace-objects",
		"--no-lazy-fetch", "--no-advice":
		return true
	default:
		return false
	}
}

// CheckGitVersion validates arguments to `git version`.
func CheckGitVersion(args []string) bool {
	return len(args) == 0 || (len(args) == 1 && args[0] == "--build-options")
}

// CheckGitLogShowDiff validates flags and operands for read-only git log, shortlog, show,
// diff*, and stash-show invocations. pathspecAllowed validates explicit pathspecs (after `--`,
// `--relative=<path>`, or `-L ...:<path>`); operandAllowed validates revision/path operands.
func CheckGitLogShowDiff(sub string, args []string, pathspecAllowed, operandAllowed func(string) bool) bool {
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
			key, val, inline := strings.Cut(arg, "=")
			// Explicitly reject file-writing, external-command, and outside-repo flags.
			switch key {
			case "--output", "--output-indicator-new", "--output-indicator-old", "--output-indicator-context",
				"--ext-diff", "--textconv", "--no-index", "--orderfile":
				return false
			case "--oneline", "--stat", "--numstat", "--shortstat", "--dirstat", "--summary",
				"--patch", "--no-patch", "--name-only", "--name-status", "--raw", "--cached", "--staged",
				"--graph", "--decorate", "--no-decorate", "--all", "--branches", "--tags", "--remotes",
				"--first-parent", "--merges", "--no-merges", "--reverse", "--follow", "--full-diff",
				"--abbrev-commit", "--no-abbrev-commit", "--color", "--no-color", "--word-diff",
				"--ignore-all-space", "--ignore-space-change", "--ignore-blank-lines", "--ignore-cr-at-eol",
				"--check", "--quiet", "--exit-code", "--no-ext-diff", "--no-textconv", "--no-renames",
				"--find-renames", "--find-copies", "--numbered", "--email", "--numbered-summary",
				"--left-right", "--cherry-pick", "--cherry-mark", "--boundary", "--topo-order", "--date-order",
				"--ancestry-path", "--simplify-by-decoration", "--pickaxe-regex", "--pickaxe-all",
				"--regexp-ignore-case", "--extended-regexp", "--fixed-strings", "--invert-grep",
				"--all-match", "--no-walk", "--patch-with-stat", "--compact-summary", "--histogram", "--patience",
				"--unified", "--abbrev", "--pretty", "--submodule", "--color-moved",
				"--notes", "--color-words", "--ignore-submodules":
				// Optional-value flags accept inline "=value" only so they cannot swallow a following pathspec.
			case "--author-date-order", "--left-only", "--right-only", "--parents", "--children",
				"--full-history", "--dense", "--sparse", "--no-abbrev", "--no-notes",
				"--minimal", "--renames", "--ignore-space-at-eol",
				"--cherry", "--no-min-parents", "--no-max-parents":
				if inline {
					return false
				}
			case "--no-numbered", "--no-committer", "--no-summary", "--no-email", "--no-group":
				if sub != "shortlog" || inline {
					return false
				}
			case "--group":
				if sub != "shortlog" {
					return false
				}
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if val == "" {
					return false
				}
			case "--committer":
				if sub == "shortlog" {
					if inline {
						return false
					}
					break
				}
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			case "--diff-algorithm":
				if sub == "shortlog" {
					return false
				}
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
			case "--include-untracked", "--only-untracked":
				if sub != "stash-show" || inline {
					return false
				}
			case "--no-prefix", "--function-context", "--text", "--full-index", "--cc", "--root", "--no-color-moved":
				if sub == "shortlog" || inline {
					return false
				}
			case "--no-commit-id":
				if sub != "diff-tree" || inline {
					return false
				}
			case "--dual-color", "--no-dual-color", "--remerge-diff":
				if sub != "range-diff" || inline {
					return false
				}
			case "--creation-factor":
				if sub != "range-diff" {
					return false
				}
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
			case "--diff-merges":
				if sub != "log" && sub != "show" && sub != "diff-tree" && sub != "range-diff" {
					return false
				}
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if val == "" {
					return false
				}
				if sub != "range-diff" {
					// Reject remerge/r (which re-runs merges and can invoke configured external merge drivers).
					switch val {
					case "off", "none", "on", "first-parent", "1", "separate", "m", "combined", "c", "dense-combined", "cc":
					default:
						return false
					}
				}
			case "--color-moved-ws":
				if sub == "shortlog" {
					return false
				}
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if val == "" {
					return false
				}
			case "--exclude":
				if sub != "log" && sub != "show" {
					return false
				}
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if val == "" {
					return false
				}
			case "--word-diff-regex", "--ignore-matching-lines":
				if sub == "shortlog" {
					return false
				}
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			case "--relative":
				if inline && val != "" {
					if !pathspecAllowed(val) {
						return false
					}
				}
			case "--max-count", "--skip", "--inter-hunk-context",
				"--min-parents", "--max-parents",
				"--stat-width", "--stat-name-width", "--stat-graph-width", "--stat-count":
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
			case "--since", "--after", "--until", "--before",
				"--author", "--grep", "--format", "--date",
				"--diff-filter", "--src-prefix", "--dst-prefix":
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
			if gitShortNumRe.MatchString(arg) {
				continue
			}
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'p', 'u', 's', 'b', 'q', 'm', 'c', 'i', 'E', 'F', 'e', 'g':
				case 'w':
					if sub == "shortlog" && j+1 < len(arg) {
						if !gitShortlogWrapRe.MatchString(arg[j+1:]) {
							return false
						}
						j = len(arg)
					}
				case 'W', 'R', 'z', 'a':
					if sub == "shortlog" {
						return false
					}
				case 'I':
					if sub == "shortlog" {
						return false
					}
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				case 'r':
					if sub != "diff-tree" {
						return false
					}
				case 'n':
					if sub == "shortlog" {
						continue
					}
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
				case 'U':
					// -U[n] takes an optional inline digit count and never consumes the next argv element.
					if j+1 < len(arg) {
						if !gitPlainDigitsRe.MatchString(arg[j+1:]) {
							return false
						}
						j = len(arg)
					}
				case 'M', 'C':
					// -M[n%] / -C[n%] take an optional inline similarity threshold and never consume the next argv element.
					if j+1 < len(arg) {
						if !gitSimPctRe.MatchString(arg[j+1:]) {
							return false
						}
						j = len(arg)
					}
				case 'S', 'G':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				case 'L':
					var lval string
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
						lval = args[i]
					} else {
						lval = arg[j+1:]
					}
					idx := strings.LastIndex(lval, ":")
					if idx < 0 || idx+1 >= len(lval) {
						return false
					}
					if !pathspecAllowed(lval[idx+1:]) {
						return false
					}
					j = len(arg)
				default:
					// Rejects -O (orderfile) and unknown short flags.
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
