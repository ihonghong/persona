package kbhistory

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

func twoChatSource(ids ...string) *fakeHistory {
	src := &fakeHistory{convs: map[string][]history.SourceMessage{}}
	for _, id := range ids {
		src.chats = append(src.chats, history.HistoryChat{ID: id, Kind: "dm"})
		src.convs[id] = historyConv(id, 60, recentStart(60, time.Hour), time.Hour)
	}
	return src
}

// The root cause of the stops: a read that took about 30 s and came back as an error without a code. The driver
// classifies that as call_no_code and stops the whole import (unchanged here; this pins what the connector must
// not send for a timeout).
func TestHistoryUncodedSlowErrorStopsTheImport(t *testing.T) {
	src := twoChatSource("a", "b")
	src.hook = func(n int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
		if n == 2 {
			src.clock.Advance(31 * time.Second)
			return history.HistoryPage{}, errors.New("connector: the read timed out"), true
		}
		return history.HistoryPage{}, nil, false
	}
	ht := newHistoryTest(t, src)
	ht.plan(true, nil)
	ht.run()
	stop, stopped := readStop(ht.e)
	if !stopped || stop.Code != "call_no_code" {
		t.Fatalf("STOP %+v %v", stop, stopped)
	}
}

// What the connector answers for a timed-out read now: a deferred page with retry for that chat. Two such reads of
// one chat, each taking 31 s on the clock and the second inside the very-slow watch window, used to stop the whole
// import (very_slow_twice). Now the first rests the source for the very-slow rest, the second rests it once more
// for the longest very-slow rest instead of stopping, the other chat goes on, and the timed-out chat is read again
// from the same place after its own backoff, without losing a message.
func TestHistoryTimeoutDeferredRetryKeepsTheImportRunning(t *testing.T) {
	src := twoChatSource("a", "b")
	src.convs["b"] = historyConv("b", 3000, recentStart(3000, time.Hour), time.Hour) // more than one turn: it runs between the timeouts
	var timeouts []time.Time
	var timedOutQueries []history.HistoryQuery
	var nextAfter []time.Time
	var timeoutAt []int // the timed-out calls' index in src.queries
	src.hook = func(n int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
		now := src.clock.Now()
		if len(timeouts) > len(nextAfter) {
			nextAfter = append(nextAfter, now)
		}
		if q.Chat == "a" && len(timeouts) < 2 {
			src.clock.Advance(31 * time.Second)
			timeouts = append(timeouts, src.clock.Now())
			timedOutQueries = append(timedOutQueries, q)
			timeoutAt = append(timeoutAt, n-1)
			return history.HistoryPage{Deferred: true, Retry: true, DeferredReason: "read_timeout"}, nil, true
		}
		return history.HistoryPage{}, nil, false
	}
	ht := newHistoryTest(t, src)
	ht.plan(true, nil)
	ht.run()
	if stop, stopped := readStop(ht.e); stopped {
		t.Fatalf("stopped: %+v", stop)
	}
	st := readStatus(ht.data)[testSource]
	if st.State != "done" || st.LastStop != nil {
		t.Fatalf("status %+v", st)
	}
	if len(timeouts) != 2 || len(nextAfter) != 2 {
		t.Fatalf("timeouts %v, next calls %v", timeouts, nextAfter)
	}
	// The second timeout came inside the watch window (rest + watch after the first), so it is the case that
	// used to stop; it rested instead, at least the existing very-slow rest each time.
	watch := timeouts[0].Add(historyVerySlowRest + historyVerySlowWatch)
	if !timeouts[1].Before(watch) {
		t.Fatalf("second timeout %v not inside the watch window ending %v", timeouts[1], watch)
	}
	for i := range timeouts {
		if rest := nextAfter[i].Sub(timeouts[i]); rest < historyVerySlowRest {
			t.Fatalf("rest after timeout %d: %v, want at least %v", i+1, rest, historyVerySlowRest)
		}
	}
	if st.LastSlow == nil {
		t.Fatal("the slow calls were not recorded")
	}
	if timedOutQueries[1] != timedOutQueries[0] {
		t.Fatalf("retried %+v, timed out %+v", timedOutQueries[1], timedOutQueries[0])
	}
	// The other chat made progress between the two timeouts.
	between := 0
	for _, q := range src.queries[timeoutAt[0]:timeoutAt[1]] {
		if q.Chat == "b" {
			between++
		}
	}
	if between == 0 {
		t.Fatalf("the other chat did not run between the timeouts: %v", src.calls)
	}
	for id, n := range map[string]int{"a": 60, "b": 3000} {
		if got := ht.kept(id); !slices.Equal(got, span(0, n-1)) {
			t.Fatalf("chat %s kept %d", id, len(got))
		}
		if s := ht.state(id); s.State != history.HistoryDone || s.Retries != 0 || !s.RetryAt.IsZero() {
			t.Fatalf("chat %s state %+v", id, s)
		}
	}
	// a resumed from the same query after its timeouts.
	if n := slices.Index(src.queries[timeoutAt[1]:], timedOutQueries[0]); n < 0 {
		t.Fatalf("never resumed from %+v: %v", timedOutQueries[0], src.queries)
	}
}

// Any other pair of very slow calls inside the watch window still stops the import, as before.
func TestHistoryVerySlowTwiceStillStopsOtherwise(t *testing.T) {
	for name, page := range map[string]history.HistoryPage{
		"ordinary page":      {},
		"other deferral":     {Deferred: true, Retry: true, DeferredReason: "incomplete", Remaining: 5},
		"timeout with pace":  {Deferred: true, Retry: true, DeferredReason: "read_timeout", Pace: &history.Pace{RetryAfterMS: 1000}},
		"timeout, not retry": {Deferred: true, DeferredReason: "read_timeout"},
	} {
		t.Run(name, func(t *testing.T) {
			src := twoChatSource("a", "b")
			slow := 0
			src.hook = func(n int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
				if n >= 2 && slow < 2 {
					slow++
					src.clock.Advance(31 * time.Second)
					if page.Deferred {
						return page, nil, true
					}
				}
				return history.HistoryPage{}, nil, false
			}
			ht := newHistoryTest(t, src)
			ht.plan(true, nil)
			ht.run()
			stop, stopped := readStop(ht.e)
			if !stopped || stop.Code != "very_slow_twice" {
				t.Fatalf("STOP %+v %v", stop, stopped)
			}
		})
	}
}

// A chat that keeps timing out ends deferred (stalled) after the retry budget, the rest finish, and
// kb_history_resume with requeue_deferred releases it from the same place.
func TestHistoryTimeoutStallsToDeferredAndRequeues(t *testing.T) {
	src := twoChatSource("a", "b")
	src.hook = func(n int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
		if q.Chat == "a" {
			return history.HistoryPage{Deferred: true, Retry: true, DeferredReason: "read_timeout"}, nil, true
		}
		return history.HistoryPage{}, nil, false
	}
	ht := newHistoryTest(t, src)
	ht.plan(true, nil)
	ht.run()
	if stop, stopped := readStop(ht.e); stopped {
		t.Fatalf("stopped: %+v", stop)
	}
	a := ht.state("a")
	if a.State != history.HistoryDeferred || !strings.HasPrefix(a.LastError, "stalled:read_timeout") {
		t.Fatalf("a %+v", a)
	}
	if got := ht.kept("b"); !slices.Equal(got, span(0, 59)) {
		t.Fatalf("b kept %v", got)
	}
	p, _, err := ht.e.LoadPlan(testSource)
	if err != nil {
		t.Fatal(err)
	}
	n, err := requeueDeferredChats(ht.e, testSource, p, ht.e.Selection(), ht.clock.Now())
	if err != nil || n != 1 {
		t.Fatalf("requeue %d %v", n, err)
	}
	src.mu.Lock()
	src.hook = nil
	src.mu.Unlock()
	ht.run()
	if got := ht.kept("a"); !slices.Equal(got, span(0, 59)) {
		t.Fatalf("a kept %v after requeue", got)
	}
}

func firstAndLast(queries []history.HistoryQuery, id string) (firstID, lastOther int) {
	firstID, lastOther = -1, -1
	for i, q := range queries {
		switch {
		case q.Chat == id && firstID < 0:
			firstID = i
		case q.Chat != id:
			lastOther = i
		}
	}
	return firstID, lastOther
}

// Chats listed in run_last get their turn only once no other chat is ready, from the very first pick: the listed
// chat holds the first slot of the rotation (the control run starts with it), yet every page of the other chats
// comes first. The plan, the selection and the checkpoints are untouched.
func TestHistoryRunLastChatsAfterTheRest(t *testing.T) {
	// The seeded shuffle of this fixture puts the second listed chat in the first slot; the control proves it.
	control := twoChatSource("a", "0big", "b")
	ht := newHistoryTest(t, control)
	ht.plan(true, nil)
	ht.run()
	if control.queries[0].Chat != "0big" {
		t.Fatalf("the control does not start with big: %v", control.calls)
	}
	for _, tc := range []struct {
		name string
		id   string
		last []string
	}{
		{"by id", "0big", []string{"0big"}},
		{"by suffix", "0src-7000001", []string{" 7000001 ", "7000001", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := twoChatSource("a", tc.id, "b")
			ht := newHistoryTest(t, src)
			ht.cfg.Sources[0].RunLast = tc.last
			ht.plan(true, nil)
			ht.run()
			if src.queries[0].Chat == tc.id {
				t.Fatalf("the listed chat took the first pick: %v", src.calls)
			}
			if first, lastOther := firstAndLast(src.queries, tc.id); first < 0 || first < lastOther {
				t.Fatalf("order %v", src.calls)
			}
			for _, id := range []string{tc.id, "a", "b"} {
				if got := ht.kept(id); !slices.Equal(got, span(0, 59)) {
					t.Fatalf("chat %s kept %v", id, got)
				}
			}
		})
	}
}

// A run_last list belongs to its source: a driver that ran another source with one starts this source (which
// lists nothing) in the ordinary order.
func TestHistoryRunLastDoesNotCarryOverSources(t *testing.T) {
	src := twoChatSource("a", "0big", "b")
	ht := newHistoryTest(t, src)
	ht.d.runLast = []string{"0big"} // left from another source
	ht.plan(true, nil)
	ht.run()
	if src.queries[0].Chat != "0big" {
		t.Fatalf("another source's run_last applied: %v", src.calls)
	}
}

func TestHistoryRunLastMatching(t *testing.T) {
	if got := normalizeRunLast([]string{" a ", "", "a", "b", "  "}); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("normalized %v", got)
	}
	for _, tc := range []struct {
		chat string
		list []string
		want bool
	}{
		{"big", []string{"big"}, true},
		{"src-123", []string{"123"}, true},
		{"src-123", []string{"src-123"}, true},
		{"src-1-123", []string{"123"}, false},
		{"src-9123", []string{"123"}, false},
		{"-123", []string{"123"}, false},
		{"src-123", []string{"12"}, false},
		{"src-123", nil, false},
	} {
		if got := runsLast(tc.list, historyWork{chat: planChat{ID: tc.chat}}); got != tc.want {
			t.Errorf("%s in %v: %v", tc.chat, tc.list, got)
		}
	}
}

// A run_last chat still runs while the others only wait out a retry: the import does not idle.
func TestHistoryRunLastDoesNotIdle(t *testing.T) {
	now := time.Now()
	work := []historyWork{
		{chat: planChat{ID: "a"}, retryAt: now.Add(time.Hour)},
		{chat: planChat{ID: "big"}},
		{chat: planChat{ID: "b"}},
	}
	last := func(w historyWork) bool { return runsLast([]string{"big"}, w) }
	if i, d := nextHistoryWork(work, 0, now, last, nil, ""); i != 2 || d != 0 {
		t.Fatalf("picked %d %v, want b", i, d)
	}
	work[2].retryAt = now.Add(time.Hour)
	if i, d := nextHistoryWork(work, 0, now, last, nil, ""); i != 1 || d != 0 {
		t.Fatalf("picked %d %v, want big", i, d)
	}
	work[1].retryAt = now.Add(time.Minute)
	if i, d := nextHistoryWork(work, 0, now, last, nil, ""); d != time.Minute {
		t.Fatalf("picked %d %v, want a one-minute wait", i, d)
	}
}

// A window that reaches the start of the conversation says where it began: when its first position is gone (deleted
// or recalled), the start probe (one page around position 0) is no longer sent, and the years before the chat are
// still dropped.
func TestHistoryWindowAtStartSkipsTheStartProbe(t *testing.T) {
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	const n = 1150
	start := now.Add(-8 * 24 * time.Hour)
	msgs := historyConv("g", n, start, 10*time.Minute, 20, 900)
	src := positionalSource("g", msgs, 20, 900)
	src.post = func(_ history.HistoryQuery, p history.HistoryPage) history.HistoryPage {
		p.Messages = slices.DeleteFunc(p.Messages, func(m history.SourceMessage) bool { return m.Position == "0" })
		return p
	}
	ht := newHistoryTest(t, src)
	ht.clock.t = now
	ht.plan(true, nil)
	ht.run()
	probes := 0
	for _, q := range src.queries {
		if q.Around == "0" {
			probes++
		}
	}
	st := ht.state("g")
	if probes != 0 {
		t.Fatalf("%d start probes: %+v", probes, src.queries)
	}
	if st.State != history.HistoryDone || !st.Positions.Start.Equal(msgs[1].At) || len(st.Positions.Fallback) != 0 {
		t.Fatalf("state %+v %+v", st, st.Positions)
	}
	if got := ht.kept("g"); !slices.Equal(got, append(span(1, 70), span(850, 950)...)) {
		t.Fatalf("kept %v", got)
	}
}

func TestHistoryConversationStartOnlyFromBackwardOrStartPages(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	msgs := []history.SourceMessage{{Position: "7", At: at.Add(time.Hour)}, {Position: "5", At: at}}
	atStart := history.HistoryPage{Messages: msgs}
	for _, tc := range []struct {
		name string
		q    history.HistoryQuery
		page history.HistoryPage
		want bool
	}{
		{"before", history.HistoryQuery{Before: "8"}, atStart, true},
		{"around window", history.HistoryQuery{Around: "6", Limit: 10}, atStart, true},
		{"start probe", history.HistoryQuery{Around: "0", Limit: 1}, atStart, true},
		{"after", history.HistoryQuery{After: "4"}, atStart, false},
		{"single point", history.HistoryQuery{Around: "5", Limit: 1}, atStart, false},
		{"more below", history.HistoryQuery{Before: "8"}, history.HistoryPage{Messages: msgs, More: true, Older: "5"}, false},
		{"deferred", history.HistoryQuery{Before: "8"}, history.HistoryPage{Messages: msgs, Deferred: true}, false},
	} {
		got, ok := conversationStart(tc.q, tc.page, tc.page.Messages)
		if ok != tc.want || ok && !got.Equal(at) {
			t.Errorf("%s: %v %v", tc.name, got, ok)
		}
	}
}

func fallbackChat(t *testing.T) (*fakeHistory, []history.SourceMessage, time.Time) {
	t.Helper()
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	msgs := historyConv("g", 1150, now.Add(-8*24*time.Hour), 10*time.Minute, 300, 900)
	return positionalSource("g", msgs, 300, 900), msgs, now
}

// A page read forward that claims nothing is older is no evidence of where the conversation began: the start still
// comes from the start probe, the true first message.
func TestHistoryForwardPageDoesNotSetTheStart(t *testing.T) {
	src, msgs, now := fallbackChat(t)
	src.post = func(q history.HistoryQuery, p history.HistoryPage) history.HistoryPage {
		if q.After != "" {
			p.More, p.Older = false, ""
		}
		return p
	}
	ht := newHistoryTest(t, src)
	ht.clock.t = now
	ht.plan(true, nil)
	ht.run()
	st := ht.state("g")
	if !st.Positions.Start.Equal(msgs[0].At) || st.State != history.HistoryDone {
		t.Fatalf("start %v, want %v; state %+v", st.Positions.Start, msgs[0].At, st)
	}
}

// A page that crossed its cursor and made no progress is deferred before anything is learnt from it: its claim to
// be at the start sets no start.
func TestHistoryDeferredWindowDoesNotSetTheStart(t *testing.T) {
	src, msgs, now := fallbackChat(t)
	crossed := false
	src.post = func(q history.HistoryQuery, p history.HistoryPage) history.HistoryPage {
		if q.Before != "" && !crossed {
			crossed = true
			return history.HistoryPage{Messages: slices.Clone(msgs[1000:1003])}
		}
		return p
	}
	ht := newHistoryTest(t, src)
	ht.clock.t = now
	ht.plan(true, nil)
	ht.run()
	st := ht.state("g")
	if !crossed || st.State != history.HistoryDeferred || !st.Positions.Start.IsZero() {
		t.Fatalf("crossed %v, state %+v, start %v", crossed, st, st.Positions.Start)
	}
}
