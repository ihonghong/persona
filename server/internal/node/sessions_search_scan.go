package node

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/chatsearch/searchtext"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/sessionsearch"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
)

// searchCandidate is one Agent session sessions.search's scan may read, ordered newest first by mtime (the newest
// file's modification time: for a continued Codex thread, its newest segment's). path is what n.transcriptFile
// reads through (the same file session.items opens); olderCodexSegments are an earlier physical rollout of the
// same logical thread (rolloutSegments, codex.go), newest of the rest first, searched only for their own hits
// ("segment": "older", docs/plans/plan-session-search.md "A continued Codex thread is one session").
type searchCandidate struct {
	id, harness, cwd, title string
	mtime                   time.Time
	path                    string
	olderCodexSegments      []string
}

// searchCandidateCache remembers, by a Claude transcript's path, size and modification time, the id, title, cwd
// and eligibility a previous sessions.search scan already worked out for it (claudeCandidateAllowed,
// claudeAgentEligible, agent_session_eligible.go), so a search run again soon after, with most of the node's
// transcripts unchanged, does not repeat that work for every one of them. It is pure process memory: nothing here
// is written to disk, and an entry for a path that changed size or mtime is simply replaced, never read stale.
var searchCandidateCacheState = struct {
	mu     sync.Mutex
	byPath map[string]searchCandidateCacheEntry
}{byPath: map[string]searchCandidateCacheEntry{}}

type searchCandidateCacheEntry struct {
	size           int64
	mtime          time.Time
	id, title, cwd string
	eligible       bool
}

func searchCandidateCacheGet(path string, st os.FileInfo) (searchCandidateCacheEntry, bool) {
	searchCandidateCacheState.mu.Lock()
	defer searchCandidateCacheState.mu.Unlock()
	e, ok := searchCandidateCacheState.byPath[path]
	if !ok || e.size != st.Size() || !e.mtime.Equal(st.ModTime()) {
		return searchCandidateCacheEntry{}, false
	}
	return e, true
}

func searchCandidateCachePut(path string, st os.FileInfo, e searchCandidateCacheEntry) {
	e.size, e.mtime = st.Size(), st.ModTime()
	searchCandidateCacheState.mu.Lock()
	searchCandidateCacheState.byPath[path] = e
	searchCandidateCacheState.mu.Unlock()
}

// searchClaudeCandidates lists every Claude transcript this node would ever consider its own Agent work
// (agent_session_eligible.go's claudeCandidateAllowed and claudeAgentEligible, exactly as scanOffline applies
// them: assistant conversations, the health space, meeting rooms, other platforms' runs, one-shot `claude -p`
// runs, launcher health checks, out-of-scope and blocked directories are never candidates), without
// scanOffline's 7-day window or small-file grace: content search reaches further back than the list does.
func (n *Node) searchClaudeCandidates(ctx context.Context) []searchCandidate {
	files := n.globProjects("*", "*.jsonl")
	keep := n.keptSessions()
	n.mu.Lock()
	forked := maps.Clone(n.forked)
	n.mu.Unlock()
	unlisted := n.runtimes.unlistedTranscripts()
	desktop := readClaudeDesktopIndex(n.home)
	elig := n.newEligCtx(keep, forked, unlisted, desktop)
	var out []searchCandidate
	seen := map[string]bool{}
	for _, p := range files {
		if err := ctx.Err(); err != nil { // the budget/supersede deadline bounds discovery too, not just the hit search below
			break
		}
		id := strings.TrimSuffix(filepath.Base(p), ".jsonl")
		if !validID(id) || n.isRoundFork(id) || seen[id] {
			continue
		}
		st, err := os.Stat(p)
		if err != nil {
			continue
		}
		if cached, ok := searchCandidateCacheGet(p, st); ok {
			seen[id] = true
			if cached.eligible {
				out = append(out, searchCandidate{id: id, harness: "claude", cwd: cached.cwd, title: cached.title, mtime: st.ModTime(), path: p})
			}
			continue
		}
		inDesktop := desktop.Listed(id)
		base := filepath.Base(filepath.Dir(p))
		assistant, ok := n.claudeCandidateAllowed(elig, id, base, p, st, inDesktop)
		title, cwd, eligible := "", "", false
		if ok && !assistant { // assistant_search already covers the assistant's own conversations (the plan's "Which sessions")
			m := n.metaQuick(p, st)
			title, cwd, eligible = n.claudeAgentEligible(elig, id, p, st, m, assistant, inDesktop)
		}
		searchCandidateCachePut(p, st, searchCandidateCacheEntry{id: id, title: title, cwd: cwd, eligible: eligible})
		seen[id] = true
		if eligible {
			n.setPath(id, p)
			out = append(out, searchCandidate{id: id, harness: "claude", cwd: cwd, title: title, mtime: st.ModTime(), path: p})
		}
	}
	return out
}

// searchCodexCandidates lists every Codex (and compatible CLI) rollout thread this node would consider its own
// Agent work (codexAgentEligible), one candidate per logical thread at its newest segment, with any older
// continuation segments of the same thread kept for a search of their own (searchCandidate.olderCodexSegments).
func (n *Node) searchCodexCandidates(ctx context.Context) []searchCandidate {
	keep := n.keptSessions()
	var out []searchCandidate
	for _, home := range n.codexInventory().Homes {
		if err := ctx.Err(); err != nil {
			break
		}
		canonical, legacy := n.codexSearchHome(home)
		if canonical == "" {
			continue
		}
		segs := rolloutSegments(home)
		order := make([]string, 0, len(segs))
		byID := map[string][]codexRollout{}
		for _, s := range segs {
			if _, ok := byID[s.id]; !ok {
				order = append(order, s.id)
			}
			byID[s.id] = append(byID[s.id], s)
		}
		for _, id := range order {
			if err := ctx.Err(); err != nil {
				break
			}
			list := byID[id]
			newest := list[0]
			if !validID(id) {
				continue
			}
			sid := codexSourceID(canonical, id, legacy) // the session id the node lists the thread under
			if !n.codexAgentEligible(sid, newest.path, newest.cwd, keep) {
				continue
			}
			var older []string
			for _, s := range list[1:] {
				older = append(older, s.path)
			}
			out = append(out, searchCandidate{id: sid, harness: "codex", cwd: newest.cwd, mtime: newest.mtime, path: newest.path, olderCodexSegments: older})
		}
	}
	return out
}

// searchCodexAppCandidates lists every Codex App chat with no rollout this node would consider its own Agent
// work, across every Codex home it reads.
func (n *Node) searchCodexAppCandidates(ctx context.Context) []searchCandidate {
	keep := n.keptSessions()
	var out []searchCandidate
	for _, home := range n.codexInventory().Homes {
		if err := ctx.Err(); err != nil {
			break
		}
		for _, c := range n.codexAppSearchCandidates(home, keep) {
			out = append(out, searchCandidate{id: c.id, harness: "codex_app", cwd: c.cwd, title: c.title, mtime: c.updated, path: c.path})
		}
	}
	return out
}

// searchCandidates is every candidate this node would search, newest first, from every source
// (searchClaudeCandidates, searchCodexCandidates, searchCodexAppCandidates): the order the scan reads them in. ctx
// bounds discovery itself, not just the hit search that follows it — a node with a huge number of transcripts must
// not blow through the whole budget before ever searching one.
func (n *Node) searchCandidates(ctx context.Context) []searchCandidate {
	var out []searchCandidate
	out = append(out, n.searchClaudeCandidates(ctx)...)
	out = append(out, n.searchCodexCandidates(ctx)...)
	out = append(out, n.searchCodexAppCandidates(ctx)...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].mtime.After(out[j].mtime) })
	return out
}

// searchCandidateMatchesFilters reports whether c passes the request's project, harness and since filters. project
// matches as a case-folded substring of the session's working directory (a convenience filter; the manager's own
// `project:` operator, docs/plans/plan-session-search.md section 3, is a later PR's concern, not this node's).
func searchCandidateMatchesFilters(c searchCandidate, project, harness string, since time.Time) bool {
	if harness != "" && c.harness != harness {
		return false
	}
	if project != "" && !strings.Contains(strings.ToLower(c.cwd), strings.ToLower(project)) {
		return false
	}
	if !since.IsZero() && c.mtime.Before(since) {
		return false
	}
	return true
}

// sessionsSearchScan is sessions.search's only backend today ("scan", docs/plans/plan-session-search.md section
// 2): ctx carries the request's budget and this node's single-flight cancellation (sessions_search.go); words are
// the already-folded query (searchtext.Words). It returns at most limit sessions with hits, newest hit first,
// each capped to searchMaxHitsPerSession hits and the whole answer to searchResultCap bytes of snippet text.
func (n *Node) sessionsSearchScan(ctx context.Context, words []string, p devicewire.SessionsSearchParams, limit int) devicewire.SessionsSearchReply {
	reply := devicewire.SessionsSearchReply{Backend: "scan"}
	candidates := n.searchCandidates(ctx)
	if ctx.Err() != nil {
		reply.Partial = true // discovery itself ran out of budget before any candidate (possibly before any at all) was searched
	}
	usedBytes := 0
	pf := sessionsearch.NewPrefilter(words)
	for i := range candidates {
		c := candidates[i]
		if err := ctx.Err(); err != nil {
			reply.Partial = true
			break
		}
		if !searchCandidateMatchesFilters(c, p.Project, p.Harness, p.Since) {
			continue
		}
		if c.harness == "codex_app" {
			path, skip, ok := n.codexAppSearchFile(ctx, c.id)
			if skip {
				continue
			}
			if !ok || ctx.Err() != nil { // not searched, which is not the same as nothing found: say so
				reply.Uncovered = addUncovered(reply.Uncovered, "codex_app")
				continue
			}
			c.path = path
		}
		sess, hitBytes, sessionPartial, ok := n.searchCandidateHits(ctx, c, words, pf, p.IncludeTools)
		reply.Partial = reply.Partial || sessionPartial // a session's own search cut short still makes the whole answer partial
		reply.SearchedBackTo = c.mtime
		if !ok {
			continue
		}
		if usedBytes+hitBytes > searchResultCap {
			reply.More = true
			break
		}
		usedBytes += hitBytes
		sess.Partial = sess.Partial || sessionPartial
		reply.Sessions = append(reply.Sessions, sess)
		if len(reply.Sessions) >= limit {
			if i+1 < len(candidates) {
				reply.More = true
			}
			break
		}
	}
	return reply
}

func addUncovered(m map[string]int, program string) map[string]int {
	if m == nil {
		m = map[string]int{}
	}
	m[program]++
	return m
}

// searchCandidateHits searches one candidate's newest file, and (for a continued Codex thread) its older
// segments, for words; ok is false when it has no hit to show at all. hitBytes is the total snippet length added
// (the caller's own size cap, sessions_search.go), and partial is true when ctx ended before every older segment
// of a continued Codex thread was searched.
func (n *Node) searchCandidateHits(ctx context.Context, c searchCandidate, words []string, pf *sessionsearch.Prefilter, includeTools bool) (sess devicewire.SearchSession, hitBytes int, partial bool, ok bool) {
	sess = devicewire.SearchSession{SessionID: wireids.SessionID(c.id), Harness: c.harness, Cwd: c.cwd, Title: c.title, UpdatedAt: c.mtime}
	moreHits := 0
	if c.path != "" {
		if sessionsearch.FileMayMatch(ctx, c.path, pf) {
			f, items, err := n.searchTranscript(c.id, c.path)
			if err == nil {
				hits, more, n := searchItemsForHits(f, items, words, includeTools, searchMaxHitsPerSession-len(sess.Hits))
				sess.Hits = append(sess.Hits, hits...)
				moreHits += more
				hitBytes += n
			}
		} else if ctx.Err() != nil {
			return devicewire.SearchSession{}, 0, true, false
		}
	}
	for _, old := range c.olderCodexSegments {
		if err := ctx.Err(); err != nil {
			partial = true
			break
		}
		if len(sess.Hits) >= searchMaxHitsPerSession {
			break
		}
		if !sessionsearch.FileMayMatch(ctx, old, pf) {
			if ctx.Err() != nil {
				partial = true
				break
			}
			continue
		}
		of := transcript.NewFile(old)
		items, err := of.Refresh() // a file of its own, read once: every line it has
		if err != nil {
			continue
		}
		hits, more, n := searchItemsForHits(of, items, words, includeTools, searchMaxHitsPerSession-len(sess.Hits))
		for i := range hits {
			hits[i].ItemID, hits[i].Seq, hits[i].Segment = "", 0, "older"
		}
		sess.Hits = append(sess.Hits, hits...)
		moreHits += more
		hitBytes += n
	}
	sess.MoreHits = moreHits
	if len(sess.Hits) == 0 {
		return devicewire.SearchSession{}, 0, partial, false
	}
	return sess, hitBytes, partial, true
}

// searchTranscript opens path afresh for one search, never through the node's shared transcript.File
// (n.transcriptFile): that file's Refresh hands out only the lines appended since its last read, so a second search,
// or a search of a session someone has open, saw almost nothing; and its new lines are the live watch's to push
// (session_watch.go), which a search reading them first would have kept from the people watching. A rewind the node
// keeps for the session (applyPersistedRewind) is applied to this copy alone, so what is searched is what
// session.items shows. items are the visible items read.
func (n *Node) searchTranscript(id, path string) (*transcript.File, []proto.Item, error) {
	f := transcript.NewFile(path)
	if _, _, err := f.RefreshSpan(); err != nil {
		return nil, nil, err
	}
	if n.state != nil {
		if st, ok := n.state.get(id); ok && st.PendingRewindCutUUID != "" {
			f.RewoundAt(st.PendingRewindCutUUID)
		}
	}
	items, _ := f.LoadedItems()
	return f, items, nil
}

// searchItemsForHits matches words against items, the visible items read from f (newest first), through
// sessionsearch.ItemText and sessionsearch.HitFor (sessions_search_snippet.go): a candidate item whose text was cut
// (proto.Item.FullSize) is read whole with f.Full before it is matched, redacted or clipped, and dropped with no hit
// at all if that fails (the line changed since the page was read). It returns at most max hits, how many further
// matching items it found beyond that, and the total byte length of the snippets returned.
func searchItemsForHits(f *transcript.File, items []proto.Item, words []string, includeTools bool, max int) (hits []devicewire.SearchHit, more, totalBytes int) {
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		text, role, ok := sessionsearch.ItemText(it, includeTools)
		if !ok {
			continue
		}
		if !searchtext.Matches(text, words) {
			continue
		}
		if it.FullSize > 0 {
			full, err := f.Full(it.ID)
			if err != nil {
				continue // the line changed since the page copy was read: no hit, never a stale one
			}
			text, role, ok = sessionsearch.ItemText(full, includeTools)
			if !ok || !searchtext.Matches(text, words) {
				continue
			}
		}
		if len(hits) >= max {
			more++
			continue
		}
		snippet, ranges, ok := sessionsearch.HitFor(text, words)
		if !ok {
			continue
		}
		hits = append(hits, devicewire.SearchHit{ItemID: devicewire.SearchItemID(it.ID), Seq: it.Seq, Role: devicewire.SearchHitRole(role), TS: it.TS, Snippet: snippet, Ranges: ranges})
		totalBytes += len(snippet)
	}
	return hits, more, totalBytes
}
