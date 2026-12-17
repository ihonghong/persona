// Package sessioncache keeps the hub's bounded, in-memory hot tail of Agent-session items. A read of a session
// whose latest tail was pushed or read is answered from this cache without asking the session's computer again,
// and while that computer is offline or asleep the cached tail is served marked stale and read-only. Assistant
// conversations are not stored here: their durable history is the assistant manager's (internal/assistant/
// durablehistory), backed by Postgres.
//
// Entries are fenced by (machine_id, session_id, history, rev, clear_floor_seq). Any rewrite, clear, delete or
// rewind invalidates the entry at once, and a different rev never matches a fresh read. Deliveries with strict
// reads, user-input indexes, clear-boundary reads, fold ranges or missing history bypass the cache.
//
//persona:layer library
package sessioncache

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	// MaxSessions bounds how many conversations keep a hot tail.
	MaxSessions = 256
	// MaxItemsPerSession bounds one conversation's cached tail.
	MaxItemsPerSession = 2000
	// MaxBytesPerSession bounds one conversation's cached tail.
	MaxBytesPerSession = 4 << 20
	// MaxBytes bounds the whole cache.
	MaxBytes = 32 << 20

	maxAfterItems    = 500
	maxTurns         = 10
	maxTurnsItems    = 2000
	defaultPageLimit = 80
	maxPageLimit     = 500
)

// Key identifies one conversation.
type Key struct {
	machineID string
	sessionID string
}

// NewKey builds a cache key for one conversation.
func NewKey(machineID, sessionID string) Key { return Key{machineID: machineID, sessionID: sessionID} }

// Session is what the hub's session list says of the requested conversation at the time of the read.
type Session struct {
	listed    bool
	assistant bool // Assistant conversations (Assistant && PaneID == "") belong to durable history.
	deleted   bool
	rev       int64
}

// NewSession describes the session list's row for a read or a push.
func NewSession(listed, assistant, deleted bool, rev int64) Session {
	return Session{listed: listed, assistant: assistant, deleted: deleted, rev: rev}
}

// Span is the transcript position a node reports with a page or push.
type Span struct {
	history       string
	fromSeq       *int
	toSeq         *int
	clearFloorSeq *int
}

// NewSpan builds a transcript position span.
func NewSpan(history string, fromSeq, toSeq, clearFloorSeq *int) Span {
	return Span{history: history, fromSeq: fromSeq, toSeq: toSeq, clearFloorSeq: clearFloorSeq}
}

// Page is a session.items response or the answer served from the cache. Its JSON fields match the hub's items
// response, so an older client that does not know stale ignores it.
type Page struct {
	items          []proto.Item
	tailBranches   []proto.BranchSummary
	hasMore        bool
	moreAfter      bool
	more           bool
	strictRead     bool
	partial        bool
	fallback       bool
	stale          bool
	committedToSeq *int
	span           Span
}

// Items is the page's items.
func (p Page) Items() []proto.Item { return p.items }

// SetItems replaces the page's items.
func (p *Page) SetItems(items []proto.Item) { p.items = items }

// HasMore reports whether older items exist before the page.
func (p Page) HasMore() bool { return p.hasMore }

// MoreAfter reports whether after_seq has more items beyond this page.
func (p Page) MoreAfter() bool { return p.moreAfter }

// More reports whether a fold's lines continue after this page.
func (p Page) More() bool { return p.more }

// StrictRead reports whether the node acknowledged a strict source read.
func (p Page) StrictRead() bool { return p.strictRead }

// Partial reports missing coverage or an uncertain end.
func (p Page) Partial() bool { return p.partial }

// Fallback reports a degraded answer that may lag behind live items.
func (p Page) Fallback() bool { return p.fallback }

// Stale reports cached read-only history served while the computer was offline or asleep.
func (p Page) Stale() bool { return p.stale }

// History is the transcript generation token.
func (p Page) History() string { return p.span.history }

// FromSeq is the continuation cursor before this page, when present.
func (p Page) FromSeq() *int { return p.span.fromSeq }

// ToSeq is the last transcript line this page covers, when present.
func (p Page) ToSeq() *int { return p.span.toSeq }

// ClearFloorSeq is the exclusive lower bound after a clear, when present.
func (p Page) ClearFloorSeq() *int { return p.span.clearFloorSeq }

// UnmarshalJSON reads the hub/node items wire shape.
func (p *Page) UnmarshalJSON(raw []byte) error {
	var w struct {
		Items          []proto.Item          `json:"items"`
		TailBranches   []proto.BranchSummary `json:"tail_branches,omitempty"`
		HasMore        bool                  `json:"has_more"`
		MoreAfter      bool                  `json:"more_after,omitempty"`
		More           bool                  `json:"more,omitempty"`
		StrictRead     bool                  `json:"strict_read,omitempty"`
		Partial        bool                  `json:"partial,omitempty"`
		Fallback       bool                  `json:"fallback,omitempty"`
		Stale          bool                  `json:"stale,omitempty"`
		CommittedToSeq *int                  `json:"committed_to_seq,omitempty"`
		History        string                `json:"history,omitempty"`
		FromSeq        *int                  `json:"from_seq,omitempty"`
		ToSeq          *int                  `json:"to_seq,omitempty"`
		ClearFloorSeq  *int                  `json:"clear_floor_seq,omitempty"`
	}
	if err := json.Unmarshal(raw, &w); err != nil {
		return err
	}
	*p = Page{
		items: w.Items, tailBranches: w.TailBranches, hasMore: w.HasMore, moreAfter: w.MoreAfter,
		more: w.More, strictRead: w.StrictRead, partial: w.Partial, fallback: w.Fallback, stale: w.Stale,
		committedToSeq: w.CommittedToSeq,
		span:           Span{history: w.History, fromSeq: w.FromSeq, toSeq: w.ToSeq, clearFloorSeq: w.ClearFloorSeq},
	}
	return nil
}

// MarshalJSON writes the hub/node items wire shape, including the additive stale marker, without HTML escaping.
func (p Page) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(struct {
		Items          []proto.Item          `json:"items"`
		TailBranches   []proto.BranchSummary `json:"tail_branches,omitempty"`
		HasMore        bool                  `json:"has_more"`
		MoreAfter      bool                  `json:"more_after,omitempty"`
		More           bool                  `json:"more,omitempty"`
		StrictRead     bool                  `json:"strict_read,omitempty"`
		Partial        bool                  `json:"partial,omitempty"`
		Fallback       bool                  `json:"fallback,omitempty"`
		Stale          bool                  `json:"stale,omitempty"`
		CommittedToSeq *int                  `json:"committed_to_seq,omitempty"`
		History        string                `json:"history,omitempty"`
		FromSeq        *int                  `json:"from_seq,omitempty"`
		ToSeq          *int                  `json:"to_seq,omitempty"`
		ClearFloorSeq  *int                  `json:"clear_floor_seq,omitempty"`
	}{
		Items: p.items, TailBranches: p.tailBranches, HasMore: p.hasMore, MoreAfter: p.moreAfter,
		More: p.more, StrictRead: p.strictRead, Partial: p.partial, Fallback: p.fallback, Stale: p.stale,
		CommittedToSeq: p.committedToSeq, History: p.span.history, FromSeq: p.span.fromSeq, ToSeq: p.span.toSeq,
		ClearFloorSeq: p.span.clearFloorSeq,
	}); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// Query is the cache-relevant part of a session.items HTTP query.
type Query struct {
	strict             bool
	userInputs         bool
	includeBeforeClear bool
	foldRange          bool
	after              bool
	afterSeq           int
	beforeSeq          int
	turns              int
	limit              int
	foldWork           bool
	lazyImages         bool
}

// QueryFrom parses the cache-relevant session.items query parameters.
func QueryFrom(q url.Values) Query {
	return Query{
		strict:             q.Get("strict") == "1",
		userInputs:         q.Get("user_inputs") == "1",
		includeBeforeClear: q.Get("include_before_clear") == "1",
		foldRange:          q.Has("through_seq") && atoi(q.Get("through_seq")) > 0,
		after:              q.Has("after_seq"),
		afterSeq:           atoi(q.Get("after_seq")),
		beforeSeq:          atoi(q.Get("before_seq")),
		turns:              atoi(q.Get("turns")),
		limit:              atoi(q.Get("limit")),
		foldWork:           q.Get("fold_work") == "1",
		lazyImages:         q.Get("lazy_images") == "1",
	}
}

func (q Query) cacheable() bool {
	return !q.strict && !q.userInputs && !q.includeBeforeClear && !q.foldRange
}

// atoi matches the hub's query parsing: leading decimal digits, zero when there are none.
func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}

type clearFloor struct {
	value int
	set   bool
}

func clearOf(p *int) clearFloor {
	if p == nil {
		return clearFloor{}
	}
	return clearFloor{value: *p, set: true}
}

func (c clearFloor) same(o clearFloor) bool { return c == o }

func (c clearFloor) ptr() *int {
	if !c.set {
		return nil
	}
	v := c.value
	return &v
}

type entry struct {
	key                   Key
	history               string
	rev                   int64
	clear                 clearFloor
	items                 []proto.Item
	coveredFrom           int
	coveredTo             int
	older                 bool // there is transcript content before the cached window
	atEnd                 bool // coveredTo is the transcript's current end
	imagesLazy            bool // items may carry image placeholders without the full bytes
	folded                bool // items came from a node fold_work response
	foldTurns             int  // the folded request's turn count (0 for a limit page)
	foldLimit             int  // the folded request's normalized limit
	rereadThrough         *int // end of the last capped page of a safe projected-tail reread
	rereadFloor           int  // original watermark lower bound of the capped reread in progress
	projectionFrontier    int  // cache-owned seq through which projected items are replaced; valid when set
	projectionFrontierSet bool // whether projectionFrontier tracks unreplaced projections
	tailBranches          []proto.BranchSummary
	committedToSeq        *int
	bytes                 int
	lastUsed              time.Time
}

// Cache is the hub's hot-tail session message cache. Its zero value is ready to use.
type Cache struct {
	mu      sync.Mutex
	entries map[Key]*entry
	total   int
	clock   int64
}

// Invalidate forgets one conversation immediately.
func (c *Cache) Invalidate(machineID, sessionID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deleteLocked(Key{machineID: machineID, sessionID: sessionID})
}

// InvalidateMachine forgets every conversation of one computer.
func (c *Cache) InvalidateMachine(machineID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.entries {
		if k.machineID == machineID {
			c.deleteLocked(k)
		}
	}
}

// Clear forgets every conversation.
func (c *Cache) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = nil
	c.total = 0
}

// Len is how many conversations are cached.
func (c *Cache) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

func (c *Cache) deleteLocked(k Key) {
	if e, ok := c.entries[k]; ok {
		c.total -= e.bytes
		delete(c.entries, k)
	}
}

func (c *Cache) stampLocked() time.Time {
	c.clock++
	return time.Unix(0, c.clock)
}

func itemBytes(it proto.Item) int {
	n := 256 + len(it.ID) + len(it.Text) + len(it.ToolInput) + len(it.ToolUseID) + len(it.ToolName)
	if it.Image != nil {
		n += 256 + len(it.Image.Data) + len(it.Image.Mime)
	}
	if it.Fold != nil {
		n += 256
		if it.Fold.LatestThinking != nil {
			n += len(it.Fold.LatestThinking.Text)
		}
	}
	if it.Task != nil {
		n += 128 + len(it.Task.Detail) + len(it.Task.Title)
	}
	return n
}

func sumItems(items []proto.Item) int {
	n := 0
	for _, it := range items {
		n += itemBytes(it)
	}
	return n
}

func cloneItems(items []proto.Item) []proto.Item {
	if items == nil {
		return nil
	}
	return slices.Clone(items)
}

func cloneInt(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func intOf(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

func cloneBranches(in []proto.BranchSummary) []proto.BranchSummary {
	if in == nil {
		return nil
	}
	return slices.Clone(in)
}

func imagesComplete(items []proto.Item) bool {
	for _, it := range items {
		if it.Image != nil && (it.Image.Lazy || it.Image.Data == "") {
			return false
		}
	}
	return true
}

func limitOf(q Query) int {
	limit := q.limit
	if limit <= 0 || limit > maxPageLimit {
		limit = defaultPageLimit
	}
	return limit
}

func maxSeq(items []proto.Item) int {
	n := 0
	for _, it := range items {
		if it.Seq > n {
			n = it.Seq
		}
	}
	return n
}

func sortItems(items []proto.Item) {
	slices.SortStableFunc(items, func(a, b proto.Item) int { return a.Seq - b.Seq })
}

// mergeItems combines existing and incoming items, keeping one item per ID. Existing entries in the replaced
// range are overwritten by incoming ones; items outside the range (other than the same ID) stay.
func mergeItems(existing, incoming []proto.Item, replaceThrough int) []proto.Item {
	out := make([]proto.Item, 0, len(existing)+len(incoming))
	index := make(map[string]int, len(existing)+len(incoming))
	for _, it := range existing {
		if it.ID != "" {
			index[it.ID] = len(out)
		}
		out = append(out, it)
	}
	for _, it := range incoming {
		if i, ok := index[it.ID]; ok && it.ID != "" {
			if it.Seq > replaceThrough && out[i].Seq <= replaceThrough {
				// An item beyond the replaced range is kept when the incoming copy is older.
				continue
			}
			out[i] = it
			continue
		}
		if it.ID != "" {
			index[it.ID] = len(out)
		}
		out = append(out, it)
	}
	sortItems(out)
	return out
}

// trimLocked enforces the per-conversation item and byte bounds, dropping whole oldest lines and moving the
// coverage floor with them so after_seq reads never claim a gap.
func trimLocked(e *entry) {
	e.bytes = sumItems(e.items) + 256
	for len(e.items) > 0 && (len(e.items) > MaxItemsPerSession || e.bytes > MaxBytesPerSession) {
		dropSeq := e.items[0].Seq
		i := 0
		for i < len(e.items) && e.items[i].Seq == dropSeq {
			e.bytes -= itemBytes(e.items[i])
			i++
		}
		e.items = slices.Delete(e.items, 0, i)
		if dropSeq > e.coveredFrom {
			e.coveredFrom = dropSeq
		}
		e.older = true
	}
}

// insertLocked puts e into the cache (handling both new inserts and in-place updates of an
// existing entry pointer), trimming e, updating total byte accounting, and evicting least
// recently used conversations to stay within bounds.
func (c *Cache) insertLocked(e *entry) {
	if c.entries == nil {
		c.entries = map[Key]*entry{}
	}
	if old, ok := c.entries[e.key]; ok {
		c.total -= old.bytes
		delete(c.entries, e.key)
	}
	trimLocked(e)
	e.imagesLazy = !imagesComplete(e.items)
	if e.bytes > MaxBytes {
		return
	}
	e.lastUsed = c.stampLocked()
	c.entries[e.key] = e
	c.total += e.bytes
	for len(c.entries) > MaxSessions || c.total > MaxBytes {
		var oldest Key
		var at time.Time
		found := false
		for k, v := range c.entries {
			if k == e.key && len(c.entries) == 1 {
				break
			}
			if !found || v.lastUsed.Before(at) {
				oldest, at, found = k, v.lastUsed, true
			}
		}
		if !found {
			break
		}
		c.deleteLocked(oldest)
	}
}

func (c *Cache) touchLocked(e *entry) {
	e.lastUsed = c.stampLocked()
}

// Lookup returns the fresh cached page for q, if the entry matches the session's current rev and fence.
func (c *Cache) Lookup(key Key, session Session, q Query) (Page, bool) {
	if c == nil || session.assistant || session.deleted || !q.cacheable() {
		return Page{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[key]
	if e == nil || e.history == "" || e.rev != session.rev {
		return Page{}, false
	}
	if !q.lazyImages && e.imagesLazy {
		return Page{}, false
	}
	p, ok := serveLocked(e, q)
	if !ok {
		return Page{}, false
	}
	c.touchLocked(e)
	return p, true
}

// Stale serves the cached tail when the computer is offline or asleep. The answer is marked stale, fallback and
// partial; it is never served for strict or user-input reads and never ignores a fence change already observed.
func (c *Cache) Stale(key Key, session Session, q Query) (Page, bool) {
	if c == nil || session.assistant || session.deleted || !q.cacheable() {
		return Page{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[key]
	if e == nil || e.history == "" {
		return Page{}, false
	}
	if !q.lazyImages && e.imagesLazy {
		return Page{}, false
	}
	p, ok := serveStaleLocked(e, q)
	if !ok {
		return Page{}, false
	}
	p.stale, p.fallback, p.partial = true, true, true
	return p, true
}

// NodeUnavailable reports whether an error from the node call may be answered with stale cached history rather
// than a refusal: offline, asleep, dropped or timed out connections. A definite protocol refusal is not.
func NodeUnavailable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		switch re.Code {
		case "conversation_deleted", "not_found", "bad_request", "invalid_params", "unsupported", "node_outdated",
			"forbidden", "bad_password", "history_changed", "conflict", "clear_unsupported", "not_loaded":
			return false
		}
	}
	return true
}

// Store writes a node's session.items answer through to the cache.
func (c *Cache) Store(key Key, session Session, q Query, p Page) {
	if c == nil || session.assistant || session.deleted || !q.cacheable() || p.strictRead || p.partial || p.fallback || p.stale || p.span.history == "" {
		return
	}
	items := cloneItems(p.items)
	if p.span.toSeq == nil && len(items) == 0 {
		return
	}
	to := intOf(p.span.toSeq)
	if p.span.toSeq == nil {
		to = maxSeq(items)
	}
	clear := clearOf(p.span.clearFloorSeq)
	c.mu.Lock()
	defer c.mu.Unlock()
	if q.after {
		c.storeAfterLocked(key, session, q, p, items, to, clear)
		return
	}
	if q.beforeSeq > 0 {
		return
	}
	c.storeLatestLocked(key, session, q, p, items, to, clear)
}

func (c *Cache) storeLatestLocked(key Key, session Session, q Query, p Page, items []proto.Item, to int, clear clearFloor) {
	from := 0
	older := p.hasMore
	if p.hasMore {
		if len(items) == 0 {
			return
		}
		from = items[0].Seq - 1
		if from < 0 {
			from = 0
		}
	}
	next := &entry{
		key: key, history: p.span.history, rev: session.rev, clear: clear,
		items: items, coveredFrom: from, coveredTo: to, older: older || from > 0, atEnd: true,
		folded: q.foldWork, foldTurns: q.turns, foldLimit: limitOf(q),
		tailBranches: cloneBranches(p.tailBranches), committedToSeq: cloneInt(p.committedToSeq),
		imagesLazy: !imagesComplete(items),
	}
	if p.committedToSeq != nil {
		next.projectionFrontier, next.projectionFrontierSet = *p.committedToSeq, true
	}
	if e := c.entries[key]; e != nil {
		if e.history != next.history || e.rev != next.rev || !e.clear.same(next.clear) {
			c.deleteLocked(key)
		} else if e.folded != next.folded {
			// Folded and unfolded items cannot be mixed; keep whichever answer is newer.
			if e.coveredTo > next.coveredTo {
				return
			}
			c.deleteLocked(key)
		} else if e.coveredTo > next.coveredTo {
			if e.folded {
				return
			}
			// A push advanced the cache while this read was in flight: keep the newer tail and refresh
			// the items this page covers.
			if p.hasMore && next.coveredFrom > e.coveredTo {
				return
			}
			e.items = mergeItems(e.items, items, next.coveredTo)
			if p.hasMore && next.coveredFrom < e.coveredFrom {
				e.coveredFrom = next.coveredFrom
			}
			e.older = e.older || older
			sortItems(e.items)
			c.insertLocked(e)
			return
		} else if e.coveredTo >= next.coveredFrom {
			// Overlapping coverage: keep the older cached items the new page did not carry and extend.
			// Folded responses are authoritative for their exact window; replacing them avoids mixing
			// windows folded for different pages.
			if !e.folded && e.coveredFrom < next.coveredFrom {
				olderItems := make([]proto.Item, 0)
				for _, it := range e.items {
					if it.Seq <= next.coveredFrom {
						olderItems = append(olderItems, it)
					}
				}
				next.items = mergeItems(olderItems, items, next.coveredTo)
				next.coveredFrom = e.coveredFrom
				next.older = e.older
			}
		}
	}
	c.insertLocked(next)
}

func unreplacedFrontier(e *entry) int {
	if e.projectionFrontierSet {
		return e.projectionFrontier
	}
	if e.committedToSeq != nil {
		return *e.committedToSeq
	}
	return 0
}

// startAfterReread decides whether a nonempty after_seq response can reread the projected tail from the
// cache-owned unreplaced frontier (or continues an unfinished anchored reread). It returns the floor above which
// superseded projected items must be dropped and the original reread base retained across capped pages. stop
// reports a response that must leave the cached state unchanged: a complete answer ending below the cached tip,
// a request that starts above the unreplaced frontier without continuing the last capped page, or a non-reread
// response that raises the server watermark above the cache frontier (raisedWatermark then carries the new
// metadata-only watermark).
func startAfterReread(e *entry, p Page, from, to int) (reread bool, floor, base int, stop bool, raisedWatermark *int) {
	if e.committedToSeq == nil {
		return false, 0, 0, false, nil
	}
	committed := *e.committedToSeq
	frontier := unreplacedFrontier(e)
	active := e.rereadThrough != nil
	if active || frontier < committed {
		if from > frontier && (e.rereadThrough == nil || from > *e.rereadThrough) {
			return false, 0, 0, true, nil
		}
		if !p.moreAfter && to < max(e.coveredTo, committed) {
			return false, 0, 0, true, nil
		}
		if len(p.items) == 0 {
			return false, 0, 0, false, nil
		}
		if active {
			base = e.rereadFloor
		} else {
			base = frontier
		}
		return true, max(base, from), base, false, nil
	}
	if from > committed {
		if p.committedToSeq != nil && *p.committedToSeq > frontier && from > frontier {
			// A non-reread page may report a newer server watermark, but the cache's unreplaced projection
			// frontier stays where it was and its uncropped rows are not merged.
			return false, 0, 0, true, p.committedToSeq
		}
		return false, 0, 0, false, nil
	}
	if !p.moreAfter && to < max(e.coveredTo, committed) {
		return false, 0, 0, true, nil
	}
	if len(p.items) == 0 {
		return false, 0, 0, false, nil
	}
	base = committed
	return true, max(base, from), base, false, nil
}

func dropProjectedTail(items []proto.Item, floor, through int) []proto.Item {
	return slices.DeleteFunc(items, func(it proto.Item) bool { return it.Seq > floor && it.Seq <= through })
}

func finishAfterReread(e *entry, p Page, reread bool, to, oldCoveredTo, base int) {
	frontier := unreplacedFrontier(e)
	if reread {
		if to > frontier {
			provenDurableTo := to
			if p.committedToSeq != nil && *p.committedToSeq < provenDurableTo {
				provenDurableTo = *p.committedToSeq
			}
			if provenDurableTo > frontier {
				frontier = provenDurableTo
			}
		}
		e.projectionFrontier, e.projectionFrontierSet = frontier, true
		if p.moreAfter {
			value := to
			e.rereadThrough = &value
			e.rereadFloor = base
		} else {
			e.rereadThrough = nil
			e.rereadFloor = 0
		}
	}
	if p.committedToSeq != nil {
		e.committedToSeq = cloneInt(p.committedToSeq)
		if !e.projectionFrontierSet {
			e.projectionFrontier, e.projectionFrontierSet = *p.committedToSeq, true
		}
	} else if reread && !p.moreAfter && to >= oldCoveredTo && (e.committedToSeq == nil || to >= *e.committedToSeq) {
		e.committedToSeq = nil
	}
	if e.committedToSeq == nil {
		e.rereadThrough = nil
		e.rereadFloor = 0
		e.projectionFrontier, e.projectionFrontierSet = 0, false
	}
}

func (c *Cache) storeAfterLocked(key Key, session Session, q Query, p Page, items []proto.Item, to int, clear clearFloor) {
	from := q.afterSeq
	atEnd := !p.moreAfter
	older := from > 0
	if e := c.entries[key]; e != nil {
		if e.history != p.span.history || e.rev != session.rev || !e.clear.same(clear) {
			c.deleteLocked(key)
		} else if e.folded {
			if len(items) == 0 {
				return
			}
			// Raw after_seq rows facing a folded entry replace it as an unfolded entry.
			c.deleteLocked(key)
		} else if from >= e.coveredFrom && from <= e.coveredTo {
			oldCoveredTo := e.coveredTo
			reread, floor, base, stop, raised := startAfterReread(e, p, from, to)
			if stop {
				if raised != nil {
					e.committedToSeq = cloneInt(raised)
					if p.tailBranches != nil {
						e.tailBranches = cloneBranches(p.tailBranches)
					}
				}
				return
			}
			if reread {
				e.items = dropProjectedTail(e.items, floor, to)
			}
			e.items = mergeItems(e.items, items, intOf(p.span.toSeq))
			if to >= e.coveredTo {
				e.coveredTo = to
				e.atEnd = atEnd
			}
			if from < e.coveredFrom {
				e.coveredFrom = from
			}
			e.older = e.coveredFrom > 0 && (e.older || older)
			if p.tailBranches != nil {
				e.tailBranches = cloneBranches(p.tailBranches)
			}
			finishAfterReread(e, p, reread, to, oldCoveredTo, base)
			sortItems(e.items)
			c.insertLocked(e)
			return
		} else if from > e.coveredTo {
			c.deleteLocked(key)
		} else if to < e.coveredFrom {
			// A capped reread page before the cached window still advances the continuation cursor so the page
			// that later reaches the cached tail can prune superseded projections and settle the watermark.
			oldCoveredTo := e.coveredTo
			reread, _, base, stop, raised := startAfterReread(e, p, from, to)
			if stop {
				if raised != nil {
					e.committedToSeq = cloneInt(raised)
					if p.tailBranches != nil {
						e.tailBranches = cloneBranches(p.tailBranches)
					}
				}
				return
			}
			if reread {
				finishAfterReread(e, p, true, to, oldCoveredTo, base)
			}
			return
		} else {
			// The read starts before the cached window and reaches into it: absorb the newer tail.
			oldCoveredTo := e.coveredTo
			reread, floor, base, stop, raised := startAfterReread(e, p, from, to)
			if stop {
				if raised != nil {
					e.committedToSeq = cloneInt(raised)
					if p.tailBranches != nil {
						e.tailBranches = cloneBranches(p.tailBranches)
					}
				}
				return
			}
			if reread {
				e.items = dropProjectedTail(e.items, floor, to)
			}
			e.items = mergeItems(e.items, items, e.coveredTo)
			e.coveredFrom = from
			e.older = e.older || older
			if to >= e.coveredTo {
				e.coveredTo = to
				e.atEnd = atEnd
			}
			if p.tailBranches != nil {
				e.tailBranches = cloneBranches(p.tailBranches)
			}
			finishAfterReread(e, p, reread, to, oldCoveredTo, base)
			sortItems(e.items)
			c.insertLocked(e)
			return
		}
	}
	created := &entry{
		key: key, history: p.span.history, rev: session.rev, clear: clear,
		items: items, coveredFrom: from, coveredTo: to, older: older, atEnd: atEnd,
		tailBranches: cloneBranches(p.tailBranches), committedToSeq: cloneInt(p.committedToSeq),
		imagesLazy: !imagesComplete(items),
	}
	if p.committedToSeq != nil {
		created.projectionFrontier, created.projectionFrontierSet = *p.committedToSeq, true
	}
	c.insertLocked(created)
}

// ApplyPush writes a live session.items push frame through to the cache. A changed history or clear floor, a
// from_seq=0 replay, or a non-contiguous gap invalidates the old tail immediately.
func (c *Cache) ApplyPush(key Key, session Session, span Span, moreAfter bool, items []proto.Item) {
	if c == nil || session.assistant || session.deleted || span.history == "" {
		return
	}
	raw := sliceItems(items)
	to := intOf(span.toSeq)
	if span.toSeq == nil {
		if len(raw) == 0 {
			return
		}
		to = maxSeq(raw)
	}
	clear := clearOf(span.clearFloorSeq)
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[key]
	from := intOf(span.fromSeq)
	if span.fromSeq == nil && e != nil && e.history == span.history && e.clear.same(clear) {
		from = e.coveredTo
	} else if span.fromSeq == nil {
		from = 0
	}
	if e != nil {
		if e.history != span.history || !e.clear.same(clear) || from == 0 {
			c.deleteLocked(key)
			return
		}
		if e.folded {
			// Raw push rows cannot join a folded tail; drop it and seed an unfolded push tail.
			c.deleteLocked(key)
			e = nil
		} else if from > e.coveredTo {
			c.deleteLocked(key)
			e = nil
		} else if to < e.coveredFrom {
			return
		}
	}
	if e == nil {
		kept := make([]proto.Item, 0, len(raw))
		for _, it := range raw {
			if it.Seq > from && it.Seq <= to {
				kept = append(kept, it)
			}
		}
		sortItems(kept)
		c.insertLocked(&entry{
			key: key, history: span.history, rev: session.rev, clear: clear,
			items: kept, coveredFrom: from, coveredTo: to, older: from > 0, atEnd: !moreAfter,
			imagesLazy: !imagesComplete(kept),
		})
		return
	}
	newer := intOf(span.toSeq)
	if span.toSeq == nil {
		newer = to
	}
	e.items = mergeItems(e.items, raw, e.coveredTo)
	if newer > e.coveredTo {
		e.coveredTo = newer
		e.atEnd = !moreAfter
	} else if newer == e.coveredTo {
		e.atEnd = !moreAfter
	}
	if from < e.coveredFrom {
		e.coveredFrom = from
	}
	e.older = e.older || e.coveredFrom > 0
	sortItems(e.items)
	c.insertLocked(e)
}

func sliceItems(items []proto.Item) []proto.Item {
	if items == nil {
		return nil
	}
	return slices.Clone(items)
}

func serveLocked(e *entry, q Query) (Page, bool) {
	if !q.lazyImages && e.imagesLazy {
		return Page{}, false
	}
	if q.after {
		return serveAfterLocked(e, q)
	}
	return servePageLocked(e, q)
}

func entryPage(e *entry, items []proto.Item, hasMore bool, to int) Page {
	return Page{
		items: items, tailBranches: cloneBranches(e.tailBranches), committedToSeq: cloneInt(e.committedToSeq),
		hasMore: hasMore, span: Span{history: e.history, toSeq: &to, clearFloorSeq: e.clear.ptr()},
	}
}

func serveStaleLocked(e *entry, q Query) (Page, bool) {
	if p, ok := serveLocked(e, q); ok {
		return p, true
	}
	if q.after || q.foldWork || e.folded || !q.lazyImages && e.imagesLazy {
		return Page{}, false
	}
	items := cloneItems(e.items)
	if q.beforeSeq > 0 {
		items = filterBefore(items, q.beforeSeq)
	}
	to := e.coveredTo
	if q.beforeSeq > 0 {
		to = q.beforeSeq - 1
	}
	return entryPage(e, items, e.older || e.coveredFrom > 0, to), true
}

func filterBefore(items []proto.Item, before int) []proto.Item {
	out := make([]proto.Item, 0, len(items))
	for _, it := range items {
		if it.Seq < before {
			out = append(out, it)
		}
	}
	return out
}

func serveAfterLocked(e *entry, q Query) (Page, bool) {
	n := q.afterSeq
	if e.committedToSeq != nil {
		if n <= *e.committedToSeq {
			return Page{}, false
		}
		if e.rereadThrough != nil || unreplacedFrontier(e) < *e.committedToSeq {
			// An unfinished projected-tail reread or a server watermark above the cache frontier must reach
			// the authoritative source so Store can prune superseded items and settle the watermark.
			return Page{}, false
		}
	}
	if !e.atEnd {
		return Page{}, false
	}
	if n < e.coveredFrom || n > e.coveredTo {
		return Page{}, false
	}
	if e.folded {
		for _, it := range e.items {
			if it.Kind == proto.KindFold && (it.Seq > n || it.Fold != nil && it.Fold.ThroughSeq > n) {
				return Page{}, false
			}
		}
	}
	all := make([]proto.Item, 0, len(e.items))
	for _, it := range e.items {
		if it.Seq > n {
			all = append(all, it)
		}
	}
	moreAfter := false
	if len(all) > maxAfterItems {
		end := maxAfterItems
		for end < len(all) && all[end].Seq == all[end-1].Seq {
			end++
		}
		moreAfter = end < len(all)
		all = all[:end]
	}
	to := max(e.coveredTo, n)
	if moreAfter && len(all) > 0 {
		to = all[len(all)-1].Seq
	}
	from := n
	return Page{
		items: all, tailBranches: cloneBranches(e.tailBranches), committedToSeq: cloneInt(e.committedToSeq),
		hasMore: false, moreAfter: moreAfter,
		span: Span{history: e.history, fromSeq: &from, toSeq: &to, clearFloorSeq: e.clear.ptr()},
	}, true
}

func servePageLocked(e *entry, q Query) (Page, bool) {
	if !e.atEnd {
		return Page{}, false
	}
	if q.foldWork {
		if !e.folded || q.beforeSeq > 0 {
			return Page{}, false
		}
		if q.turns > 0 {
			if e.foldTurns != q.turns {
				return Page{}, false
			}
			all := e.items
			turns := min(q.turns, maxTurns)
			end := len(all)
			start, seen := end, 0
			for start > 0 && seen < turns && end-start < maxTurnsItems {
				start--
				if transcript.IsPagePrompt(all[start]) {
					seen++
				}
			}
			for start > 0 && start < len(all) && all[start].Seq == all[start-1].Seq {
				start--
			}
			if seen < turns && start == 0 && (e.older || e.coveredFrom > 0) {
				return Page{}, false
			}
			pageItems := cloneItems(all[start:end])
			hasMore := start > 0 || e.older || e.coveredFrom > 0
			return entryPage(e, pageItems, hasMore, e.coveredTo), true
		}
		if e.foldTurns > 0 || e.foldLimit != limitOf(q) {
			return Page{}, false
		}
		limit := limitOf(q)
		start := max(len(e.items)-limit, 0)
		for start > 0 && start < len(e.items) && e.items[start].Seq == e.items[start-1].Seq {
			start--
		}
		return entryPage(e, cloneItems(e.items[start:]), start > 0 || e.older || e.coveredFrom > 0, e.coveredTo), true
	}
	if e.folded {
		return Page{}, false
	}
	all := e.items
	if q.beforeSeq > 0 {
		if q.beforeSeq > e.coveredTo+1 {
			return Page{}, false
		}
		all = filterBefore(all, q.beforeSeq)
	}
	to := e.coveredTo
	if q.beforeSeq > 0 {
		to = q.beforeSeq - 1
	}
	if q.turns > 0 {
		turns := min(q.turns, maxTurns)
		end := len(all)
		start, seen := end, 0
		for start > 0 && seen < turns && end-start < maxTurnsItems {
			start--
			if transcript.IsPagePrompt(all[start]) {
				seen++
			}
		}
		for start > 0 && start < len(all) && all[start].Seq == all[start-1].Seq {
			start--
		}
		if seen < turns && start == 0 && (e.older || e.coveredFrom > 0) {
			return Page{}, false
		}
		pageItems := cloneItems(all[start:end])
		hasMore := start > 0 || e.older || e.coveredFrom > 0
		return entryPage(e, pageItems, hasMore, to), true
	}
	limit := limitOf(q)
	end := len(all)
	start := max(end-limit, 0)
	for start > 0 && all[start].Seq == all[start-1].Seq {
		start--
	}
	if end-start < limit && (e.older || e.coveredFrom > 0) {
		return Page{}, false
	}
	pageItems := cloneItems(all[start:end])
	hasMore := start > 0 || e.older || e.coveredFrom > 0
	return entryPage(e, pageItems, hasMore, to), true
}
