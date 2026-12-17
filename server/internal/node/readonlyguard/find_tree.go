package readonlyguard

import (
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

var findOptLevelRe = lazyre.New(`^-O[0-3]$`)

// CheckTree validates read-only `tree` options and directory operands.
// Always recursive; forbids -o/--output (writes file) and --fromfile.
func CheckTree(args []string, baseCwd string, allowPath func(arg, baseCwd string, recursive bool) bool) bool {
	if allowPath == nil {
		return false
	}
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
			key, _, inline := strings.Cut(arg, "=")
			switch key {
			case "--dirsfirst", "--filesfirst", "--noreport", "--prune", "--gitignore",
				"--matchdirs", "--ignore-case", "--du", "--inodes", "--device", "--si", "--nolinks":
				if inline {
					return false
				}
			case "--filelimit", "--sort", "--timefmt", "--charset":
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
				case 'a', 'd', 'f', 'i', 'q', 'N', 'Q', 'p', 'u', 'g', 's', 'h', 'D', 'F', 'v', 'r', 't', 'c', 'U', 'n', 'C', 'A', 'S', 'x', 'J':
				case 'L', 'P', 'I':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				default:
					// Rejects -o (write output file) and unknown flags.
					return false
				}
			}
			continue
		}
		seenOperand = true
		paths = append(paths, arg)
	}
	if len(paths) == 0 {
		return allowPath(baseCwd, baseCwd, true)
	}
	for _, p := range paths {
		if !allowPath(p, baseCwd, true) {
			return false
		}
	}
	return true
}

// CheckFind validates read-only `find` leading flags, search paths, and expression predicates.
// Rejects -L/-H symlink-following flags and -exec/-execdir/-ok/-okdir/-delete/-fls/-fprint*/-files0-from.
func CheckFind(args []string, baseCwd string, allowPath func(arg, baseCwd string, recursive bool) bool) bool {
	if allowPath == nil {
		return false
	}
	i := 0
	for i < len(args) {
		a := args[i]
		// Reject -L / -H symlink-following flags; allow only -P (no-follow), -E (BSD extended regex), and -O[0-3].
		if a == "-P" || a == "-E" || findOptLevelRe.MatchString(a) {
			i++
			continue
		}
		break
	}
	var paths []string
	for i < len(args) {
		a := args[i]
		if a == "" || strings.HasPrefix(a, "-") || a == "(" || a == ")" || a == "!" || a == "," {
			break
		}
		paths = append(paths, a)
		i++
	}
	if len(paths) == 0 {
		if !allowPath(baseCwd, baseCwd, true) {
			return false
		}
	} else {
		for _, p := range paths {
			if !allowPath(p, baseCwd, true) {
				return false
			}
		}
	}
	// Strictly allowlist read-only find expression predicates/actions.
	// Rejects -exec, -execdir, -ok, -okdir, -delete, -fls, -fprint, -fprint0, -fprintf, -files0-from, etc.
	for ; i < len(args); i++ {
		tok := args[i]
		switch tok {
		case "(", ")", "!", "-not", "-a", "-and", "-o", "-or", ",",
			"-print", "-print0", "-ls", "-prune", "-quit", "-depth", "-mount", "-xdev",
			"-empty", "-readable", "-writable", "-executable", "-true", "-false",
			"-daystart", "-noleaf", "-nowarn", "-warn",
			"-ignore_readdir_race", "-noignore_readdir_race",
			"-nogroup", "-nouser":
		case "-name", "-iname", "-path", "-ipath", "-wholename", "-iwholename",
			"-lname", "-ilname", "-regex", "-iregex", "-regextype",
			"-type", "-xtype", "-maxdepth", "-mindepth", "-size",
			"-mtime", "-mmin", "-atime", "-amin", "-ctime", "-cmin",
			"-perm", "-user", "-group", "-uid", "-gid", "-links", "-inum", "-used",
			"-fstype", "-newermt", "-newerat", "-newerct", "-newerBt", "-printf":
			if i+1 >= len(args) {
				return false
			}
			i++
		case "-samefile", "-newer", "-anewer", "-cnewer":
			if i+1 >= len(args) {
				return false
			}
			i++
			if !allowPath(args[i], baseCwd, false) {
				return false
			}
		default:
			return false
		}
	}
	return true
}
