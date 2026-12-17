// Package codexqueue tracks Codex persistent native queues: decoding queue_*.sqlite payloads,
// matching projected queue entries for Send-now, and detecting Persona-sent queued messages
// withdrawn before entering the rollout transcript (#32509).
//
//persona:layer library
package codexqueue

import (
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	// WithdrawnKeep is how long a confirmed withdrawn queued ID stays projected on proto.Session
	// so clients that reconnect or poll shortly after deletion still clear their local bubble.
	WithdrawnKeep = 20 * time.Minute
	// WithdrawnMax bounds the number of withdrawn queued IDs attached to one session row.
	WithdrawnMax = 16
	consumedKeep = 5 * time.Minute

	SourceUnknown = 0
	SourceSQLite  = 1
	SourceWire    = 2
)

type trackedItem struct {
	home     string
	threadID string
	source   int
	seenAt   time.Time
}

type withdrawKey struct {
	sessionID   string
	clientMsgID string
}

// Candidate identifies one tracked Persona-sent queued message that vanished from an
// authoritative queue snapshot and needs asynchronous transcript + queue verification.
type Candidate struct {
	sessionID   string
	clientMsgID string
	home        string
	threadID    string
	source      int
	token       uint64
}

func (c Candidate) SessionID() string   { return c.sessionID }
func (c Candidate) ClientMsgID() string { return c.clientMsgID }
func (c Candidate) Home() string        { return c.home }
func (c Candidate) ThreadID() string    { return c.threadID }
func (c Candidate) Source() int         { return c.source }

// Withdrawals tracks Persona-sent messages queued inside Codex's native queue and records
// confirmed removals before the message ever entered the rollout transcript (#32509).
// Its zero value is ready for use.
type Withdrawals struct {
	initOnce  sync.Once
	mu        sync.Mutex
	tracked   map[string]map[string]trackedItem
	pending   map[withdrawKey]uint64
	withdrawn map[string]map[string]time.Time
	consumed  map[withdrawKey]time.Time
	seq       uint64
}

func (w *Withdrawals) init() {
	w.initOnce.Do(func() {
		w.tracked = map[string]map[string]trackedItem{}
		w.pending = map[withdrawKey]uint64{}
		w.withdrawn = map[string]map[string]time.Time{}
		w.consumed = map[withdrawKey]time.Time{}
	})
}

// NoteQueued records that a Persona-sent clientMsgID entered Codex's native queue.
func (w *Withdrawals) NoteQueued(sessionID, home, threadID, clientID string, source int, now time.Time) {
	if sessionID == "" || clientID == "" {
		return
	}
	w.init()
	w.mu.Lock()
	defer w.mu.Unlock()
	key := withdrawKey{sessionID: sessionID, clientMsgID: clientID}
	delete(w.consumed, key)
	delete(w.pending, key)
	if bySession := w.withdrawn[sessionID]; bySession != nil {
		delete(bySession, clientID)
		if len(bySession) == 0 {
			delete(w.withdrawn, sessionID)
		}
	}
	bySession := w.tracked[sessionID]
	if bySession == nil {
		bySession = map[string]trackedItem{}
		w.tracked[sessionID] = bySession
	}
	cur := bySession[clientID]
	if home != "" {
		cur.home = home
	}
	if threadID != "" {
		cur.threadID = threadID
	}
	if source != SourceUnknown {
		cur.source = source
	}
	cur.seenAt = now
	bySession[clientID] = cur
}

// MarkConsumed notes that a queued item was steered into the active turn via Send-now and is
// about to be deleted from the persistent queue, so its removal is never flagged withdrawn.
func (w *Withdrawals) MarkConsumed(sessionID, clientID string, now time.Time) {
	if sessionID == "" || clientID == "" {
		return
	}
	w.init()
	w.mu.Lock()
	defer w.mu.Unlock()
	key := withdrawKey{sessionID: sessionID, clientMsgID: clientID}
	delete(w.pending, key)
	if bySession := w.tracked[sessionID]; bySession != nil {
		delete(bySession, clientID)
		if len(bySession) == 0 {
			delete(w.tracked, sessionID)
		}
	}
	w.consumed[key] = now
	for k, at := range w.consumed {
		if now.Sub(at) > consumedKeep {
			delete(w.consumed, k)
		}
	}
}

// MarkWithdrawn records a confirmed removal of an unmatched queued message and reports whether
// it was newly recorded.
func (w *Withdrawals) MarkWithdrawn(sessionID, clientID string, now time.Time) bool {
	if sessionID == "" || clientID == "" {
		return false
	}
	w.init()
	w.mu.Lock()
	defer w.mu.Unlock()
	key := withdrawKey{sessionID: sessionID, clientMsgID: clientID}
	delete(w.pending, key)
	if bySession := w.tracked[sessionID]; bySession != nil {
		delete(bySession, clientID)
		if len(bySession) == 0 {
			delete(w.tracked, sessionID)
		}
	}
	bySession := w.withdrawn[sessionID]
	if bySession == nil {
		bySession = map[string]time.Time{}
		w.withdrawn[sessionID] = bySession
	}
	_, existed := bySession[clientID]
	if !existed {
		bySession[clientID] = now
	}
	pruneWithdrawnMap(bySession, now)
	return !existed
}

// DropTracking stops tracking clientID for sessionID without marking it withdrawn.
func (w *Withdrawals) DropTracking(sessionID, clientID string) {
	if sessionID == "" || clientID == "" {
		return
	}
	w.init()
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.pending, withdrawKey{sessionID: sessionID, clientMsgID: clientID})
	if bySession := w.tracked[sessionID]; bySession != nil {
		delete(bySession, clientID)
		if len(bySession) == 0 {
			delete(w.tracked, sessionID)
		}
	}
}

// ClearWithdrawn drops any tracked or withdrawn record for clientID after a late transcript
// match self-repairs a premature withdrawal, reporting whether a withdrawn entry was removed.
func (w *Withdrawals) ClearWithdrawn(sessionID, clientID string) bool {
	if sessionID == "" || clientID == "" {
		return false
	}
	w.init()
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.pending, withdrawKey{sessionID: sessionID, clientMsgID: clientID})
	if bySession := w.tracked[sessionID]; bySession != nil {
		delete(bySession, clientID)
		if len(bySession) == 0 {
			delete(w.tracked, sessionID)
		}
	}
	bySession := w.withdrawn[sessionID]
	if bySession == nil {
		return false
	}
	if _, existed := bySession[clientID]; !existed {
		return false
	}
	delete(bySession, clientID)
	if len(bySession) == 0 {
		delete(w.withdrawn, sessionID)
	}
	return true
}

// ObserveSnapshot reconciles an authoritative snapshot of client_msg_ids currently in Codex's
// persistent queue for one session and returns any tracked Persona-sent candidates that vanished
// and need departure verification.
func (w *Withdrawals) ObserveSnapshot(
	sessionID, home, threadID string,
	clientIDs []string,
	source int,
	authoritative bool,
	now time.Time,
	maxTrackAge time.Duration,
	hasExpected func(sessionID, clientID string) bool,
) []Candidate {
	if sessionID == "" {
		return nil
	}
	present := make(map[string]struct{}, len(clientIDs))
	for _, cid := range clientIDs {
		if cid = strings.TrimSpace(cid); cid != "" {
			present[cid] = struct{}{}
		}
	}

	w.init()
	w.mu.Lock()
	defer w.mu.Unlock()
	for k, at := range w.consumed {
		if now.Sub(at) > consumedKeep {
			delete(w.consumed, k)
		}
	}
	bySession := w.tracked[sessionID]
	for cid := range present {
		// Track items we already noted via Persona send or that Persona still expects via echoes
		// (covering node restarts where sent_messages.echo was restored from the hub). Never
		// track arbitrary messages typed directly inside Codex App.
		_, alreadyTracked := bySession[cid]
		if !alreadyTracked && (hasExpected == nil || !hasExpected(sessionID, cid)) {
			continue
		}
		key := withdrawKey{sessionID: sessionID, clientMsgID: cid}
		delete(w.pending, key)
		if withdrawn := w.withdrawn[sessionID]; withdrawn != nil {
			delete(withdrawn, cid)
			if len(withdrawn) == 0 {
				delete(w.withdrawn, sessionID)
			}
		}
		if bySession == nil {
			bySession = map[string]trackedItem{}
			w.tracked[sessionID] = bySession
		}
		cur := bySession[cid]
		if home != "" {
			cur.home = home
		}
		if threadID != "" {
			cur.threadID = threadID
		}
		if source != SourceUnknown && (cur.source == SourceUnknown || cur.source == source) {
			cur.source = source
		}
		cur.seenAt = now
		bySession[cid] = cur
	}

	var verify []Candidate
	if authoritative && len(bySession) > 0 {
		for cid, item := range bySession {
			if _, ok := present[cid]; ok {
				continue
			}
			key := withdrawKey{sessionID: sessionID, clientMsgID: cid}
			if _, consumed := w.consumed[key]; consumed || (maxTrackAge > 0 && now.Sub(item.seenAt) > maxTrackAge) {
				delete(bySession, cid)
				delete(w.pending, key)
				continue
			}
			// A wire-queued item belongs to a live app-server queue; do not trigger a departure
			// check solely from an unrelated SQLite snapshot while that wire owner is active.
			if item.source == SourceWire && source == SourceSQLite {
				continue
			}
			if _, running := w.pending[key]; running {
				continue
			}
			w.seq++
			token := w.seq
			w.pending[key] = token
			candHome := item.home
			if candHome == "" {
				candHome = home
			}
			candThread := item.threadID
			if candThread == "" {
				candThread = threadID
			}
			candSource := item.source
			if candSource == SourceUnknown {
				candSource = source
			}
			verify = append(verify, Candidate{
				sessionID:   sessionID,
				clientMsgID: cid,
				home:        candHome,
				threadID:    candThread,
				source:      candSource,
				token:       token,
			})
		}
		if len(bySession) == 0 {
			delete(w.tracked, sessionID)
		}
	}
	return verify
}

func (w *Withdrawals) isPending(key withdrawKey, token uint64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.pending[key] == token
}

func (w *Withdrawals) clearPending(key withdrawKey, token uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.pending[key] == token {
		delete(w.pending, key)
	}
}

// VerifyDeparture waits across looks, refreshes the rollout transcript, and confirms the
// candidate is absent from both transcript and queue before calling onWithdraw.
func (w *Withdrawals) VerifyDeparture(
	cand Candidate,
	looks []time.Duration,
	checkTranscript func(sessionID, clientID string) (inTranscript, alreadyWithdrawn, readable bool),
	checkQueue func(cand Candidate) (inQueue, readable bool),
	hasMatchedLine func(sessionID, clientID string) bool,
	onWithdraw func(sessionID, clientID string),
) {
	w.init()
	key := withdrawKey{sessionID: cand.sessionID, clientMsgID: cand.clientMsgID}
	defer w.clearPending(key, cand.token)

	if len(looks) == 0 {
		looks = []time.Duration{0}
	}
	for i, wait := range looks {
		if wait > 0 {
			timer := time.NewTimer(wait)
			<-timer.C
		}
		if !w.isPending(key, cand.token) {
			return
		}
		inTranscript, alreadyWithdrawn, transcriptReadable := checkTranscript(cand.sessionID, cand.clientMsgID)
		if inTranscript || alreadyWithdrawn {
			w.DropTracking(cand.sessionID, cand.clientMsgID)
			return
		}
		if i < len(looks)-1 {
			continue
		}
		if !transcriptReadable {
			return
		}
		inQueue, queueReadable := checkQueue(cand)
		if !queueReadable || inQueue {
			return
		}
		if !w.isPending(key, cand.token) {
			return
		}
		if hasMatchedLine != nil && hasMatchedLine(cand.sessionID, cand.clientMsgID) {
			w.DropTracking(cand.sessionID, cand.clientMsgID)
			return
		}
		onWithdraw(cand.sessionID, cand.clientMsgID)
	}
}

// MergeWithdrawn combines in-memory withdrawal verdicts with echo-restored withdrawals for
// sessionID, drops any ID that later matched a transcript line, and returns the newest-capped
// slice ordered chronologically.
func (w *Withdrawals) MergeWithdrawn(
	sessionID string,
	echoWithdrawn map[string]time.Time,
	hasMatchedLine func(sessionID, clientID string) bool,
	now time.Time,
) []wireids.ClientMsgID {
	if sessionID == "" {
		return nil
	}
	merged := make(map[string]time.Time, len(echoWithdrawn))
	for cid, at := range echoWithdrawn {
		if now.Sub(at) > WithdrawnKeep {
			continue
		}
		if hasMatchedLine != nil && hasMatchedLine(sessionID, cid) {
			continue
		}
		merged[cid] = at
	}
	w.init()
	w.mu.Lock()
	if bySession := w.withdrawn[sessionID]; len(bySession) > 0 {
		pruneWithdrawnMap(bySession, now)
		for cid, at := range bySession {
			if hasMatchedLine != nil && hasMatchedLine(sessionID, cid) {
				delete(bySession, cid)
				continue
			}
			if prev, exists := merged[cid]; !exists || at.After(prev) {
				merged[cid] = at
			}
		}
		if len(bySession) == 0 {
			delete(w.withdrawn, sessionID)
		}
	}
	w.mu.Unlock()

	if len(merged) == 0 {
		return nil
	}
	type entry struct {
		id string
		at time.Time
	}
	list := make([]entry, 0, len(merged))
	for id, at := range merged {
		list = append(list, entry{id: id, at: at})
	}
	sort.SliceStable(list, func(i, j int) bool {
		if !list[i].at.Equal(list[j].at) {
			return list[i].at.Before(list[j].at)
		}
		return list[i].id < list[j].id
	})
	if len(list) > WithdrawnMax {
		list = list[len(list)-WithdrawnMax:]
	}
	out := make([]wireids.ClientMsgID, len(list))
	for i, e := range list {
		out[i] = wireids.ClientMsgID(e.id)
	}
	return out
}

func pruneWithdrawnMap(m map[string]time.Time, now time.Time) {
	for cid, at := range m {
		if now.Sub(at) > WithdrawnKeep {
			delete(m, cid)
		}
	}
	if len(m) <= WithdrawnMax {
		return
	}
	type entry struct {
		id string
		at time.Time
	}
	list := make([]entry, 0, len(m))
	for id, at := range m {
		list = append(list, entry{id: id, at: at})
	}
	sort.SliceStable(list, func(i, j int) bool {
		if !list[i].at.Equal(list[j].at) {
			return list[i].at.Before(list[j].at)
		}
		return list[i].id < list[j].id
	})
	for _, drop := range list[:len(list)-WithdrawnMax] {
		delete(m, drop.id)
	}
}
