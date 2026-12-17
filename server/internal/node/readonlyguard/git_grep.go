package readonlyguard

import "strings"

// CheckGitGrep validates read-only `git grep` options, revisions, and pathspecs.
func CheckGitGrep(
	args []string,
	gitCwd string,
	operandAllowed func(string) bool,
	pathspecAllowed func(string) bool,
	contentPathAllowed func(arg, baseCwd string, recursive bool) bool,
) bool {
	if operandAllowed == nil || pathspecAllowed == nil || contentPathAllowed == nil {
		return false
	}
	var preDashDash, postDashDash []string
	afterEnd := false
	seenOperand := false
	hasPattern := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if seenOperand {
				return false
			}
			key, val, inline := strings.Cut(arg, "=")
			switch key {
			case "--no-index", "--open-files-in-pager", "--textconv":
				return false
			case "--line-number", "--column", "--ignore-case", "--word-regexp", "--invert-match",
				"--files-with-matches", "--files-without-match", "--name-only", "--count",
				"--only-matching", "--extended-regexp", "--basic-regexp", "--perl-regexp",
				"--fixed-strings", "--cached", "--untracked", "--no-exclude-standard",
				"--heading", "--break", "--full-name", "--show-function", "--function-context",
				"--quiet", "--null", "--color", "--no-color", "--all-match", "--and", "--or", "--not":
			case "--text", "--recursive", "--no-recursive", "--exclude-standard", "--no-textconv",
				"--no-line-number", "--no-column", "--no-heading", "--no-break",
				"--no-full-name", "--no-function-context":
				if inline {
					return false
				}
			case "--max-depth":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if val != "-1" && !gitPlainDigitsRe.MatchString(val) {
					return false
				}
			case "--max-count", "--after-context", "--before-context", "--context", "--threads":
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
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if seenOperand {
				return false
			}
			if gitShortNumRe.MatchString(arg) {
				continue
			}
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'a', 'r', 'n', 'i', 'w', 'v', 'l', 'L', 'c', 'o', 'E', 'G', 'P', 'F', 'I', 'p', 'W', 'q', 'z', 'h', 'H':
				case 'e':
					hasPattern = true
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				case 'A', 'B', 'C', 'm':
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
					// Rejects -O (open in pager), -f (pattern file), and unknown flags.
					return false
				}
			}
			continue
		}
		if afterEnd {
			postDashDash = append(postDashDash, arg)
			continue
		}
		seenOperand = true
		preDashDash = append(preDashDash, arg)
	}
	revs := preDashDash
	if !hasPattern {
		if len(preDashDash) == 0 {
			return false
		}
		// The first positional argument before "--" (when -e was not supplied) is the search pattern.
		revs = preDashDash[1:]
	}
	// Any remaining positional operand before "--" is a tree/rev/object; route through Layer 3.
	for _, op := range revs {
		if !operandAllowed(op) {
			return false
		}
	}
	if len(postDashDash) == 0 {
		return contentPathAllowed(gitCwd, gitCwd, true)
	}
	for _, p := range postDashDash {
		if !pathspecAllowed(p) {
			return false
		}
		if !contentPathAllowed(p, gitCwd, true) {
			return false
		}
	}
	return true
}
