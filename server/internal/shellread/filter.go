package shellread

import (
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

const (
	awkSafeCond   = `(?:(?:NR|NF) *(?:==|!=|<=|>=|<|>) *[0-9]+|NF)`
	awkSafePat    = awkSafeCond + `(?: *(?:&&|\|\||,) *` + awkSafeCond + `)?`
	awkSafeField  = `(?:\$(?:[0-9]+|NF|\( *NF *- *[0-9]+ *\))|NR|NF)`
	awkSafeAction = `\{ *print(?: +` + awkSafeField + `(?: *, *` + awkSafeField + `)*)? *;? *\}`
)

var awkSafePrintRe = lazyre.New(`^ *(?:` + awkSafePat + `(?: *` + awkSafeAction + `)?|` + awkSafeAction + `) *$`)

// StreamFilter accepts only projections over stdin. No file operands, programs,
// module imports, environment lookups or options taking external inputs.
func StreamFilter(w []string) bool {
	if len(w) == 0 {
		return false
	}
	a := w[1:]
	switch w[0] {
	case "cat":
		return stdinCat(a)
	case "wc":
		return stdinWC(a)
	case "head":
		return stdinHeadTail(a, false, false)
	case "tail":
		return stdinHeadTail(a, true, true)
	case "grep", "egrep", "fgrep":
		return stdinGrep(a, false)
	case "rg":
		return stdinGrep(a, true)
	case "jq":
		return stdinJq(a, false)
	case "sed":
		return stdinSed(a)
	case "awk":
		return stdinAwk(a)
	case "column":
		return stdinColumn(a)
	}
	return false
}

func allShortIn(arg, allowed string) bool {
	if len(arg) < 2 || arg[0] != '-' || arg[1] == '-' {
		return false
	}
	for i := 1; i < len(arg); i++ {
		if strings.IndexByte(allowed, arg[i]) < 0 {
			return false
		}
	}
	return true
}

func stdinCat(args []string) bool {
	for _, a := range args {
		if allShortIn(a, "nbsvetETAu") {
			continue
		}
		switch a {
		case "--number", "--number-nonblank", "--squeeze-blank",
			"--show-ends", "--show-tabs", "--show-nonprinting", "--show-all":
		default:
			return false
		}
	}
	return true
}

func stdinColumn(args []string) bool {
	// Omit -n fail-closed: BSD column -n is boolean while util-linux column -n takes a table name.
	const (
		shortBool = "txeLJd"
		shortVal  = "socNORTWH"
	)
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "--") {
			key, _, inline := strings.Cut(a, "=")
			switch key {
			case "--table", "--fillrows", "--json", "--table-noheadings", "--table-empty-lines", "--table-header-repeat":
				if inline {
					return false
				}
			case "--separator", "--output-separator", "--output-width", "--table-columns",
				"--table-order", "--table-right", "--table-truncate", "--table-hide", "--table-wrap":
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
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			for j := 1; j < len(a); j++ {
				ch := a[j]
				if strings.IndexByte(shortVal, ch) >= 0 {
					if j+1 == len(a) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(a)
				} else if strings.IndexByte(shortBool, ch) < 0 {
					return false
				}
			}
			continue
		}
		// Any positional argument is a file operand: rejected for stdin-only StreamFilter.
		return false
	}
	return true
}

func stdinWC(args []string) bool {
	for _, a := range args {
		if allShortIn(a, "clwmL") {
			continue
		}
		switch a {
		case "--bytes", "--lines", "--words", "--chars", "--max-line-length":
		default:
			return false
		}
	}
	return true
}

var headTailByteCountRe = lazyre.New(`^[0-9]+(?:[bBkKmMgGtTpPeEzZyY]|[kKmMgGtTpPeEzZyY][iI]?[bB])?$`)

func validHeadTailCount(v string, allowPlus bool) bool {
	if allowPlus && strings.HasPrefix(v, "+") {
		return digits(v[1:])
	}
	return digits(v)
}

func validHeadTailByteCount(v string, allowPlus bool) bool {
	if allowPlus && strings.HasPrefix(v, "+") {
		v = v[1:]
	}
	return headTailByteCountRe.MatchString(v)
}

// StdinHeadTailArgs permits only counts (including +N) and quiet/verbose/zero flags,
// with no file operands or follow mode. StreamFilter restricts head to
// unsigned counts, while gate projections accept +N for both commands.
func StdinHeadTailArgs(args []string) bool { return stdinHeadTail(args, true, false) }

func stdinHeadTail(args []string, allowPlus, allowReverse bool) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "--") {
			flag, val, inline := strings.Cut(a, "=")
			switch flag {
			case "--quiet", "--silent", "--verbose", "--zero-terminated":
				if inline {
					return false
				}
			case "--lines":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if !validHeadTailCount(val, allowPlus) {
					return false
				}
			case "--bytes":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if !validHeadTailByteCount(val, allowPlus) {
					return false
				}
			default:
				return false
			}
			continue
		}
		if !strings.HasPrefix(a, "-") || len(a) < 2 {
			return false
		}
		if digits(a[1:]) {
			continue
		}
		for j := 1; j < len(a); j++ {
			switch a[j] {
			case 'q', 'v', 'z':
			case 'r':
				if !allowReverse {
					return false
				}
			case 'n', 'c':
				val := a[j+1:]
				if val == "" {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if a[j] == 'n' {
					if !validHeadTailCount(val, allowPlus) {
						return false
					}
				} else if !validHeadTailByteCount(val, allowPlus) {
					return false
				}
				j = len(a)
			default:
				return false
			}
		}
	}
	return true
}

func stdinGrep(args []string, isRG bool) bool {
	shortBool := "iqvncFEwohxsLlHaPbGUIzT"
	if isRG {
		shortBool = "iqvncFwHoxsSNIPaUlbp0"
	}
	readVal := func(i int, val string, inline bool) (int, string, bool) {
		if inline {
			return i, val, val != ""
		}
		if i+1 >= len(args) {
			return i, "", false
		}
		return i + 1, args[i+1], args[i+1] != ""
	}
	afterEnd, patternSeen := false, false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !afterEnd && a == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(a, "--") {
			flag, val, inline := strings.Cut(a, "=")
			switch flag {
			case "--ignore-case", "--invert-match", "--line-number", "--count",
				"--files-with-matches", "--files-without-match", "--quiet", "--no-messages",
				"--fixed-strings", "--word-regexp", "--line-regexp", "--only-matching",
				"--no-filename", "--with-filename", "--text", "--binary",
				"--line-buffered", "--byte-offset", "--null", "--null-data":
				if inline {
					return false
				}
			case "--silent", "--extended-regexp", "--perl-regexp", "--basic-regexp",
				"--no-group-separator", "--no-ignore-case", "--initial-tab":
				if isRG || inline {
					return false
				}
			case "--group-separator":
				if isRG {
					return false
				}
				var ok bool
				if i, _, ok = readVal(i, val, inline); !ok {
					return false
				}
			case "--binary-files":
				if isRG {
					return false
				}
				var ok bool
				if i, val, ok = readVal(i, val, inline); !ok || (val != "binary" && val != "without-match" && val != "text") {
					return false
				}
			case "--case-sensitive", "--smart-case", "--no-line-number", "--count-matches",
				"--heading", "--no-heading", "--trim", "--column", "--json", "--pcre2",
				"--multiline", "--multiline-dotall", "--block-buffered", "--no-context-separator",
				"--passthru", "--passthrough", "--crlf", "--no-crlf", "--no-unicode",
				"--no-column", "--stop-on-nonmatch", "--no-follow", "--stats", "--no-stats",
				"--vimgrep", "--include-zero", "--pretty", "--max-columns-preview", "--no-config":
				if !isRG || inline {
					return false
				}
			case "--max-columns":
				if !isRG {
					return false
				}
				var ok bool
				if i, val, ok = readVal(i, val, inline); !ok || !digits(val) {
					return false
				}
			case "--replace", "--context-separator", "--field-context-separator", "--field-match-separator":
				if !isRG {
					return false
				}
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			case "--color", "--colour":
				if isRG {
					if flag == "--colour" {
						return false
					}
					var ok bool
					if i, val, ok = readVal(i, val, inline); !ok {
						return false
					}
					if val != "never" && val != "auto" && val != "always" && val != "ansi" {
						return false
					}
				} else if inline && val != "never" && val != "auto" && val != "always" {
					return false
				}
			case "--regexp":
				var ok bool
				if i, _, ok = readVal(i, val, inline); !ok {
					return false
				}
				patternSeen = true
			case "--max-count", "--after-context", "--before-context", "--context":
				var ok bool
				if i, val, ok = readVal(i, val, inline); !ok || !digits(val) {
					return false
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(a, "-") && len(a) > 1 {
			if !isRG && digits(a[1:]) {
				continue
			}
			for j := 1; j < len(a); j++ {
				ch := a[j]
				switch ch {
				case 'e', 'm', 'A', 'B', 'C':
					val := a[j+1:]
					var ok bool
					if i, val, ok = readVal(i, val, val != ""); !ok || (ch != 'e' && !digits(val)) {
						return false
					}
					if ch == 'e' {
						patternSeen = true
					}
					j = len(a)
				case 'M':
					if !isRG {
						return false
					}
					val := a[j+1:]
					var ok bool
					if i, val, ok = readVal(i, val, val != ""); !ok || !digits(val) {
						return false
					}
					j = len(a)
				case 'r':
					if !isRG {
						return false
					}
					if j+1 == len(a) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(a)
				default:
					if strings.IndexByte(shortBool, ch) < 0 {
						return false
					}
				}
			}
			continue
		}
		if patternSeen || a == "" {
			return false
		}
		patternSeen = true
	}
	return patternSeen
}

func stdinAwk(args []string) bool { return awkReadArgs(args, false) }

// AwkReads reports whether awk args run a safe print-only program over stdin or file operands.
func AwkReads(args []string) bool { return awkReadArgs(args, true) }

func awkReadArgs(args []string, allowFiles bool) bool {
	if len(args) == 0 {
		return false
	}
	switch {
	case args[0] == "-F" || args[0] == "--field-separator":
		if len(args) < 3 || args[1] == "" || strings.ContainsRune(args[1], 0) {
			return false
		}
		args = args[2:]
	case strings.HasPrefix(args[0], "-F") && len(args[0]) > 2:
		if strings.ContainsRune(args[0][2:], 0) {
			return false
		}
		args = args[1:]
	case strings.HasPrefix(args[0], "--field-separator="):
		sep := strings.TrimPrefix(args[0], "--field-separator=")
		if sep == "" || strings.ContainsRune(sep, 0) {
			return false
		}
		args = args[1:]
	}
	afterEnd := false
	if len(args) > 0 && args[0] == "--" {
		afterEnd = true
		args = args[1:]
	}
	if len(args) == 0 || !awkSafePrintRe.MatchString(args[0]) {
		return false
	}
	files := args[1:]
	if !allowFiles {
		return len(files) == 0
	}
	for _, f := range files {
		if !afterEnd && f == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(f, "-") && f != "-" {
			return false
		}
		if strings.Contains(f, "=") || strings.ContainsRune(f, 0) {
			return false
		}
	}
	return true
}

func stdinSed(args []string) bool { return sedReadArgs(args, false) }

// SedReads reports whether sed args run safe read-only filter scripts over stdin or file operands.
func SedReads(args []string) bool { return sedReadArgs(args, true) }

func sedReadArgs(args []string, allowFiles bool) bool {
	var scripts []string
	hasE := false
	seenPos := false
	hasFile := false
	afterEnd := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !afterEnd && a == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(a, "--") {
			if seenPos || hasFile {
				return false
			}
			flag, val, inline := strings.Cut(a, "=")
			switch flag {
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
		if !afterEnd && strings.HasPrefix(a, "-") && len(a) > 1 {
			if seenPos || hasFile {
				return false
			}
			for j := 1; j < len(a); j++ {
				switch a[j] {
				case 'n', 'E', 'r', 'u', 'z':
				case 'e':
					val := a[j+1:]
					if val == "" {
						if i+1 >= len(args) {
							return false
						}
						i++
						val = args[i]
					}
					hasE = true
					scripts = append(scripts, val)
					j = len(a)
				default:
					return false
				}
			}
			continue
		}
		if seenPos || hasE {
			if !allowFiles {
				return false
			}
			hasFile = true
			continue
		}
		seenPos = true
		scripts = append(scripts, a)
	}
	if len(scripts) == 0 {
		return false
	}
	for _, sc := range scripts {
		if !isSafeSedFilterScript(sc) {
			return false
		}
	}
	return true
}

func isSafeSedFilterScript(s string) bool {
	if strings.ContainsAny(s, "\r\n\x00") {
		return false
	}
	skipWS := func(i int) int {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		return i
	}
	scanBracket := func(start int, delim byte) (int, bool) {
		j := start + 1
		if j < len(s) && s[j] == '^' {
			j++
		}
		if j < len(s) && s[j] == ']' {
			j++
		}
		for j < len(s) {
			switch s[j] {
			case '\\':
				if j+1 >= len(s) || s[j+1] == ']' || s[j+1] == delim {
					return len(s), false
				}
				j += 2
			case '[':
				if j+1 < len(s) && (s[j+1] == ':' || s[j+1] == '.' || s[j+1] == '=') {
					if s[j+1] != ':' {
						return len(s), false
					}
					j += 2
					body := j
					closed := false
					for j+1 < len(s) {
						if s[j] == ':' && s[j+1] == ']' {
							switch s[body:j] {
							case "alnum", "alpha", "blank", "cntrl", "digit", "graph",
								"lower", "print", "punct", "space", "upper", "xdigit":
							default:
								return len(s), false
							}
							j += 2
							closed = true
							break
						}
						if s[j] < 'a' || s[j] > 'z' {
							return len(s), false
						}
						j++
					}
					if !closed {
						return len(s), false
					}
					continue
				}
				j++
			case ']':
				return j + 1, true
			default:
				j++
			}
		}
		return len(s), false
	}
	scanSection := func(start int, delim byte, regex bool) (int, bool) {
		for i := start; i < len(s); i++ {
			switch s[i] {
			case '\\':
				if i+1 >= len(s) {
					return len(s), false
				}
				i++
			case '[':
				if regex {
					next, ok := scanBracket(i, delim)
					if !ok {
						return len(s), false
					}
					i = next - 1
				} else if s[i] == delim {
					return i + 1, true
				}
			default:
				if s[i] == delim {
					return i + 1, true
				}
			}
		}
		return len(s), false
	}
	scanAddr := func(i int) (int, bool) {
		if i >= len(s) {
			return i, false
		}
		switch {
		case s[i] >= '0' && s[i] <= '9':
			for i < len(s) && s[i] >= '0' && s[i] <= '9' {
				i++
			}
			if i < len(s) && s[i] == '~' {
				i++
				if i >= len(s) || s[i] < '0' || s[i] > '9' {
					return i, false
				}
				for i < len(s) && s[i] >= '0' && s[i] <= '9' {
					i++
				}
			}
			return i, true
		case s[i] == '$':
			return i + 1, true
		case s[i] == '/':
			next, ok := scanSection(i+1, '/', true)
			if !ok {
				return len(s), false
			}
			for next < len(s) && (s[next] == 'I' || s[next] == 'M') {
				next++
			}
			return next, true
		case s[i] == '\\':
			if i+1 >= len(s) || strings.IndexByte("|#@:,", s[i+1]) < 0 {
				return len(s), false
			}
			next, ok := scanSection(i+2, s[i+1], true)
			if !ok {
				return len(s), false
			}
			for next < len(s) && (s[next] == 'I' || s[next] == 'M') {
				next++
			}
			return next, true
		default:
			return i, false
		}
	}

	depth, cmdCount := 0, 0
	for i := 0; i < len(s); {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == ';') {
			i++
		}
		if i >= len(s) {
			break
		}
		if s[i] == '}' {
			if depth == 0 {
				return false
			}
			depth--
			i++
			continue
		}
		hasAddr := false
		if next, ok := scanAddr(i); ok {
			hasAddr = true
			i = skipWS(next)
			if i < len(s) && s[i] == ',' {
				i = skipWS(i + 1)
				if i < len(s) && (s[i] == '+' || s[i] == '~') {
					i++
					if i >= len(s) || s[i] < '0' || s[i] > '9' {
						return false
					}
					for i < len(s) && s[i] >= '0' && s[i] <= '9' {
						i++
					}
				} else if next2, ok := scanAddr(i); ok {
					i = next2
				} else {
					return false
				}
			}
		} else if s[i] == '/' || s[i] == '\\' {
			return false
		}
		i = skipWS(i)
		if i < len(s) && s[i] == '!' {
			if !hasAddr {
				return false
			}
			i = skipWS(i + 1)
		}
		if i >= len(s) {
			return false
		}
		switch s[i] {
		case '{':
			depth++
			i++
		case 'p', 'P', 'd', 'D', '=', 'n', 'N', 'h', 'H', 'g', 'G', 'x', 'z':
			cmdCount++
			i = skipWS(i + 1)
			if i < len(s) && s[i] != ';' && s[i] != '}' {
				return false
			}
		case 'q', 'Q':
			cmdCount++
			i = skipWS(i + 1)
			for i < len(s) && s[i] >= '0' && s[i] <= '9' {
				i++
			}
			i = skipWS(i)
			if i < len(s) && s[i] != ';' && s[i] != '}' {
				return false
			}
		case 's':
			if i+1 >= len(s) || strings.IndexByte("/|#@:,", s[i+1]) < 0 {
				return false
			}
			delim := s[i+1]
			next, ok := scanSection(i+2, delim, true)
			if !ok {
				return false
			}
			next, ok = scanSection(next, delim, false)
			if !ok {
				return false
			}
			i = next
			for i < len(s) {
				c := s[i]
				if c == 'g' || c == 'i' || c == 'I' || c == 'm' || c == 'M' || c == 'p' || (c >= '0' && c <= '9') {
					i++
					continue
				}
				break
			}
			cmdCount++
			i = skipWS(i)
			if i < len(s) && s[i] != ';' && s[i] != '}' {
				return false
			}
		case 'y':
			if i+1 >= len(s) || strings.IndexByte("/|#@:,", s[i+1]) < 0 {
				return false
			}
			delim := s[i+1]
			next, ok := scanSection(i+2, delim, false)
			if !ok {
				return false
			}
			next, ok = scanSection(next, delim, false)
			if !ok {
				return false
			}
			cmdCount++
			i = skipWS(next)
			if i < len(s) && s[i] != ';' && s[i] != '}' {
				return false
			}
		default:
			return false
		}
	}
	return depth == 0 && cmdCount > 0
}
