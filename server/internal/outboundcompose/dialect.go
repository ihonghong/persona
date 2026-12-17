package outboundcompose

import (
	_ "embed"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/visiblewrite"
)

//go:embed zh_common_ngrams.txt
var zhCommonLexiconRaw string

var (
	zhCommonOnce sync.Once
	zhCommonSet  map[string]struct{}
)

const (
	maxDialectHits       = 12
	maxDialectDraftRunes = 4096
)

// DialectHit records one source-diff agent dialect candidate (in A \ H \ L) together with its
// sanitized <= 200-rune decoding snippet from the in-scope agent corpus A.
type DialectHit struct {
	term    string
	snippet string
	source  SnippetSource
}

// NewDialectHit constructs an immutable DialectHit.
func NewDialectHit(term, snippet string, source SnippetSource) DialectHit {
	return DialectHit{
		term:    strings.TrimSpace(term),
		snippet: SanitizeSnippetText(snippet, MaxSnippetRunes),
		source:  source,
	}
}

func (h DialectHit) Term() string          { return h.term }
func (h DialectHit) Snippet() string       { return h.snippet }
func (h DialectHit) Source() SnippetSource { return h.source }
func (h DialectHit) Valid() bool           { return h.term != "" && h.snippet != "" }

func commonChineseLexicon() map[string]struct{} {
	zhCommonOnce.Do(func() {
		set := make(map[string]struct{}, 3000)
		for _, line := range strings.Split(zhCommonLexiconRaw, "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			set[trimmed] = struct{}{}
		}
		zhCommonSet = set
	})
	return zhCommonSet
}

// IsCommonChineseTerm reports whether term appears in the bundled open-source everyday Chinese
// high-frequency lexicon L.
func IsCommonChineseTerm(term string) bool {
	_, ok := commonChineseLexicon()[strings.TrimSpace(term)]
	return ok
}

// edgeGrammaticalParticles are common grammatical function runes pruned from the start or end of
// extracted 3-4 char Han n-grams to eliminate boundary noise across clause boundaries.
var edgeGrammaticalParticles = map[rune]struct{}{
	'的': {}, '了': {}, '是': {}, '在': {}, '和': {}, '与': {}, '把': {}, '将': {}, '被': {},
	'给': {}, '到': {}, '对': {}, '从': {}, '向': {}, '为': {}, '着': {}, '过': {}, '吗': {},
	'呢': {}, '吧': {}, '啊': {}, '也': {}, '都': {}, '就': {}, '还': {}, '又': {}, '很': {},
	'太': {}, '更': {}, '最': {}, '不': {}, '没': {}, '有': {}, '我': {}, '你': {}, '他': {},
	'她': {}, '它': {}, '这': {}, '那': {},
}

func isEdgeParticle(r rune) bool {
	_, ok := edgeGrammaticalParticles[r]
	return ok
}

type dialectCandidate struct {
	term    string
	runIdx  int
	runePos int
	runeLen int
	snippet string
	source  SnippetSource
}

// DetectAgentDialect runs Persona's Source-Diff Agent Dialect Detector (A \ H \ L):
//   - Strips fenced/inline code blocks, URLs, ⟦rN⟧ placeholders, and @mentions from draft to
//     isolate contiguous Han runs.
//   - Extracts 3-4 character Han n-grams (pruning edge grammatical particles) plus delimited 2-char
//     Han terms explicitly isolated in the in-scope Agent corpus A.
//   - Flags a term ONLY when it appears in A (agentSnippets with Origin == ProvenanceAgent),
//     does NOT appear in H (humanCorpus), and is NOT in L (bundled zh_common_ngrams.txt).
//   - Deduplicates overlapping sub-grams (preferring longer 4-char matches over contained 3-char
//     sub-grams) and attaches the matching sanitized <= 200-rune decoding snippet from A.
func DetectAgentDialect(draft string, agentSnippets []ContextSnippet, humanCorpus []string) []DialectHit {
	if strings.TrimSpace(draft) == "" || len(agentSnippets) == 0 {
		return nil
	}
	type agentDoc struct {
		text   string
		source SnippetSource
	}
	docs := make([]agentDoc, 0, len(agentSnippets))
	for _, s := range agentSnippets {
		if s.Origin() != visiblewrite.ProvenanceAgent {
			continue
		}
		clean := SanitizeSnippetText(s.Text(), MaxSnippetRunes)
		if clean == "" {
			continue
		}
		docs = append(docs, agentDoc{text: clean, source: s.Source()})
	}
	if len(docs) == 0 {
		return nil
	}

	cleanedDraft := stripNonProseForDialect(draft)
	if utf8.RuneCountInString(cleanedDraft) > maxDialectDraftRunes {
		cleanedDraft = string([]rune(cleanedDraft)[:maxDialectDraftRunes])
	}
	runs := extractHanRuns(cleanedDraft)
	if len(runs) == 0 {
		return nil
	}

	lexicon := commonChineseLexicon()
	inHuman := func(term string) bool {
		for _, h := range humanCorpus {
			if strings.Contains(h, term) {
				return true
			}
		}
		return false
	}
	findInAgent := func(term string) (string, SnippetSource, bool) {
		for _, d := range docs {
			if strings.Contains(d.text, term) {
				return d.text, d.source, true
			}
		}
		return "", SnippetSource{}, false
	}

	var candidates []dialectCandidate
	checkedTerms := make(map[string]struct{}, 64)
	// 1. Primary 3-4 char sliding Han n-grams across every Han run in draft.
	for runIdx, run := range runs {
		n := len(run)
		if n < 3 {
			continue
		}
		for win := 4; win >= 3; win-- {
			if n < win {
				continue
			}
			for start := 0; start+win <= n; start++ {
				if isEdgeParticle(run[start]) || isEdgeParticle(run[start+win-1]) {
					continue
				}
				term := string(run[start : start+win])
				if _, seen := checkedTerms[term]; seen {
					continue
				}
				checkedTerms[term] = struct{}{}
				if _, common := lexicon[term]; common {
					continue
				}
				if inHuman(term) {
					continue
				}
				snippet, src, ok := findInAgent(term)
				if !ok {
					continue
				}
				candidates = append(candidates, dialectCandidate{
					term:    term,
					runIdx:  runIdx,
					runePos: start,
					runeLen: win,
					snippet: snippet,
					source:  src,
				})
			}
		}
	}

	// 2a. Delimited 2-char Han terms explicitly isolated in A (e.g. "伪绿：..." or "「伪绿」").
	// Scanning delimited 2-char runs from A catches coined 2-char dialect terms without
	// triggering false positives on normal interior bigrams.
	seenTwoChar := make(map[string]struct{})
	for _, d := range docs {
		for _, aRun := range extractHanRuns(stripNonProseForDialect(d.text)) {
			if len(aRun) != 2 {
				continue
			}
			if isEdgeParticle(aRun[0]) || isEdgeParticle(aRun[1]) {
				continue
			}
			term := string(aRun)
			if _, dup := seenTwoChar[term]; dup {
				continue
			}
			seenTwoChar[term] = struct{}{}
			if _, common := lexicon[term]; common || inHuman(term) {
				continue
			}
			for runIdx, run := range runs {
				if pos := indexRuneSlice(run, aRun); pos >= 0 {
					candidates = append(candidates, dialectCandidate{
						term:    term,
						runIdx:  runIdx,
						runePos: pos,
						runeLen: 2,
						snippet: d.text,
						source:  d.source,
					})
					break
				}
			}
		}
	}

	// 2b. Particle- or punctuation-bounded 2-char Han segments in draft (for example "其实是伪绿，")
	// that appear anywhere inside A (even inside a longer Han run) and are absent from H and L.
	for runIdx, run := range runs {
		segStart := 0
		for i := 0; i <= len(run); i++ {
			if i < len(run) && !isEdgeParticle(run[i]) {
				continue
			}
			if i-segStart == 2 {
				term := string(run[segStart:i])
				if _, dup := seenTwoChar[term]; !dup {
					seenTwoChar[term] = struct{}{}
					if _, common := lexicon[term]; !common && !inHuman(term) {
						if snippet, src, ok := findInAgent(term); ok {
							candidates = append(candidates, dialectCandidate{
								term:    term,
								runIdx:  runIdx,
								runePos: segStart,
								runeLen: 2,
								snippet: snippet,
								source:  src,
							})
						}
					}
				}
			}
			segStart = i + 1
		}
	}

	if len(candidates) == 0 {
		return nil
	}

	// Prefer longer matches (4 > 3 > 2), then earlier position in draft.
	slices.SortFunc(candidates, func(a, b dialectCandidate) int {
		if a.runeLen != b.runeLen {
			return b.runeLen - a.runeLen
		}
		if a.runIdx != b.runIdx {
			return a.runIdx - b.runIdx
		}
		if a.runePos != b.runePos {
			return a.runePos - b.runePos
		}
		return strings.Compare(a.term, b.term)
	})

	var accepted []dialectCandidate
	seenTerms := make(map[string]struct{}, len(candidates))
	for _, c := range candidates {
		if _, dup := seenTerms[c.term]; dup {
			continue
		}
		covered := false
		cEnd := c.runePos + c.runeLen
		for _, prev := range accepted {
			if prev.runIdx == c.runIdx && prev.runePos <= c.runePos && prev.runePos+prev.runeLen >= cEnd {
				covered = true
				break
			}
			// Also suppress a shorter sub-gram contained in an already accepted longer term from the same snippet.
			if prev.runeLen > c.runeLen && prev.snippet == c.snippet && strings.Contains(prev.term, c.term) {
				covered = true
				break
			}
		}
		if covered {
			continue
		}
		seenTerms[c.term] = struct{}{}
		accepted = append(accepted, c)
	}

	// Return accepted hits in deterministic first-occurrence order in draft.
	slices.SortFunc(accepted, func(a, b dialectCandidate) int {
		if a.runIdx != b.runIdx {
			return a.runIdx - b.runIdx
		}
		if a.runePos != b.runePos {
			return a.runePos - b.runePos
		}
		return b.runeLen - a.runeLen
	})
	if len(accepted) > maxDialectHits {
		accepted = accepted[:maxDialectHits]
	}
	hits := make([]DialectHit, len(accepted))
	for i, c := range accepted {
		hits[i] = DialectHit{
			term:    c.term,
			snippet: c.snippet,
			source:  c.source,
		}
	}
	return hits
}

func indexRuneSlice(haystack, needle []rune) int {
	if len(needle) == 0 || len(needle) > len(haystack) {
		return -1
	}
	for i := 0; i+len(needle) <= len(haystack); i++ {
		match := true
		for j := range needle {
			if haystack[i+j] != needle[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

func extractHanRuns(s string) [][]rune {
	var runs [][]rune
	var cur []rune
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			cur = append(cur, r)
			continue
		}
		if len(cur) > 0 {
			runs = append(runs, cur)
			cur = nil
		}
	}
	if len(cur) > 0 {
		runs = append(runs, cur)
	}
	return runs
}

// stripNonProseForDialect strips fenced code blocks, inline code spans, ⟦rN⟧ placeholders,
// http(s) URLs, and @mentions before isolating Han runs.
func stripNonProseForDialect(raw string) string {
	s := stripCodeBlocksAndSpans(normalizeLF(raw))
	s = stripPlaceholders(s)
	s = stripURLsAndMentions(s)
	return s
}

func stripCodeBlocksAndSpans(s string) string {
	lines := strings.Split(s, "\n")
	var out strings.Builder
	out.Grow(len(s))
	inFence := false
	var fenceChar byte
	fenceLen := 0
	for i, line := range lines {
		if i > 0 {
			out.WriteByte('\n')
		}
		trimmed := strings.TrimLeft(line, " \t")
		if !inFence {
			if len(trimmed) >= 3 && (trimmed[0] == '`' || trimmed[0] == '~') {
				ch := trimmed[0]
				run := 0
				for run < len(trimmed) && trimmed[run] == ch {
					run++
				}
				if run >= 3 && !(ch == '`' && strings.ContainsRune(trimmed[run:], '`')) {
					inFence = true
					fenceChar = ch
					fenceLen = run
					continue
				}
			}
			// Strip inline backtick spans on this line.
			for j := 0; j < len(line); {
				if line[j] != '`' {
					out.WriteByte(line[j])
					j++
					continue
				}
				start := j
				for j < len(line) && line[j] == '`' {
					j++
				}
				delim := line[start:j]
				closeIdx := strings.Index(line[j:], delim)
				if closeIdx < 0 {
					out.WriteString(line[start:])
					break
				}
				out.WriteByte(' ')
				j += closeIdx + len(delim)
			}
			continue
		}
		if len(trimmed) >= fenceLen && trimmed[0] == fenceChar {
			run := 0
			for run < len(trimmed) && trimmed[run] == fenceChar {
				run++
			}
			if run >= fenceLen && strings.TrimSpace(trimmed[run:]) == "" {
				inFence = false
				fenceChar = 0
				fenceLen = 0
			}
		}
	}
	return out.String()
}

func stripPlaceholders(s string) string {
	if !strings.Contains(s, visiblewrite.SlotOpenDelim) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if strings.HasPrefix(s[i:], visiblewrite.SlotOpenDelim) {
			afterOpen := i + len(visiblewrite.SlotOpenDelim)
			if closeIdx := strings.Index(s[afterOpen:], visiblewrite.SlotCloseDelim); closeIdx > 0 && closeIdx <= 16 {
				b.WriteByte(' ')
				i = afterOpen + closeIdx + len(visiblewrite.SlotCloseDelim)
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func stripURLsAndMentions(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	n := len(s)
	for i := 0; i < n; {
		if (i == 0 || !isASCIILetter(s[i-1])) &&
			((n-i >= 8 && strings.EqualFold(s[i:i+8], "https://")) ||
				(n-i >= 7 && strings.EqualFold(s[i:i+7], "http://"))) {
			b.WriteByte(' ')
			for i < n {
				r, size := utf8.DecodeRuneInString(s[i:])
				if isURLTerminatorRune(r) {
					break
				}
				i += size
			}
			continue
		}
		if s[i] == '@' && (i == 0 || !isASCIIIdentChar(s[i-1])) {
			b.WriteByte(' ')
			i++
			for i < n && (isASCIIIdentChar(s[i]) || s[i] == '-' || s[i] == '.') {
				i++
			}
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func isURLTerminatorRune(r rune) bool {
	if unicode.IsSpace(r) {
		return true
	}
	switch r {
	case '<', '>', '"', '\'', '(', ')', '[', ']', '{', '}', '`', ',', ';',
		'。', '，', '、', '；', '：', '！', '？', '（', '）', '【', '】', '《', '》', '「', '」':
		return true
	}
	return false
}
