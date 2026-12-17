package outboundcomposeadapt

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

const (
	// Registered as excluded KB-root diagnostic pattern `outbound_doc_writes.jsonl*` in
	// server/internal/update/webdev.py (RUNTIME_PATH_SPECS) and docs/operations/runtime-layout.md.
	docLedgerFileName   = "outbound_doc_writes.jsonl"
	docLedgerRotateMax  = 10 << 20 // 10 MiB bounded rotating JSONL (active + .1 <= 20 MiB)
	docLedgerMaxEntries = 4096
	docKeyHashHexLen    = 32
)

// docWriteLedgerEntry is the strictly zero-PII on-disk JSONL wire shape stored in
// outbound_doc_writes.jsonl. It persists only hashed document keys, hashed account scopes, closed
// enums, timestamps, revision tags, and sanitized tool names — never raw URLs, titles, or prose.
type docWriteLedgerEntry struct {
	DocKeyHash       string `json:"doc_key_hash"`
	LastWrittenAt    string `json:"last_written_at"`
	Revision         string `json:"revision,omitempty"`
	Origin           string `json:"origin"`
	Tool             string `json:"tool,omitempty"`
	AccountScopeHash string `json:"account_scope_hash,omitempty"`
	PrivacyScope     string `json:"privacy_scope,omitempty"`
}

type docLedgerRecord struct {
	docKeyHash       string
	lastWrittenAt    time.Time
	revision         string
	origin           visiblewrite.ProvenanceOrigin
	tool             string
	accountScopeHash string
	privacyScope     visiblewrite.PrivacyScope
}

// DocWriteLedger is a zero-migration, symlink-safe, rotating 0600 local write ledger tracking
// document provenance (agent vs human) and last-written timestamps for zero-RPC staleness checks.
// In-memory state is bounded to <= 4096 entries and strictly isolated by (accountScope, PrivacyScope).
type DocWriteLedger struct {
	mu      sync.Mutex
	dir     string
	maxSize int64
	maxCap  int
	now     func() time.Time
	loaded  bool
	// Keyed by compositeKey(docKeyHash, accountScopeHash, privacyScope).
	entries map[string]docLedgerRecord
	order   []string
	// Secondary index: docKeyHash -> set of composite keys for fast scoped Lookup.
	byDocHash map[string][]string
}

// NewDocWriteLedger constructs a local DocWriteLedger rooted in dir (empty dir runs in-memory only).
func NewDocWriteLedger(dir string, now func() time.Time) *DocWriteLedger {
	if now == nil {
		now = time.Now
	}
	return &DocWriteLedger{
		dir:       strings.TrimSpace(dir),
		maxSize:   docLedgerRotateMax,
		maxCap:    docLedgerMaxEntries,
		now:       now,
		entries:   make(map[string]docLedgerRecord),
		byDocHash: make(map[string][]string),
	}
}

func compositeLedgerKey(docKeyHash, accountScopeHash string, scope visiblewrite.PrivacyScope) string {
	return docKeyHash + "\x00" + accountScopeHash + "\x00" + scope.String()
}

// HashDocKey32 returns the first 32 lowercase hex chars of SHA-256(normalizedDocKey), or "" if empty.
func HashDocKey32(rawDocKey string) string {
	norm := NormalizeDocKey(rawDocKey)
	if norm == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(sum[:])[:docKeyHashHexLen]
}

// NormalizeDocKey normalizes a document URL or canonical doc reference into a deterministic,
// query/fragment-free key:
//   - Feishu/Lark `/docx/<token>`, `/docs/<token>`, `/wiki/<token>` URLs normalize to
//     `feishu:docx/<token>`, `feishu:docs/<token>`, or `feishu:wiki/<token>` (subdomain-independent
//     so node `/open-apis/docx/...` writes match shared URLs with zero live RPCs).
//   - Existing canonical `feishu:<kind>/<token>` keys are preserved cleanly.
//   - Other http(s) URLs normalize to `url:<lower-host><clean-path>` with query and fragment stripped.
func NormalizeDocKey(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "feishu:") {
		rest := strings.TrimPrefix(s, "feishu:")
		kind, token, ok := strings.Cut(rest, "/")
		kind = strings.ToLower(strings.TrimSpace(kind))
		token = cleanDocToken(token)
		if ok && token != "" && (kind == "docx" || kind == "docs" || kind == "wiki") {
			return "feishu:" + kind + "/" + token
		}
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || (strings.ToLower(u.Scheme) != "http" && strings.ToLower(u.Scheme) != "https") || u.Hostname() == "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	cleanPath := strings.TrimRight(u.Path, "/")
	if isLarkDocHost(host) {
		if kind, token, ok := extractFeishuPathDocToken(cleanPath); ok {
			return "feishu:" + kind + "/" + token
		}
	}
	if cleanPath == "" {
		cleanPath = "/"
	}
	return "url:" + host + cleanPath
}

func isLarkDocHost(host string) bool {
	return host == "feishu.cn" || strings.HasSuffix(host, ".feishu.cn") ||
		host == "larksuite.com" || strings.HasSuffix(host, ".larksuite.com") ||
		host == "larkoffice.com" || strings.HasSuffix(host, ".larkoffice.com")
}

func extractFeishuPathDocToken(cleanPath string) (kind, token string, ok bool) {
	segs := strings.FieldsFunc(cleanPath, func(r rune) bool { return r == '/' })
	if len(segs) < 2 {
		return "", "", false
	}
	// Explicit /open-apis/... handling so API version/action segments (v1, blocks, spaces, nodes)
	// can never be misread as document tokens.
	if strings.EqualFold(segs[0], "open-apis") {
		if len(segs) >= 5 && strings.EqualFold(segs[1], "docx") && strings.EqualFold(segs[3], "documents") {
			if !isLarkDocReservedSegment(segs[4]) {
				if tok := cleanDocToken(segs[4]); tok != "" {
					return "docx", tok, true
				}
			}
			return "", "", false
		}
		if len(segs) >= 5 && strings.EqualFold(segs[1], "doc") && strings.EqualFold(segs[3], "documents") {
			if !isLarkDocReservedSegment(segs[4]) {
				if tok := cleanDocToken(segs[4]); tok != "" {
					return "docs", tok, true
				}
			}
			return "", "", false
		}
		if len(segs) >= 4 && strings.EqualFold(segs[1], "doc") {
			if !isLarkDocReservedSegment(segs[3]) {
				if tok := cleanDocToken(segs[3]); tok != "" {
					return "docs", tok, true
				}
			}
		}
		return "", "", false
	}
	// Web document URLs anchor strictly at segs[0] in {docx, docs, doc, wiki}.
	first := strings.ToLower(segs[0])
	switch first {
	case "docx", "docs", "wiki":
		if !isLarkDocReservedSegment(segs[1]) {
			if tok := cleanDocToken(segs[1]); tok != "" {
				return first, tok, true
			}
		}
	case "doc":
		if !isLarkDocReservedSegment(segs[1]) {
			if tok := cleanDocToken(segs[1]); tok != "" {
				return "docs", tok, true
			}
		}
	}
	return "", "", false
}

func cleanDocToken(raw string) string {
	tok := strings.TrimSpace(raw)
	if tok == "" || len(tok) > 128 {
		return ""
	}
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-'
		if !ok {
			return ""
		}
	}
	return tok
}

// ExtractDocRefKeys deterministically extracts normalized document keys from http(s) URLs in text
// with zero network RPCs. Non-doc web URLs (unless matching known doc surfaces) are still
// normalized only when they look like cloud documents (Feishu/Lark `/docx|docs|wiki/`, Google Docs,
// Notion, Confluence, or `/docs/` paths) to keep lookups fast and focused.
func ExtractDocRefKeys(text string) []string {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	var out []string
	seen := make(map[string]struct{})
	n := len(text)
	for i := 0; i < n; {
		if (i == 0 || !isASCIIAlphaByte(text[i-1])) &&
			((n-i >= 8 && strings.EqualFold(text[i:i+8], "https://")) ||
				(n-i >= 7 && strings.EqualFold(text[i:i+7], "http://"))) {
			start := i
			for i < n {
				r, sz := utf8.DecodeRuneInString(text[i:])
				if isDocURLTerminator(r) {
					break
				}
				i += sz
			}
			rawURL := strings.TrimRight(text[start:i], ".,;:!?)")
			if isLikelyDocURL(rawURL) {
				if key := NormalizeDocKey(rawURL); key != "" {
					if _, dup := seen[key]; !dup {
						seen[key] = struct{}{}
						out = append(out, key)
					}
				}
			}
			continue
		}
		i++
	}
	return out
}

func isASCIIAlphaByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isDocURLTerminator(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\r', '<', '>', '"', '\'', ')', ']', '}', '`',
		'。', '，', '、', '；', '：', '！', '？', '（', '）', '【', '】', '《', '》', '「', '」':
		return true
	}
	return false
}

func isLikelyDocURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Hostname() == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	lowPath := strings.ToLower(u.Path)
	if isLarkDocHost(host) {
		_, _, ok := extractFeishuPathDocToken(strings.TrimRight(u.Path, "/"))
		return ok
	}
	if host == "docs.google.com" ||
		host == "notion.so" || strings.HasSuffix(host, ".notion.so") ||
		host == "notion.site" || strings.HasSuffix(host, ".notion.site") {
		return true
	}
	for _, seg := range []string{"/docx/", "/docs/", "/doc/", "/wiki/", "/document/", "/documents/", "/proposal/", "/proposals/", "/spec/", "/specs/"} {
		if strings.Contains(lowPath, seg) {
			return true
		}
	}
	return false
}

func hashNormalizedAccountScope(accountScope string) string {
	return outboundcompose.HashAnonymous16(strings.ToLower(strings.TrimSpace(accountScope)))
}

// Record stores an anonymous doc-write record in memory and appends a zero-PII JSONL line to the
// symlink-safe rotating 0600 ledger file when dir is configured. Fail-open on disk errors.
func (l *DocWriteLedger) Record(
	docKey string,
	writtenAt time.Time,
	revision string,
	origin visiblewrite.ProvenanceOrigin,
	tool string,
	accountScope string,
	privacyScope visiblewrite.PrivacyScope,
) bool {
	if l == nil || !origin.Valid() || !privacyScope.Valid() {
		return false
	}
	keyHash := HashDocKey32(docKey)
	if keyHash == "" {
		return false
	}
	if writtenAt.IsZero() {
		writtenAt = l.now()
	}
	ts := writtenAt.UTC()
	acctHash := hashNormalizedAccountScope(accountScope)
	safeTool := sanitizeLedgerTool(tool)
	safeRev := sanitizeLedgerRevision(revision)

	rec := docLedgerRecord{
		docKeyHash:       keyHash,
		lastWrittenAt:    ts,
		revision:         safeRev,
		origin:           origin,
		tool:             safeTool,
		accountScopeHash: acctHash,
		privacyScope:     privacyScope,
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	l.ensureLoadedLocked()
	l.putLocked(rec)
	if l.dir != "" {
		if line, err := encodeLedgerEntry(rec); err == nil {
			l.appendJSONLLocked(line)
		}
	}
	return true
}

// Lookup looks up the freshest matching local DocWriteRecord for docKey strictly isolated by
// (accountScope, targetScope) (Invariant I6):
//   - Fails closed if targetScope is invalid or docKey cannot be normalized.
//   - Never returns entries whose PrivacyScope is more restrictive than targetScope.
//   - Never crosses account scopes: account-tagged entries match only the exact same account hash,
//     and non-public lookups with a non-empty accountScope never match untagged entries.
func (l *DocWriteLedger) Lookup(
	docKey string,
	accountScope string,
	targetScope visiblewrite.PrivacyScope,
) (outboundcompose.DocWriteRecord, bool) {
	if l == nil || !targetScope.Valid() {
		return outboundcompose.DocWriteRecord{}, false
	}
	normKey := NormalizeDocKey(docKey)
	if normKey == "" {
		return outboundcompose.DocWriteRecord{}, false
	}
	keyHash := HashDocKey32(normKey)
	targetAcctHash := hashNormalizedAccountScope(accountScope)

	l.mu.Lock()
	defer l.mu.Unlock()
	l.ensureLoadedLocked()

	compKeys := l.byDocHash[keyHash]
	if len(compKeys) == 0 {
		return outboundcompose.DocWriteRecord{}, false
	}
	var best docLedgerRecord
	found := false
	for _, ck := range compKeys {
		rec, ok := l.entries[ck]
		if !ok || !rec.origin.Valid() || !rec.privacyScope.Valid() {
			continue
		}
		if rec.privacyScope.IsMoreRestrictiveThan(targetScope) {
			continue
		}
		// Strict account-scope isolation (mirrors outboundcompose.FilterSnippets Invariant I6).
		if rec.accountScopeHash != "" && (targetAcctHash == "" || rec.accountScopeHash != targetAcctHash) {
			continue
		}
		if targetAcctHash != "" && rec.privacyScope != visiblewrite.PrivacyPublic && rec.accountScopeHash == "" {
			continue
		}
		if !found || rec.lastWrittenAt.After(best.lastWrittenAt) {
			best = rec
			found = true
		}
	}
	if !found {
		return outboundcompose.DocWriteRecord{}, false
	}
	return outboundcompose.NewDocWriteRecord(normKey, best.lastWrittenAt, best.revision, best.origin, best.tool), true
}

// Len returns the current number of entries held in the bounded in-memory index.
func (l *DocWriteLedger) Len() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ensureLoadedLocked()
	return len(l.entries)
}

func (l *DocWriteLedger) ensureLoadedLocked() {
	if l.loaded {
		return
	}
	l.loaded = true
	if l.dir == "" {
		return
	}
	root, err := os.OpenRoot(l.dir)
	if err != nil {
		return
	}
	defer func() { _ = root.Close() }()
	// Load rotated .1 first, then active file so newer lines win cleanly.
	l.loadFileLocked(root, docLedgerFileName+".1")
	l.loadFileLocked(root, docLedgerFileName)
}

func (l *DocWriteLedger) loadFileLocked(root *os.Root, name string) {
	// Symlink-safe + TOCTOU-resistant read: pin root directory fd, reject symlinks via Lstat,
	// and verify the opened descriptor matches the Lstat inode via os.SameFile.
	info, err := root.Lstat(name)
	if err != nil {
		return
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return
	}
	f, err := root.Open(name)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || !os.SameFile(info, fi) {
		return
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 8192), 64*1024)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var wire docWriteLedgerEntry
		if err := json.Unmarshal(line, &wire); err != nil {
			continue
		}
		rec, ok := decodeLedgerEntry(wire)
		if !ok {
			continue
		}
		l.putLocked(rec)
	}
}

func (l *DocWriteLedger) putLocked(rec docLedgerRecord) {
	ck := compositeLedgerKey(rec.docKeyHash, rec.accountScopeHash, rec.privacyScope)
	if prev, exists := l.entries[ck]; exists {
		if prev.lastWrittenAt.After(rec.lastWrittenAt) {
			return
		}
		l.entries[ck] = rec
		return
	}
	if l.maxCap > 0 && len(l.order) >= l.maxCap {
		evict := l.order[0]
		l.order = l.order[1:]
		if old, ok := l.entries[evict]; ok {
			delete(l.entries, evict)
			l.removeSecondaryLocked(old.docKeyHash, evict)
		}
	}
	l.order = append(l.order, ck)
	l.entries[ck] = rec
	l.byDocHash[rec.docKeyHash] = append(l.byDocHash[rec.docKeyHash], ck)
}

func (l *DocWriteLedger) removeSecondaryLocked(docKeyHash, ck string) {
	list := l.byDocHash[docKeyHash]
	if len(list) == 0 {
		return
	}
	for i, item := range list {
		if item == ck {
			list = append(list[:i], list[i+1:]...)
			break
		}
	}
	if len(list) == 0 {
		delete(l.byDocHash, docKeyHash)
	} else {
		l.byDocHash[docKeyHash] = list
	}
}

func (l *DocWriteLedger) appendJSONLLocked(line []byte) {
	if err := os.MkdirAll(l.dir, 0o700); err != nil {
		return
	}
	root, err := os.OpenRoot(l.dir)
	if err != nil {
		return
	}
	defer func() { _ = root.Close() }()

	backupName := docLedgerFileName + ".1"
	var existingInfo os.FileInfo
	if info, err := root.Lstat(docLedgerFileName); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return
		}
		if l.maxSize > 0 && info.Size()+int64(len(line)) > l.maxSize {
			if binfo, berr := root.Lstat(backupName); berr == nil {
				if binfo.Mode()&os.ModeSymlink != 0 || !binfo.Mode().IsRegular() {
					return
				}
			} else if !os.IsNotExist(berr) {
				return
			}
			if err := root.Rename(docLedgerFileName, backupName); err != nil {
				return
			}
		} else {
			existingInfo = info
		}
	} else if !os.IsNotExist(err) {
		return
	}

	var f *os.File
	if existingInfo == nil {
		// O_CREATE|O_EXCL atomically refuses to follow a symlink or raced file on creation.
		f, err = root.OpenFile(docLedgerFileName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return
		}
		if fi, serr := f.Stat(); serr != nil || !fi.Mode().IsRegular() {
			_ = f.Close()
			return
		}
	} else {
		f, err = root.OpenFile(docLedgerFileName, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return
		}
		if fi, serr := f.Stat(); serr != nil || !fi.Mode().IsRegular() || !os.SameFile(existingInfo, fi) {
			_ = f.Close()
			return
		}
	}
	_, _ = f.Write(line)
	_ = f.Close()
}

func encodeLedgerEntry(rec docLedgerRecord) ([]byte, error) {
	wire := docWriteLedgerEntry{
		DocKeyHash:       rec.docKeyHash,
		LastWrittenAt:    rec.lastWrittenAt.UTC().Format(time.RFC3339Nano),
		Revision:         rec.revision,
		Origin:           rec.origin.String(),
		Tool:             rec.tool,
		AccountScopeHash: rec.accountScopeHash,
		PrivacyScope:     rec.privacyScope.String(),
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(wire); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func decodeLedgerEntry(wire docWriteLedgerEntry) (docLedgerRecord, bool) {
	if !isLowerHexOfLen(wire.DocKeyHash, docKeyHashHexLen) {
		return docLedgerRecord{}, false
	}
	if wire.AccountScopeHash != "" && !isLowerHexOfLen(wire.AccountScopeHash, 16) {
		return docLedgerRecord{}, false
	}
	ts, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(wire.LastWrittenAt))
	if err != nil {
		return docLedgerRecord{}, false
	}
	origin, ok := visiblewrite.ParseProvenanceOrigin(wire.Origin)
	if !ok {
		return docLedgerRecord{}, false
	}
	scope, ok := visiblewrite.ParsePrivacyScope(wire.PrivacyScope)
	if !ok {
		return docLedgerRecord{}, false
	}
	return docLedgerRecord{
		docKeyHash:       wire.DocKeyHash,
		lastWrittenAt:    ts.UTC(),
		revision:         sanitizeLedgerRevision(wire.Revision),
		origin:           origin,
		tool:             sanitizeLedgerTool(wire.Tool),
		accountScopeHash: wire.AccountScopeHash,
		privacyScope:     scope,
	}, true
}

func isLowerHexOfLen(s string, want int) bool {
	if len(s) != want {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func sanitizeLedgerTool(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(min(len(s), 48))
	for i := 0; i < len(s) && b.Len() < 48; i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == '-' || c == ':' {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func sanitizeLedgerRevision(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(min(len(s), 32))
	for i := 0; i < len(s) && b.Len() < 32; i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-' {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// --- Node MethodLarkSent doc-write extraction (fail-open, zero RPC) ---

type larkSentDocParams struct {
	Command      string `json:"command"`
	Method       string `json:"method"`
	Path         string `json:"path"`
	MessageRef   string `json:"message_ref"`
	Account      string `json:"account"`
	AccountScope string `json:"account_scope"`
}

// extractNodeLarkDocWrite inspects MethodLarkSent raw JSON params for write calls targeting
// `/open-apis/docx/...` or `/open-apis/doc/...` (or short `/docx/...` / `/docs/...` doc routes)
// and returns the canonical normalized docKey, safe tool label, and optional account scope.
func extractNodeLarkDocWrite(rawParams json.RawMessage) (docKey, tool, accountScope string, ok bool) {
	if len(rawParams) == 0 {
		return "", "", "", false
	}
	var p larkSentDocParams
	if err := json.Unmarshal(rawParams, &p); err != nil {
		return "", "", "", false
	}
	method := strings.ToUpper(strings.TrimSpace(p.Method))
	if method != http.MethodPost && method != http.MethodPut && method != http.MethodPatch {
		return "", "", "", false
	}
	cleanPath, _, _ := strings.Cut(strings.TrimSpace(p.Path), "?")
	segs := strings.FieldsFunc(cleanPath, func(r rune) bool { return r == '/' })
	if len(segs) < 2 {
		return "", "", "", false
	}
	acct := strings.TrimSpace(p.AccountScope)
	if acct == "" {
		acct = strings.TrimSpace(p.Account)
	}
	toolName := "lark.doc.write"
	if cmd := sanitizeLedgerTool(p.Command); cmd != "" {
		toolName = cmd + ":doc.write"
	}

	// Pattern 1: /open-apis/docx/<ver>/documents/<doc_token>[/...]
	//            /open-apis/docx/<ver>/documents (with MessageRef as newly created doc_token)
	if len(segs) >= 3 && strings.EqualFold(segs[0], "open-apis") && strings.EqualFold(segs[1], "docx") {
		for i := 2; i < len(segs); i++ {
			if strings.EqualFold(segs[i], "documents") {
				if i+1 < len(segs) {
					cand := segs[i+1]
					if isLarkDocReservedSegment(cand) {
						return "", "", "", false
					}
					if tok := cleanDocToken(cand); tok != "" {
						return "feishu:docx/" + tok, toolName, acct, true
					}
					return "", "", "", false
				}
				if !isLarkDocReservedSegment(p.MessageRef) {
					if tok := cleanDocToken(p.MessageRef); tok != "" {
						return "feishu:docx/" + tok, toolName, acct, true
					}
				}
			}
		}
		return "", "", "", false
	}

	// Pattern 2: /open-apis/doc/<ver>/<doc_token>/... or /open-apis/doc/<ver>/documents/<doc_token>/...
	if len(segs) >= 3 && strings.EqualFold(segs[0], "open-apis") && strings.EqualFold(segs[1], "doc") {
		for i := 2; i < len(segs); i++ {
			if strings.EqualFold(segs[i], "documents") && i+1 < len(segs) {
				cand := segs[i+1]
				if isLarkDocReservedSegment(cand) {
					return "", "", "", false
				}
				if tok := cleanDocToken(cand); tok != "" {
					return "feishu:docs/" + tok, toolName, acct, true
				}
				return "", "", "", false
			}
		}
		// /open-apis/doc/v2/<doc_token>/batch_update (skip version segment v1/v2 and action keywords).
		if len(segs) >= 4 {
			cand := segs[3]
			if !isLarkDocReservedSegment(cand) {
				if tok := cleanDocToken(cand); tok != "" {
					return "feishu:docs/" + tok, toolName, acct, true
				}
			}
		}
		if !isLarkDocReservedSegment(p.MessageRef) {
			if tok := cleanDocToken(p.MessageRef); tok != "" {
				return "feishu:docs/" + tok, toolName, acct, true
			}
		}
		return "", "", "", false
	}

	// Pattern 3: short Lark/Feishu gate routes strictly anchored at /docx/<token> or /docs/<token>
	// (rejecting non-Lark gate paths such as GitHub /repos/acme/docs/issues or /open-apis/wiki/...).
	if isLarkOrFeishuCommand(p.Command) && (strings.EqualFold(segs[0], "docx") || strings.EqualFold(segs[0], "docs")) {
		if !isLarkDocReservedSegment(segs[1]) {
			if tok := cleanDocToken(segs[1]); tok != "" {
				return "feishu:" + strings.ToLower(segs[0]) + "/" + tok, toolName, acct, true
			}
		}
	}
	return "", "", "", false
}

func isLarkOrFeishuCommand(cmd string) bool {
	low := strings.ToLower(strings.TrimSpace(cmd))
	switch {
	case low == "", low == "lark", low == "feishu",
		strings.HasPrefix(low, "lark-"), strings.HasPrefix(low, "lark_"),
		strings.HasPrefix(low, "feishu-"), strings.HasPrefix(low, "feishu_"):
		return true
	}
	return false
}

func isLarkDocReservedSegment(seg string) bool {
	switch strings.ToLower(strings.TrimSpace(seg)) {
	case "v1", "v2", "v3", "v4",
		"space", "spaces", "settings", "blocks", "create", "documents",
		"convert", "nodes", "get_node", "edit", "new", "list", "search",
		"batch_update", "content", "meta", "raw_content":
		return true
	}
	return false
}
