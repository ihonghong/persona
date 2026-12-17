package readonlyguard

import "strings"

type searchPosArg struct {
	val      string
	afterEnd bool
}

// CheckGrep validates read-only `grep`/`egrep`/`fgrep` options, pattern-file operands, and search paths.
func CheckGrep(
	args []string,
	baseCwd string,
	allowPath func(arg, baseCwd string, recursive bool) bool,
	allowSearchPath func(arg, baseCwd string, recursive bool) bool,
) bool {
	if allowPath == nil || allowSearchPath == nil {
		return false
	}
	recursive := false
	hasPatternFlag := false
	var flagFiles []string
	var pos []searchPosArg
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
		if !afterEnd && gitShortNumRe.MatchString(arg) {
			if seenOperand {
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if seenOperand {
				return false
			}
			key, val, inline := strings.Cut(arg, "=")
			switch key {
			case "--recursive":
				if inline {
					return false
				}
				recursive = true
			case "--extended-regexp", "--fixed-strings", "--basic-regexp", "--perl-regexp",
				"--ignore-case", "--no-ignore-case", "--invert-match", "--word-regexp", "--line-regexp",
				"--count", "--files-without-match", "--files-with-matches", "--only-matching",
				"--quiet", "--silent", "--no-messages", "--line-number", "--with-filename",
				"--no-filename", "--byte-offset", "--initial-tab", "--null", "--text",
				"--binary", "--null-data", "--line-buffered", "--no-group-separator":
				if inline {
					return false
				}
			case "--color", "--colour":
				// Optional value via =when.
			case "--regexp":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
				hasPatternFlag = true
			case "--file", "--exclude-from":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if key == "--file" {
					hasPatternFlag = true
				}
				if val != "-" {
					flagFiles = append(flagFiles, val)
				}
			case "--directories":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				switch val {
				case "recurse":
					recursive = true
				case "read", "skip":
				default:
					return false
				}
			case "--max-count", "--after-context", "--before-context", "--context",
				"--group-separator", "--binary-files", "--label", "--include", "--exclude", "--exclude-dir":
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
			if seenOperand {
				return false
			}
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'r':
					recursive = true
				case 'E', 'F', 'G', 'P', 'i', 'v', 'w', 'x', 'c', 'L', 'l', 'o', 'q', 's', 'n', 'H', 'h', 'b', 'T', 'Z', 'u', 'U', 'a', 'I', 'z':
				case 'e':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					hasPatternFlag = true
					j = len(arg)
				case 'f':
					var val string
					if j+1 < len(arg) {
						val = arg[j+1:]
					} else {
						if i+1 >= len(args) {
							return false
						}
						i++
						val = args[i]
					}
					hasPatternFlag = true
					if val != "-" {
						flagFiles = append(flagFiles, val)
					}
					j = len(arg)
				case 'd':
					var val string
					if j+1 < len(arg) {
						val = arg[j+1:]
					} else {
						if i+1 >= len(args) {
							return false
						}
						i++
						val = args[i]
					}
					switch val {
					case "recurse":
						recursive = true
					case "read", "skip":
					default:
						return false
					}
					j = len(arg)
				case 'm', 'A', 'B', 'C':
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
		seenOperand = true
		pos = append(pos, searchPosArg{val: arg, afterEnd: afterEnd})
	}
	if !hasPatternFlag {
		if len(pos) == 0 {
			return false
		}
		pos = pos[1:]
	}
	var paths []string
	for _, p := range pos {
		if p.afterEnd || p.val != "-" {
			paths = append(paths, p.val)
		}
	}
	for _, f := range flagFiles {
		if !allowPath(f, baseCwd, false) {
			return false
		}
	}
	if len(paths) == 0 {
		if recursive {
			return allowSearchPath(baseCwd, baseCwd, true)
		}
		return true
	}
	for _, p := range paths {
		if !allowSearchPath(p, baseCwd, recursive) {
			return false
		}
	}
	return true
}

// CheckRG validates read-only `rg` options, pattern/ignore file operands, and search paths.
func CheckRG(
	args []string,
	baseCwd string,
	pipedIn bool,
	allowPath func(arg, baseCwd string, recursive bool) bool,
	allowSearchPath func(arg, baseCwd string, recursive bool) bool,
) bool {
	if allowPath == nil || allowSearchPath == nil {
		return false
	}
	hasPatternFlag := false
	filesMode := false
	typeListMode := false
	var flagFiles []string
	var pos []searchPosArg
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
			key, val, inline := strings.Cut(arg, "=")
			// Explicitly rejects --pre, --pre-glob, --hostname-bin, --search-zip, --follow, etc.
			switch key {
			case "--files":
				if inline {
					return false
				}
				filesMode = true
			case "--type-list":
				if inline {
					return false
				}
				typeListMode = true
			case "--line-number", "--no-line-number", "--with-filename", "--no-filename",
				"--ignore-case", "--case-sensitive", "--smart-case", "--fixed-strings",
				"--invert-match", "--word-regexp", "--line-regexp", "--count", "--count-matches",
				"--files-with-matches", "--files-without-match", "--only-matching", "--quiet",
				"--no-messages", "--hidden", "--unrestricted", "--no-follow",
				"--no-ignore", "--no-ignore-vcs", "--no-ignore-dot",
				"--no-ignore-global", "--no-ignore-parent", "--no-ignore-messages",
				"--no-ignore-files", "--no-ignore-exclude", "--no-require-git",
				"--multiline", "--multiline-dotall", "--pcre2", "--heading", "--no-heading",
				"--column", "--no-column", "--no-unicode", "--vimgrep", "--json",
				"--stats", "--no-stats", "--null", "--null-data", "--trim",
				"--crlf", "--no-crlf", "--stop-on-nonmatch", "--no-mmap",
				"--text", "--binary", "--no-config", "--one-file-system", "--passthrough", "--passthru",
				"--glob-case-insensitive", "--include-zero", "--byte-offset",
				"--pretty", "--max-columns-preview", "--no-context-separator",
				"--line-buffered", "--block-buffered":
				if inline {
					return false
				}
			case "--regexp":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
				hasPatternFlag = true
			case "--file", "--ignore-file":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if key == "--file" {
					hasPatternFlag = true
				}
				if val != "-" {
					flagFiles = append(flagFiles, val)
				}
			case "--after-context", "--before-context", "--context", "--max-count",
				"--max-depth", "--maxdepth", "--max-filesize", "--max-columns",
				"--type", "--type-not", "--type-add", "--type-clear", "--glob", "--iglob",
				"--threads", "--color", "--colors", "--encoding", "--engine", "--sort", "--sortr",
				"--replace", "--field-context-separator", "--field-match-separator", "--context-separator",
				"--path-separator":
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
			if seenOperand {
				return false
			}
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'n', 'N', 'H', 'I', 'i', 's', 'S', 'F', 'v', 'w', 'x', 'c', 'l', 'o', 'q', 'U', 'P', 'u', 'a', '0', 'b', 'p', '.':
				case 'e':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					hasPatternFlag = true
					j = len(arg)
				case 'f':
					var val string
					if j+1 < len(arg) {
						val = arg[j+1:]
					} else {
						if i+1 >= len(args) {
							return false
						}
						i++
						val = args[i]
					}
					hasPatternFlag = true
					if val != "-" {
						flagFiles = append(flagFiles, val)
					}
					j = len(arg)
				case 'A', 'B', 'C', 'm', 'M', 't', 'T', 'g', 'j', 'd', 'E', 'r':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				default:
					// Explicitly rejects -L (--follow) and unknown short flags.
					return false
				}
			}
			continue
		}
		seenOperand = true
		pos = append(pos, searchPosArg{val: arg, afterEnd: afterEnd})
	}
	if !filesMode && !typeListMode && !hasPatternFlag {
		if len(pos) == 0 {
			return false
		}
		pos = pos[1:]
	}
	var paths []string
	for _, p := range pos {
		if p.afterEnd || p.val != "-" {
			paths = append(paths, p.val)
		}
	}
	for _, f := range flagFiles {
		if !allowPath(f, baseCwd, false) {
			return false
		}
	}
	if len(paths) == 0 {
		if typeListMode || (pipedIn && !filesMode) {
			return true
		}
		return allowSearchPath(baseCwd, baseCwd, true)
	}
	for _, p := range paths {
		if !allowSearchPath(p, baseCwd, true) {
			return false
		}
	}
	return true
}
