package readonlyguard

import "strings"

// CheckJQ validates read-only `jq` options, inline filter expressions (via filterDisallowed),
// and file operands (including --argfile/--slurpfile/--rawfile).
func CheckJQ(
	args []string,
	baseCwd string,
	pipedIn bool,
	filterDisallowed func(filter string) bool,
	allowPath func(arg, baseCwd string, recursive bool) bool,
) bool {
	if filterDisallowed == nil || allowPath == nil {
		return false
	}
	var filter string
	hasFilter := false
	var files []string
	afterEnd := false
	seenOperand := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			if seenOperand {
				return false
			}
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if seenOperand {
				return false
			}
			key, _, inline := strings.Cut(arg, "=")
			// Explicitly rejects --from-file and --library-path (symmetric with sed rejecting -f/--file)
			// so external filter/module files cannot bypass the inline env/$ENV redline or TOCTOU.
			switch key {
			case "--raw-output", "--raw-input", "--slurp", "--compact-output", "--null-input",
				"--exit-status", "--ascii-output", "--sort-keys", "--color-output", "--monochrome-output",
				"--join-output", "--raw-output0", "--tab", "--unbuffered", "--stream", "--stream-errors", "--seq":
				if inline {
					return false
				}
			case "--indent":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			case "--arg", "--argjson":
				if inline || i+2 >= len(args) {
					return false
				}
				i += 2
			case "--argfile", "--slurpfile", "--rawfile":
				if inline || i+2 >= len(args) {
					return false
				}
				files = append(files, args[i+2])
				i += 2
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if seenOperand {
				return false
			}
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'r', 'R', 's', 'c', 'n', 'e', 'a', 'S', 'C', 'M', 'j', '0':
				default:
					// Explicitly rejects -f (from-file), -L (library-path), and unknown flags.
					return false
				}
			}
			continue
		}
		seenOperand = true
		if !hasFilter {
			filter = arg
			hasFilter = true
		} else if afterEnd || arg != "-" {
			files = append(files, arg)
		}
	}
	if !hasFilter {
		if !pipedIn {
			return false
		}
	} else if filterDisallowed(filter) {
		return false
	}
	for _, f := range files {
		if !allowPath(f, baseCwd, false) {
			return false
		}
	}
	return true
}

// CheckFD validates read-only `fd`/`fdfind` options and search paths without -x/--exec or -X/--exec-batch.
func CheckFD(
	args []string,
	baseCwd string,
	allowPath func(arg, baseCwd string, recursive bool) bool,
	resolveBaseDir func(val, baseCwd string) (string, bool),
) bool {
	if allowPath == nil || resolveBaseDir == nil {
		return false
	}
	effBase := baseCwd
	seenBaseDir := false
	var flagFiles, searchPaths, pos []string
	afterEnd := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			key, val, inline := strings.Cut(arg, "=")
			// Explicitly rejects --exec, --exec-batch, etc.
			switch key {
			case "--hidden", "--no-hidden", "--no-ignore", "--no-ignore-vcs", "--no-ignore-parent",
				"--no-ignore-dot", "--no-ignore-global", "--no-require-git", "--no-follow", "--unrestricted",
				"--case-sensitive", "--ignore-case", "--glob", "--regex", "--fixed-strings", "--absolute-path",
				"--list-details", "--full-path", "--print0", "--quiet", "--prune",
				"--one-file-system", "--show-errors":
				if inline {
					return false
				}
			case "--strip-cwd-prefix":
				if inline && val != "auto" && val != "always" && val != "never" {
					return false
				}
			case "--ignore-contain", "--max-buffer-time":
				if inline {
					if val == "" {
						return false
					}
				} else {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			case "--max-depth", "--min-depth", "--exact-depth", "--type", "--extension", "--exclude",
				"--size", "--changed-within", "--changed-after", "--changed-before", "--color", "--threads",
				"--max-results", "--format", "--path-separator", "--and":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			case "--ignore-file":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				} else if strings.HasPrefix(val, "~") {
					// Bash does not tilde-expand after "="; reject ambiguous inline tilde paths fail-closed.
					return false
				}
				flagFiles = append(flagFiles, val)
			case "--search-path":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				} else if strings.HasPrefix(val, "~") {
					return false
				}
				searchPaths = append(searchPaths, val)
			case "--base-directory":
				if seenBaseDir {
					return false
				}
				seenBaseDir = true
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				} else if strings.HasPrefix(val, "~") {
					return false
				}
				resolved, ok := resolveBaseDir(val, baseCwd)
				if !ok {
					return false
				}
				effBase = resolved
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'H', 'I', 'u', 's', 'i', 'g', 'F', 'a', 'l', 'p', '0', '1', 'q':
				case 'd', 't', 'e', 'E', 'S', 'c', 'j':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				default:
					// Explicitly rejects -x, -X, and unknown flags.
					return false
				}
			}
			continue
		}
		pos = append(pos, arg)
	}
	for _, f := range flagFiles {
		if !allowPath(f, effBase, false) {
			return false
		}
		if effBase != baseCwd && !allowPath(f, baseCwd, false) {
			return false
		}
	}
	if len(searchPaths) > 0 {
		if len(pos) > 1 {
			return false
		}
		for _, p := range searchPaths {
			if !allowPath(p, effBase, true) {
				return false
			}
		}
		return true
	}
	if len(pos) >= 2 {
		for _, p := range pos[1:] {
			if !allowPath(p, effBase, true) {
				return false
			}
		}
		return true
	}
	return allowPath(effBase, effBase, true)
}
