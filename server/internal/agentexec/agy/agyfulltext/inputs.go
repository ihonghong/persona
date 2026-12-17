package agytext

import (
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Match the whitespace used by JavaScript's \s and String.trim in cleanUserText.
const jsWhitespace = `\x09-\x0D\x20\x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}`
const jsSpace = `[` + jsWhitespace + `]`

var (
	userRequest         = lazyre.New(`(?s)<USER_REQUEST>` + jsSpace + `*(.*?)` + jsSpace + `*</USER_REQUEST>`)
	contextResourceOpen = lazyre.New(`(?i)^<(` + compat.ContextPattern() + `)\b[^>]*>`)
	uuidRE              = lazyre.New(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

func isJSSpace(r rune) bool {
	if r <= 0x20 {
		return r == 0x20 || (r >= 0x09 && r <= 0x0D)
	}
	return r == 0x00A0 || r == 0x1680 || (r >= 0x2000 && r <= 0x200A) ||
		r == 0x2028 || r == 0x2029 || r == 0x202F || r == 0x205F || r == 0x3000 || r == 0xFEFF
}

// TrimJSSpace trims JavaScript whitespace, matching String.trim.
func TrimJSSpace(s string) string {
	return strings.TrimFunc(s, isJSSpace)
}

// IsCompactCommand reports whether text is the /compact command, optionally followed by whitespace and arguments.
func IsCompactCommand(text string) bool {
	text = strings.TrimSpace(text)
	const cmd = "/compact"
	if len(text) < len(cmd) || !strings.EqualFold(text[:len(cmd)], cmd) {
		return false
	}
	if len(text) == len(cmd) {
		return true
	}
	r, _ := utf8.DecodeRuneInString(text[len(cmd):])
	return unicode.IsSpace(r)
}

// ToolOutput strips a tool result's timestamp header when present.
func ToolOutput(text string) string {
	if stripped := transcript.StripToolResultTimestampHeaders(text); stripped != text {
		return stripped
	}
	if strings.HasPrefix(text, "Created At:") {
		if _, output, ok := strings.Cut(text, "\nOutput:\n"); ok {
			return output
		}
	}
	return text
}

func isAbsPath(p string) bool {
	if filepath.IsAbs(p) {
		return true
	}
	return len(p) >= 3 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

func indexCloseTag(s, tagName string) int {
	closeLen := len(tagName) + 3 // "</" + tagName + ">"
	for i := 0; i+closeLen <= len(s); {
		rel := strings.Index(s[i:], "</")
		if rel < 0 {
			return -1
		}
		pos := i + rel
		if pos+closeLen <= len(s) && s[pos+closeLen-1] == '>' && strings.EqualFold(s[pos+2:pos+2+len(tagName)], tagName) {
			return pos
		}
		i = pos + 2
	}
	return -1
}

// WorkspaceCwd extracts the working directory from a leading Persona workspace context block.
// Only leading context envelopes before the user's text are inspected so prompt body text cannot spoof cwd.
func WorkspaceCwd(raw string) string {
	if strings.Contains(raw, "<USER_REQUEST>") {
		if m := userRequest.FindStringSubmatch(raw); m != nil {
			raw = m[1]
		}
	}
	rest := TrimJSSpace(raw)
	for strings.HasPrefix(rest, "Content of persona-context://") {
		nl := strings.IndexByte(rest, '\n')
		if nl < 0 {
			break
		}
		header := strings.TrimRight(rest[:nl], "\r")
		afterHeader := rest[nl+1:]
		openMatch := contextResourceOpen.FindStringSubmatchIndex(afterHeader)
		if openMatch == nil {
			break
		}
		openEnd := openMatch[1]
		tagName := afterHeader[openMatch[2]:openMatch[3]]
		closeIdx := indexCloseTag(afterHeader[openEnd:], tagName)
		if closeIdx < 0 {
			break
		}
		body := strings.TrimSpace(afterHeader[openEnd : openEnd+closeIdx])
		if header == "Content of persona-context:///workspace.txt:" {
			if dir, ok := strings.CutPrefix(body, "Working directory:"); ok {
				cwd := strings.TrimSpace(dir)
				if cwd != "" && !strings.ContainsAny(cwd, "\x00\r\n") && isAbsPath(cwd) {
					return filepath.Clean(cwd)
				}
			}
		}
		rest = TrimJSSpace(afterHeader[openEnd+closeIdx+len(tagName)+3:])
	}
	return ""
}

// SystemMessageMeta extracts the parent conversation UUID and task prompt from an Antigravity subagent's
// opening SYSTEM_MESSAGE envelope.
func SystemMessageMeta(raw string) (parentID, prompt string) {
	const openTag = "<SYSTEM_MESSAGE>"
	const closeTag = "</SYSTEM_MESSAGE>"
	for rest := raw; ; {
		_, after, ok := strings.Cut(rest, openTag)
		if !ok {
			return "", ""
		}
		trimmed := strings.TrimSpace(after)
		if strings.HasPrefix(trimmed, "[Message]") {
			body, _, found := strings.Cut(trimmed, closeTag)
			if found {
				body = strings.TrimSpace(body)
			} else {
				body = trimmed
			}
			header, _, _ := strings.Cut(body, "\n")
			if idx := strings.Index(body, " content="); idx >= 0 {
				header = body[:idx]
				prompt = strings.TrimSpace(body[idx+len(" content="):])
			}
			for field := range strings.FieldsSeq(header) {
				if id, ok := strings.CutPrefix(field, "sender="); ok {
					if slash := strings.IndexByte(id, '/'); slash > 0 {
						id = id[:slash]
					}
					if uuidRE.MatchString(id) {
						parentID = strings.ToLower(id)
					}
				}
			}
			return parentID, prompt
		}
		rest = after
	}
}
