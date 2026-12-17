package readonlyguard

import (
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

var diffCtxShortRe = lazyre.New(`^-[UC][0-9]+$`)

// CheckDiff validates read-only `diff` options and file/directory operands.
func CheckDiff(
	args []string,
	baseCwd string,
	allowPath func(arg, baseCwd string, recursive bool) bool,
	allowSearchPath func(arg, baseCwd string, recursive bool) bool,
) bool {
	if allowPath == nil || allowSearchPath == nil {
		return false
	}
	recursive := false
	var flagFiles, targets []string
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
		if !afterEnd && diffCtxShortRe.MatchString(arg) {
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
			case "--unified", "--context", "--color":
				// Optional value via =val; bare flag does not consume next arg.
			case "--brief", "--report-identical-files", "--ignore-case", "--ignore-all-space",
				"--ignore-space-change", "--ignore-blank-lines", "--ignore-tab-expansion",
				"--ignore-trailing-space", "--text", "--new-file", "--unidirectional-new-file",
				"--show-c-function", "--side-by-side", "--minimal", "--expand-tabs",
				"--suppress-common-lines", "--no-dereference", "--strip-trailing-cr",
				"--normal", "--ignore-file-name-case", "--no-ignore-file-name-case",
				"--speed-large-files":
				if inline {
					return false
				}
			case "--width", "--ignore-matching-lines", "--show-function-line",
				"--exclude", "--label", "--tabsize", "--horizon-lines":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			case "--from-file", "--to-file":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				targets = append(targets, val)
			case "--exclude-from":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				flagFiles = append(flagFiles, val)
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
				case 'u', 'c', 'q', 's', 'i', 'w', 'b', 'B', 'E', 'Z', 'a', 'N', 'p', 'y', 'd', 't':
				case 'U', 'C', 'W', 'I', 'F', 'x', 'L':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				case 'X':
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
					flagFiles = append(flagFiles, val)
					j = len(arg)
				default:
					return false
				}
			}
			continue
		}
		seenOperand = true
		if afterEnd || arg != "-" {
			targets = append(targets, arg)
		}
	}
	if len(targets) == 0 {
		return false
	}
	for _, f := range flagFiles {
		if !allowPath(f, baseCwd, false) {
			return false
		}
	}
	for _, f := range targets {
		if !allowSearchPath(f, baseCwd, recursive) {
			return false
		}
	}
	return true
}

// CheckLS validates read-only `ls` options and path operands.
// Rejects -T, -w, -I fail-closed (whose arity differs between GNU and BSD/macOS ls)
// and rejects symlink-following -L/-H flags.
func CheckLS(args []string, baseCwd string, allowPath func(arg, baseCwd string, recursive bool) bool) bool {
	if allowPath == nil {
		return false
	}
	recursive := false
	var paths []string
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
			switch key {
			case "--recursive":
				if inline {
					return false
				}
				recursive = true
			case "--all", "--almost-all", "--human-readable", "--reverse",
				"--directory", "--inode", "--numeric-uid-gid", "--size", "--full-time",
				"--group-directories-first", "--no-group", "--si", "--literal",
				"--zero", "--escape", "--hide-control-chars", "--quote-name", "--author":
				if inline {
					return false
				}
			case "--color", "--classify":
				// Optional inline =WHEN; bare flag does not consume next arg.
				if inline && val == "" {
					return false
				}
			case "--time-style", "--sort", "--time", "--format", "--indicator-style", "--quoting-style", "--width", "--hide", "--ignore":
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
				case 'R':
					recursive = true
				case 'a', 'A', 'l', 'h', 'r', 't', 'S', '1', 'd', 'F', 'G', 'i', 'n', 'o', 'g', 's', 'U', 'u', 'c', 'X', 'v', 'p', 'k', 'm', 'x', 'C', 'Q', 'b', 'q', 'f', 'N':
				default:
					return false
				}
			}
			continue
		}
		seenOperand = true
		paths = append(paths, arg)
	}
	if len(paths) == 0 {
		return allowPath(baseCwd, baseCwd, recursive)
	}
	for _, p := range paths {
		if !allowPath(p, baseCwd, recursive) {
			return false
		}
	}
	return true
}

// CheckSed validates read-only `sed` options, scripts (via scriptOK), and file operands.
// Explicitly rejects -i/--in-place, -f/--file, and unknown flags.
func CheckSed(
	args []string,
	baseCwd string,
	scriptOK func(string) bool,
	allowPath func(arg, baseCwd string, recursive bool) bool,
) bool {
	if scriptOK == nil || allowPath == nil {
		return false
	}
	var scripts, files []string
	hasE := false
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
			switch key {
			case "--quiet", "--silent", "--regexp-extended", "--unbuffered",
				"--null-data", "--posix", "--sandbox":
				if inline {
					return false
				}
			case "--expression":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				hasE = true
				scripts = append(scripts, val)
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
				case 'n', 'E', 'r', 'u', 'z':
				case 'e':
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
					hasE = true
					scripts = append(scripts, val)
					j = len(arg)
				default:
					return false
				}
			}
			continue
		}
		seenOperand = true
		if !hasE && len(scripts) == 0 {
			scripts = append(scripts, arg)
		} else if afterEnd || arg != "-" {
			files = append(files, arg)
		}
	}
	if len(scripts) == 0 {
		return false
	}
	for _, sc := range scripts {
		if !scriptOK(sc) {
			return false
		}
	}
	for _, f := range files {
		if !allowPath(f, baseCwd, false) {
			return false
		}
	}
	return true
}
