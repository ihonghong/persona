package outboundcompose

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/visiblewrite"
)

const (
	// MaxSnippetRunes caps every runtime decoding snippet delivered to the Composer.
	MaxSnippetRunes = 200

	maxContextPackSnippets = 12
)

// ContextSnippet is an immutable, provenance- and privacy-tagged source snippet used to decode
// technical symbols or agent dialect terms without dumping full session history.
type ContextSnippet struct {
	source       SnippetSource
	text         string
	scope        visiblewrite.PrivacyScope
	accountScope string
	origin       visiblewrite.ProvenanceOrigin
	matchedTerms []string
}

// NewContextSnippet constructs an immutable ContextSnippet.
func NewContextSnippet(
	source SnippetSource,
	text string,
	scope visiblewrite.PrivacyScope,
	accountScope string,
	origin visiblewrite.ProvenanceOrigin,
	matchedTerms ...string,
) ContextSnippet {
	var cleanTerms []string
	if len(matchedTerms) > 0 {
		cleanTerms = make([]string, 0, len(matchedTerms))
		for _, t := range matchedTerms {
			if trimmed := strings.TrimSpace(t); trimmed != "" {
				cleanTerms = append(cleanTerms, trimmed)
			}
		}
	}
	return ContextSnippet{
		source:       source,
		text:         text,
		scope:        scope,
		accountScope: strings.TrimSpace(accountScope),
		origin:       origin,
		matchedTerms: cleanTerms,
	}
}

func (s ContextSnippet) Source() SnippetSource                 { return s.source }
func (s ContextSnippet) Text() string                          { return s.text }
func (s ContextSnippet) Scope() visiblewrite.PrivacyScope      { return s.scope }
func (s ContextSnippet) AccountScope() string                  { return s.accountScope }
func (s ContextSnippet) Origin() visiblewrite.ProvenanceOrigin { return s.origin }
func (s ContextSnippet) MatchedTerms() []string                { return slices.Clone(s.matchedTerms) }
func (s ContextSnippet) Valid() bool {
	return s.source.Valid() && s.scope.Valid() && strings.TrimSpace(s.text) != ""
}

// FilterSnippets enforces fail-closed snippet-level PrivacyScope and AccountScope isolation (I6),
// strips internal runtime IDs and local filesystem paths, normalizes whitespace, and cleanly
// truncates accepted snippets to <= MaxSnippetRunes (200) runes.
func FilterSnippets(
	snippets []ContextSnippet,
	targetScope visiblewrite.PrivacyScope,
	targetAccountScope string,
) (allowed []ContextSnippet, filteredCount int) {
	if len(snippets) == 0 {
		return nil, 0
	}
	if !targetScope.Valid() {
		return nil, len(snippets)
	}
	targetAcct := strings.TrimSpace(targetAccountScope)
	seen := make(map[string]struct{}, len(snippets))
	out := make([]ContextSnippet, 0, len(snippets))
	for _, s := range snippets {
		if !s.source.Valid() || !s.scope.Valid() {
			filteredCount++
			continue
		}
		if s.scope.IsMoreRestrictiveThan(targetScope) {
			filteredCount++
			continue
		}
		if s.accountScope != "" && (targetAcct == "" || !strings.EqualFold(s.accountScope, targetAcct)) {
			filteredCount++
			continue
		}
		if targetAcct != "" && s.scope != visiblewrite.PrivacyPublic && s.accountScope == "" {
			filteredCount++
			continue
		}
		clean := SanitizeSnippetText(s.text, MaxSnippetRunes)
		if clean == "" {
			if strings.TrimSpace(s.text) != "" {
				filteredCount++
			}
			continue
		}
		dedupKey := s.source.String() + "\x00" + clean
		if _, dup := seen[dedupKey]; dup {
			continue
		}
		seen[dedupKey] = struct{}{}
		cp := s
		cp.text = clean
		cp.matchedTerms = slices.Clone(s.matchedTerms)
		out = append(out, cp)
	}
	return out, filteredCount
}

// SanitizeSnippetText strips internal runtime identifiers (todo_*, ix_*, sess_*, act_*) and local
// host filesystem paths (/Users/..., /home/..., /var/..., /private/..., C:\...), collapses
// whitespace, and truncates cleanly to <= maxRunes (default MaxSnippetRunes = 200).
func SanitizeSnippetText(raw string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = MaxSnippetRunes
	}
	stripped := stripInternalTokensAndPaths(normalizeLF(raw))
	collapsed := strings.Join(strings.Fields(stripped), " ")
	if collapsed == "" {
		return ""
	}
	if utf8.RuneCountInString(collapsed) <= maxRunes {
		return collapsed
	}
	if maxRunes == 1 {
		return "…"
	}
	runes := []rune(collapsed)
	trimmed := strings.TrimRightFunc(string(runes[:maxRunes-1]), unicode.IsSpace)
	if trimmed == "" {
		return string(runes[:maxRunes])
	}
	return trimmed + "…"
}

func stripInternalTokensAndPaths(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	n := len(s)
	for i := 0; i < n; {
		if end, ok := matchInternalIDAt(s, i); ok {
			b.WriteByte(' ')
			i = end
			continue
		}
		if end, ok := matchHostPathAt(s, i); ok {
			b.WriteByte(' ')
			i = end
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

var internalIDPrefixes = [...]string{"todo_", "ix_", "sess_", "act_"}

func matchInternalIDAt(s string, pos int) (int, bool) {
	if pos > 0 && isASCIIIdentChar(s[pos-1]) {
		return pos, false
	}
	for _, prefix := range internalIDPrefixes {
		if len(s)-pos <= len(prefix) {
			continue
		}
		if !strings.EqualFold(s[pos:pos+len(prefix)], prefix) {
			continue
		}
		j := pos + len(prefix)
		startBody := j
		for j < len(s) && (isASCIIIdentChar(s[j]) || s[j] == '-') {
			j++
		}
		if j > startBody {
			return j, true
		}
	}
	return pos, false
}

var hostUnixPathPrefixes = [...]string{"/users/", "/home/", "/var/", "/private/", "/tmp/"}

func matchHostPathAt(s string, pos int) (int, bool) {
	// Unix absolute paths (/Users/..., /home/..., /var/..., /private/..., /tmp/...) case-insensitive.
	if s[pos] == '/' {
		if pos > 0 && isASCIIIdentChar(s[pos-1]) {
			return pos, false
		}
		for _, prefix := range hostUnixPathPrefixes {
			if len(s)-pos >= len(prefix) && strings.EqualFold(s[pos:pos+len(prefix)], prefix) {
				j := consumeHostPath(s, pos+len(prefix))
				return j, true
			}
		}
		return pos, false
	}
	// Unix home-relative paths (~/...)
	if s[pos] == '~' && pos+1 < len(s) && s[pos+1] == '/' {
		if pos > 0 && isASCIIIdentChar(s[pos-1]) {
			return pos, false
		}
		return consumeHostPath(s, pos+2), true
	}
	// Windows UNC paths (\\server\share...)
	if s[pos] == '\\' && pos+2 < len(s) && s[pos+1] == '\\' && isASCIIIdentChar(s[pos+2]) {
		if pos > 0 && isASCIIIdentChar(s[pos-1]) {
			return pos, false
		}
		return consumeHostPath(s, pos+2), true
	}
	// Windows drive paths (C:\..., C:/..., D:\...)
	if isASCIILetter(s[pos]) && pos+2 < len(s) && s[pos+1] == ':' && (s[pos+2] == '\\' || s[pos+2] == '/') {
		if pos > 0 && isASCIIIdentChar(s[pos-1]) {
			return pos, false
		}
		return consumeHostPath(s, pos+3), true
	}
	return pos, false
}

func consumeHostPath(s string, j int) int {
	for j < len(s) {
		r, size := utf8.DecodeRuneInString(s[j:])
		if isPathTerminatorRune(r) {
			break
		}
		j += size
	}
	return j
}

func isPathTerminatorRune(r rune) bool {
	if unicode.IsSpace(r) {
		return true
	}
	switch r {
	case ',', ';', '"', '\'', '(', ')', '[', ']', '{', '}', '<', '>', '`',
		'。', '，', '、', '；', '：', '！', '？', '（', '）', '【', '】', '《', '》', '「', '」':
		return true
	}
	return false
}

func isASCIIIdentChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
}

func isASCIILetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// DetectColdStart reports whether the thread is cold-starting on the draft's referenced symbols
// or entities: returns true when draft carries technical ASCII runs or entity labels (len >= 2
// runes) and none of them appeared in recentHumanMessages (the thread's last-14-day human corpus).
func DetectColdStart(draft string, entityLabels []string, recentHumanMessages []string) bool {
	asciiRuns := visiblewrite.ExtractASCIIRuns(draft)
	terms := make([]string, 0, len(asciiRuns)+len(entityLabels))
	seen := make(map[string]struct{}, len(asciiRuns)+len(entityLabels))
	for _, r := range asciiRuns {
		t := strings.TrimSpace(r)
		if len(t) < 2 || isAllDigits(t) {
			continue
		}
		low := strings.ToLower(t)
		if _, dup := seen[low]; !dup {
			seen[low] = struct{}{}
			terms = append(terms, t)
		}
	}
	for _, label := range entityLabels {
		t := strings.TrimSpace(label)
		if utf8.RuneCountInString(t) < 2 {
			continue
		}
		low := strings.ToLower(t)
		if _, dup := seen[low]; !dup {
			seen[low] = struct{}{}
			terms = append(terms, t)
		}
	}
	if len(terms) == 0 {
		return false
	}
	if len(recentHumanMessages) == 0 {
		return true
	}
	lowerMsgs := make([]string, 0, len(recentHumanMessages))
	for _, m := range recentHumanMessages {
		if trimmed := strings.TrimSpace(m); trimmed != "" {
			lowerMsgs = append(lowerMsgs, strings.ToLower(trimmed))
		}
	}
	if len(lowerMsgs) == 0 {
		return true
	}
	for _, term := range terms {
		lowTerm := strings.ToLower(term)
		requireBoundary := len(lowTerm) <= 3 && isPureASCIIAlnum(lowTerm)
		for _, msg := range lowerMsgs {
			if matchTermInLowerText(msg, lowTerm, requireBoundary) {
				return false
			}
		}
	}
	return true
}

func isPureASCIIAlnum(s string) bool {
	for i := 0; i < len(s); i++ {
		if !isASCIIIdentChar(s[i]) {
			return false
		}
	}
	return len(s) > 0
}

func isAllDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return len(s) > 0
}

func matchTermInLowerText(haystack, needle string, requireBoundary bool) bool {
	if !requireBoundary {
		return strings.Contains(haystack, needle)
	}
	for offset := 0; offset < len(haystack); {
		idx := strings.Index(haystack[offset:], needle)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(needle)
		beforeOK := start == 0 || !isASCIIIdentChar(haystack[start-1])
		afterOK := end == len(haystack) || !isASCIIIdentChar(haystack[end])
		if beforeOK && afterOK {
			return true
		}
		offset = start + 1
	}
	return false
}

// ContextPackOption configures optional fields when building a ContextPack.
type ContextPackOption func(*contextPackConfig)

type contextPackConfig struct {
	recipientCount   int
	isGroup          bool
	audienceRegister visiblewrite.AudienceRegister
}

func WithRecipientCount(n int) ContextPackOption {
	return func(c *contextPackConfig) {
		if n > 0 {
			c.recipientCount = n
		}
	}
}

func WithIsGroup(isGroup bool) ContextPackOption {
	return func(c *contextPackConfig) { c.isGroup = isGroup }
}

func WithContextAudienceRegister(reg visiblewrite.AudienceRegister) ContextPackOption {
	return func(c *contextPackConfig) {
		if reg.Valid() {
			c.audienceRegister = reg
		}
	}
}

// ContextPack is the immutable, PrivacyScope-filtered runtime decoding context handed to Composer.
type ContextPack struct {
	targetScope          visiblewrite.PrivacyScope
	targetAccountScope   string
	snippets             []ContextSnippet
	coldStart            bool
	recipientCount       int
	isGroup              bool
	audienceRegister     visiblewrite.AudienceRegister
	dialectHits          []DialectHit
	filteredSnippetCount int
}

// BuildContextPack filters rawSnippets fail-closed against (targetScope, targetAccountScope) FIRST
// (so out-of-scope snippets never leak into DialectHits or prompt text), detects source-diff agent
// dialect terms (A \ H \ L) and 14-day thread cold-start, and bounds the retained decoding snippets.
func BuildContextPack(
	draft string,
	targetScope visiblewrite.PrivacyScope,
	targetAccountScope string,
	rawSnippets []ContextSnippet,
	humanCorpus []string,
	entityLabels []string,
	opts ...ContextPackOption,
) ContextPack {
	cfg := contextPackConfig{
		audienceRegister: visiblewrite.RegisterEngineer,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if !cfg.audienceRegister.Valid() {
		cfg.audienceRegister = visiblewrite.RegisterEngineer
	}
	if cfg.recipientCount >= 3 {
		cfg.isGroup = true
	}

	// Enforce snippet-level PrivacyScope and AccountScope filtering BEFORE any dialect or prompt work.
	allowed, filteredCount := FilterSnippets(rawSnippets, targetScope, targetAccountScope)
	dialectHits := DetectAgentDialect(draft, allowed, humanCorpus)
	coldStart := DetectColdStart(draft, entityLabels, humanCorpus)

	selected := selectBoundedSnippets(draft, allowed, dialectHits, maxContextPackSnippets)

	return ContextPack{
		targetScope:          targetScope,
		targetAccountScope:   strings.TrimSpace(targetAccountScope),
		snippets:             selected,
		coldStart:            coldStart,
		recipientCount:       cfg.recipientCount,
		isGroup:              cfg.isGroup,
		audienceRegister:     cfg.audienceRegister,
		dialectHits:          dialectHits,
		filteredSnippetCount: filteredCount,
	}
}

func (p ContextPack) TargetScope() visiblewrite.PrivacyScope          { return p.targetScope }
func (p ContextPack) TargetAccountScope() string                      { return p.targetAccountScope }
func (p ContextPack) Snippets() []ContextSnippet                      { return slices.Clone(p.snippets) }
func (p ContextPack) ColdStart() bool                                 { return p.coldStart }
func (p ContextPack) RecipientCount() int                             { return p.recipientCount }
func (p ContextPack) IsGroup() bool                                   { return p.isGroup }
func (p ContextPack) AudienceRegister() visiblewrite.AudienceRegister { return p.audienceRegister }
func (p ContextPack) DialectHits() []DialectHit                       { return slices.Clone(p.dialectHits) }
func (p ContextPack) FilteredSnippetCount() int                       { return p.filteredSnippetCount }

// bindForTarget enforces fail-closed compatibility between a ContextPack and the target Envelope's
// (PrivacyScope, AccountScope) at Composer.Compose entry (Invariant I6). If the pack was built for
// an invalid, less-restrictive, or different account scope, every snippet and dialect hit is
// re-filtered fail-closed against the envelope's scope/account.
func (p ContextPack) bindForTarget(targetScope visiblewrite.PrivacyScope, targetAccountScope string) ContextPack {
	envAcct := strings.TrimSpace(targetAccountScope)
	packAcct := strings.TrimSpace(p.targetAccountScope)
	compatible := targetScope.Valid() &&
		p.targetScope.Valid() &&
		!p.targetScope.IsMoreRestrictiveThan(targetScope) &&
		!targetScope.IsMoreRestrictiveThan(p.targetScope)
	if compatible {
		if packAcct != "" && (envAcct == "" || !strings.EqualFold(packAcct, envAcct)) {
			compatible = false
		}
		if envAcct != "" && targetScope != visiblewrite.PrivacyPublic && packAcct == "" {
			compatible = false
		}
	}
	if compatible {
		return p
	}
	rebound := p
	rebound.targetScope = targetScope
	rebound.targetAccountScope = envAcct
	if !targetScope.Valid() {
		rebound.filteredSnippetCount += len(p.snippets)
		rebound.snippets = nil
		rebound.dialectHits = nil
		return rebound
	}
	allowed, extraFiltered := FilterSnippets(p.snippets, targetScope, envAcct)
	rebound.snippets = allowed
	rebound.filteredSnippetCount += extraFiltered
	if len(p.dialectHits) > 0 {
		allowedTexts := make(map[string]struct{}, len(allowed))
		for _, s := range allowed {
			allowedTexts[s.text] = struct{}{}
		}
		var kept []DialectHit
		for _, h := range p.dialectHits {
			if _, ok := allowedTexts[h.snippet]; ok {
				kept = append(kept, h)
			}
		}
		rebound.dialectHits = kept
	}
	return rebound
}

// AllowedSnippetTexts returns the deduplicated sanitized text of every in-scope ContextPack snippet
// and dialect-hit snippet for visiblewrite.ValidateComposedOutput's ASCII subset guard.
func (p ContextPack) AllowedSnippetTexts() []string {
	if len(p.snippets) == 0 && len(p.dialectHits) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(p.snippets)+len(p.dialectHits))
	out := make([]string, 0, len(p.snippets)+len(p.dialectHits))
	for _, s := range p.snippets {
		if s.text == "" {
			continue
		}
		if _, dup := seen[s.text]; !dup {
			seen[s.text] = struct{}{}
			out = append(out, s.text)
		}
	}
	for _, h := range p.dialectHits {
		if h.snippet == "" {
			continue
		}
		if _, dup := seen[h.snippet]; !dup {
			seen[h.snippet] = struct{}{}
			out = append(out, h.snippet)
		}
	}
	return out
}

// DetectResidualDialect reports which flagged input DialectHits still appear unexpanded in the
// prose of candidate (fail-open telemetry check). Checking input hits directly avoids falsely
// penalizing plain-Chinese explanations legitimately grounded in the decoding snippets.
func (p ContextPack) DetectResidualDialect(candidate string) []DialectHit {
	if len(p.dialectHits) == 0 || strings.TrimSpace(candidate) == "" {
		return nil
	}
	cleaned := stripNonProseForDialect(candidate)
	var residual []DialectHit
	for _, h := range p.dialectHits {
		if h.term != "" && strings.Contains(cleaned, h.term) {
			residual = append(residual, h)
		}
	}
	return residual
}

func selectBoundedSnippets(draft string, allowed []ContextSnippet, hits []DialectHit, limit int) []ContextSnippet {
	if len(allowed) <= limit {
		return allowed
	}
	dialectTexts := make(map[string]struct{}, len(hits))
	for _, h := range hits {
		dialectTexts[h.snippet] = struct{}{}
	}
	asciiRuns := visiblewrite.ExtractASCIIRuns(draft)
	var dialectBucket, asciiBucket, rest []ContextSnippet
	for _, s := range allowed {
		if _, isDialect := dialectTexts[s.text]; isDialect {
			dialectBucket = append(dialectBucket, s)
		} else if snippetMatchesAnyASCII(s.text, asciiRuns) {
			asciiBucket = append(asciiBucket, s)
		} else {
			rest = append(rest, s)
		}
	}
	out := make([]ContextSnippet, 0, limit)
	for _, bucket := range [][]ContextSnippet{dialectBucket, asciiBucket, rest} {
		for _, s := range bucket {
			if len(out) >= limit {
				return out
			}
			out = append(out, s)
		}
	}
	return out
}

func snippetMatchesAnyASCII(text string, runs []string) bool {
	if len(runs) == 0 {
		return false
	}
	low := strings.ToLower(text)
	for _, r := range runs {
		if strings.Contains(low, strings.ToLower(r)) {
			return true
		}
	}
	return false
}
