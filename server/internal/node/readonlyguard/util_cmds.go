package readonlyguard

import "strings"

func isLongFlagPrefix(flag, full string, minPrefix int) bool {
	name, _, _ := strings.Cut(flag, "=")
	return len(name) >= minPrefix && strings.HasPrefix(full, name)
}

// SafeDateArgs reports whether `date` arguments cannot set the system clock.
func SafeDateArgs(args []string) bool {
	afterEnd := false
	noSet := false
	hasShortF := false
	nonFormatPos := 0
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if isLongFlagPrefix(arg, "--set", 3) {
				return false
			}
			if !strings.Contains(arg, "=") {
				switch arg {
				case "--date", "--file", "--reference", "--rfc-3339":
					i++
				}
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 's':
					return false
				case 'j':
					noSet = true
				case 'd', 'r':
					if j+1 == len(arg) {
						i++
					}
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
					if val == "" {
						return false
					}
					hasShortF = true
					j = len(arg)
				case 'v', 'z':
					// BSD date -v adjusts the displayed date and -z selects the output zone; consume their
					// values so arguments like `-1s` or `UTC` are not misread as `-s` or a clock-setting timestamp.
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
					if val == "" {
						return false
					}
					j = len(arg)
				case 'I':
					// GNU date -I accepts an optional attached argument (such as -Iseconds);
					// it never consumes the next word, and characters in that value are not flags.
					j = len(arg)
				}
			}
			continue
		}
		// Without BSD -j (do not set clock), GNU and BSD date treat any positional operand not
		// starting with '+' as a clock-setting timestamp.
		if !strings.HasPrefix(arg, "+") {
			nonFormatPos++
		}
	}
	if nonFormatPos > 0 {
		return noSet && nonFormatPos == 1
	}
	if noSet && hasShortF {
		return false
	}
	return true
}

// CheckDate validates read-only `date` options and file operands.
func CheckDate(args []string, baseCwd string, pathAllowed func(arg, baseCwd string, recursive bool) bool) bool {
	if pathAllowed == nil || !SafeDateArgs(args) {
		return false
	}
	afterEnd := false
	noSet := false
	nonFormatPos := 0
	var shortFileArgs []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			key, val, inline := strings.Cut(arg, "=")
			switch key {
			case "--utc", "--universal", "--rfc-email", "--rfc-2822", "--iso-8601", "--rfc-3339":
				if key == "--rfc-3339" && !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			case "--date":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			case "--file", "--reference":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if val != "-" && !pathAllowed(val, baseCwd, false) {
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
				case 'u', 'R':
				case 'j':
					noSet = true
				case 'I':
					j = len(arg)
				case 'd':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				case 'v', 'z':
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
					if val == "" {
						return false
					}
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
					if val == "" {
						return false
					}
					shortFileArgs = append(shortFileArgs, val)
					j = len(arg)
				case 'r':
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
					if val != "-" && !pathAllowed(val, baseCwd, false) {
						return false
					}
					j = len(arg)
				default:
					return false
				}
			}
			continue
		}
		if !strings.HasPrefix(arg, "+") {
			nonFormatPos++
		}
	}
	if nonFormatPos > 0 && (!noSet || nonFormatPos != 1) {
		return false
	}
	if noSet && len(shortFileArgs) > 0 && nonFormatPos != 1 {
		return false
	}
	// With BSD -j, -f specifies a strptime input format (not a file), and GNU date rejects -j during
	// option parsing before opening any -f batch file. Without -j, GNU -f reads a file path.
	if !noSet {
		for _, val := range shortFileArgs {
			if val != "-" && !pathAllowed(val, baseCwd, false) {
				return false
			}
		}
	}
	return true
}

// CheckDU validates read-only `du` options and recursive path operands.
func CheckDU(args []string, baseCwd string, pathAllowed func(arg, baseCwd string, recursive bool) bool) bool {
	if pathAllowed == nil {
		return false
	}
	// Always recursive; forbids --files0-from.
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
			case "--all", "--apparent-size", "--bytes", "--total", "--human-readable", "--si",
				"--inodes", "--summarize", "--one-file-system", "--separate-dirs", "--null", "--count-links":
				if inline {
					return false
				}
			case "--time":
				if inline {
					switch val {
					case "atime", "access", "use", "ctime", "status", "mtime", "birth", "creation":
					default:
						return false
					}
				}
			case "--max-depth", "--block-size", "--threshold", "--exclude", "--time-style":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			case "--exclude-from":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if !pathAllowed(val, baseCwd, false) {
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
				case 'a', 'b', 'c', 'h', 'H', 'k', 'l', 'm', 'g', 's', 'x', 'P', 'S', '0':
				case 'd', 'B', 't', 'I':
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
					if !pathAllowed(val, baseCwd, false) {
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
		paths = append(paths, arg)
	}
	if len(paths) == 0 {
		return pathAllowed(baseCwd, baseCwd, true)
	}
	for _, p := range paths {
		if !pathAllowed(p, baseCwd, true) {
			return false
		}
	}
	return true
}

// CheckSort validates read-only `sort` options and file operands.
func CheckSort(args []string, baseCwd string, pathAllowed func(arg, baseCwd string, recursive bool) bool) bool {
	if pathAllowed == nil {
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
			// Explicitly reject --output, --compress-program, --files0-from, --temporary-directory, --random-source.
			switch key {
			case "--ignore-leading-blanks", "--dictionary-order", "--ignore-case",
				"--general-numeric-sort", "--ignore-nonprinting", "--month-sort",
				"--human-numeric-sort", "--numeric-sort", "--random-sort", "--reverse",
				"--version-sort", "--check", "--merge", "--stable", "--unique", "--zero-terminated",
				"--debug":
				if inline && key != "--check" {
					return false
				}
			case "--key", "--field-separator", "--buffer-size", "--batch-size", "--parallel", "--sort":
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
				case 'b', 'd', 'f', 'g', 'i', 'M', 'h', 'n', 'R', 'r', 'V', 'c', 'C', 'm', 's', 'u', 'z':
				case 'k', 't', 'S':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				default:
					// Rejects -o, -T, and unknown flags.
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
		if !pathAllowed(f, baseCwd, false) {
			return false
		}
	}
	return true
}

// CheckUniq validates read-only `uniq` options and at most one input file operand.
func CheckUniq(args []string, baseCwd string, pathAllowed func(arg, baseCwd string, recursive bool) bool) bool {
	if pathAllowed == nil {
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
			switch key {
			case "--count", "--repeated", "--all-repeated", "--group", "--ignore-case", "--unique", "--zero-terminated":
				if inline && key != "--all-repeated" && key != "--group" {
					return false
				}
			case "--skip-fields", "--skip-chars", "--check-chars":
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
				case 'c', 'd', 'D', 'i', 'u', 'z':
				case 'f', 's', 'w':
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
	if len(files) > 1 {
		return false
	}
	if len(files) == 1 && (afterEnd || files[0] != "-") {
		return pathAllowed(files[0], baseCwd, false)
	}
	return true
}
