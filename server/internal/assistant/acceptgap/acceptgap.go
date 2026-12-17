// Package acceptgap holds the text matching a supervisor's deferred-scope hand-off is checked with (#28924): whether
// the deferred scope, the linked follow-up's title and notes, and an outstanding acceptance gap or its done_when
// criterion name the same work. It is pure: the assistant's review flow supplies the texts and decides what a match
// allows.
//
//persona:layer library
package acceptgap

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/textfmt"
)

// Covers reports whether the supervisor named a gap (its text, and its current done_when criterion when it has one)
// through the deferred scope, linked to the follow-up followUpID. followUp is that follow-up's parts (FollowUpParts),
// nil when it is not known. An ID alone never covers a gap.
func Covers(scope, followUpID string, followUp []string, gapText, gapCriterion string) bool {
	return CoversWithTitle(scope, followUpID, "", followUp, gapText, gapCriterion)
}

// CoversWithTitle checks deferred-scope coverage using the linked follow-up's title and parts (title, notes
// statements, and done_when criteria). Matching order:
//  1. Legacy exact one-line substring containment or normalized phrase mention on gapText / gapCriterion.
//  2. Conservative statement correspondence between deferred_scope and gapText / gapCriterion.
//  3. Explicit follow-up title bridge: when deferred_scope corresponds to followUpTitle, any gap corresponding to
//     one of followUp's parts is covered (an uncovered gap still fails closed).
//  4. Same-part correspondence: a specific follow-up part corresponds to both deferred_scope and the gap.
func CoversWithTitle(scope, followUpID, followUpTitle string, followUp []string, gapText, gapCriterion string) bool {
	if followUpID == "" || strings.TrimSpace(scope) == "" {
		return false
	}
	// Preserve the original exact, case-insensitive one-line behavior and allow punctuation normalization.
	if gapLine := strings.ToLower(textfmt.OneLine(gapText)); gapLine != "" &&
		strings.Contains(strings.ToLower(textfmt.OneLine(scope)), gapLine) ||
		Mentions(scope, gapText) {
		return true
	}
	if gapCriterion != "" && Mentions(scope, gapCriterion) {
		return true
	}
	scopeParts := ScopeParts(scope)
	if correspondsAny(scopeParts, gapText) || gapCriterion != "" && correspondsAny(scopeParts, gapCriterion) {
		return true
	}
	if title := strings.TrimSpace(followUpTitle); title != "" && correspondsAny(scopeParts, title) {
		for _, part := range followUp {
			if Correspond(gapText, part) || gapCriterion != "" && Correspond(gapCriterion, part) {
				return true
			}
		}
	}
	for _, part := range followUp {
		if !correspondsAny(scopeParts, part) {
			continue
		}
		if Correspond(gapText, part) || gapCriterion != "" && Correspond(gapCriterion, part) {
			return true
		}
	}
	return false
}

// BridgesCoveredGap reports whether a Closeout gap conservatively corresponds to an already-settled check gap
// (its criterion, text, or recorded evidence), settling cross-source or cross-language duplicates without covering
// unrelated Closeout items.
func BridgesCoveredGap(gapText string, coveredTexts []string) bool {
	for _, ref := range coveredTexts {
		if Correspond(gapText, ref) {
			return true
		}
	}
	return false
}

// Declines reports whether text explicitly declines gapText or its verified current done_when criterion.
func Declines(text, gapText, gapCriterion string, match func(text, gap string) bool) bool {
	return match(text, gapText) || gapCriterion != "" && match(text, gapCriterion)
}

// RefusalError formats the standard bare-accepted refusal with gap source metadata and a stable criterion hint.
func RefusalError(source string, checkIndex int, gapText, gapCriterion string) error {
	location := source
	if checkIndex > 0 {
		location = fmt.Sprintf("%s, check %d", source, checkIndex)
	}
	criterionHint := ""
	if gapCriterion != "" && NormalizedWords(gapCriterion) != NormalizedWords(gapText) {
		criterionHint = fmt.Sprintf(" For this check, deferred_scope or No follow-up may name its current criterion %q instead of unstable or clipped evidence text.", textfmt.Clip(gapCriterion, 300))
	}
	return fmt.Errorf("bare accepted refused: outstanding acceptance gap (%s) %q. Use rework, needs_user, deferred_scope naming the criterion or the linked follow-up's title/scope with an open linked follow_up_todo_id, or record No follow-up: <exact gap>. <reason> in note.%s nothing was written", location, textfmt.Clip(gapText, 300), criterionHint)
}

// StableCriterion only adopts a criterion from the current ledger. A caller cannot make arbitrary evidence easier to
// defer by renaming its check.
func StableCriterion(criterion string, doneWhen []string) string {
	key := NormalizedWords(criterion)
	if key == "" {
		return ""
	}
	for _, current := range doneWhen {
		if NormalizedWords(current) == key {
			return current
		}
	}
	return ""
}

// Mentions is a normalized phrase test. Punctuation and spacing may differ, but a short Latin word must match on a
// token boundary.
func Mentions(text, phrase string) bool {
	haystack := NormalizedWords(text)
	needle := NormalizedWords(phrase)
	if haystack == "" || needle == "" {
		return false
	}
	for start := 0; ; {
		at := strings.Index(haystack[start:], needle)
		if at < 0 {
			return false
		}
		at += start
		end := at + len(needle)
		beforeOK := at == 0 || !asciiWord(haystack[at-1]) || !asciiWord(needle[0])
		afterOK := end == len(haystack) || !asciiWord(haystack[end]) || !asciiWord(needle[len(needle)-1])
		if beforeOK && afterOK {
			return true
		}
		start = at + 1
		if start >= len(haystack) {
			return false
		}
	}
}

func asciiWord(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= '0' && b <= '9'
}

// NormalizedWords is text lowercased, with every run of characters that are neither letters nor numbers made one
// space, trimmed.
func NormalizedWords(text string) string {
	var b strings.Builder
	space := false
	flushSpace := func() {
		if space && b.Len() > 0 {
			b.WriteByte(' ')
			space = false
		}
	}
	for _, r := range strings.ToLower(text) {
		switch {
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			flushSpace()
			b.WriteRune(r)
		default:
			space = true
		}
	}
	return strings.TrimSpace(b.String())
}

// Correspond accepts the same normalized text or substantial overlap of distinctive tokens. At least two tokens must
// agree, so one shared keyword cannot connect unrelated scope, follow-up and gap prose.
func Correspond(a, b string) bool {
	na, nb := NormalizedWords(a), NormalizedWords(b)
	if na == "" || nb == "" {
		return false
	}
	if na == nb {
		return true
	}
	ta, tb := textTokens(a), textTokens(b)
	if len(ta) == 0 || len(tb) == 0 {
		return false
	}
	shared := 0
	for token := range ta {
		if _, ok := tb[token]; ok {
			shared++
		}
	}
	if shared < 2 {
		return false
	}
	small := min(len(ta), len(tb))
	if shared == small {
		// Every distinctive token of the shorter side is present. The longer side
		// may add words such as "sign-off" or "real release".
		return true
	}
	return float64(shared)/float64(small) >= 0.5
}

func correspondsAny(parts []string, target string) bool {
	for _, part := range parts {
		if Correspond(part, target) {
			return true
		}
	}
	return false
}

var genericTokens = map[string]struct{}{
	"a": {}, "an": {}, "and": {}, "are": {}, "as": {}, "at": {}, "be": {}, "by": {},
	"check": {}, "checks": {}, "complete": {}, "completed": {}, "done": {}, "evidence": {},
	"for": {}, "from": {}, "in": {}, "into": {}, "is": {}, "it": {}, "missing": {},
	"not": {}, "of": {}, "on": {}, "or": {}, "pending": {}, "remaining": {}, "report": {},
	"still": {}, "task": {}, "tasks": {}, "that": {}, "the": {}, "this": {}, "to": {},
	"up": {}, "waiting": {}, "when": {}, "with": {}, "work": {},
}

func textTokens(text string) map[string]struct{} {
	tokens := map[string]struct{}{}
	var latin strings.Builder
	flushLatin := func() {
		word := latin.String()
		if len(word) >= 2 {
			if _, generic := genericTokens[word]; !generic {
				tokens[word] = struct{}{}
			}
		}
		latin.Reset()
	}
	var cjk []rune
	flushCJK := func() {
		if len(cjk) == 1 {
			tokens[string(cjk)] = struct{}{}
		}
		for i := 0; i+1 < len(cjk); i++ {
			tokens[string(cjk[i:i+2])] = struct{}{}
		}
		cjk = nil
	}
	for _, r := range strings.ToLower(text) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			flushCJK()
			latin.WriteRune(r)
		case unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r):
			flushLatin()
			cjk = append(cjk, r)
		default:
			flushLatin()
			flushCJK()
		}
	}
	flushLatin()
	flushCJK()
	return tokens
}

// ScopeParts returns the full deferred_scope plus each statement inside it so a multi-item deferred_scope
// (separated by semicolons, newlines, or sentence boundaries) can match each covered gap without diluting token
// overlap.
func ScopeParts(scope string) []string {
	trimmed := strings.TrimSpace(scope)
	if trimmed == "" {
		return nil
	}
	parts := []string{trimmed}
	for _, stmt := range splitStatements(trimmed) {
		if stmt != trimmed {
			parts = append(parts, stmt)
		}
	}
	return parts
}

// FollowUpParts are a follow-up to-do's title, the statements of its notes, and any explicit done_when criteria,
// each compared with the deferred scope and gap text.
func FollowUpParts(title, notes string, criteria ...string) []string {
	parts := []string{}
	if t := strings.TrimSpace(title); t != "" {
		parts = append(parts, t)
	}
	parts = append(parts, splitStatements(notes)...)
	for _, c := range criteria {
		if c = strings.TrimSpace(c); c != "" {
			parts = append(parts, c)
		}
	}
	return parts
}

func splitStatements(text string) []string {
	var out []string
	flush := func(seg string) {
		seg = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(seg), "-*#0123456789.)、 ")) // i18n-ignore: list markers matched in prose
		if seg != "" {
			out = append(out, seg)
		}
	}
	runes := []rune(text)
	start := 0
	for i, r := range runes {
		sep := r == '\n' || r == '\r' || r == ';' || r == '；' || r == '。' || r == '!' || r == '！' || r == '?' || r == '？'
		if !sep && r == '.' {
			// Split on sentence-ending periods (at EOL or followed by whitespace), preserving tokens like v2.1 or foo.go.
			sep = i+1 == len(runes) || unicode.IsSpace(runes[i+1])
		}
		if sep {
			flush(string(runes[start:i]))
			start = i + 1
		}
	}
	flush(string(runes[start:]))
	return out
}
