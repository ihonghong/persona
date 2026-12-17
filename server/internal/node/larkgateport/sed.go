package larkgateport

import "strings"

// IsPOSIXCharClassName reports whether name is a standard POSIX character class name.
func IsPOSIXCharClassName(name string) bool {
	switch name {
	case "alnum", "alpha", "blank", "cntrl", "digit", "graph", "lower", "print", "punct", "space", "upper", "xdigit":
		return true
	}
	return false
}

// SedScriptReadsOnly reports whether a sed script uses only non-mutating, non-executing, non-file-reading
// commands. It parses commands with an allowlist and handles POSIX [...] bracket expressions inside regex
// sections so comments (#), backslash escapes (\c...c, a\/i\/c\), branch/label commands, multiline sections,
// and unsafe flags (e/E/w/W/r/R) fail closed instead of desynchronizing delimiter scanning.
func SedScriptReadsOnly(code string) bool {
	if strings.TrimSpace(code) == "" || strings.IndexByte(code, 0) >= 0 {
		return false
	}
	scanBracket := func(start int) (int, bool) {
		j := start + 1
		if j < len(code) && code[j] == '^' {
			j++
		}
		if j < len(code) && code[j] == ']' {
			j++
		}
		for j < len(code) {
			switch code[j] {
			case '\n', '\r', '\\':
				// Reject multiline brackets and backslashes inside [...] (BSD vs GNU portability differential).
				return len(code), false
			case '[':
				if j+1 < len(code) && (code[j+1] == ':' || code[j+1] == '.' || code[j+1] == '=') {
					if code[j+1] != ':' {
						// Reject collating symbols ([....]) and equivalence classes ([=...=]) for regex engine portability.
						return len(code), false
					}
					j += 2
					bodyStart := j
					closed := false
					for j+1 < len(code) {
						if code[j] == ':' && code[j+1] == ']' {
							if !IsPOSIXCharClassName(code[bodyStart:j]) {
								return len(code), false
							}
							j += 2
							closed = true
							break
						}
						if code[j] < 'a' || code[j] > 'z' {
							return len(code), false
						}
						j++
					}
					if !closed {
						return len(code), false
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
		return len(code), false
	}
	section := func(start int, delimiter byte, regex bool) (int, bool) {
		for i := start; i < len(code); i++ {
			switch code[i] {
			case '\n', '\r':
				return len(code), false
			case '\\':
				if i+1 >= len(code) || code[i+1] == '\n' || code[i+1] == '\r' {
					return len(code), false
				}
				i++ // an escaped delimiter (or backslash) remains part of the section
			case '[':
				if regex {
					next, ok := scanBracket(i)
					if !ok {
						return len(code), false
					}
					i = next - 1
				} else if code[i] == delimiter {
					return i + 1, true
				}
			default:
				if code[i] == delimiter {
					return i + 1, true
				}
			}
		}
		return len(code), false
	}
	isSedDelim := func(b byte) bool {
		return b >= 0x21 && b <= 0x7e && b != '\\' && b != '[' && b != ']' && b != ';'
	}
	isSedLabelByte := func(b byte) bool {
		return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '.' || b == '-'
	}
	isTerm := func(b byte) bool {
		return b == ';' || b == '\n' || b == '\r' || b == '}'
	}
	skipWS := func(i int) int {
		for i < len(code) && (code[i] == ' ' || code[i] == '\t') {
			i++
		}
		return i
	}
	scanAddress := func(i int) (int, bool) {
		if i >= len(code) {
			return i, false
		}
		switch {
		case code[i] >= '0' && code[i] <= '9':
			for i < len(code) && code[i] >= '0' && code[i] <= '9' {
				i++
			}
			// Optional GNU step address: first~step.
			if i < len(code) && code[i] == '~' {
				i++
				if i >= len(code) || code[i] < '0' || code[i] > '9' {
					return i, false
				}
				for i < len(code) && code[i] >= '0' && code[i] <= '9' {
					i++
				}
			}
			return i, true
		case code[i] == '$':
			return i + 1, true
		case code[i] == '/':
			next, ok := section(i+1, '/', true)
			if !ok {
				return len(code), false
			}
			// Optional GNU regex address modifiers (I/M).
			for next < len(code) && (code[next] == 'I' || code[next] == 'M') {
				next++
			}
			return next, true
		case code[i] == '\\':
			if i+1 >= len(code) || !isSedDelim(code[i+1]) {
				return len(code), false
			}
			next, ok := section(i+2, code[i+1], true)
			if !ok {
				return len(code), false
			}
			for next < len(code) && (code[next] == 'I' || code[next] == 'M') {
				next++
			}
			return next, true
		default:
			return i, false
		}
	}

	depth := 0
	cmdCount := 0
	for i := 0; i < len(code); {
		for i < len(code) && (code[i] == ' ' || code[i] == '\t' || code[i] == ';' || code[i] == '\n' || code[i] == '\r') {
			i++
		}
		if i >= len(code) {
			break
		}
		if code[i] == '#' {
			for i < len(code) && code[i] != '\n' {
				if code[i] == '\r' && (i+1 >= len(code) || code[i+1] != '\n') {
					return false
				}
				i++
			}
			continue
		}
		if code[i] == '}' {
			if depth == 0 {
				return false
			}
			depth--
			i++
			continue
		}
		// Optional address or address range.
		hasAddr := false
		if next, ok := scanAddress(i); ok {
			hasAddr = true
			i = skipWS(next)
			if i < len(code) && code[i] == ',' {
				i = skipWS(i + 1)
				if i < len(code) && (code[i] == '+' || code[i] == '~') {
					i++
					if i >= len(code) || code[i] < '0' || code[i] > '9' {
						return false
					}
					for i < len(code) && code[i] >= '0' && code[i] <= '9' {
						i++
					}
				} else if next2, ok := scanAddress(i); ok {
					i = next2
				} else {
					return false
				}
			}
		} else if code[i] == '/' || code[i] == '\\' {
			return false
		}
		i = skipWS(i)
		for i < len(code) && code[i] == '!' {
			hasAddr = true
			i = skipWS(i + 1)
		}
		if i >= len(code) {
			return false
		}
		switch code[i] {
		case '{':
			depth++
			i++
		case ':':
			if hasAddr {
				return false
			}
			i = skipWS(i + 1)
			start := i
			for i < len(code) && isSedLabelByte(code[i]) {
				i++
			}
			if i == start {
				return false
			}
			i = skipWS(i)
			if i < len(code) && !isTerm(code[i]) {
				return false
			}
			cmdCount++
		case 'b', 't', 'T':
			i = skipWS(i + 1)
			for i < len(code) && isSedLabelByte(code[i]) {
				i++
			}
			i = skipWS(i)
			if i < len(code) && !isTerm(code[i]) {
				return false
			}
			cmdCount++
		case 's':
			if i+1 >= len(code) {
				return false
			}
			delim := code[i+1]
			if !isSedDelim(delim) {
				return false
			}
			next, ok := section(i+2, delim, true)
			if !ok {
				return false
			}
			next, ok = section(next, delim, false)
			if !ok {
				return false
			}
			// Allow only safe substitution flags (count digits, g, p, i/I, m/M); reject e, w, W, etc.
			for next < len(code) && code[next] != ' ' && code[next] != '\t' && !isTerm(code[next]) {
				switch code[next] {
				case '0', '1', '2', '3', '4', '5', '6', '7', '8', '9', 'g', 'p', 'i', 'I', 'm', 'M':
					next++
				default:
					return false
				}
			}
			next = skipWS(next)
			if next < len(code) && !isTerm(code[next]) {
				return false
			}
			cmdCount++
			i = next
		case 'y':
			if i+1 >= len(code) {
				return false
			}
			delim := code[i+1]
			if !isSedDelim(delim) {
				return false
			}
			next, ok := section(i+2, delim, false)
			if !ok {
				return false
			}
			next, ok = section(next, delim, false)
			if !ok {
				return false
			}
			next = skipWS(next)
			if next < len(code) && !isTerm(code[next]) {
				return false
			}
			cmdCount++
			i = next
		case 'p', 'P', 'd', 'D', 'n', 'N', 'h', 'H', 'g', 'G', 'x', 'z', '=':
			i = skipWS(i + 1)
			if i < len(code) && !isTerm(code[i]) {
				return false
			}
			cmdCount++
		case 'q', 'Q', 'l':
			i = skipWS(i + 1)
			for i < len(code) && code[i] >= '0' && code[i] <= '9' {
				i++
			}
			i = skipWS(i)
			if i < len(code) && !isTerm(code[i]) {
				return false
			}
			cmdCount++
		default:
			return false
		}
	}
	return depth == 0 && cmdCount > 0
}

// SedScripts collects every inline script of `sed [options] SCRIPT [files…]`, supporting combined safe short
// flags (`-n`, `-E`, `-r`, `-u`, attached/separate `-e`) and GNU long flags (`--quiet`, `--silent`,
// `--regexp-extended`, `--unbuffered`, `--expression`) while rejecting `-i`, `-f`, unknown options, and any
// option after operands. hasFiles reports whether any input operand (including `-`, which BSD sed treats as a
// file path) follows the inline script(s).
func SedScripts(args []string) (scripts []string, hasFiles, ok bool) {
	hasE, afterEnd, seenOperand := false, false, false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !afterEnd && a == "--" {
			if seenOperand {
				return nil, false, false
			}
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(a, "--") {
			if seenOperand {
				return nil, false, false
			}
			key, val, inline := strings.Cut(a, "=")
			switch key {
			case "--quiet", "--silent", "--regexp-extended", "--unbuffered",
				"--null-data", "--posix", "--sandbox":
				if inline {
					return nil, false, false
				}
			case "--expression":
				if !inline {
					if i+1 >= len(args) {
						return nil, false, false
					}
					i++
					val = args[i]
				}
				scripts = append(scripts, val)
				hasE = true
			default:
				return nil, false, false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(a, "-") {
			if a == "-" && len(scripts) > 0 {
				seenOperand = true
				hasFiles = true
				continue
			}
			if seenOperand || len(a) < 2 {
				return nil, false, false
			}
			for j := 1; j < len(a); j++ {
				switch a[j] {
				case 'n', 'E', 'r', 'u', 'z':
				case 'e':
					val := a[j+1:]
					if j+1 == len(a) {
						if i+1 >= len(args) {
							return nil, false, false
						}
						i++
						val = args[i]
					}
					scripts = append(scripts, val)
					hasE = true
					j = len(a)
				default:
					return nil, false, false
				}
			}
			continue
		}
		if !hasE && len(scripts) == 0 {
			scripts = append(scripts, a)
		} else {
			hasFiles = true
		}
		seenOperand = true
	}
	if len(scripts) == 0 {
		return nil, false, false
	}
	return scripts, hasFiles, true
}
