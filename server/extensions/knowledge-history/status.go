package kbhistory

import (
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

// ---- the log and the status ----

func (d *historyDriver) log(l logLine) {
	if l.At.IsZero() {
		l.At = d.now()
	}
	if l.Source == "" {
		l.Source = d.source
	}
	l.historyReason = l.historyReason.logged()
	if err := appendLog(d.data, d.zone, l); err != nil {
		d.logf("kb history: log: %v", err)
	}
}

// historyAlerts spans scheduler rounds and tool calls, including when the
// archive cannot persist status. A connector outage does not start a new run.
type historyAlerts struct {
	mu   sync.Mutex
	seen map[alertKey]bool
}

type alertKey struct{ data, source, state, code string }

func (a *historyAlerts) clear(data, source string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for key := range a.seen {
		if key.data == data && key.source == source {
			delete(a.seen, key)
		}
	}
}

// A withdrawn plan becomes not_approved on the next poll. A missing plan
// likewise becomes no_plan. Keep the more specific cause in LastStop.
func blockState(code string) string {
	switch code {
	case "plan_changed":
		return "not_approved"
	case "plan_gone":
		return "no_plan"
	case "plan_save_failed":
		return "stopped"
	}
	return code
}

func (d *historyDriver) recordBlock(source string, why historyReason) bool {
	a := d.alerts
	a.mu.Lock()
	defer a.mu.Unlock()
	state := blockState(why.Code)
	key := alertKey{d.data, source, state, why.Code}
	if a.seen == nil {
		a.seen = make(map[alertKey]bool)
	}
	repeated := a.seen[key]
	a.seen[key] = true
	// Suppress the less specific follow-up even when status cannot be saved.
	if state == "not_approved" || state == "no_plan" {
		a.seen[alertKey{d.data, source, state, state}] = true
	}
	st := d.status(source)
	if st.State == state && st.LastStop != nil && (st.LastStop.Code == why.Code || why.Code == state && blockState(st.LastStop.Code) == state) {
		return false
	}
	err := updateStatus(d.data, source, func(st *sourceStatus) {
		st.State, st.Until = state, time.Time{}
		st.LastStop = &statusEvent{At: d.now().UTC(), historyReason: why}
	})
	if err != nil && !repeated {
		d.logf("kb history: save blocked status: %v", err)
	}
	return !repeated
}

// sourceStatus is a source's line of history/status.json.
type sourceStatus struct {
	State     string       `json:"state,omitempty"` // running, resting, quiet, paused, stopped, retry_wait, deferred, error, done, idle, unavailable
	Since     time.Time    `json:"since,omitzero"`
	Until     time.Time    `json:"until,omitzero"` // the end of a rest, quiet period or pause
	Calls     int          `json:"calls,omitempty"`
	LastCall  *logLine     `json:"last_call,omitempty"`
	LastSlow  *statusEvent `json:"last_slow,omitempty"` // Latest slowdown across both tracks for older readers.
	LastPause *statusEvent `json:"last_pause,omitempty"`
	LastStop  *statusEvent `json:"last_stop,omitempty"`
	// Events outlive backoff and can precede the first pace snapshot (a plan refresh).
	RemoteLastSlow *statusEvent `json:"remote_last_slow,omitempty"`
	LocalLastSlow  *statusEvent `json:"local_last_slow,omitempty"`
	// SlowUntil: kb_history_resume with slow: the slowest pace until then. SlowPending: asked for, and the two hours
	// start with the next call (the first after the resume).
	SlowUntil   time.Time `json:"slow_until,omitzero"`
	SlowPending bool      `json:"slow_pending,omitempty"`
	// Pace is the remote pacer's state, kept under "pace" for backward compatibility across restarts (pace.go).
	Pace *historyPaceState `json:"pace,omitempty"`
	// LocalPace is the local-read pacer's state for archive.history when history_fill is "local".
	LocalPace *historyPaceState `json:"local_pace,omitempty"`
	// HistoryFill is the read mode last reported by the source. A different value releases conversations deferred
	// under the previous mode.
	HistoryFill string `json:"history_fill,omitempty"`
	// RequeueDeferred is set by kb_history_resume with requeue_deferred until the writer persists the released checkpoints.
	RequeueDeferred bool `json:"requeue_deferred,omitempty"`
	// RequeueVersion distinguishes a newer request arriving during a checkpoint scan.
	RequeueVersion uint64 `json:"requeue_version,omitempty"`
	// Read, Written and Deferred are the totals over Chats. Deferred counts deferred pages; DeferredChats is the
	// number currently waiting in the deferred state.
	Read          int `json:"read,omitempty"`
	Written       int `json:"written,omitempty"`
	Deferred      int `json:"deferred,omitempty"`
	DeferredChats int `json:"deferred_chats,omitempty"`
	RetryChats    int `json:"retry_chats,omitempty"`
	ErrorChats    int `json:"error_chats,omitempty"`
	// Chats is each conversation's progress, keyed by the same 12-hex HMAC reference the call log uses (never the
	// source chat id). It is the reconciliation view; the authoritative resume state remains history/state/<chat>.json.
	Chats map[string]historyChatStatus `json:"chats,omitempty"`
	// Turn is the reference (as in Chats) of the chat whose turn is in progress, empty between turns. A run that ends
	// in the middle of a turn leaves it set, and the next run reads that chat first (historyDriver.resumeTurn).
	Turn string `json:"turn,omitempty"`
}

func (st *sourceStatus) requestRequeue() {
	st.RequeueDeferred = true
	st.RequeueVersion++
}

// A marker without a version came from an older writer and can still be consumed.
func (st *sourceStatus) acknowledgeRequeue(observed sourceStatus) {
	if observed.RequeueDeferred && st.RequeueVersion == observed.RequeueVersion {
		st.RequeueDeferred = false
		st.RequeueVersion = 0
	}
}

// historyChatStatus is one conversation's line in status.json. Cursor and filter state stay in the chat's state
// file: this is the countable progress a person reconciles.
type historyChatStatus struct {
	State    string `json:"state"`
	Read     int    `json:"read"`
	Written  int    `json:"written"`
	Deferred int    `json:"deferred,omitempty"`
	// RetryWaiting: the chat is still running after a page asked to be read again (history.HistoryState.Retries > 0),
	// so it waits for its retry. The key stays "retrying" in status.json.
	RetryWaiting bool      `json:"retrying,omitempty"`
	Reason       string    `json:"reason,omitempty"`
	UpdatedAt    time.Time `json:"updated_at,omitzero"`
}

// recomputeTotals folds Chats into the source-level counters.
func (st *sourceStatus) recomputeTotals() {
	st.Read, st.Written, st.Deferred, st.DeferredChats = 0, 0, 0, 0
	st.RetryChats, st.ErrorChats = 0, 0
	for _, c := range st.Chats {
		st.Read += c.Read
		st.Written += c.Written
		st.Deferred += c.Deferred
		if c.RetryWaiting {
			st.RetryChats++
		}
		if c.State == history.HistoryError {
			st.ErrorChats++
		}
		if c.State == history.HistoryDeferred {
			st.DeferredChats++
		}
	}
}

type statusEvent struct {
	At time.Time `json:"at"`
	historyReason
}

// paceStateOf snapshots one pacer with the driver's source-wide pause counter, for status.json.
func (d *historyDriver) paceStateOf(pc *historyPacer) *historyPaceState {
	if pc == nil {
		return nil
	}
	ps := pc.snapshot()
	ps.PausedSince = d.pausedSince
	return &ps
}

// savePaceStates copies the active remote and local pacer snapshots onto st.
func (d *historyDriver) savePaceStates(st *sourceStatus) {
	if d.remotePacer != nil {
		st.Pace = d.paceStateOf(d.remotePacer)
	}
	if d.localPacer != nil && d.localPaceUsed {
		st.LocalPace = d.paceStateOf(d.localPacer)
	}
}

func (d *historyDriver) persistPaceStates() {
	d.setStatus(d.source, func(st *sourceStatus) { d.savePaceStates(st) })
}

func historyStatusPath(data string) string { return filepath.Join(Dir(data), "status.json") }

var historyStatusMu sync.Mutex

func readStatus(data string) map[string]sourceStatus {
	out := map[string]sourceStatus{}
	_, _ = readJSONFile(historyStatusPath(data), &out)
	if out == nil {
		out = map[string]sourceStatus{}
	}
	return out
}

func changeStatus(data, source string, f func(*sourceStatus)) {
	_ = updateStatus(data, source, f)
}

// Control requests need to know whether their marker reached disk.
func updateStatus(data, source string, f func(*sourceStatus)) error {
	if source == "" || f == nil {
		return nil
	}
	historyStatusMu.Lock()
	defer historyStatusMu.Unlock()
	all := map[string]sourceStatus{}
	if _, err := readJSONFile(historyStatusPath(data), &all); err != nil {
		return err
	}
	if all == nil {
		all = map[string]sourceStatus{}
	}
	st := all[source]
	f(&st)
	all[source] = st
	return writeJSONFile(historyStatusPath(data), all)
}

func (d *historyDriver) status(source string) sourceStatus {
	return readStatus(d.data)[source]
}

func (d *historyDriver) setStatus(source string, f func(*sourceStatus)) {
	if source == "" {
		return
	}
	changeStatus(d.data, source, f)
}

// recordChatProgress mirrors a saved chat state into status.json under the log's hashed chat reference, never the
// raw source id. It is best effort, like every status update: the state file, not this mirror, decides where the
// import resumes.
func (d *historyDriver) recordChatProgress(filing, rawID string, st history.HistoryState) {
	id := historyHash(d.key, filing, rawID)
	if d.source == "" || id == "" {
		return
	}
	d.setStatus(d.source, func(ss *sourceStatus) {
		if ss.Chats == nil {
			ss.Chats = map[string]historyChatStatus{}
		}
		ss.Chats[id] = chatProgress(st)
		ss.recomputeTotals()
	})
}

// replaceChatProgress rebuilds the per-chat mirror from the plan's state files and recomputes the totals.
func (d *historyDriver) replaceChatProgress(chats map[string]historyChatStatus) {
	if d.source == "" {
		return
	}
	d.setStatus(d.source, func(ss *sourceStatus) {
		ss.Chats = chats
		ss.recomputeTotals()
	})
}

func orText(s, d string) string {
	if s == "" {
		return d
	}
	return s
}
