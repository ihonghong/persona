package visiblewrite

import (
	"fmt"
	"html"
	"maps"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/entityref"
)

const (
	// SlotOpenDelim and SlotCloseDelim frame entity/mention/link placeholders (`\u27e6r1\u27e7`)
	// using Unicode mathematical white square brackets so placeholders never collide with Rust
	// attributes (`#[...]`), nested arrays, wiki links (`[[...]]`), or template syntax (`{{...}}`).
	SlotOpenDelim  = "\u27e6"
	SlotCloseDelim = "\u27e7"

	maxASCIIRunBracketDepth       = 4
	coldStartLengthAllowanceRunes = 80
)

// FormatSlotPlaceholder returns the canonical placeholder token for slotID (e.g. `\u27e6r1\u27e7`).
func FormatSlotPlaceholder(slotID string) string {
	return SlotOpenDelim + strings.TrimSpace(slotID) + SlotCloseDelim
}

// Slot is a single immutable, authorized entity, mention, or link entry in a SlotTable.
type Slot struct {
	id         string
	kind       SlotKind
	ref        entityref.Ref
	mention    MentionRef
	literal    string
	sourceID   string
	authorized bool
}

func (s Slot) ID() string               { return s.id }
func (s Slot) Kind() SlotKind           { return s.kind }
func (s Slot) EntityRef() entityref.Ref { return s.ref }
func (s Slot) MentionRef() MentionRef   { return s.mention }
func (s Slot) Literal() string          { return s.literal }
func (s Slot) SourceID() string         { return s.sourceID }
func (s Slot) Authorized() bool         { return s.authorized }

// Render returns the exact target-format representation for s.
func (s Slot) Render(format ContentFormat) string {
	if !s.authorized {
		return ""
	}
	if !format.Valid() {
		format = FormatPlain
	}
	switch s.kind {
	case SlotEntityRef:
		return RenderEntityRef(s.ref, format)
	case SlotMention:
		return RenderMentionRef(s.mention, format)
	case SlotLink:
		if !IsSafeHTTPURL(s.literal) {
			return ""
		}
		if format == FormatHTML || format == FormatXMLFragment {
			esc := html.EscapeString(s.literal)
			return fmt.Sprintf(`<a href="%s">%s</a>`, esc, esc)
		}
		return s.literal
	default:
		return ""
	}
}

// SlotTable holds the pre-generation immutable r1..rN slots authorized for a single outbound Envelope.
type SlotTable struct {
	slots           []Slot
	byID            map[string]int
	mentionSlotByID map[string]string
	allowedURLs     map[string]struct{}
	allowedMentions map[string]struct{}
	blockedURLs     map[string]DiagnosticCode
}

// Len returns the number of authorized slots in t.
func (t SlotTable) Len() int { return len(t.slots) }

// Slots returns a defensive copy of all slots in deterministic allocation order.
func (t SlotTable) Slots() []Slot { return slices.Clone(t.slots) }

// Lookup returns the slot with id (e.g. "r1"), if present in t.
func (t SlotTable) Lookup(id string) (Slot, bool) {
	if t.byID == nil {
		return Slot{}, false
	}
	idx, ok := t.byID[strings.TrimSpace(id)]
	if !ok || idx < 0 || idx >= len(t.slots) {
		return Slot{}, false
	}
	return t.slots[idx], true
}

// MentionSlotForID returns the allocated slot ID (e.g. "r2") for an authorized MentionRef ID.
func (t SlotTable) MentionSlotForID(mentionID string) (string, bool) {
	if len(t.mentionSlotByID) == 0 {
		return "", false
	}
	id, ok := t.mentionSlotByID[strings.ToLower(strings.TrimSpace(mentionID))]
	return id, ok
}

// AuthorizedURLs returns a sorted copy of all authorized http(s) URLs in t.
func (t SlotTable) AuthorizedURLs() []string {
	if len(t.allowedURLs) == 0 {
		return nil
	}
	return slices.Sorted(maps.Keys(t.allowedURLs))
}

// AuthorizedMentions returns a sorted copy of all normalized authorized @mention tokens in t.
func (t SlotTable) AuthorizedMentions() []string {
	if len(t.allowedMentions) == 0 {
		return nil
	}
	return slices.Sorted(maps.Keys(t.allowedMentions))
}

func (t SlotTable) clone() SlotTable {
	out := SlotTable{
		slots: slices.Clone(t.slots),
	}
	if len(t.byID) > 0 {
		out.byID = maps.Clone(t.byID)
	}
	if len(t.mentionSlotByID) > 0 {
		out.mentionSlotByID = maps.Clone(t.mentionSlotByID)
	}
	if len(t.allowedURLs) > 0 {
		out.allowedURLs = maps.Clone(t.allowedURLs)
	}
	if len(t.allowedMentions) > 0 {
		out.allowedMentions = maps.Clone(t.allowedMentions)
	}
	if len(t.blockedURLs) > 0 {
		out.blockedURLs = maps.Clone(t.blockedURLs)
	}
	return out
}

// SlotValidationResult reports whether a composed output satisfies all SlotTable, native-tag,
// ASCII symbol, URL, and mention integrity invariants.
type SlotValidationResult struct {
	valid                bool
	diagnostics          []Diagnostic
	unauthorizedSlots    []string
	unauthorizedURLs     []string
	unauthorizedMentions []string
	mutatedSymbols       []string
	droppedSymbols       []string
}

func (r SlotValidationResult) Valid() bool                 { return r.valid }
func (r SlotValidationResult) Diagnostics() []Diagnostic   { return slices.Clone(r.diagnostics) }
func (r SlotValidationResult) UnauthorizedSlots() []string { return slices.Clone(r.unauthorizedSlots) }
func (r SlotValidationResult) UnauthorizedURLs() []string  { return slices.Clone(r.unauthorizedURLs) }
func (r SlotValidationResult) UnauthorizedMentions() []string {
	return slices.Clone(r.unauthorizedMentions)
}
func (r SlotValidationResult) MutatedSymbols() []string { return slices.Clone(r.mutatedSymbols) }
func (r SlotValidationResult) DroppedSymbols() []string { return slices.Clone(r.droppedSymbols) }

type slotBuildOutcome struct {
	table          SlotTable
	unresolvedRefs []entityref.Ref
	diagnostics    []Diagnostic
}

func buildSlotTable(env Envelope) slotBuildOutcome {
	table := SlotTable{
		byID:            make(map[string]int),
		mentionSlotByID: make(map[string]string),
		allowedURLs:     make(map[string]struct{}),
		allowedMentions: make(map[string]struct{}),
		blockedURLs:     make(map[string]DiagnosticCode),
	}
	var unresolved []entityref.Ref
	var diags []Diagnostic

	recordBlockedURL := func(rawURL string, code DiagnosticCode) {
		if k := normalizeURLKey(rawURL); k != "" {
			if _, exists := table.blockedURLs[k]; !exists {
				table.blockedURLs[k] = code
			}
		}
		if k := normalizeURLKey(escapeMarkdownURL(rawURL)); k != "" {
			if _, exists := table.blockedURLs[k]; !exists {
				table.blockedURLs[k] = code
			}
		}
	}

	// 1. Collect entity references from Envelope.Refs and Envelope.Handoff in deterministic order.
	// Assign rN positionally before filtering so rejecting refs[0] never shifts refs[1] into r1.
	rawRefs := make([]entityref.Ref, 0, len(env.refs))
	rawRefs = append(rawRefs, env.refs...)
	if env.handoff != nil && env.handoff.Valid() {
		rawRefs = append(rawRefs, env.handoff.Refs()...)
	}

	seenRefs := make(map[entityref.Ref]struct{}, len(rawRefs))
	refSeq := 0
	for _, ref := range rawRefs {
		if !ref.Valid() {
			refSeq++
			diags = append(diags, NewDiagnostic(DiagUnresolvedReference, fmt.Sprintf("r%d", refSeq), "invalid_entity_ref"))
			continue
		}
		if _, dup := seenRefs[ref]; dup {
			continue
		}
		seenRefs[ref] = struct{}{}
		refSeq++
		slotID := fmt.Sprintf("r%d", refSeq)

		if !entityRefScopeAllowed(ref, env.scope, env.target.AccountScope()) {
			if ref.HasDisplayURL() {
				recordBlockedURL(ref.DisplayURL(), DiagUnauthorizedEntityScope)
			}
			diags = append(diags, NewDiagnostic(DiagUnauthorizedEntityScope, slotID, "scope_mismatch"))
			continue
		}
		if !ref.HasDisplayName() && !ref.HasDisplayURL() {
			unresolved = append(unresolved, ref)
			diags = append(diags, NewDiagnostic(DiagUnresolvedReference, slotID, "missing_display"))
			continue
		}
		if ref.HasDisplayURL() && !IsSafeHTTPURL(ref.DisplayURL()) {
			recordBlockedURL(ref.DisplayURL(), DiagDangerousURLScheme)
			diags = append(diags, NewDiagnostic(DiagDangerousURLScheme, slotID, "unsafe_url_scheme"))
			continue
		}

		slot := Slot{
			id:         slotID,
			kind:       SlotEntityRef,
			ref:        ref,
			literal:    RenderEntityRef(ref, env.policy.Format()),
			sourceID:   ref.Ref(),
			authorized: true,
		}
		table.byID[slotID] = len(table.slots)
		table.slots = append(table.slots, slot)
		if ref.HasDisplayURL() {
			registerAllowedURL(table.allowedURLs, ref.DisplayURL())
		}
	}

	// 2. Allocate authorized MentionRef slots (r<N>) and index by ID for ingress <at> lifting.
	seenMentions := make(map[string]struct{}, len(env.mentions))
	for _, m := range env.mentions {
		if !m.Valid() {
			continue
		}
		dedupKey := strings.ToLower(m.ID()) + "\x00" + strings.ToLower(m.DisplayName()) + "\x00" + strings.ToLower(m.RawToken())
		if _, dup := seenMentions[dedupKey]; dup {
			continue
		}
		seenMentions[dedupKey] = struct{}{}
		refSeq++
		slotID := fmt.Sprintf("r%d", refSeq)
		slot := Slot{
			id:         slotID,
			kind:       SlotMention,
			mention:    m,
			literal:    RenderMentionRef(m, env.policy.Format()),
			sourceID:   m.ID(),
			authorized: true,
		}
		table.byID[slotID] = len(table.slots)
		table.slots = append(table.slots, slot)
		if m.ID() != "" {
			idKey := strings.ToLower(m.ID())
			if _, exists := table.mentionSlotByID[idKey]; !exists {
				table.mentionSlotByID[idKey] = slotID
			}
			registerAllowedMention(table.allowedMentions, m.ID())
		}
		if m.DisplayName() != "" {
			registerAllowedMention(table.allowedMentions, m.DisplayName())
		}
		if m.RawToken() != "" && !isAtXMLTag(m.RawToken()) {
			registerAllowedMention(table.allowedMentions, m.RawToken())
		}
	}

	// 3. Allocate safe, non-blocked explicit link slots (r<N>) not already covered by an EntityRef.
	for _, link := range env.links {
		trimmed := strings.TrimSpace(link)
		if trimmed == "" {
			continue
		}
		if !IsSafeHTTPURL(trimmed) {
			diags = append(diags, NewDiagnostic(DiagDangerousURLScheme, "link", "unsafe_url_scheme"))
			continue
		}
		normKey := normalizeURLKey(trimmed)
		if code, blocked := table.blockedURLs[normKey]; blocked {
			diags = append(diags, NewDiagnostic(code, "link", "blocked_url"))
			continue
		}
		if _, already := table.allowedURLs[normKey]; already {
			continue
		}
		registerAllowedURL(table.allowedURLs, trimmed)
		refSeq++
		slotID := fmt.Sprintf("r%d", refSeq)
		slot := Slot{
			id:         slotID,
			kind:       SlotLink,
			literal:    trimmed,
			sourceID:   "link",
			authorized: true,
		}
		table.byID[slotID] = len(table.slots)
		table.slots = append(table.slots, slot)
	}

	// 4. Authorize pre-existing safe, non-blocked http(s) URLs in Draft (without laundering blocked URLs).
	if env.draft != "" {
		for _, u := range extractHTTPURLs(env.draft) {
			if !IsSafeHTTPURL(u) {
				continue
			}
			normKey := normalizeURLKey(u)
			if code, blocked := table.blockedURLs[normKey]; blocked {
				diags = append(diags, NewDiagnostic(code, "draft", "blocked_url"))
				continue
			}
			registerAllowedURL(table.allowedURLs, u)
		}
	}

	// Defensive cleanup: never keep any blocked URL inside allowedURLs.
	for blockedKey := range table.blockedURLs {
		delete(table.allowedURLs, blockedKey)
	}

	return slotBuildOutcome{
		table:          table,
		unresolvedRefs: unresolved,
		diagnostics:    diags,
	}
}

func registerAllowedURL(dst map[string]struct{}, rawURL string) {
	if k := normalizeURLKey(rawURL); k != "" {
		dst[k] = struct{}{}
	}
	if esc := normalizeURLKey(escapeMarkdownURL(rawURL)); esc != "" {
		dst[esc] = struct{}{}
	}
}

func entityRefScopeAllowed(ref entityref.Ref, envScope PrivacyScope, targetAccountScope string) bool {
	if !envScope.Valid() {
		return false
	}
	refScope := strings.TrimSpace(ref.ProvenanceScope())
	if refScope == "" {
		return true
	}
	if strings.EqualFold(refScope, DisclosureOwnerOnly.String()) {
		return envScope == PrivacyOwnerPrivate
	}
	if parsed, ok := ParsePrivacyScope(refScope); ok {
		return envScope.value <= parsed.value
	}
	targetScope := strings.TrimSpace(targetAccountScope)
	if targetScope == "" {
		return false
	}
	return strings.EqualFold(refScope, targetScope)
}

// asciiLower lowercases only ASCII 'A'..'Z' bytes 1:1, preserving exact byte offsets for all
// UTF-8 sequences (avoiding strings.ToLower length shifts on Unicode runes like U+0130 or U+212A).
func asciiLower(s string) string {
	hasUpper := false
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			hasUpper = true
			break
		}
	}
	if !hasUpper {
		return s
	}
	b := make([]byte, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		b[i] = c
	}
	return string(b)
}

// NormalizeNativeTags runs ONCE at ingress on draft, lifting every well-formed, authorized native
// `<at ...>...</at>` mention tag into its `\u27e6rN\u27e7` slot placeholder and stripping any
// malformed, nested, conflicting-ID, or unauthorized `<at ...>` tag while recording diagnostics.
// The returned string contains zero raw `<at` tags so downstream composers never touch native tags.
func NormalizeNativeTags(draft string, table SlotTable) (string, []Diagnostic) {
	norm := normalizeLF(draft)
	lower := asciiLower(norm)
	if !strings.Contains(lower, "<at") {
		return norm, nil
	}
	var out strings.Builder
	out.Grow(len(norm))
	var diags []Diagnostic

	for i := 0; i < len(norm); {
		rel := strings.Index(lower[i:], "<at")
		if rel < 0 {
			out.WriteString(norm[i:])
			break
		}
		pos := i + rel
		out.WriteString(norm[i:pos])

		after := pos + 3
		if after >= len(norm) {
			out.WriteString(norm[pos:])
			break
		}
		c := lower[after]
		if c != ' ' && c != '\t' && c != '\n' && c != '\r' && c != '>' && c != '/' {
			out.WriteString(norm[pos:after])
			i = after
			continue
		}

		gt := findTagCloseGT(norm, pos)
		if gt < 0 {
			diags = append(diags,
				NewDiagnostic(DiagRawNativeTag, "ingress", "unclosed_native_at_tag"),
				NewDiagnostic(DiagUnauthorizedFreeTextMention, "ingress", "unauthorized_native_at_tag"),
			)
			break
		}
		openEnd := gt + 1
		openTag := norm[pos:openEnd]

		closeRel := strings.Index(lower[openEnd:], "</at>")
		if closeRel >= 0 && closeRel <= 128 && strings.ContainsRune(norm[openEnd:openEnd+closeRel], '<') {
			// Nested `<at` inside body: reject and strip only the outer opening tag so the inner
			// tag is scanned and rejected independently on the next iteration.
			diags = append(diags,
				NewDiagnostic(DiagRawNativeTag, "ingress", "nested_native_at_tag"),
				NewDiagnostic(DiagUnauthorizedFreeTextMention, "ingress", "unauthorized_native_at_tag"),
			)
			i = openEnd
			continue
		}
		fullEnd := openEnd
		if closeRel >= 0 && closeRel <= 128 {
			fullEnd = openEnd + closeRel + len("</at>")
		}

		ids := extractAtTagUserIDs(openTag)
		slotID, authorized := authorizedAtTagSlot(ids, table)
		if !authorized {
			diags = append(diags,
				NewDiagnostic(DiagRawNativeTag, "ingress", "unauthorized_native_at_tag"),
				NewDiagnostic(DiagUnauthorizedFreeTextMention, "ingress", "unauthorized_native_at_tag"),
			)
			i = fullEnd
			continue
		}
		out.WriteString(FormatSlotPlaceholder(slotID))
		i = fullEnd
	}
	return out.String(), diags
}

func authorizedAtTagSlot(ids []string, table SlotTable) (string, bool) {
	if len(ids) == 0 {
		return "", false
	}
	first := strings.ToLower(strings.TrimSpace(ids[0]))
	if first == "" {
		return "", false
	}
	for _, id := range ids {
		norm := strings.ToLower(strings.TrimSpace(id))
		if norm == "" || norm != first {
			return "", false
		}
	}
	return table.MentionSlotForID(first)
}

// ExtractASCIIRuns deterministically extracts distinct technical ASCII symbol runs from text in
// first-occurrence order using a balanced-bracket scanner (`<>`, `()`, `[]`, max depth 4). It
// preserves identifiers, generic/scoped types (`Option<i64>`, `Option<std::time::Duration>`,
// `Result<http::StatusCode, io::Error>`), compound codes (`HTTP 200`, `MR 88`), sentinels (`-1`,
// `nil`), ratios (`0/0`, `50/53`), and enums (`UNPRICED`) while skipping `\u27e6rN\u27e7`
// placeholders, URLs, `@mentions`, and ordinary prose words.
func ExtractASCIIRuns(text string) []string {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	cleaned := stripURLTokens(stripSlotPlaceholders(normalizeLF(text)))

	seen := make(map[string]struct{})
	var out []string
	record := func(tok string) {
		t := strings.TrimSpace(tok)
		if t == "" {
			return
		}
		if _, dup := seen[t]; dup {
			return
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}

	// Scan inline backtick spans first so explicitly backticked technical literals (even short
	// lowercase tokens like `nil`, `true`, `err`) are captured verbatim before scanning prose.
	var residual strings.Builder
	residual.Grow(len(cleaned))
	for i := 0; i < len(cleaned); {
		if cleaned[i] != '`' {
			residual.WriteByte(cleaned[i])
			i++
			continue
		}
		runStart := i
		for i < len(cleaned) && cleaned[i] == '`' {
			i++
		}
		delim := cleaned[runStart:i]
		// Skip fenced-code delimiter lines (``` or more) without swallowing to EOF.
		if len(delim) >= 3 {
			residual.WriteByte(' ')
			continue
		}
		closeRel := strings.Index(cleaned[i:], delim)
		if closeRel < 0 || strings.ContainsAny(cleaned[i:i+closeRel], "\n\r") {
			residual.WriteString(cleaned[runStart:i])
			continue
		}
		inner := strings.TrimSpace(cleaned[i : i+closeRel])
		i += closeRel + len(delim)
		residual.WriteByte(' ')
		if inner == "" || len(inner) > 128 {
			continue
		}
		if isSingleBacktickRun(inner) {
			record(inner)
		} else {
			for _, sub := range scanASCIIRunSegment(inner, true) {
				record(sub)
			}
		}
	}

	for _, tok := range scanASCIIRunSegment(residual.String(), false) {
		record(tok)
	}
	return out
}

func isSingleBacktickRun(s string) bool {
	if !isPurePrintableASCII(s) || !containsASCIIAlnum(s) {
		return false
	}
	if strings.HasPrefix(s, "@") {
		return false
	}
	if !strings.ContainsAny(s, " \t") {
		return true
	}
	// Preserve balanced generic/call expressions with internal spaces (`Result<A, B>`, `fn(a, b)`),
	// and ALL_CAPS + digits compounds (`HTTP 200`, `MR 88`).
	if isBalancedBracketSingleExpr(s) {
		return true
	}
	parts := strings.Fields(s)
	if len(parts) == 2 && isAllCapsASCII(parts[0]) && isAllDigits(parts[1]) {
		return true
	}
	return false
}

func isBalancedBracketSingleExpr(s string) bool {
	if len(s) == 0 || !isASCIILetterByte(s[0]) {
		return false
	}
	j := 0
	for j < len(s) && (isASCIIAlnum(s[j]) || s[j] == ':' || s[j] == '.') {
		j++
	}
	if j >= len(s) || (s[j] != '<' && s[j] != '(' && s[j] != '[') {
		return false
	}
	end, ok := scanBalancedBracket(s, j, maxASCIIRunBracketDepth)
	return ok && end == len(s)
}

func scanASCIIRunSegment(s string, fromBacktick bool) []string {
	var out []string
	n := len(s)
	for i := 0; i < n; {
		// Skip @mentions and full-width U+FF20 mentions (governed by Mention/Slot guard).
		if s[i] == '@' {
			i++
			for i < n && (isASCIIAlnum(s[i]) || s[i] == '-' || s[i] == '.') {
				i++
			}
			continue
		}
		r, rSize := utf8.DecodeRuneInString(s[i:])
		if r == '\uFF20' {
			i += rSize
			for i < n && (isASCIIAlnum(s[i]) || s[i] == '-' || s[i] == '.') {
				i++
			}
			continue
		}
		if r >= utf8.RuneSelf {
			i += rSize
			continue
		}

		// Start a candidate technical ASCII run.
		startOK := isASCIILetterByte(s[i]) || isASCIIDigit(s[i]) ||
			(s[i] == '_' && i+1 < n && isASCIIAlnum(s[i+1])) ||
			(s[i] == '-' && i+1 < n && isASCIIDigit(s[i+1]) && (i == 0 || !isASCIIAlnum(s[i-1])))
		if !startOK {
			i++
			continue
		}

		j := i + 1
		for j < n {
			c := s[j]
			if isASCIIAlnum(c) {
				j++
				continue
			}
			if (c == '<' || c == '(' || c == '[') && j > i {
				if end, ok := scanBalancedBracket(s, j, maxASCIIRunBracketDepth); ok {
					j = end
					continue
				}
				break
			}
			if c == ':' && j+1 < n && s[j+1] == ':' && j+2 < n && (isASCIILetterByte(s[j+2]) || s[j+2] == '_') {
				j += 2
				continue
			}
			if c == '-' && j+1 < n && s[j+1] == '>' && j+2 < n && isASCIIAlnum(s[j+2]) {
				j += 2
				continue
			}
			if (c == '+' || c == '/' || c == '=' || c == '-') && j+1 < n && (isASCIIAlnum(s[j+1]) || s[j+1] == '-') {
				j++
				continue
			}
			if c == '.' && j+1 < n && isASCIIAlnum(s[j+1]) {
				j++
				continue
			}
			if c == '@' && j > i && isEmailAddressAt(s, j) {
				j++
				for j < n && (isASCIILetterByte(s[j]) || isASCIIDigit(s[j]) || s[j] == '-' || s[j] == '.') {
					j++
				}
				continue
			}
			break
		}
		if j < n && s[j] == '%' && j > i && isASCIIDigit(s[j-1]) {
			j++
		}

		tok := strings.TrimRight(s[i:j], ".,;:!?")
		// Coalesce `ALL_CAPS <digits>` compounds such as "HTTP 200", "MR 88", "PR 295".
		if isAllCapsASCII(tok) && j+1 < n && s[j] == ' ' {
			k := j + 1
			if k < n && isASCIIDigit(s[k]) {
				dEnd := k
				for dEnd < n && isASCIIDigit(s[dEnd]) {
					dEnd++
				}
				if dEnd == n || !isASCIIAlnum(s[dEnd]) {
					tok = tok + " " + s[k:dEnd]
					j = dEnd
				}
			}
		}

		if tok != "" && (fromBacktick || (isTechnicalASCIIToken(tok) && !isListOrdinalMarker(s, i, j))) {
			out = append(out, tok)
		}
		i = max(j, i+1)
	}
	return out
}

// scanBalancedBracket scans from s[start] ('<', '(', or '[') to its matching closer while enforcing
// maxDepth (4) and disallowing newlines or non-ASCII bytes.
func scanBalancedBracket(s string, start, maxDepth int) (int, bool) {
	if start >= len(s) || maxDepth <= 0 {
		return start, false
	}
	var stack [8]byte
	depth := 0
	push := func(open byte) bool {
		if depth >= maxDepth || depth >= len(stack) {
			return false
		}
		switch open {
		case '<':
			stack[depth] = '>'
		case '(':
			stack[depth] = ')'
		case '[':
			stack[depth] = ']'
		default:
			return false
		}
		depth++
		return true
	}
	if !push(s[start]) {
		return start, false
	}
	for i := start + 1; i < len(s); i++ {
		c := s[i]
		if c >= utf8.RuneSelf || c == '\n' || c == '\r' || c == '`' {
			return start, false
		}
		if c == '<' || c == '(' || c == '[' {
			if !push(c) {
				return start, false
			}
			continue
		}
		if c == '>' || c == ')' || c == ']' {
			if depth == 0 || stack[depth-1] != c {
				return start, false
			}
			depth--
			if depth == 0 {
				if s[start] == '<' {
					inner := s[start+1 : i]
					if strings.ContainsAny(inner, " \t") && !strings.ContainsAny(inner, ",:") {
						return start, false
					}
				}
				return i + 1, true
			}
		}
	}
	return start, false
}

var codeSentinelKeywords = map[string]struct{}{
	"nil":       {},
	"null":      {},
	"NaN":       {},
	"nullptr":   {},
	"undefined": {},
}

func isTechnicalASCIIToken(tok string) bool {
	if _, ok := codeSentinelKeywords[tok]; ok {
		return true
	}
	if isAllCapsASCII(tok) {
		return true
	}
	hasLower := false
	hasUpperAfterLower := false
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		if isASCIIDigit(c) {
			return true
		}
		switch c {
		case '_', '<', '>', '(', ')', '[', ']', ':', '/', '+', '=', '.', '@', '%':
			return true
		}
		if c >= 'a' && c <= 'z' {
			hasLower = true
		} else if c >= 'A' && c <= 'Z' && hasLower {
			hasUpperAfterLower = true
		}
	}
	return hasUpperAfterLower
}

func isAllCapsASCII(s string) bool {
	if len(s) < 2 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 'A' || s[i] > 'Z' {
			return false
		}
	}
	return true
}

func isAllDigits(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isASCIIDigit(s[i]) {
			return false
		}
	}
	return true
}

func isASCIIDigit(c byte) bool { return c >= '0' && c <= '9' }

// isListOrdinalMarker reports whether s[start:end] is a structural numbered-list bullet marker
// (e.g. line-start "1. ..." / "1) ..." / "1、..." or paired sequential "1) ... 2) ...") rather than
// a factual numeric quantity, parenthetical value, sentence-ending count, or numeric enumeration.
func isListOrdinalMarker(s string, start, end int) bool {
	if end-start != 1 {
		return false
	}
	digit, delim, atLineStart, ok := listOrdinalCandidate(s, start)
	if !ok {
		return false
	}
	if atLineStart && digit == '1' {
		return true
	}
	return hasPairedListOrdinal(s, start, digit, delim)
}

func listOrdinalCandidate(s string, pos int) (digit byte, delim string, atLineStart bool, ok bool) {
	if pos < 0 || pos >= len(s) || s[pos] < '1' || s[pos] > '9' || pos+1 >= len(s) {
		return 0, "", false, false
	}
	// Reject digits attached to an identifier, number, or technical symbol on the left.
	if pos > 0 {
		lb := s[pos-1]
		if isASCIIAlnum(lb) || lb == '_' || lb == '.' || lb == '-' || lb == '/' || lb == '+' || lb == '$' || lb == '%' || lb == '`' {
			return 0, "", false, false
		}
	}
	// Validate left boundary: line start (ignoring horizontal spaces/tabs) or sentence/clause delimiter.
	left := strings.TrimRight(s[:pos], " \t")
	if left == "" {
		atLineStart = true
	} else {
		prev, _ := utf8.DecodeLastRuneInString(left)
		switch prev {
		case '\n', '\r':
			atLineStart = true
		case ':', '：', ';', '；', '?', '？', '。', '!', '！':
			atLineStart = false
		default:
			return 0, "", false, false
		}
	}
	// Validate right delimiter and prose immediately following on the same line.
	rest := s[pos+1:]
	var after string
	switch {
	case strings.HasPrefix(rest, ")"):
		if hasUnclosedOpenParenOnLine(s, pos) {
			return 0, "", false, false
		}
		delim, after = ")", rest[1:]
	case strings.HasPrefix(rest, "）"):
		if hasUnclosedOpenParenOnLine(s, pos) {
			return 0, "", false, false
		}
		delim, after = "）", rest[len("）"):]
	case strings.HasPrefix(rest, "、"):
		delim, after = "、", rest[len("、"):]
		trimmedAfter := strings.TrimLeft(after, " \t")
		if trimmedAfter == "" {
			return 0, "", false, false
		}
		nextR, _ := utf8.DecodeRuneInString(trimmedAfter)
		if unicode.IsDigit(nextR) {
			return 0, "", false, false
		}
	case strings.HasPrefix(rest, "."):
		if len(rest) < 2 || (rest[1] != ' ' && rest[1] != '\t') {
			return 0, "", false, false
		}
		delim, after = ".", rest[1:]
	default:
		return 0, "", false, false
	}
	if !hasSameLineListProse(after) {
		return 0, "", false, false
	}
	return s[pos], delim, atLineStart, true
}

func hasUnclosedOpenParenOnLine(s string, pos int) bool {
	lineStart := strings.LastIndexAny(s[:pos], "\n\r") + 1
	depth := 0
	for _, r := range s[lineStart:pos] {
		switch r {
		case '(', '（':
			depth++
		case ')', '）':
			if depth > 0 {
				depth--
			}
		}
	}
	return depth > 0
}

func hasSameLineListProse(after string) bool {
	trimmed := strings.TrimLeft(after, " \t")
	if trimmed == "" {
		return false
	}
	r, _ := utf8.DecodeRuneInString(trimmed)
	if r == '\n' || r == '\r' {
		return false
	}
	switch r {
	case ')', '）', ']', '】', '}', '"', '\'', '”', '’', '.', '。', ',', '，', ';', '；', '!', '！':
		return false
	}
	return true
}

func hasPairedListOrdinal(s string, pos int, digit byte, delim string) bool {
	foundAdjacent := false
	foundEarlierOne := digit == '1'
	for i := 0; i < len(s); i++ {
		if i == pos || s[i] < '1' || s[i] > '9' {
			continue
		}
		wantPrev := i < pos && digit > '1' && s[i] == digit-1
		wantNext := i > pos && digit < '9' && s[i] == digit+1
		wantOne := !foundEarlierOne && i < pos && s[i] == '1'
		if !wantPrev && !wantNext && !wantOne {
			continue
		}
		_, otherDelim, _, ok := listOrdinalCandidate(s, i)
		if !ok || otherDelim != delim {
			continue
		}
		if wantPrev || wantNext {
			foundAdjacent = true
		}
		if wantOne {
			foundEarlierOne = true
		}
		if foundAdjacent && foundEarlierOne {
			return true
		}
	}
	return false
}

func isPurePrintableASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func containsASCIIAlnum(s string) bool {
	for i := 0; i < len(s); i++ {
		if isASCIILetterByte(s[i]) || isASCIIDigit(s[i]) {
			return true
		}
	}
	return false
}

// ExceedsLengthBudget reports whether output exceeds the deterministic length inflation budget
// relative to draft: runeLen(output) > ceil(runeLen(draft)*1.5) + coldStartAllowance.
func ExceedsLengthBudget(draft, output string, coldStartAdded bool) bool {
	draftRunes := utf8.RuneCountInString(strings.TrimSpace(normalizeLF(draft)))
	outRunes := utf8.RuneCountInString(strings.TrimSpace(normalizeLF(output)))
	budget := (draftRunes*3 + 1) / 2
	if coldStartAdded {
		budget += coldStartLengthAllowanceRunes
	}
	return outRunes > budget
}

// RenderSlots validates composedText (pre-expansion Composer output) against table and then expands
// every authorized `\u27e6rN\u27e7` placeholder into format ONCE. Unknown/unauthorized placeholders
// remain unexpanded and are flagged in SlotValidationResult.
func RenderSlots(table SlotTable, format ContentFormat, composedText string) (string, SlotValidationResult) {
	if !format.Valid() {
		format = FormatPlain
	}
	norm := normalizeLF(composedText)
	val := ValidateSlotOutput(table, norm, format)
	rendered, _ := expandSlotPlaceholders(table, format, norm)
	return rendered, val
}

// ValidateSlotOutput verifies placeholder authorization, zero raw `<at` tags, and URL/mention
// smuggling invariants on composedText (without ASCII diffing against a baseline draft).
func ValidateSlotOutput(table SlotTable, composedText string, format ContentFormat) SlotValidationResult {
	return ValidateComposedOutput(table, "", composedText, RegisterExecutive, nil, format)
}

// ValidateComposedOutput enforces all Phase 1/2 deterministic Composer output invariants:
//  1. Every `\u27e6rN\u27e7` placeholder exists in table and is authorized.
//  2. Zero raw `<at` tags (or HTML-entity `&lt;at` / `&#60;at`) appear anywhere in Composer output.
//  3. ASCII Subset Guard: every technical ASCII run in composedText belongs to draft or
//     allowedContextSnippets (invented or mutated symbols always fail).
//  4. Audience-Aware Coverage Guard: RegisterEngineer requires 100% of draft's technical ASCII runs
//     verbatim; RegisterExecutive permits dropping internal runs while still forbidding invention.
//  5. Zero dangerous URL schemes, unauthorized http(s)/protocol-relative/www/non-http links, or
//     unauthorized free-text @mentions appear in composedText.
func ValidateComposedOutput(
	table SlotTable,
	draft string,
	composedText string,
	register AudienceRegister,
	allowedContextSnippets []string,
	format ContentFormat,
) SlotValidationResult {
	if !format.Valid() {
		format = FormatPlain
	}
	if !register.Valid() {
		register = RegisterEngineer
	}
	normText := normalizeLF(composedText)
	decodedText := unescapeStrictHTMLEntities(normText)

	var diags []Diagnostic
	var unauthorizedSlots []string
	var unauthorizedURLs []string
	var unauthorizedMentions []string
	var mutatedSymbols []string
	var droppedSymbols []string

	// 1. Verify every placeholder in composedText exists and is authorized.
	seenUnauthSlot := make(map[string]bool)
	for _, id := range findSlotPlaceholderIDs(normText) {
		slot, ok := table.Lookup(id)
		if !ok || !slot.Authorized() {
			if !seenUnauthSlot[id] {
				seenUnauthSlot[id] = true
				unauthorizedSlots = append(unauthorizedSlots, id)
				diags = append(diags, NewDiagnostic(DiagUnauthorizedSlot, id, "unknown_or_unauthorized_slot"))
			}
		}
	}

	// 2. Unconditionally reject any raw `<at` tag in Composer output (raw or entity-encoded).
	seenUnauthMention := make(map[string]bool)
	recordRawAtTag := func(tag string) {
		norm := strings.ToLower(strings.TrimSpace(tag))
		if norm == "" || seenUnauthMention[norm] {
			return
		}
		seenUnauthMention[norm] = true
		unauthorizedMentions = append(unauthorizedMentions, tag)
		diags = append(diags,
			NewDiagnostic(DiagRawNativeTag, "composed_output", "raw_native_at_tag_forbidden"),
			NewDiagnostic(DiagUnauthorizedFreeTextMention, "free_text", "raw_native_at_tag_forbidden"),
		)
	}
	for _, tag := range extractRawAtTags(normText) {
		recordRawAtTag(tag)
	}
	if decodedText != normText {
		for _, tag := range extractRawAtTags(decodedText) {
			recordRawAtTag(tag)
		}
	}

	// 3. Audience-aware ASCII symbol subset & coverage guards (when a baseline draft is supplied).
	if strings.TrimSpace(draft) != "" || len(allowedContextSnippets) > 0 {
		draftRuns := ExtractASCIIRuns(draft)
		allowedRuns := make(map[string]struct{}, len(draftRuns))
		for _, r := range draftRuns {
			allowedRuns[r] = struct{}{}
		}
		for _, snippet := range allowedContextSnippets {
			for _, r := range ExtractASCIIRuns(snippet) {
				allowedRuns[r] = struct{}{}
			}
		}
		outRuns := ExtractASCIIRuns(normText)
		outSet := make(map[string]struct{}, len(outRuns))
		for _, r := range outRuns {
			outSet[r] = struct{}{}
			if _, ok := allowedRuns[r]; !ok {
				mutatedSymbols = append(mutatedSymbols, r)
				diags = append(diags, NewDiagnostic(DiagASCIISymbolMutated, "ascii_run", "invented_or_mutated_symbol"))
			}
		}
		if register != RegisterExecutive {
			for _, r := range draftRuns {
				if _, present := outSet[r]; !present {
					droppedSymbols = append(droppedSymbols, r)
					diags = append(diags, NewDiagnostic(DiagASCIISymbolDropped, "ascii_run", "required_symbol_dropped"))
				}
			}
		}
	}

	// 4. Reject dangerous URL schemes (including HTML-entity & invisible-char obfuscations).
	if hasDangerousURLScheme(normText) || (decodedText != normText && hasDangerousURLScheme(decodedText)) {
		diags = append(diags, NewDiagnostic(DiagDangerousURLScheme, "composed_output", "unsafe_url_scheme"))
	}

	// 5. Reject any free-text http(s) URL, protocol-relative URL, bare www autolink, or non-http
	// link destination not present in table's authorized URL set.
	seenUnauthURL := make(map[string]bool)
	recordUnauthURL := func(rawURL string) {
		key := normalizeURLKey(rawURL)
		if key == "" {
			key = strings.ToLower(strings.TrimSpace(rawURL))
		}
		if key == "" || seenUnauthURL[key] {
			return
		}
		seenUnauthURL[key] = true
		unauthorizedURLs = append(unauthorizedURLs, rawURL)
		diags = append(diags, NewDiagnostic(DiagUnauthorizedFreeTextURL, "free_text", "unauthorized_url"))
	}

	checkHTTPURL := func(rawURL string, unescapeHTML bool) {
		cand := rawURL
		if unescapeHTML {
			cand = unescapeStrictHTMLEntities(rawURL)
		}
		key := normalizeURLKey(cand)
		if _, allowed := table.allowedURLs[key]; !allowed {
			recordUnauthURL(cand)
		}
	}
	unescapeForFormat := format == FormatHTML || format == FormatXMLFragment
	for _, rawURL := range extractHTTPURLs(normText) {
		checkHTTPURL(rawURL, unescapeForFormat)
	}
	if decodedText != normText {
		for _, rawURL := range extractHTTPURLs(decodedText) {
			checkHTTPURL(rawURL, false)
		}
	}
	for _, target := range extractSuspiciousLinkTargets(normText, decodedText) {
		cand := target
		if unescapeForFormat {
			cand = unescapeStrictHTMLEntities(cand)
		}
		if IsSafeHTTPURL(cand) {
			if _, allowed := table.allowedURLs[normalizeURLKey(cand)]; allowed {
				continue
			}
		}
		recordUnauthURL(target)
	}

	// 6. Reject any free-text @mention or full-width U+FF20 mention not in authorized mentions.
	checkMentions := func(src string) {
		for _, mention := range extractFreeTextMentions(src, format, table.allowedMentions) {
			norm := normalizeMentionKey(mention)
			if _, allowed := table.allowedMentions[norm]; allowed {
				continue
			}
			if norm == "" {
				norm = strings.ToLower(strings.TrimSpace(mention))
			}
			if !seenUnauthMention[norm] {
				seenUnauthMention[norm] = true
				unauthorizedMentions = append(unauthorizedMentions, mention)
				diags = append(diags, NewDiagnostic(DiagUnauthorizedFreeTextMention, "free_text", "unauthorized_mention"))
			}
		}
	}
	checkMentions(normText)
	if decodedText != normText {
		checkMentions(decodedText)
	}

	return SlotValidationResult{
		valid:                len(diags) == 0,
		diagnostics:          diags,
		unauthorizedSlots:    unauthorizedSlots,
		unauthorizedURLs:     unauthorizedURLs,
		unauthorizedMentions: unauthorizedMentions,
		mutatedSymbols:       mutatedSymbols,
		droppedSymbols:       droppedSymbols,
	}
}

func expandSlotPlaceholders(table SlotTable, format ContentFormat, text string) (string, []string) {
	if !strings.Contains(text, SlotOpenDelim) {
		return text, nil
	}
	var b strings.Builder
	b.Grow(len(text))
	var referenced []string
	i := 0
	for i < len(text) {
		if id, end, ok := matchSlotPlaceholderAt(text, i); ok {
			referenced = append(referenced, id)
			if slot, exists := table.Lookup(id); exists && slot.Authorized() {
				b.WriteString(slot.Render(format))
			} else {
				b.WriteString(text[i:end])
			}
			i = end
			continue
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String(), referenced
}

func stripSlotPlaceholders(text string) string {
	if !strings.Contains(text, SlotOpenDelim) {
		return text
	}
	var b strings.Builder
	b.Grow(len(text))
	for i := 0; i < len(text); {
		if _, end, ok := matchSlotPlaceholderAt(text, i); ok {
			b.WriteByte(' ')
			i = end
			continue
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

func findSlotPlaceholderIDs(text string) []string {
	if !strings.Contains(text, SlotOpenDelim) && !strings.Contains(text, SlotCloseDelim) {
		return nil
	}
	var out []string
	for i := 0; i < len(text); {
		if strings.HasPrefix(text[i:], SlotCloseDelim) {
			out = append(out, SlotCloseDelim)
			i += len(SlotCloseDelim)
			continue
		}
		if !strings.HasPrefix(text[i:], SlotOpenDelim) {
			i++
			continue
		}
		bodyStart := i + len(SlotOpenDelim)
		closeRel := strings.Index(text[bodyStart:], SlotCloseDelim)
		openRel := strings.Index(text[bodyStart:], SlotOpenDelim)
		if openRel >= 0 && (closeRel < 0 || openRel < closeRel) {
			out = append(out, text[i:bodyStart+openRel])
			i = bodyStart + openRel
			continue
		}
		if closeRel < 0 {
			// Unclosed slot delimiter fails closed as an unauthorized slot token.
			out = append(out, text[i:])
			break
		}
		rawBody := text[bodyStart : bodyStart+closeRel]
		end := bodyStart + closeRel + len(SlotCloseDelim)
		if isSlotTokenID(rawBody) {
			out = append(out, rawBody)
		} else {
			out = append(out, text[i:end])
		}
		i = end
	}
	return out
}

func matchSlotPlaceholderAt(s string, start int) (id string, end int, ok bool) {
	if !strings.HasPrefix(s[start:], SlotOpenDelim) {
		return "", 0, false
	}
	bodyStart := start + len(SlotOpenDelim)
	closeRel := strings.Index(s[bodyStart:], SlotCloseDelim)
	if closeRel <= 0 || closeRel > 16 {
		return "", 0, false
	}
	candidate := s[bodyStart : bodyStart+closeRel]
	if !isSlotTokenID(candidate) {
		return "", 0, false
	}
	return candidate, bodyStart + closeRel + len(SlotCloseDelim), true
}

func isSlotTokenID(s string) bool {
	if len(s) < 2 || s[0] != 'r' || s[1] < '1' || s[1] > '9' {
		return false
	}
	for i := 2; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func extractHTTPURLs(s string) []string {
	var out []string
	i := 0
	for i < len(s) {
		if (i == 0 || !isASCIILetterByte(s[i-1])) && hasHTTPURLPrefix(s[i:]) {
			end := scanURLTokenEnd(s, i)
			raw := strings.TrimRight(s[i:end], ".,;:!?")
			if raw != "" {
				out = append(out, raw)
			}
			i = end
			continue
		}
		i++
	}
	return out
}

func hasHTTPURLPrefix(s string) bool {
	if len(s) >= 8 && strings.EqualFold(s[:8], "https://") {
		return true
	}
	if len(s) >= 7 && strings.EqualFold(s[:7], "http://") {
		return true
	}
	return false
}

func isASCIILetterByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func scanURLTokenEnd(s string, start int) int {
	i := start
	parenDepth := 0
	for i < len(s) {
		r, size := utf8.DecodeRuneInString(s[i:])
		if unicode.IsSpace(r) || unicode.IsControl(r) || isCJKRune(r) {
			break
		}
		if r >= utf8.RuneSelf && (unicode.IsPunct(r) || unicode.IsSymbol(r)) {
			break
		}
		switch r {
		case '<', '>', '"', '\'', '`', '[', ']', '{', '}':
			return i
		case '(':
			parenDepth++
		case ')':
			if parenDepth == 0 {
				return i
			}
			parenDepth--
		}
		i += size
	}
	return i
}

// normalizeURLKey canonicalizes an http(s) URL key by lowercasing scheme and host (RFC 3986) while
// preserving path/query case and trimming trailing slashes.
func normalizeURLKey(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err == nil && parsed.Scheme != "" && parsed.Host != "" {
		parsed.Scheme = strings.ToLower(parsed.Scheme)
		parsed.Host = strings.ToLower(parsed.Host)
		return strings.TrimRight(parsed.String(), "/")
	}
	return strings.TrimRight(trimmed, "/")
}

func registerAllowedMention(dst map[string]struct{}, raw string) {
	norm := normalizeMentionKey(raw)
	if norm == "" {
		return
	}
	dst[norm] = struct{}{}
}

func normalizeMentionKey(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	trimmed = strings.TrimPrefix(trimmed, "@")
	trimmed = strings.TrimPrefix(trimmed, "\uFF20")
	trimmed = strings.TrimSpace(trimmed)
	if trimmed == "" {
		return ""
	}
	return "@" + strings.ToLower(trimmed)
}

func isAtXMLTag(s string) bool {
	t := strings.ToLower(strings.TrimSpace(s))
	if len(t) < 4 || t[:3] != "<at" {
		return false
	}
	switch t[3] {
	case ' ', '\t', '\n', '\r', '>', '/':
		return true
	default:
		return false
	}
}

type htmlAttrPair struct {
	name  string
	value string
}

// findTagCloseGT returns the index of the closing '>' for the HTML/XML tag starting at pos,
// skipping '>' characters embedded inside double- or single-quoted attribute values.
func findTagCloseGT(s string, pos int) int {
	var quote byte
	for i := pos + 1; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == '>' {
			return i
		}
	}
	return -1
}

// extractAtTagUserIDs returns every value of user_id, open_id, id, and email attributes on an
// opening <at ...> tag so duplicate or conflicting recipient identifiers fail closed.
func extractAtTagUserIDs(tag string) []string {
	endOpen := findTagCloseGT(tag, 0)
	if endOpen < 0 {
		endOpen = len(tag)
	}
	openTag := strings.TrimSpace(tag[:endOpen])
	if len(openTag) < 3 {
		return nil
	}
	attrs := parseHTMLTagAttributes(openTag[3:])
	var ids []string
	for _, a := range attrs {
		switch a.name {
		case "user_id", "open_id", "id", "email":
			ids = append(ids, a.value)
		}
	}
	return ids
}

// parseHTMLTagAttributes parses HTML/XML attribute name=value pairs from the body of an opening
// tag (after the tag name). Handles double-quoted, single-quoted, unquoted, and adjacent attributes.
func parseHTMLTagAttributes(body string) []htmlAttrPair {
	var out []htmlAttrPair
	n := len(body)
	for i := 0; i < n; {
		for i < n && (body[i] == ' ' || body[i] == '\t' || body[i] == '\n' || body[i] == '\r' || body[i] == '/') {
			i++
		}
		if i >= n {
			break
		}
		nameStart := i
		for i < n && !isHTMLAttrNameEnd(body[i]) {
			i++
		}
		if i == nameStart {
			i++
			continue
		}
		name := strings.ToLower(body[nameStart:i])
		for i < n && (body[i] == ' ' || body[i] == '\t' || body[i] == '\n' || body[i] == '\r') {
			i++
		}
		if i >= n || body[i] != '=' {
			continue
		}
		i++
		for i < n && (body[i] == ' ' || body[i] == '\t' || body[i] == '\n' || body[i] == '\r') {
			i++
		}
		var val string
		if i < n && (body[i] == '"' || body[i] == '\'') {
			q := body[i]
			i++
			valStart := i
			endRel := strings.IndexByte(body[i:], q)
			if endRel < 0 {
				val = body[valStart:]
				i = n
			} else {
				val = body[valStart : valStart+endRel]
				i = valStart + endRel + 1
			}
		} else {
			valStart := i
			for i < n && !isHTMLUnquotedAttrEnd(body[i]) {
				i++
			}
			val = body[valStart:i]
		}
		out = append(out, htmlAttrPair{name: name, value: val})
	}
	return out
}

func isHTMLAttrNameEnd(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '=' || c == '>' || c == '/' || c == '"' || c == '\''
}

func isHTMLUnquotedAttrEnd(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '>' || c == '/'
}

// extractRawAtTags unconditionally extracts any raw `<at ...>` tag anywhere in Composer output.
// Because ingress normalizes authorized native tags into `\u27e6rN\u27e7`, Composer never sees or
// emits raw `<at` tags regardless of format or surrounding backticks.
func extractRawAtTags(s string) []string {
	norm := normalizeLF(s)
	lower := asciiLower(norm)
	var out []string
	for i := 0; i < len(lower); {
		rel := strings.Index(lower[i:], "<at")
		if rel < 0 {
			break
		}
		pos := i + rel
		after := pos + 3
		if after >= len(lower) {
			break
		}
		c := lower[after]
		if c != ' ' && c != '\t' && c != '\n' && c != '\r' && c != '>' && c != '/' {
			i = after
			continue
		}
		gt := findTagCloseGT(norm, pos)
		if gt < 0 {
			out = append(out, norm[pos:])
			break
		}
		end := gt + 1
		if closeRel := strings.Index(lower[end:], "</at>"); closeRel >= 0 && closeRel <= 128 &&
			!strings.ContainsRune(norm[end:end+closeRel], '<') {
			end = end + closeRel + len("</at>")
		}
		out = append(out, norm[pos:end])
		i = end
	}
	return out
}

// extractFreeTextMentions extracts standalone @handle and full-width U+FF20 handle tokens outside
// closed code fences and inline code (or everywhere in FormatPlain).
func extractFreeTextMentions(s string, format ContentFormat, allowedMentions map[string]struct{}) []string {
	scrubbed := stripInlineAndFencedCode(s, format)

	var multiWordAllowed []string
	for m := range allowedMentions {
		if strings.ContainsRune(m, ' ') {
			multiWordAllowed = append(multiWordAllowed, m)
		}
	}
	slices.SortFunc(multiWordAllowed, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})

	var out []string
	i := 0
	for i < len(scrubbed) {
		r, rSize := utf8.DecodeRuneInString(scrubbed[i:])
		if r != '@' && r != '\uFF20' {
			i += rSize
			continue
		}
		if r == '@' && isEmailAddressAt(scrubbed, i) {
			i += rSize
			continue
		}
		start := i
		afterAt := i + rSize

		if matched, endIdx, ok := matchAllowedMultiWordMention(scrubbed, start, afterAt, multiWordAllowed); ok {
			out = append(out, matched)
			i = endIdx
			continue
		}

		j := afterAt
		if j < len(scrubbed) {
			first, _ := utf8.DecodeRuneInString(scrubbed[j:])
			asciiHead := first < utf8.RuneSelf
			for j < len(scrubbed) {
				ch, size := utf8.DecodeRuneInString(scrubbed[j:])
				if asciiHead {
					if ch < utf8.RuneSelf && (unicode.IsLetter(ch) || unicode.IsDigit(ch) || ch == '_' || ch == '-' || ch == '.') {
						j += size
						continue
					}
					break
				}
				if unicode.IsLetter(ch) || unicode.IsDigit(ch) || ch == '_' || ch == '-' || ch == '.' {
					j += size
					continue
				}
				break
			}
		}
		token := strings.TrimRight(scrubbed[start:j], ".")
		if len(token) > rSize {
			out = append(out, token)
		}
		i = j
	}
	return out
}

func matchAllowedMultiWordMention(s string, start, afterAt int, multiWordAllowed []string) (string, int, bool) {
	if len(multiWordAllowed) == 0 || afterAt >= len(s) {
		return "", start, false
	}
	rest := s[afterAt:]
	restLower := strings.ToLower(rest)
	for _, allowed := range multiWordAllowed {
		wantBody := strings.TrimPrefix(allowed, "@")
		if wantBody == "" || len(restLower) < len(wantBody) {
			continue
		}
		if !strings.HasPrefix(restLower, wantBody) {
			continue
		}
		byteLen := matchedPrefixByteLen(rest, wantBody)
		if byteLen <= 0 {
			continue
		}
		endIdx := afterAt + byteLen
		if endIdx < len(s) {
			next, _ := utf8.DecodeRuneInString(s[endIdx:])
			if isIdentContinuation(next) {
				continue
			}
		}
		return s[start:endIdx], endIdx, true
	}
	return "", start, false
}

func matchedPrefixByteLen(orig, wantLower string) int {
	origIdx := 0
	wantIdx := 0
	for wantIdx < len(wantLower) && origIdx < len(orig) {
		rOrig, sOrig := utf8.DecodeRuneInString(orig[origIdx:])
		rWant, sWant := utf8.DecodeRuneInString(wantLower[wantIdx:])
		if unicode.ToLower(rOrig) != rWant {
			return 0
		}
		origIdx += sOrig
		wantIdx += sWant
	}
	if wantIdx != len(wantLower) {
		return 0
	}
	return origIdx
}

// isEmailAddressAt reports whether s[atIdx] == '@' is part of an ASCII email address
// (ASCII local-part ending in alnum/_ and ASCII domain containing a dot + >=2-letter TLD).
// CJK-adjacent mentions and numbered punctuation ("1.@Mallory") return false.
func isEmailAddressAt(s string, atIdx int) bool {
	if atIdx <= 0 || atIdx+3 >= len(s) {
		return false
	}
	prev, _ := utf8.DecodeLastRuneInString(s[:atIdx])
	if prev >= utf8.RuneSelf || !(isASCIIAlnum(byte(prev))) {
		return false
	}
	j := atIdx + 1
	labelLen := 0
	lastLabelStart := j
	dotCount := 0
	for j < len(s) {
		c := s[j]
		if c >= utf8.RuneSelf {
			break
		}
		if isASCIILetterByte(c) || (c >= '0' && c <= '9') || c == '-' {
			labelLen++
			j++
			continue
		}
		if c == '.' {
			if labelLen == 0 {
				return false
			}
			dotCount++
			labelLen = 0
			j++
			lastLabelStart = j
			continue
		}
		break
	}
	if dotCount == 0 || labelLen < 2 {
		return false
	}
	tld := s[lastLabelStart:j]
	for k := 0; k < len(tld); k++ {
		if !isASCIILetterByte(tld[k]) {
			return false
		}
	}
	return true
}

// stripInlineAndFencedCode strips closed fenced code blocks and inline backtick spans for
// Markdown/HTML/XML formats. For FormatPlain it returns text unchanged; unclosed fences fail
// closed and remain scannable.
func stripInlineAndFencedCode(s string, format ContentFormat) string {
	norm := normalizeLF(s)
	if format == FormatPlain {
		return norm
	}
	lines := strings.Split(norm, "\n")
	var out strings.Builder
	inFence := false
	var fenceChar byte
	fenceLen := 0
	var fenceBuf []string

	writeStrippedLine := func(line string) {
		for i := 0; i < len(line); {
			if line[i] != '`' {
				out.WriteByte(line[i])
				i++
				continue
			}
			runStart := i
			for i < len(line) && line[i] == '`' {
				i++
			}
			delim := line[runStart:i]
			closeRel := strings.Index(line[i:], delim)
			if closeRel < 0 {
				out.WriteString(line[runStart:])
				break
			}
			out.WriteByte(' ')
			i += closeRel + len(delim)
		}
	}

	wroteAny := false
	appendNewline := func() {
		if wroteAny {
			out.WriteByte('\n')
		}
		wroteAny = true
	}

	for _, line := range lines {
		trimmed := strings.TrimLeft(line, " \t")
		if !inFence {
			if len(trimmed) >= 3 && (trimmed[0] == '`' || trimmed[0] == '~') {
				ch := trimmed[0]
				run := 0
				for run < len(trimmed) && trimmed[run] == ch {
					run++
				}
				if !(ch == '`' && strings.ContainsRune(trimmed[run:], '`')) {
					inFence = true
					fenceChar = ch
					fenceLen = run
					fenceBuf = append(fenceBuf[:0], line)
					continue
				}
			}
			appendNewline()
			writeStrippedLine(line)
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
				fenceBuf = fenceBuf[:0]
				appendNewline()
				continue
			}
		}
		fenceBuf = append(fenceBuf, line)
	}
	if inFence {
		for _, line := range fenceBuf {
			appendNewline()
			writeStrippedLine(line)
		}
	}
	return out.String()
}

// extractSuspiciousLinkTargets finds protocol-relative URLs, bare www.<domain> autolinks, non-http
// scheme URIs, and Markdown/HTML link targets across raw and entity-decoded text.
func extractSuspiciousLinkTargets(rawText, decodedText string) []string {
	var out []string
	seen := make(map[string]struct{})
	add := func(target string) {
		t := strings.TrimSpace(target)
		if t == "" {
			return
		}
		if _, dup := seen[t]; dup {
			return
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}

	scan := func(s string) {
		for _, dest := range extractMarkdownLinkDestinations(s) {
			if isLinkTargetCandidate(dest) {
				add(dest)
			}
		}
		for _, dest := range extractHTMLAttrLinkTargets(s) {
			if isLinkTargetCandidate(dest) {
				add(dest)
			}
		}
		for _, dest := range extractAngleAutolinks(s) {
			if isLinkTargetCandidate(dest) {
				add(dest)
			}
		}
		for _, dest := range extractBareWWWAndNonHTTPURIs(s) {
			add(dest)
		}
	}

	scan(rawText)
	if decodedText != rawText {
		scan(decodedText)
	}
	return out
}

func isLinkTargetCandidate(dest string) bool {
	compact := stripAllWhitespaceAndInvisible(dest)
	if compact == "" {
		return false
	}
	if strings.HasPrefix(compact, "//") {
		return true
	}
	if len(compact) >= 4 && strings.EqualFold(compact[:4], "www.") {
		return true
	}
	if _, ok := leadingURIScheme(compact); ok {
		return true
	}
	return false
}

var slashlessURISchemes = map[string]struct{}{
	"mailto":     {},
	"tel":        {},
	"sms":        {},
	"urn":        {},
	"javascript": {},
	"vbscript":   {},
	"data":       {},
	"file":       {},
	"blob":       {},
	"filesystem": {},
	"about":      {},
	"magnet":     {},
	"geo":        {},
}

func leadingURIScheme(s string) (string, bool) {
	if len(s) < 2 || !isASCIILetterByte(s[0]) {
		return "", false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if c == ':' {
			if i+1 < len(s) && s[i+1] == ':' {
				return "", false
			}
			scheme := strings.ToLower(s[:i])
			if i+2 < len(s) && s[i+1] == '/' && s[i+2] == '/' {
				return scheme, true
			}
			if _, ok := slashlessURISchemes[scheme]; ok {
				return scheme, true
			}
			return "", false
		}
		if !(isASCIILetterByte(c) || (c >= '0' && c <= '9') || c == '+' || c == '-' || c == '.') {
			return "", false
		}
		if i > 24 {
			return "", false
		}
	}
	return "", false
}

func extractMarkdownLinkDestinations(s string) []string {
	var out []string
	// 1. Inline Markdown link destinations: [label](dest) / [label](<dest>).
	for i := 0; i+2 < len(s); i++ {
		if s[i] != ']' || s[i+1] != '(' {
			continue
		}
		j := i + 2
		for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
			j++
		}
		if j >= len(s) {
			break
		}
		if s[j] == '<' {
			end := strings.IndexByte(s[j+1:], '>')
			if end >= 0 {
				out = append(out, s[j+1:j+1+end])
				i = j + 1 + end
			}
			continue
		}
		depth := 0
		end := j
		for end < len(s) {
			c := s[end]
			if c == '(' {
				depth++
			} else if c == ')' {
				if depth == 0 {
					break
				}
				depth--
			} else if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
				break
			}
			end++
		}
		if end > j {
			out = append(out, s[j:end])
		}
		i = end
	}
	// 2. Markdown reference-style link definitions: `^\s*\[[^\]]+\]:\s*(?:<dest>|dest)`.
	for _, line := range strings.Split(s, "\n") {
		trimmed := strings.TrimLeft(line, " \t")
		if len(trimmed) < 5 || trimmed[0] != '[' {
			continue
		}
		closeBracket := strings.IndexByte(trimmed[1:], ']')
		if closeBracket <= 0 {
			continue
		}
		colonIdx := 1 + closeBracket + 1
		if colonIdx >= len(trimmed) || trimmed[colonIdx] != ':' {
			continue
		}
		rest := strings.TrimLeft(trimmed[colonIdx+1:], " \t")
		if rest == "" {
			continue
		}
		if rest[0] == '<' {
			if gt := strings.IndexByte(rest[1:], '>'); gt > 0 {
				out = append(out, rest[1:1+gt])
			}
			continue
		}
		end := 0
		for end < len(rest) && rest[end] != ' ' && rest[end] != '\t' && rest[end] != '\r' {
			end++
		}
		if end > 0 {
			out = append(out, rest[:end])
		}
	}
	return out
}

// extractHTMLAttrLinkTargets extracts href= and src= attribute values strictly from HTML/XML
// `<tag ...>` opening tags so bare code/prose expressions like `src=std::move(buf)` are ignored.
func extractHTMLAttrLinkTargets(s string) []string {
	var out []string
	n := len(s)
	for i := 0; i < n; i++ {
		if s[i] != '<' || i+2 >= n || !isASCIILetterByte(s[i+1]) {
			continue
		}
		j := i + 2
		for j < n && (isASCIIAlnum(s[j]) || s[j] == '-' || s[j] == ':') {
			j++
		}
		if j >= n || (s[j] != ' ' && s[j] != '\t' && s[j] != '\n' && s[j] != '\r' && s[j] != '/') {
			continue
		}
		k := j
		var quote byte
		for k < n {
			c := s[k]
			if quote != 0 {
				if c == quote {
					quote = 0
				}
				k++
				continue
			}
			if c == '"' || c == '\'' {
				quote = c
				k++
				continue
			}
			if c == '>' || c == '<' {
				break
			}
			k++
		}
		for _, attr := range parseHTMLTagAttributes(s[j:k]) {
			if (attr.name == "href" || attr.name == "src") && strings.TrimSpace(attr.value) != "" {
				out = append(out, attr.value)
			}
		}
		if k < n && s[k] == '<' {
			i = k - 1
		} else {
			i = k
		}
	}
	return out
}

func extractAngleAutolinks(s string) []string {
	var out []string
	for i := 0; i < len(s); i++ {
		if s[i] != '<' {
			continue
		}
		end := strings.IndexByte(s[i+1:], '>')
		if end <= 0 || end > 2048 {
			continue
		}
		inner := s[i+1 : i+1+end]
		if strings.ContainsAny(inner, " \t\n\r<") {
			continue
		}
		if isLinkTargetCandidate(inner) {
			out = append(out, inner)
		}
		i = i + 1 + end
	}
	return out
}

func extractBareWWWAndNonHTTPURIs(s string) []string {
	var out []string
	n := len(s)
	for i := 0; i < n; {
		if i+4 < n && strings.EqualFold(s[i:i+4], "www.") {
			if i == 0 || (!isASCIIAlnum(s[i-1]) && s[i-1] != '/' && s[i-1] != '.') {
				end := scanURLTokenEnd(s, i)
				tok := strings.TrimRight(s[i:end], ".,;:!?")
				rest := tok[4:]
				if strings.ContainsRune(rest, '.') && len(rest) >= 3 && isASCIIAlnum(rest[0]) && rest[0] != '_' {
					out = append(out, tok)
					i = end
					continue
				}
			}
		}
		if isASCIILetterByte(s[i]) && (i == 0 || (!isASCIIAlnum(s[i-1]) && s[i-1] != '-' && s[i-1] != '.' && s[i-1] != '/')) {
			if i+7 < n && strings.EqualFold(s[i:i+7], "mailto:") {
				end := scanURLTokenEnd(s, i)
				tok := strings.TrimRight(s[i:end], ".,;:!?")
				if len(tok) > 7 {
					out = append(out, tok)
					i = end
					continue
				}
			}
			j := i + 1
			for j < n && j-i <= 24 && (isASCIILetterByte(s[j]) || (s[j] >= '0' && s[j] <= '9') || s[j] == '+' || s[j] == '-' || s[j] == '.') {
				j++
			}
			if j+3 <= n && s[j:j+3] == "://" {
				scheme := strings.ToLower(s[i:j])
				if scheme != "http" && scheme != "https" {
					end := scanURLTokenEnd(s, i)
					tok := strings.TrimRight(s[i:end], ".,;:!?")
					if len(tok) > len(scheme)+3 {
						out = append(out, tok)
						i = end
						continue
					}
				}
			}
		}
		i++
	}
	return out
}

var alwaysDangerousSchemes = []string{
	"javascript:",
	"vbscript:",
	"blob:",
	"filesystem:",
}

var allLinkDangerousSchemes = []string{
	"javascript:",
	"vbscript:",
	"data:",
	"file:",
	"blob:",
	"filesystem:",
	"about:",
}

func hasDangerousURLScheme(s string) bool {
	decoded := unescapeStrictHTMLEntities(s)
	for _, dest := range extractMarkdownLinkDestinations(decoded) {
		if hasLinkDangerousScheme(dest) {
			return true
		}
	}
	for _, dest := range extractHTMLAttrLinkTargets(decoded) {
		if hasLinkDangerousScheme(dest) {
			return true
		}
	}
	for _, dest := range extractAngleAutolinks(decoded) {
		if hasLinkDangerousScheme(dest) {
			return true
		}
	}
	cleaned := strings.ToLower(stripControlAndInvisibleKeepSpace(decoded))
	for _, scheme := range alwaysDangerousSchemes {
		if containsSchemeToken(cleaned, scheme) {
			return true
		}
	}
	if containsSchemeToken(cleaned, "file:/") {
		return true
	}
	if containsDataURIScheme(cleaned) {
		return true
	}
	if containsAboutPayloadScheme(cleaned) {
		return true
	}
	return false
}

func hasLinkDangerousScheme(dest string) bool {
	compact := strings.ToLower(stripAllWhitespaceAndInvisible(unescapeStrictHTMLEntities(dest)))
	for _, scheme := range allLinkDangerousSchemes {
		if strings.HasPrefix(compact, scheme) {
			return true
		}
	}
	return false
}

// unescapeStrictHTMLEntities decodes HTML character references with semicolon mandatory ONLY for
// named entities (`&name;`, preserving bare URL query parameters like `&region=`, `&copy=`,
// `&times=`, `&not=`, and `&para=`), while decoding numeric character references (`&#digits[;]`
// and `&#xhex[;]`, skipping arbitrary leading zeros) with optional semicolons per HTML5.
func unescapeStrictHTMLEntities(s string) string {
	if !strings.ContainsRune(s, '&') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	n := len(s)
	for i := 0; i < n; {
		if s[i] != '&' {
			b.WriteByte(s[i])
			i++
			continue
		}
		if i+2 < n && s[i+1] == '#' {
			if decoded, nextIdx, ok := decodeNumericHTMLEntity(s, i); ok {
				b.WriteRune(decoded)
				i = nextIdx
				continue
			}
		}
		limit := min(n, i+33)
		semiRel := strings.IndexByte(s[i+1:limit], ';')
		if semiRel <= 0 {
			b.WriteByte('&')
			i++
			continue
		}
		body := s[i+1 : i+1+semiRel]
		if isStrictNamedHTMLEntityBody(body) {
			b.WriteString(html.UnescapeString(s[i : i+1+semiRel+1]))
			i += semiRel + 2
			continue
		}
		b.WriteByte('&')
		i++
	}
	return b.String()
}

func decodeNumericHTMLEntity(s string, start int) (rune, int, bool) {
	n := len(s)
	j := start + 2
	if j >= n {
		return 0, start, false
	}
	hexMode := false
	if s[j] == 'x' || s[j] == 'X' {
		hexMode = true
		j++
	}
	sawDigit := false
	for j < n && s[j] == '0' {
		sawDigit = true
		j++
	}
	var val uint32
	overflow := false
	for j < n {
		c := s[j]
		var d uint32
		if hexMode {
			switch {
			case c >= '0' && c <= '9':
				d = uint32(c - '0')
			case c >= 'a' && c <= 'f':
				d = uint32(c-'a') + 10
			case c >= 'A' && c <= 'F':
				d = uint32(c-'A') + 10
			default:
				goto doneDigits
			}
			sawDigit = true
			if !overflow {
				val = val*16 + d
				if val > utf8.MaxRune {
					overflow = true
				}
			}
		} else {
			if c < '0' || c > '9' {
				goto doneDigits
			}
			sawDigit = true
			if !overflow {
				val = val*10 + uint32(c-'0')
				if val > utf8.MaxRune {
					overflow = true
				}
			}
		}
		j++
	}
doneDigits:
	if !sawDigit {
		return 0, start, false
	}
	if j < n && s[j] == ';' {
		j++
	}
	if overflow || val == 0 || val > utf8.MaxRune || (val >= 0xD800 && val <= 0xDFFF) {
		return utf8.RuneError, j, true
	}
	return rune(val), j, true
}

func isStrictNamedHTMLEntityBody(body string) bool {
	if len(body) == 0 || !isASCIILetterByte(body[0]) {
		return false
	}
	for i := 1; i < len(body); i++ {
		c := body[i]
		if !(isASCIILetterByte(c) || (c >= '0' && c <= '9')) {
			return false
		}
	}
	return true
}

func containsSchemeToken(lower, scheme string) bool {
	offset := 0
	for offset < len(lower) {
		idx := strings.Index(lower[offset:], scheme)
		if idx < 0 {
			return false
		}
		pos := offset + idx
		if pos == 0 || (!isASCIILetterByte(lower[pos-1]) && lower[pos-1] != '_' && lower[pos-1] != '-') {
			return true
		}
		offset = pos + len(scheme)
	}
	return false
}

func containsDataURIScheme(lower string) bool {
	const scheme = "data:"
	offset := 0
	for offset < len(lower) {
		idx := strings.Index(lower[offset:], scheme)
		if idx < 0 {
			return false
		}
		pos := offset + idx
		after := pos + len(scheme)
		if (pos == 0 || (!isASCIILetterByte(lower[pos-1]) && lower[pos-1] != '_' && lower[pos-1] != '-')) && after < len(lower) {
			c := lower[after]
			if c == ',' || c == ';' {
				return true
			}
			if isASCIILetterByte(c) {
				j := after + 1
				for j < len(lower) && (isASCIILetterByte(lower[j]) || (lower[j] >= '0' && lower[j] <= '9') || lower[j] == '+' || lower[j] == '-' || lower[j] == '.') {
					j++
				}
				if j+1 < len(lower) && lower[j] == '/' && isASCIILetterByte(lower[j+1]) {
					return true
				}
			}
		}
		offset = after
	}
	return false
}

func containsAboutPayloadScheme(lower string) bool {
	const scheme = "about:"
	offset := 0
	for offset < len(lower) {
		idx := strings.Index(lower[offset:], scheme)
		if idx < 0 {
			return false
		}
		pos := offset + idx
		after := pos + len(scheme)
		if (pos == 0 || (!isASCIILetterByte(lower[pos-1]) && lower[pos-1] != '_' && lower[pos-1] != '-')) &&
			after < len(lower) && isASCIILetterByte(lower[after]) {
			return true
		}
		offset = after
	}
	return false
}

func stripControlAndInvisibleKeepSpace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if unicode.IsControl(r) || isInvisibleControlRune(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func stripAllWhitespaceAndInvisible(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) || isInvisibleControlRune(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
