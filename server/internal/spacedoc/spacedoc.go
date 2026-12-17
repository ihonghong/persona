package spacedoc

import (
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

const (
	limit      = 64 << 10
	stateLimit = 2048
	marker     = "<!-- persona:managed:"
	begin      = marker + "state:begin -->"
	end        = marker + "state:end -->"
)

// Text is an exact sequence of document bytes. The zero Text is empty.
type Text struct{ text string }

// ParseText retains even malformed input for validation at the edit boundary.
func ParseText(raw string) Text { return Text{text: raw} }

// Wire preserves whitespace and line endings.
func (t Text) Wire() string { return t.text }

// Valid reports whether the document fits PostgreSQL text and the node file limit.
func (t Text) Valid() bool {
	return len(t.text) <= limit && utf8.ValidString(t.text) && !strings.ContainsRune(t.text, 0)
}

// Fail describes a rejected edit. The zero Fail is absent.
type Fail interface {
	fail.Fail
	documentFailure()
}
type refusal struct{ fail.Refusal }

func (refusal) documentFailure() {}
func reject(code string) Fail    { return refusal{fail.NewRefusal(fail.NewCode(code))} }

func block(s string) (int, int, bool) {
	a, b := strings.Index(s, begin)+len(begin), strings.Index(s, end)
	return a, b, strings.Count(s, begin) == 1 && strings.Count(s, end) == 1 && b >= a
}

// ParseStateBlock reads the inner state with the node's framing removed.
func ParseStateBlock(raw string) Text {
	a, b, ok := block(raw)
	if !ok {
		return Text{}
	}
	return ParseText(strings.TrimSuffix(strings.TrimPrefix(raw[a:b], "\n"), "\n"))
}

// ExtractManagedParts length-frames each raw block or orphan marker in source order.
func ExtractManagedParts(t Text) Text {
	var parts strings.Builder
	s := t.text
	for {
		at := strings.Index(s, marker)
		if at < 0 {
			break
		}
		tail := s[at+len(marker):]
		s = tail
		i := 0
		for i < len(tail) && (tail[i] >= 'a' && tail[i] <= 'z' || tail[i] >= 'A' && tail[i] <= 'Z' || tail[i] >= '0' && tail[i] <= '9' || strings.ContainsRune("_.-", rune(tail[i]))) {
			i++
		}
		if i == 0 {
			continue
		}
		closeMark := marker + tail[:i] + ":end -->"
		n := i + len(":end -->")
		switch {
		case strings.HasPrefix(tail[i:], ":begin -->"):
			n = i + len(":begin -->")
			if j := strings.Index(tail[n:], closeMark); j >= 0 {
				n += j + len(closeMark)
			}
		case strings.HasPrefix(tail[i:], ":end -->"):
		default:
			continue
		}
		parts.WriteString(strconv.Itoa(n + len(marker)))
		parts.WriteString(marker)
		parts.WriteString(tail[:n])
		s = tail[n:]
	}
	return ParseText(parts.String())
}

// EditHuman protects every byte managed by Persona.
func EditHuman(old, next Text) (out outcome.Of[Text, Fail]) {
	if !next.Valid() {
		return out.Err(reject("too_large"))
	}
	if ExtractManagedParts(old) != ExtractManagedParts(next) {
		return out.Err(reject("managed"))
	}
	return out.Ok(next)
}

// ReplaceState replaces exactly one delimited block without inventing missing markers.
func ReplaceState(old, state Text) (out outcome.Of[Text, Fail]) {
	v := strings.TrimRight(state.text, "\r\n")
	if len(v) > stateLimit {
		return out.Err(reject("too_large"))
	}
	if strings.Contains(v, marker) {
		return out.Err(reject("managed"))
	}
	a, b, ok := block(old.text)
	if !ok {
		return out.Err(reject("no_state_block"))
	}
	if v != "" {
		v += "\n"
	}
	next := ParseText(old.text[:a] + "\n" + v + old.text[b:])
	if !next.Valid() {
		return out.Err(reject("too_large"))
	}
	return out.Ok(next)
}

// MergeHumanAndState keeps the original user's bytes around the latest state.
func MergeHumanAndState(original, latest Text) outcome.Of[Text, Fail] {
	return ReplaceState(original, ParseStateBlock(latest.text))
}
