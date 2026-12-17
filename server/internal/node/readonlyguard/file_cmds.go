package readonlyguard

import (
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

var (
	fileNumericFlagRe = lazyre.New(`^[-+][0-9]+$`)
	fileCountArgRe    = lazyre.New(`^[+-]?[0-9]+(?:[bBkKmMgGtTpPeEzZyY]|[kKmMgGtTpPeEzZyY][iI]?[bB])?$`)
)

// CheckFileReader validates read-only file-reading utilities whose flags fit a fixed short/long flag table.
func CheckFileReader(
	args []string,
	baseCwd, shortBool, shortVal string,
	longFlags map[string]bool,
	recursive, checkCwdWhenEmpty bool,
	allowPath func(arg, baseCwd string, recursive bool) bool,
) bool {
	if allowPath == nil {
		return false
	}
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
			takesVal, ok := longFlags[key]
			if !ok {
				return false
			}
			if takesVal {
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			} else if inline {
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if seenOperand {
				return false
			}
			for j := 1; j < len(arg); j++ {
				ch := rune(arg[j])
				if strings.ContainsRune(shortVal, ch) {
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				} else if !strings.ContainsRune(shortBool, ch) {
					return false
				}
			}
			continue
		}
		seenOperand = true
		if afterEnd || arg != "-" {
			files = append(files, arg)
		}
	}
	if len(files) == 0 && checkCwdWhenEmpty {
		return allowPath(baseCwd, baseCwd, recursive)
	}
	for _, f := range files {
		if !allowPath(f, baseCwd, recursive) {
			return false
		}
	}
	return true
}

// CheckHead validates read-only `head` options (including IEC byte-count suffixes) and file operands.
func CheckHead(args []string, baseCwd string, allowPath func(arg, baseCwd string, recursive bool) bool) bool {
	return checkHeadTail(args, baseCwd, false, allowPath)
}

// CheckTail validates read-only `tail` options (including BSD/macOS `-r` and IEC byte-count suffixes)
// while explicitly rejecting follow flags (-f, -F, --follow, --retry, --pid, --sleep-interval).
func CheckTail(args []string, baseCwd string, allowPath func(arg, baseCwd string, recursive bool) bool) bool {
	return checkHeadTail(args, baseCwd, true, allowPath)
}

func checkHeadTail(args []string, baseCwd string, isTail bool, allowPath func(arg, baseCwd string, recursive bool) bool) bool {
	if allowPath == nil {
		return false
	}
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
		if !afterEnd && fileNumericFlagRe.MatchString(arg) && (isTail || strings.HasPrefix(arg, "-")) {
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
			case "--lines", "--bytes":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if !fileCountArgRe.MatchString(val) {
					return false
				}
			case "--quiet", "--silent", "--verbose", "--zero-terminated":
				if inline {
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
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'q', 'v', 'z':
				case 'r':
					if !isTail {
						return false
					}
				case 'n', 'c':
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
					if !fileCountArgRe.MatchString(val) {
						return false
					}
					j = len(arg)
				default:
					return false
				}
			}
			continue
		}
		seenOperand = true
		if afterEnd || arg != "-" {
			files = append(files, arg)
		}
	}
	for _, f := range files {
		if !allowPath(f, baseCwd, false) {
			return false
		}
	}
	return true
}

// CheckFmt validates read-only `fmt` options and file operands.
// Rejects -p fail-closed: BSD/macOS fmt -p is boolean while GNU fmt -p takes a prefix argument; --prefix remains available.
func CheckFmt(args []string, baseCwd string, allowPath func(arg, baseCwd string, recursive bool) bool) bool {
	if allowPath == nil {
		return false
	}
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
			key, _, inline := strings.Cut(arg, "=")
			switch key {
			case "--crown-margin", "--split-only", "--tagged-paragraph", "--uniform-spacing":
				if inline {
					return false
				}
			case "--width", "--goal", "--prefix":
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
				case 'c', 's', 't', 'u':
				case 'w', 'g':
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
		if afterEnd || arg != "-" {
			files = append(files, arg)
		}
	}
	for _, f := range files {
		if !allowPath(f, baseCwd, false) {
			return false
		}
	}
	return true
}

// CheckStrings validates read-only `strings` options and file operands.
// GNU binutils strings expands @response-file arguments via libiberty expandargv()
// before option parsing (even after "--" or as a flag value); rejects any @-prefixed token fail-closed.
func CheckStrings(args []string, baseCwd string, allowPath func(arg, baseCwd string, recursive bool) bool) bool {
	if allowPath == nil {
		return false
	}
	for _, arg := range args {
		if strings.HasPrefix(strings.TrimSpace(arg), "@") {
			return false
		}
	}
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
			key, _, inline := strings.Cut(arg, "=")
			switch key {
			case "--all", "--data", "--print-file-name", "--include-all-whitespace":
				if inline {
					return false
				}
			case "--bytes", "--radix", "--encoding", "--output-separator":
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
				case 'a', 'd', 'o', 'f', 'w':
				case 'n', 't', 'e', 's':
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
		if afterEnd || arg != "-" {
			files = append(files, arg)
		}
	}
	for _, f := range files {
		if !allowPath(f, baseCwd, false) {
			return false
		}
	}
	return true
}

// CheckRealpathReadlink validates read-only `realpath` and `readlink` options and path operands.
func CheckRealpathReadlink(cmd string, args []string, baseCwd string, allowPath func(arg, baseCwd string, recursive bool) bool) bool {
	if allowPath == nil {
		return false
	}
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
			key, val, inline := strings.Cut(arg, "=")
			switch key {
			case "--canonicalize", "--canonicalize-existing", "--canonicalize-missing",
				"--no-newline", "--quiet", "--silent", "--no-symlinks", "--strip", "--zero", "--logical", "--physical":
				if inline {
					return false
				}
			case "--verbose":
				if cmd != "readlink" || inline {
					return false
				}
			case "--relative-to", "--relative-base":
				if cmd != "realpath" {
					return false
				}
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if !allowPath(val, baseCwd, false) {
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
			shortAllowed := "femnqszLP"
			if cmd == "readlink" {
				shortAllowed = "femnqsvzLP"
			}
			for j := 1; j < len(arg); j++ {
				if !strings.ContainsRune(shortAllowed, rune(arg[j])) {
					return false
				}
			}
			continue
		}
		seenOperand = true
		files = append(files, arg)
	}
	if len(files) == 0 {
		return false
	}
	for _, f := range files {
		if !allowPath(f, baseCwd, false) {
			return false
		}
	}
	return true
}

// CheckChecksum validates read-only checksum utilities (`sha1sum`, `sha224sum`, `sha256sum`, `sha384sum`,
// `sha512sum`, `b2sum`, `shasum`, `md5sum`, and BSD `md5`).
// Deliberately excludes -c / --check because a checksum manifest file can name arbitrary secret paths.
func CheckChecksum(cmd string, args []string, baseCwd string, allowPath func(arg, baseCwd string, recursive bool) bool) bool {
	if cmd == "md5" {
		return CheckFileReader(args, baseCwd, "qrp", "s", nil, false, false, allowPath)
	}
	shortBool := "btz"
	shortVal := ""
	longFlags := map[string]bool{
		"--binary": false, "--text": false, "--tag": false, "--zero": false,
	}
	switch cmd {
	case "shasum":
		shortBool = "btzU0"
		shortVal = "a"
		longFlags["--algorithm"] = true
		longFlags["--UNIVERSAL"] = false
		longFlags["--01"] = false
	case "b2sum":
		shortVal = "l"
		longFlags["--length"] = true
	}
	return CheckFileReader(args, baseCwd, shortBool, shortVal, longFlags, false, false, allowPath)
}

// CheckDF validates read-only `df` options (including BSD/macOS -g/-Y and optional-value --output[=FIELD_LIST])
// and path operands.
func CheckDF(args []string, baseCwd string, allowPath func(arg, baseCwd string, recursive bool) bool) bool {
	if allowPath == nil {
		return false
	}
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
			key, val, inline := strings.Cut(arg, "=")
			switch key {
			case "--human-readable", "--si", "--inodes", "--portability",
				"--print-type", "--local", "--all", "--total":
				if inline {
					return false
				}
			case "--output":
				// Optional inline =FIELD_LIST; bare --output never consumes the next token.
				if inline && val == "" {
					return false
				}
			case "--type", "--exclude-type", "--block-size":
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
				case 'h', 'H', 'k', 'm', 'g', 'P', 'T', 'i', 'l', 'a', 'Y':
				case 'B', 't', 'x':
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
		files = append(files, arg)
	}
	for _, f := range files {
		if !allowPath(f, baseCwd, false) {
			return false
		}
	}
	return true
}

// CheckGo validates read-only `go version` and `go doc` invocations.
func CheckGo(args []string, baseCwd string, allowPath func(arg, baseCwd string, recursive bool) bool) bool {
	if allowPath == nil || len(args) == 0 {
		return false
	}
	switch args[0] {
	case "version":
		var files []string
		for _, a := range args[1:] {
			switch a {
			case "-m", "-v":
			default:
				if strings.HasPrefix(a, "-") {
					return false
				}
				files = append(files, a)
			}
		}
		for _, f := range files {
			if !allowPath(f, baseCwd, false) {
				return false
			}
		}
		return true
	case "doc":
		if !allowPath(baseCwd, baseCwd, false) {
			return false
		}
		posCount := 0
		for _, a := range args[1:] {
			switch a {
			case "-all", "--all", "-c", "--c", "-cmd", "--cmd", "-short", "--short", "-src", "--src", "-u", "--u":
			default:
				if strings.HasPrefix(a, "-") {
					return false
				}
				if strings.HasPrefix(a, "/") || strings.HasPrefix(a, "~") || strings.Contains(a, "..") {
					return false
				}
				posCount++
			}
		}
		return posCount <= 2
	default:
		return false
	}
}
