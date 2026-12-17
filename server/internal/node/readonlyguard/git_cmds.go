package readonlyguard

import "strings"

// CheckGitStatus validates read-only `git status` options and pathspecs.
func CheckGitStatus(args []string, pathspecAllowed func(string) bool) bool {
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
			key, val, inline := strings.Cut(arg, "=")
			switch key {
			case "--short", "--branch", "--porcelain", "--long", "--verbose",
				"--untracked-files", "--ignored", "--ignore-submodules", "--column",
				"--no-column", "--ahead-behind", "--no-ahead-behind", "--renames",
				"--no-renames", "--show-stash", "--null":
			case "--no-branch", "--no-show-stash":
				if inline {
					return false
				}
			case "--find-renames":
				if inline && !gitSimPctRe.MatchString(val) {
					return false
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 's', 'b', 'v', 'z', 'u':
					if arg[j] == 'u' {
						j = len(arg) // optional mode like -uno/-uall
					}
				case 'M':
					// -M[n%] takes an optional inline similarity threshold and never consumes the next argv element.
					if j+1 < len(arg) && !gitSimPctRe.MatchString(arg[j+1:]) {
						return false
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

// CheckGitBranch validates read-only `git branch` listing options.
func CheckGitBranch(args []string) bool {
	hasList := false
	posCount := 0
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			posCount += len(args) - i - 1
			break
		}
		if strings.HasPrefix(arg, "--") {
			key, _, inline := strings.Cut(arg, "=")
			switch key {
			case "--list":
				if inline {
					return false
				}
				hasList = true
			case "--quiet":
				if inline {
					return false
				}
			case "--all", "--remotes", "--verbose", "--show-current",
				"--color", "--no-color", "--abbrev", "--no-abbrev",
				"--column", "--no-column", "--ignore-case", "--omit-empty":
			case "--merged", "--no-merged":
				hasList = true
			case "--contains", "--no-contains", "--points-at":
				hasList = true
				if !inline && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
					i++
				}
			case "--sort", "--format":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			default:
				// Explicitly rejects --delete, --move, --copy, --force, --set-upstream-to, etc.
				return false
			}
			continue
		}
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'l':
					hasList = true
				case 'a', 'r', 'v', 'i', 'q':
				default:
					// Rejects -d, -D, -m, -M, -c, -C, -f, -u, etc.
					return false
				}
			}
			continue
		}
		posCount++
	}
	// Without -l/--list, positional arguments create a branch.
	return posCount == 0 || hasList
}

// CheckGitTag validates read-only `git tag` listing options.
func CheckGitTag(args []string) bool {
	if len(args) == 0 {
		return true
	}
	hasList := false
	posCount := 0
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
			case "--list":
				if inline {
					return false
				}
				hasList = true
			case "--omit-empty":
				if inline {
					return false
				}
			case "--color", "--no-color", "--column", "--no-column", "--ignore-case":
			case "--merged", "--no-merged":
				hasList = true
			case "--contains", "--no-contains", "--points-at":
				hasList = true
				if !inline && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
					i++
				}
			case "--sort", "--format":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			default:
				// Rejects --annotate, --sign, --delete, --force, --message, --file, --verify, etc.
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'l':
					hasList = true
				case 'i':
				case 'n':
					for k := j + 1; k < len(arg); k++ {
						if arg[k] < '0' || arg[k] > '9' {
							return false
						}
					}
					hasList = true
					j = len(arg) // optional line count -n1
				default:
					return false
				}
			}
			continue
		}
		posCount++
	}
	return posCount == 0 || hasList
}

// CheckGitCountObjects validates read-only `git count-objects` options.
func CheckGitCountObjects(args []string) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return i == len(args)-1
		}
		if strings.HasPrefix(arg, "--") {
			if arg == "--verbose" || arg == "--human-readable" {
				continue
			}
			return false
		}
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				if arg[j] != 'v' && arg[j] != 'H' {
					return false
				}
			}
			continue
		}
		return false
	}
	return true
}

// CheckGitSubmodule validates read-only `git submodule status` and `git submodule summary` invocations.
func CheckGitSubmodule(args []string, pathspecAllowed, operandAllowed func(string) bool) bool {
	if pathspecAllowed == nil || operandAllowed == nil {
		return false
	}
	i := 0
	for i < len(args) && (args[i] == "--quiet" || args[i] == "-q") {
		i++
	}
	if i >= len(args) {
		return false
	}
	sub := args[i]
	rest := args[i+1:]
	switch sub {
	case "status":
		afterEnd := false
		for _, arg := range rest {
			if !afterEnd && arg == "--" {
				afterEnd = true
				continue
			}
			if !afterEnd && strings.HasPrefix(arg, "-") {
				switch arg {
				case "--quiet", "-q", "--cached", "--recursive":
				default:
					return false
				}
				continue
			}
			if !pathspecAllowed(arg) {
				return false
			}
		}
		return true
	case "summary":
		afterEnd := false
		for j := 0; j < len(rest); j++ {
			arg := rest[j]
			if !afterEnd && arg == "--" {
				afterEnd = true
				continue
			}
			if !afterEnd && strings.HasPrefix(arg, "--") {
				key, val, inline := strings.Cut(arg, "=")
				switch key {
				case "--quiet", "--cached", "--files":
					if inline {
						return false
					}
				case "--summary-limit":
					if !inline {
						if j+1 >= len(rest) {
							return false
						}
						j++
						val = rest[j]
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
				for k := 1; k < len(arg); k++ {
					switch arg[k] {
					case 'q':
					case 'n':
						var num string
						if k+1 == len(arg) {
							if j+1 >= len(rest) {
								return false
							}
							j++
							num = rest[j]
						} else {
							num = arg[k+1:]
						}
						if !gitPlainDigitsRe.MatchString(num) {
							return false
						}
						k = len(arg)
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
			} else if !operandAllowed(arg) {
				return false
			}
		}
		return true
	default:
		return false
	}
}
