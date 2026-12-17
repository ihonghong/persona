package codexstart

import (
	"strconv"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// A terminal can display a paste as several chips with literal text between or
// after them. Chips only confirm the composer took input, never its full content:
// the startup caller still requires the complete first message in the rollout.
var pasteChipRE = lazyre.New(`\[Pasted Content ([0-9]+) chars\](?: #([0-9]+))?`)

// FirstPromptShown reports whether the terminal draft already holds the whole
// first prompt: an exact match, or every paste chip's advertised character
// budget accounted for in order with the literal text around them.
func FirstPromptShown(draft, prompt string) bool {
	if codexask.SameText(draft, prompt) {
		return true
	}
	matches := pasteChipRE.FindAllStringSubmatchIndex(draft, -1)
	if len(matches) == 0 {
		return false
	}
	// Codex normalizes terminal line endings before counting a paste's chars.
	expected := []rune(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(prompt))
	// Match every visible rune in order, allowing only whitespace to disappear
	// when the terminal wraps/trims a row. Keep possible whitespace boundaries:
	// the next chip must consume exactly its advertised number of Unicode chars.
	visibleEnds := func(starts map[int]bool, text string) map[int]bool {
		ends := map[int]bool{}
		for start := range starts {
			at, matched := start, true
			for _, r := range text {
				if unicode.IsSpace(r) {
					continue
				}
				for at < len(expected) && unicode.IsSpace(expected[at]) {
					at++
				}
				if at == len(expected) || expected[at] != r {
					matched = false
					break
				}
				at++
			}
			if matched {
				for {
					ends[at] = true
					if at == len(expected) || !unicode.IsSpace(expected[at]) {
						break
					}
					at++
				}
			}
		}
		return ends
	}
	positions := map[int]bool{0: true}
	last := 0
	for _, m := range matches {
		n, err := strconv.Atoi(draft[m[2]:m[3]])
		if err != nil || n <= 0 || n > len(expected) {
			return false
		}
		// Codex disambiguates equal-sized paste elements with #2, #3, etc.
		if m[4] >= 0 {
			suffix, err := strconv.Atoi(draft[m[4]:m[5]])
			if err != nil || suffix < 2 {
				return false
			}
		}
		next := map[int]bool{}
		for at := range visibleEnds(positions, draft[last:m[0]]) {
			if n <= len(expected)-at {
				next[at+n] = true
			}
		}
		if len(next) == 0 {
			return false
		}
		positions, last = next, m[1]
	}
	// A short chip with a tail still in flight must not trigger Enter. Matching
	// the full character budget is readiness only; the rollout proves content.
	return visibleEnds(positions, draft[last:])[len(expected)]
}
