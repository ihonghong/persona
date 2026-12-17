package transcript

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/url"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/lazyre"
	"golang.org/x/text/unicode/norm"
)

const ShareMessageLimit = 1 << 20
const ShareDisplayLimit = 32 << 10

var ErrShareComponentLimit = errors.New("sharing component exceeds complete-content limit")
var privateKeyStart = lazyre.New(`(?i)-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----`)
var privateKeyEnd = lazyre.New(`(?i)-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----`)
var shareBearer = lazyre.New(`(?i)(\bBearer[ \t]+)([A-Za-z0-9._~+/=-]+)`)

// shareSecretName matches any identifier that contains a credential word, so
// OPENAI_API_KEY, DB_PASSWORD, client_secret and X-Auth-Token all count.
const shareSecretName = `[A-Za-z0-9_.-]*(?:api[_-]?key|apikey|secret|passw(?:or)?d|token|credential|private[_-]?key|access[_-]?key|session[_-]?key|authorization|cookie|signature)[A-Za-z0-9_.-]*`

var shareAssignment = lazyre.New(`(?i)(^|[^A-Za-z0-9_.-])(` + shareSecretName + `)((?:\\?["'])?[ \t]*[:=][ \t]*)`)
var shareCredential = lazyre.New(`\b(?:sk-[A-Za-z0-9_-]{16,}|(?:sk|rk|pk)_live_[A-Za-z0-9]{16,}|gh[pousr]_[A-Za-z0-9_]{16,}|github_pat_[A-Za-z0-9_]{16,}|glpat-[A-Za-z0-9_-]{16,}|xox[abprs]-[A-Za-z0-9-]{10,}|AIza[0-9A-Za-z_-]{30,}|(?:AKIA|ASIA)[A-Z0-9]{16}|npm_[A-Za-z0-9]{30,}|eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+)\b`)

// shareSecretWords matches a credential written the way people write it in Chinese (made-up examples: 密码 Zx9-made-up,
// 口令是 abc12345, 密钥：sk_made_up, 验证码 482913, token 是 made-up-xyz): a Chinese credential word, or an English one
// with a Chinese connector, then spaces, a colon or equals sign (full-width too: MaskSecrets does not normalise), 是 or
// 为. Its last group is the value, a run of ASCII without spaces, so Chinese prose after the word stays as written.
var shareSecretWords = lazyre.New(`(?i)((?:密码|口令|密钥|秘钥|私钥|验证码|校验码|令牌)` + shareSecretGap + `(?:(?:是|为|就是)` + shareSecretGap + `)?|` +
	`(?:token|password|passwd|pwd|secret|api[ _-]?key)[ \t\x{3000}]*(?:是|为|就是)` + shareSecretGap + `)([A-Za-z0-9!@#$%^&*_+=./~?-]{4,})`)

// shareSecretGap is what may stand between a credential word and its value: spaces (ideographic too) and at most one
// colon or equals sign.
const shareSecretGap = `[ \t\x{3000}]*(?:[:=：＝][ \t\x{3000}]*)?`

var shareURLScheme = lazyre.New(`(?i)(?:^|[^A-Za-z0-9])([a-z][a-z0-9+.-]{1,15}://)`)
var shareSensitiveKey = lazyre.New(`(?i)(?:api[_-]?key|apikey|secret|passw(?:or)?d|token|credential|private[_-]?key|access[_-]?key|session[_-]?key|authorization|cookie|signature|^sig$|x-amz-credential)`)
var shareBasicUser = lazyre.New(`(?i)((?:^|\s)(?:-u|--user)[ =]+)("[^"\r\n]*"|'[^'\r\n]*'|\S+)`)
var shareDigits = lazyre.New(`^[0-9]+$`)
var shareCountKey = lazyre.New(`(?i)^(?:max_tokens|max_output_tokens|max_completion_tokens|input_tokens|output_tokens|total_tokens|token_count|token_limit|tokens)$`)
var shareFlagKey = lazyre.New(`(?i)^use_tokens?$`)

type textEdit struct {
	start, end int
	repl       string
}

type nfkcSeg struct {
	origStart, origEnd int
	normStart, normEnd int
}

// nfkcView pairs original text with its NFKC-normalized view so credential
// detection can run on normalized bytes and map matched spans back to the
// original text without rewriting non-secret prose or full-width punctuation.
type nfkcView struct {
	orig string
	norm string
	segs []nfkcSeg // nil when orig == norm (identity mapping)
}

func buildNFKCView(orig string, useNFKC bool, maxNormLen int) (nfkcView, bool) {
	if !useNFKC || norm.NFKC.IsNormalString(orig) {
		if maxNormLen > 0 && len(orig) > maxNormLen {
			return nfkcView{}, false
		}
		return nfkcView{orig: orig, norm: orig}, true
	}
	var it norm.Iter
	it.InitString(norm.NFKC, orig)
	var b strings.Builder
	b.Grow(len(orig))
	segs := make([]nfkcSeg, 0, len(orig)/2+1)
	segOrigStart, segNormStart := 0, 0
	for !it.Done() {
		chunk := it.Next()
		if maxNormLen > 0 && b.Len()+len(chunk) > maxNormLen {
			return nfkcView{}, false
		}
		b.Write(chunk)
		nextPos := it.Pos()
		if nextPos > segOrigStart {
			segs = append(segs, nfkcSeg{
				origStart: segOrigStart,
				origEnd:   nextPos,
				normStart: segNormStart,
				normEnd:   b.Len(),
			})
			segOrigStart = nextPos
			segNormStart = b.Len()
		}
	}
	if segOrigStart < len(orig) || segNormStart < b.Len() {
		segs = append(segs, nfkcSeg{
			origStart: segOrigStart,
			origEnd:   len(orig),
			normStart: segNormStart,
			normEnd:   b.Len(),
		})
	}
	return nfkcView{orig: orig, norm: b.String(), segs: segs}, true
}

// mapSpan maps a normalized byte range [ns, ne) to the minimal covering byte
// range in v.orig on valid UTF-8 boundaries.
func (v nfkcView) mapSpan(ns, ne int) (int, int) {
	if v.segs == nil || ns >= ne {
		return ns, ne
	}
	first := sort.Search(len(v.segs), func(i int) bool { return v.segs[i].normEnd > ns })
	if first >= len(v.segs) {
		return len(v.orig), len(v.orig)
	}
	after := sort.Search(len(v.segs), func(i int) bool { return v.segs[i].normStart >= ne })
	last := after - 1
	if last < first {
		last = first
	}
	return v.segs[first].origStart, v.segs[last].origEnd
}

// origSliceAtNorm returns the original text slice and the end offset in v.norm
// of the segment containing normalized byte offset pos.
func (v nfkcView) origSliceAtNorm(pos int) (string, int) {
	if v.segs == nil {
		_, sz := utf8.DecodeRuneInString(v.orig[pos:])
		if sz <= 0 {
			sz = 1
		}
		return v.orig[pos : pos+sz], pos + sz
	}
	i := sort.Search(len(v.segs), func(i int) bool { return v.segs[i].normEnd > pos })
	if i >= len(v.segs) {
		return "", len(v.norm)
	}
	seg := v.segs[i]
	return v.orig[seg.origStart:seg.origEnd], seg.normEnd
}

// origSliceBeforeNorm returns the original text slice and the start offset in
// v.norm of the segment containing normalized byte offset end-1.
func (v nfkcView) origSliceBeforeNorm(end int) (string, int) {
	if end <= 0 {
		return "", 0
	}
	if v.segs == nil {
		_, sz := utf8.DecodeLastRuneInString(v.orig[:end])
		if sz <= 0 {
			sz = 1
		}
		return v.orig[end-sz : end], end - sz
	}
	i := sort.Search(len(v.segs), func(i int) bool { return v.segs[i].normEnd >= end })
	if i >= len(v.segs) {
		i = len(v.segs) - 1
	}
	seg := v.segs[i]
	return v.orig[seg.origStart:seg.origEnd], seg.normStart
}

func applyEdits(orig string, edits []textEdit) string {
	if len(edits) == 0 {
		return orig
	}
	sort.Slice(edits, func(i, j int) bool {
		if edits[i].start != edits[j].start {
			return edits[i].start < edits[j].start
		}
		return edits[i].end > edits[j].end
	})
	var b strings.Builder
	b.Grow(len(orig))
	at := 0
	for _, e := range edits {
		if e.start < at {
			if e.end > at {
				at = e.end
			}
			continue
		}
		b.WriteString(orig[at:e.start])
		b.WriteString(e.repl)
		at = e.end
	}
	b.WriteString(orig[at:])
	return b.String()
}

func applyPass(v nfkcView, useNFKC bool, edits []textEdit) nfkcView {
	if len(edits) == 0 {
		return v
	}
	next := applyEdits(v.orig, edits)
	if next == v.orig {
		return v
	}
	nv, _ := buildNFKCView(next, useNFKC, 0)
	return nv
}

func isURLAlwaysStopRune(r rune) bool {
	if unicode.IsSpace(r) || unicode.IsControl(r) {
		return true
	}
	switch r {
	case '<', '>', '"', '\'', '`',
		'\u00B7', '\u00AB', '\u00BB',
		'\uFF01', '\uFF02', '\uFF07', '\uFF08', '\uFF09', '\uFF0A', '\uFF0C',
		'\uFF1B', '\uFF1C', '\uFF1E', '\uFF3B', '\uFF3C', '\uFF3D', '\uFF3E',
		'\uFF40', '\uFF5B', '\uFF5C', '\uFF5D', '\uFF5E':
		return true
	}
	return (r >= 0x3000 && r <= 0x303F) ||
		(r >= 0x2010 && r <= 0x2027) ||
		(r >= 0x2030 && r <= 0x205E) ||
		(r >= 0xFE10 && r <= 0xFE1F) ||
		(r >= 0xFE30 && r <= 0xFE4F) ||
		(r >= 0xFE50 && r <= 0xFE6F) ||
		(r >= 0xFF5F && r <= 0xFF65) ||
		(r >= 0xFFE0 && r <= 0xFFE6)
}

func origHasURLStopRune(origChunk string) bool {
	for _, r := range origChunk {
		if isURLAlwaysStopRune(r) {
			return true
		}
	}
	return false
}

func normAuthorityHasAt(v nfkcView, start int) bool {
	for pos := start; pos < len(v.norm); {
		origChunk, nextPos := v.origSliceAtNorm(pos)
		if origHasURLStopRune(origChunk) {
			return false
		}
		normChunk := v.norm[pos:nextPos]
		if normChunk == "/" || normChunk == "?" || normChunk == "#" {
			return false
		}
		if normChunk == "@" {
			return true
		}
		pos = nextPos
	}
	return false
}

func normQueryHasEq(v nfkcView, start int) bool {
	for pos := start; pos < len(v.norm); {
		origChunk, nextPos := v.origSliceAtNorm(pos)
		if origHasURLStopRune(origChunk) {
			return false
		}
		normChunk := v.norm[pos:nextPos]
		if normChunk == "#" {
			return false
		}
		if normChunk == "=" {
			return true
		}
		pos = nextPos
	}
	return false
}

type urlSpan struct {
	start     int
	schemeEnd int
	end       int
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// findURLSpans locates URLs in v.norm while excluding trailing Markdown and
// punctuation (including GFM autolink balanced-parentheses rules and CJK/full-width
// punctuation) so surrounding Markdown links and Chinese prose stay intact.
func findURLSpans(v nfkcView) []urlSpan {
	matches := shareURLScheme.FindAllStringSubmatchIndex(v.norm, -1)
	if len(matches) == 0 {
		return nil
	}
	out := make([]urlSpan, 0, len(matches))
	cursor := 0
	for _, m := range matches {
		urlStart := m[2]
		schemeEnd := m[3]
		if urlStart < cursor {
			continue
		}
		origSchemeStart, origSchemeEnd := v.mapSpan(urlStart, schemeEnd)
		obfuscatedScheme := !isASCII(v.orig[origSchemeStart:origSchemeEnd])
		pos := schemeEnd
		seenSlash := false
		seenQuery := false
		seenFrag := false
		authAtChecked, authHasAt := false, false
		queryEqChecked, queryHasEq := false, false
		openParens := 0
		openBrackets := 0
		for pos < len(v.norm) {
			origChunk, nextPos := v.origSliceAtNorm(pos)
			if origHasURLStopRune(origChunk) {
				break
			}
			// Full-width punctuation terminates prose URLs unless used inside an
			// NFKC-obfuscated URL (non-ASCII scheme, obfuscated authority before '@',
			// or obfuscated query with '=').
			if origChunk == "\uFF1A" {
				if seenSlash || seenQuery || seenFrag {
					break
				}
				if !authAtChecked {
					authAtChecked = true
					authHasAt = normAuthorityHasAt(v, nextPos)
				}
				if !authHasAt {
					break
				}
			} else if origChunk == "\uFF1F" {
				if seenQuery || seenFrag {
					break
				}
				if !queryEqChecked {
					queryEqChecked = true
					queryHasEq = normQueryHasEq(v, nextPos)
				}
				if !queryHasEq {
					break
				}
			} else if !obfuscatedScheme && (origChunk == "\uFF0F" || (origChunk == "\uFF0E" && (seenSlash || seenQuery || seenFrag))) {
				break
			}
			normChunk := v.norm[pos:nextPos]
			if normChunk == `\` && nextPos < len(v.norm) && (v.norm[nextPos] == '"' || v.norm[nextPos] == '\'') {
				break
			}
			if normChunk == "(" {
				openParens++
			} else if normChunk == ")" {
				if openParens == 0 {
					break
				}
				openParens--
			} else if normChunk == "[" {
				openBrackets++
			} else if normChunk == "]" {
				if openBrackets == 0 {
					break
				}
				openBrackets--
			}
			if normChunk == "#" {
				seenFrag = true
			} else if normChunk == "?" && !seenFrag {
				seenQuery = true
			} else if normChunk == "/" && !seenQuery && !seenFrag {
				seenSlash = true
			}
			pos = nextPos
		}
		urlEnd := pos
		for urlEnd > schemeEnd {
			r, sz := utf8.DecodeLastRuneInString(v.norm[:urlEnd])
			switch r {
			case '*', '_', '~', '.', ',', '!', '?', ':', ';':
				urlEnd -= sz
				continue
			case ')':
				if strings.Count(v.norm[urlStart:urlEnd], ")") > strings.Count(v.norm[urlStart:urlEnd], "(") {
					urlEnd -= sz
					continue
				}
			case ']':
				if strings.Count(v.norm[urlStart:urlEnd], "]") > strings.Count(v.norm[urlStart:urlEnd], "[") {
					urlEnd -= sz
					continue
				}
			}
			break
		}
		if urlEnd <= schemeEnd {
			continue
		}
		out = append(out, urlSpan{start: urlStart, schemeEnd: schemeEnd, end: urlEnd})
		cursor = urlEnd
	}
	return out
}

func isSensitiveURLKey(rawKey string) bool {
	if shareSensitiveKey.MatchString(rawKey) {
		return true
	}
	if decoded, err := url.QueryUnescape(rawKey); err == nil && decoded != rawKey {
		if shareSensitiveKey.MatchString(decoded) {
			return true
		}
		if folded := norm.NFKC.String(decoded); folded != decoded && shareSensitiveKey.MatchString(folded) {
			return true
		}
	}
	return false
}

func collectSensitiveParamSegment(v nfkcView, absStart int, seg string, splitSemi bool, edits *[]textEdit) {
	eq := strings.IndexByte(seg, '=')
	if eq > 0 {
		rawKey := seg[:eq]
		if isSensitiveURLKey(rawKey) {
			valStart := absStart + eq + 1
			valEnd := absStart + len(seg)
			if valStart < valEnd {
				os, oe := v.mapSpan(valStart, valEnd)
				if v.orig[os:oe] != "[REDACTED]" {
					*edits = append(*edits, textEdit{start: os, end: oe, repl: "[REDACTED]"})
				}
			}
			return
		}
	}
	if splitSemi && strings.IndexByte(seg, ';') >= 0 {
		offset := 0
		for offset <= len(seg) {
			nextSemi := strings.IndexByte(seg[offset:], ';')
			subEnd := len(seg)
			if nextSemi >= 0 {
				subEnd = offset + nextSemi
			}
			collectSensitiveParamSegment(v, absStart+offset, seg[offset:subEnd], false, edits)
			if nextSemi < 0 {
				break
			}
			offset = subEnd + 1
		}
	}
}

func collectSensitiveParamEdits(v nfkcView, partStart, partEnd int, edits *[]textEdit) {
	part := v.norm[partStart:partEnd]
	offset := 0
	for offset <= len(part) {
		nextAmp := strings.IndexByte(part[offset:], '&')
		segEnd := len(part)
		if nextAmp >= 0 {
			segEnd = offset + nextAmp
		}
		collectSensitiveParamSegment(v, partStart+offset, part[offset:segEnd], true, edits)
		if nextAmp < 0 {
			break
		}
		offset = segEnd + 1
	}
}

// collectURLEdits redacts only userinfo and sensitive query/fragment parameter
// values in place, leaving URLs without secrets untouched and keeping every
// other byte (parameter order and encoding) intact.
func collectURLEdits(v nfkcView) []textEdit {
	spans := findURLSpans(v)
	if len(spans) == 0 {
		return nil
	}
	var edits []textEdit
	for _, u := range spans {
		rest := v.norm[u.schemeEnd:u.end]
		fragIdx := strings.IndexByte(rest, '#')
		beforeFrag := rest
		fragStart := u.end
		if fragIdx >= 0 {
			beforeFrag = rest[:fragIdx]
			fragStart = u.schemeEnd + fragIdx
		}
		queryIdx := strings.IndexByte(beforeFrag, '?')
		beforeQuery := beforeFrag
		queryStart := fragStart
		if queryIdx >= 0 {
			beforeQuery = beforeFrag[:queryIdx]
			queryStart = u.schemeEnd + queryIdx
		}
		authEndRel := strings.IndexByte(beforeQuery, '/')
		authority := beforeQuery
		if authEndRel >= 0 {
			authority = beforeQuery[:authEndRel]
		}
		if atIdx := strings.LastIndexByte(authority, '@'); atIdx > 0 {
			os, oe := v.mapSpan(u.schemeEnd, u.schemeEnd+atIdx)
			if v.orig[os:oe] != "[REDACTED]" {
				edits = append(edits, textEdit{start: os, end: oe, repl: "[REDACTED]"})
			}
		}
		if queryIdx >= 0 && queryStart+1 < fragStart {
			collectSensitiveParamEdits(v, queryStart+1, fragStart, &edits)
		}
		if fragIdx >= 0 && fragStart+1 < u.end {
			collectSensitiveParamEdits(v, fragStart+1, u.end, &edits)
		}
	}
	return edits
}

func isAssignmentCJKStop(origChunk string) bool {
	if origChunk == "" {
		return false
	}
	r, _ := utf8.DecodeRuneInString(origChunk)
	switch r {
	case '\uFF01', '\uFF09', '\uFF1F': // ！ ） ？
		return true
	}
	return (r >= 0x3000 && r <= 0x303F) ||
		(r >= 0x2010 && r <= 0x2027) ||
		(r >= 0xFE30 && r <= 0xFE4F) ||
		(r >= 0xFE50 && r <= 0xFE6F)
}

// collectAssignmentEdits replaces the value after `name:` or `name=` for any
// credential-like name. Quoted values end at their quote; header-style values
// (authorization, password, passwd, secret, cookie) end at the line, since they
// often contain spaces; other values end at whitespace or a delimiter. Matches
// inside a URL stay bounded by the URL's component delimiters so surrounding
// query parameters and Markdown syntax are never swallowed. Only explicit
// count/flag keys retain numeric/boolean values; numeric credentials such as
// password=123456 are still secrets.
func collectAssignmentEdits(v nfkcView) []textEdit {
	matches := shareAssignment.FindAllStringSubmatchIndex(v.norm, -1)
	if len(matches) == 0 {
		return nil
	}
	urls := findURLSpans(v)
	urlAt := func(pos int) (urlSpan, bool) {
		i := sort.Search(len(urls), func(i int) bool { return urls[i].end > pos })
		if i < len(urls) && pos >= urls[i].start {
			return urls[i], true
		}
		return urlSpan{}, false
	}
	s := v.norm
	var edits []textEdit
	at := 0
	for _, m := range matches {
		if m[0] < at {
			continue
		}
		name := strings.ToLower(s[m[4]:m[5]])
		valueStart := m[1]
		if u, ok := urlAt(m[4]); ok && valueStart <= u.end {
			if valueStart < u.schemeEnd {
				// A credential-like word that forms the URL's scheme (for example
				// token://host/path) is not an assignment: the colon ends the scheme,
				// so there is no value to redact and slicing from schemeEnd would run
				// backwards. Sensitive URL parts are still handled by collectURLEdits.
				continue
			}
			inQueryOrFrag := strings.IndexAny(s[u.schemeEnd:valueStart], "?#") >= 0
			end := valueStart
			for end < u.end {
				c := s[end]
				if c == '&' || c == '#' || c == ';' || (!inQueryOrFrag && (c == '/' || c == '?')) {
					break
				}
				end++
			}
			value := s[valueStart:end]
			if value == "" || value == "[REDACTED]" ||
				shareCountKey.MatchString(name) && shareDigits.MatchString(value) ||
				shareFlagKey.MatchString(name) && (value == "true" || value == "false") {
				at = end
				continue
			}
			os, oe := v.mapSpan(valueStart, end)
			edits = append(edits, textEdit{start: os, end: oe, repl: "[REDACTED]"})
			at = end
			continue
		}
		end := valueStart
		escapedQuote := false
		closedEscaped := false
		quoted := false
		closedQuote := false
		switch {
		case end < len(s) && (s[end] == '"' || s[end] == '\''):
			quoted = true
			q := s[end]
			end++
			for end < len(s) && s[end] != q && s[end] != '\n' {
				if s[end] == '\\' && end+1 < len(s) {
					end++
				}
				end++
			}
			if end < len(s) && s[end] == q {
				end++
				closedQuote = true
			}
		case end+1 < len(s) && s[end] == '\\' && (s[end+1] == '"' || s[end+1] == '\''):
			escapedQuote = true
			q := s[end+1]
			end += 2
			for end < len(s) && s[end] != '\n' && s[end] != '\r' {
				if s[end] == '\\' {
					bs := 0
					for end+bs < len(s) && s[end+bs] == '\\' {
						bs++
					}
					if end+bs < len(s) && s[end+bs] == q {
						// In one-level escaped text (such as JSON-in-JSON or shell double quotes),
						// each inner backslash is doubled: 1, 5, ... backslashes before q close the
						// inner string; 3, 7, ... represent an escaped quote inside it; an even run
						// ends the outer string at the unescaped q.
						if bs%4 == 1 {
							end += bs + 1
							closedEscaped = true
							break
						}
						if bs%2 == 0 {
							end += bs
							break
						}
						end += bs + 1
						continue
					}
					end += bs
					continue
				}
				if s[end] == q {
					break
				}
				end++
			}
		case strings.Contains(name, "authorization") || strings.Contains(name, "passw") || strings.Contains(name, "secret") || strings.Contains(name, "cookie"):
			for end < len(s) && s[end] != '\n' && s[end] != '\r' {
				end++
			}
		default:
			for end < len(s) {
				if strings.ContainsRune(" \t\r\n,;}\"'", rune(s[end])) {
					break
				}
				origChunk, nextPos := v.origSliceAtNorm(end)
				if isAssignmentCJKStop(origChunk) {
					break
				}
				end = nextPos
			}
		}
		value := s[valueStart:end]
		if value == "" || shareCountKey.MatchString(name) && shareDigits.MatchString(value) ||
			shareFlagKey.MatchString(name) && (value == "true" || value == "false") {
			continue
		}
		switch {
		case escapedQuote:
			innerStart := valueStart + 2
			innerEnd := end
			if closedEscaped {
				innerEnd = end - 2
			}
			if innerStart < innerEnd {
				os, oe := v.mapSpan(innerStart, innerEnd)
				edits = append(edits, textEdit{start: os, end: oe, repl: "[REDACTED]"})
			} else {
				os, oe := v.mapSpan(valueStart, end)
				prefix := `\` + string(value[1])
				repl := prefix + "[REDACTED]"
				if closedEscaped {
					repl += prefix
				}
				edits = append(edits, textEdit{start: os, end: oe, repl: repl})
			}
		case quoted:
			innerStart := valueStart + 1
			innerEnd := end
			if closedQuote {
				innerEnd = end - 1
			}
			if innerStart < innerEnd {
				os, oe := v.mapSpan(innerStart, innerEnd)
				edits = append(edits, textEdit{start: os, end: oe, repl: "[REDACTED]"})
			} else {
				os, oe := v.mapSpan(valueStart, end)
				openQ, _ := v.origSliceAtNorm(valueStart)
				repl := openQ + "[REDACTED]"
				if closedQuote {
					closeQ, _ := v.origSliceBeforeNorm(end)
					repl += closeQ
				}
				edits = append(edits, textEdit{start: os, end: oe, repl: repl})
			}
		default:
			os, oe := v.mapSpan(valueStart, end)
			edits = append(edits, textEdit{start: os, end: oe, repl: "[REDACTED]"})
		}
		at = end
	}
	return edits
}

func collectPrivateKeyEdits(v nfkcView) []textEdit {
	var edits []textEdit
	pos := 0
	for pos < len(v.norm) {
		begin := privateKeyStart.FindStringIndex(v.norm[pos:])
		if begin == nil {
			break
		}
		start := pos + begin[0]
		afterBegin := pos + begin[1]
		end := privateKeyEnd.FindStringIndex(v.norm[afterBegin:])
		stop := len(v.norm)
		if end != nil {
			stop = afterBegin + end[1]
		}
		os, oe := v.mapSpan(start, stop)
		edits = append(edits, textEdit{start: os, end: oe, repl: "[REDACTED PRIVATE KEY]"})
		pos = stop
	}
	return edits
}

func collectBearerEdits(v nfkcView) []textEdit {
	matches := shareBearer.FindAllStringSubmatchIndex(v.norm, -1)
	if len(matches) == 0 {
		return nil
	}
	edits := make([]textEdit, 0, len(matches))
	for _, m := range matches {
		valStart, valEnd := m[4], m[5]
		for valEnd > valStart {
			origChunk, prevStart := v.origSliceBeforeNorm(valEnd)
			if origChunk == "\uFF0E" || origChunk == "\uFF5E" { // ． ～
				valEnd = prevStart
				continue
			}
			break
		}
		if valEnd <= valStart {
			continue
		}
		os, oe := v.mapSpan(valStart, valEnd)
		edits = append(edits, textEdit{start: os, end: oe, repl: "[REDACTED]"})
	}
	return edits
}

func collectBasicUserEdits(v nfkcView) []textEdit {
	matches := shareBasicUser.FindAllStringSubmatchIndex(v.norm, -1)
	if len(matches) == 0 {
		return nil
	}
	edits := make([]textEdit, 0, len(matches))
	for _, m := range matches {
		valStart, valEnd := m[4], m[5]
		if valStart < valEnd && v.norm[valStart] != '"' && v.norm[valStart] != '\'' {
			for pos := valStart; pos < valEnd; {
				origChunk, nextPos := v.origSliceAtNorm(pos)
				if origHasURLStopRune(origChunk) {
					valEnd = pos
					break
				}
				pos = nextPos
			}
		}
		if valEnd <= valStart {
			continue
		}
		os, oe := v.mapSpan(valStart, valEnd)
		edits = append(edits, textEdit{start: os, end: oe, repl: "[REDACTED]"})
	}
	return edits
}

func collectSecretWordEdits(v nfkcView) []textEdit {
	matches := shareSecretWords.FindAllStringSubmatchIndex(v.norm, -1)
	if len(matches) == 0 {
		return nil
	}
	edits := make([]textEdit, 0, len(matches))
	for _, m := range matches {
		valStart, valEnd := m[4], m[5]
		for valEnd > valStart {
			origChunk, prevStart := v.origSliceBeforeNorm(valEnd)
			if origChunk == "\uFF01" || origChunk == "\uFF1F" || origChunk == "\uFF0E" || origChunk == "\uFF5E" { // ！ ？ ． ～
				valEnd = prevStart
				continue
			}
			break
		}
		if valEnd-valStart < 4 {
			continue
		}
		os, oe := v.mapSpan(valStart, valEnd)
		edits = append(edits, textEdit{start: os, end: oe, repl: "[REDACTED]"})
	}
	return edits
}

func collectCredentialEdits(v nfkcView) []textEdit {
	matches := shareCredential.FindAllStringIndex(v.norm, -1)
	if len(matches) == 0 {
		return nil
	}
	edits := make([]textEdit, 0, len(matches))
	for _, m := range matches {
		os, oe := v.mapSpan(m[0], m[1])
		edits = append(edits, textEdit{start: os, end: oe, repl: "[REDACTED]"})
	}
	return edits
}

// SanitizeShareText sees the entire decoded component before any display clipping.
// An unterminated private-key block removes everything through EOF. NFKC is used
// only to detect compatibility-obfuscated credentials while preserving original
// non-secret text (including full-width punctuation and Markdown links). This is
// best-effort credential redaction, not a promise to remove sensitive prose.
func SanitizeShareText(s string) (string, error) {
	if len(s) > ShareMessageLimit || !utf8.ValidString(s) {
		return "", ErrShareComponentLimit
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	v, ok := buildNFKCView(s, true, ShareMessageLimit)
	if !ok {
		return "", ErrShareComponentLimit
	}
	return redactCredentialsView(v, true), nil
}

// redactCredentials masks the credential shapes SanitizeShareText and MaskSecrets
// look for (mask_secrets.go). URLs without userinfo or sensitive parameters are
// preserved verbatim; when a URL contains secrets, only the sensitive values are
// replaced in place.
func redactCredentials(s string, useNFKC bool) string {
	v, _ := buildNFKCView(s, useNFKC, 0)
	return redactCredentialsView(v, useNFKC)
}

func redactCredentialsView(v nfkcView, useNFKC bool) string {
	v = applyPass(v, useNFKC, collectPrivateKeyEdits(v))
	v = applyPass(v, useNFKC, collectURLEdits(v))
	v = applyPass(v, useNFKC, collectBearerEdits(v))
	v = applyPass(v, useNFKC, collectBasicUserEdits(v))
	v = applyPass(v, useNFKC, collectAssignmentEdits(v))
	v = applyPass(v, useNFKC, collectSecretWordEdits(v))
	v = applyPass(v, useNFKC, collectCredentialEdits(v))
	return v.orig
}

// sanitizeShareSegments scans the entire logical text before choosing its final
// segment. If a private-key block spans segments it removes the separators too;
// omit that component rather than exposing an unmarked suffix as a final answer.
func sanitizeShareSegments(texts []string) ([]string, error) {
	separator := "\n" + rand.Text() + "\n"
	clean, err := SanitizeShareText(strings.Join(texts, separator))
	if err != nil {
		return nil, err
	}
	parts := strings.Split(clean, separator)
	if len(parts) != len(texts) {
		return nil, ErrShareComponentLimit
	}
	return parts, nil
}

func ShareDisplayText(s string) string {
	if len(s) <= ShareDisplayLimit {
		return s
	}
	end := ShareDisplayLimit - len("\n[Display truncated]")
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end] + "\n[Display truncated]"
}

// SanitizeShareArguments sanitizes decoded strings and redacts sensitive object
// fields while preserving valid serialized JSON. Object keys are NFKC-normalized
// for sensitive-key matching; string values retain their original Unicode form.
func SanitizeShareArguments(raw json.RawMessage) (string, error) {
	if len(raw) > ShareMessageLimit {
		return "", ErrShareComponentLimit
	}
	var value any
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&value); err != nil {
		return "", err
	}
	var walk func(any) (any, error)
	walk = func(v any) (any, error) {
		switch x := v.(type) {
		case string:
			return SanitizeShareText(x)
		case []any:
			for i := range x {
				a, err := walk(x[i])
				if err != nil {
					return nil, err
				}
				x[i] = a
			}
			return x, nil
		case map[string]any:
			out := make(map[string]any, len(x))
			for k, a := range x {
				if len(k) > ShareMessageLimit || !utf8.ValidString(k) {
					return nil, ErrShareComponentLimit
				}
				normKey := norm.NFKC.String(k)
				if len(normKey) > ShareMessageLimit {
					return nil, ErrShareComponentLimit
				}
				key, err := SanitizeShareText(normKey)
				if err != nil {
					return nil, err
				}
				if shareSensitiveKey.MatchString(key) {
					keep := a == nil
					switch a.(type) {
					case json.Number:
						keep = shareCountKey.MatchString(key)
					case bool:
						keep = shareFlagKey.MatchString(key)
					}
					if !keep {
						out[key] = "[REDACTED]"
						continue
					}
				}
				a, err = walk(a)
				if err != nil {
					return nil, err
				}
				out[key] = a
			}
			return out, nil
		default:
			return v, nil
		}
	}
	normalized, err := walk(value)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(normalized)
	if err != nil {
		return "", err
	}
	if len(b) > ShareMessageLimit {
		return "", ErrShareComponentLimit
	}
	return string(b), nil
}
