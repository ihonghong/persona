package node

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/wireids"
)

var codexNativeQueueCache codexqueue.NativeCache

// codexNativeQueueQuery is indirected so tests can verify cache hits without spawning sqlite3.
var codexNativeQueueQuery = querySQLite

// codexQueueWithdrawLooks controls transcript re-checks after a tracked queued item disappears
// from Codex's native queue before declaring it withdrawn (#32509). Tests may shorten this.
var codexQueueWithdrawLooks = []time.Duration{400 * time.Millisecond, 1200 * time.Millisecond}

// codexNativeQueue reads per-thread queued display texts from queue_*.sqlite, cached by DB+WAL stamp.
func codexNativeQueue(home string) (map[string][]string, error) {
	return codexNativeQueueIn(home, nil)
}

func codexNativeQueueIn(home string, pass *codexListPass) (map[string][]string, error) {
	texts, _, _, err := codexNativeQueueItemsIn(home, pass)
	return texts, err
}

func codexNativeQueueItems(home string) (texts map[string][]string, clientIDs map[string][]string, hasDB bool, err error) {
	return codexNativeQueueItemsIn(home, nil)
}

func codexNativeQueueItemsIn(home string, pass *codexListPass) (texts map[string][]string, clientIDs map[string][]string, hasDB bool, err error) {
	var db string
	if pass != nil {
		if names, err := pass.dirNames(home); err == nil {
			db = nodekit.PickLatestCodexQueueDB(home, names)
		}
	} else {
		db = codexqueue.LatestDB(home)
	}
	return codexNativeQueueCache.ReadDB(home, db, codexAppDBRefresh, func(db string) string {
		return db + ";" + fileStamp(db) + fileStamp(db+"-wal") + codexSQLiteStamp()
	}, codexNativeQueueQuery)
}

func (n *Node) codexSessionIDFor(home, threadID string) string {
	if n == nil || threadID == "" {
		return ""
	}
	if r := n.codices; r != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		for id, src := range r.threads {
			if src.thread == threadID && (home == "" || src.home == home) {
				return id
			}
		}
		if home != "" {
			return codexSourceID(home, threadID, r.config.LegacyHome)
		}
	}
	return threadID
}

func (n *Node) noteCodexQueued(sessionID, home, threadID, clientID string, source int) {
	if n == nil {
		return
	}
	n.codexWithdrawals.NoteQueued(sessionID, home, threadID, clientID, source, time.Now())
}

func (n *Node) markCodexQueuedConsumed(sessionID, clientID string) {
	if n == nil {
		return
	}
	n.codexWithdrawals.MarkConsumed(sessionID, clientID, time.Now())
}

func (n *Node) markCodexQueuedWithdrawn(sessionID, clientID string) bool {
	if n == nil || sessionID == "" || clientID == "" {
		return false
	}
	now := time.Now()
	rec, marked, matchedLine := n.echoes.markQueuedWithdrawn(sessionID, clientID, now)
	if matchedLine {
		n.codexWithdrawals.DropTracking(sessionID, clientID)
		return false
	}
	if marked {
		n.notifyEcho(rec)
	}
	changed := n.codexWithdrawals.MarkWithdrawn(sessionID, clientID, now) || marked
	if changed {
		n.notifySessionsSoon()
	}
	return changed
}

func (n *Node) observeCodexQueueSnapshot(sessionID, home, threadID string, clientIDs []string, source int, authoritative bool) {
	if n == nil || sessionID == "" {
		return
	}
	cands := n.codexWithdrawals.ObserveSnapshot(sessionID, home, threadID, clientIDs, source, authoritative, time.Now(), echoWithin, n.echoes.hasExpected)
	for _, cand := range cands {
		go n.codexWithdrawals.VerifyDeparture(
			cand,
			codexQueueWithdrawLooks,
			n.codexQueuedItemInTranscript,
			n.codexQueuedItemStillQueued,
			n.echoMatchedLine,
			func(sid, cid string) { n.markCodexQueuedWithdrawn(sid, cid) },
		)
	}
}

func (n *Node) echoMatchedLine(sessionID, clientID string) bool {
	rec, ok := n.echoes.record(sessionID, clientID)
	return ok && rec.Line != ""
}

func (n *Node) codexQueuedItemInTranscript(sessionID, clientID string) (inTranscript, alreadyWithdrawn, readable bool) {
	fromEcho := func() (inT, withdrawn, decided bool) {
		if rec, ok := n.echoes.record(sessionID, clientID); ok {
			if rec.Line != "" {
				return true, false, true
			}
			if !rec.Withdrawn.IsZero() {
				return false, true, true
			}
		}
		return false, false, false
	}
	if inT, w, ok := fromEcho(); ok {
		return inT, w, true
	}
	f, err := n.file(sessionID)
	if err != nil || f == nil || n.refresh(sessionID, f) != nil {
		return false, false, false
	}
	n.echoed(sessionID, f, nil)
	if inT, w, ok := fromEcho(); ok {
		return inT, w, true
	}
	loaded, _ := f.LoadedItems()
	for _, it := range loaded {
		if it.ClientMsgID != "" && strings.EqualFold(it.ClientMsgID, clientID) {
			return true, false, true
		}
	}
	return false, false, true
}

func (n *Node) codexQueuedItemStillQueued(cand codexqueue.Candidate) (inQueue, readable bool) {
	if cand.Source() == codexqueue.SourceWire {
		if c, t, err := n.codexOwner(cand.SessionID()); err == nil && c != nil && c.wire != nil && t.id != "" {
			_, clientIDs, err := listCodexQueueSnapshot(c, t.id)
			if err != nil {
				return false, false
			}
			return codexqueue.ContainsClientID(clientIDs, cand.ClientMsgID()), true
		}
	}
	if cand.Home() != "" && cand.ThreadID() != "" {
		_, clientIDs, hasDB, err := codexNativeQueueItems(cand.Home())
		if err != nil || !hasDB {
			return false, false
		}
		return codexqueue.ContainsClientID(clientIDs[cand.ThreadID()], cand.ClientMsgID()), true
	}
	return false, false
}

func (n *Node) withdrawnQueuedIDs(sessionID string) []wireids.ClientMsgID {
	if n == nil || sessionID == "" {
		return nil
	}
	now := time.Now()
	return n.codexWithdrawals.MergeWithdrawn(
		sessionID,
		n.echoes.withdrawnQueuedMap(sessionID, now, codexqueue.WithdrawnKeep),
		n.echoMatchedLine,
		now,
	)
}
