package kbhistory

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

// anchorTimeoutRun is a searchable chat whose first two whole-source anchor searches take 31 s and answer as
// the connector does when its search timed out: no anchors, paced with reason. It records when each timed out,
// the query of each, and when the next search after each began.
type anchorTimeoutRun struct {
	src         *fakeHistory
	timeouts    []time.Time
	queries     []history.HistoryAnchorsQuery
	nextAfter   []time.Time
	nextQuery   []history.HistoryAnchorsQuery
	windowsWant []int
}

func anchorTimeoutSource(reason string) *anchorTimeoutRun {
	const n = 1000
	msgs := historyConv("g", n, recentStart(n, 10*time.Minute), 10*time.Minute, 100, 600)
	r := &anchorTimeoutRun{src: positionalSource("g", msgs, 100, 600)}
	r.windowsWant = append(span(50, 150), span(550, 650)...)
	r.src.anchorHook = func(q history.HistoryAnchorsQuery) (history.HistoryAnchors, error, bool) {
		if q.Chat != "" {
			return history.HistoryAnchors{}, nil, false
		}
		if len(r.timeouts) > len(r.nextAfter) {
			r.nextAfter = append(r.nextAfter, r.src.clock.Now())
			r.nextQuery = append(r.nextQuery, q)
		}
		if len(r.timeouts) < 2 {
			r.src.clock.Advance(31 * time.Second)
			r.timeouts = append(r.timeouts, r.src.clock.Now())
			r.queries = append(r.queries, q)
			return history.HistoryAnchors{Anchors: []history.HistoryAnchor{}, Pace: &history.Pace{RetryAfterMS: 30000, Reason: reason}}, nil, true
		}
		return history.HistoryAnchors{}, nil, false
	}
	return r
}

// Two anchor searches that time out with the connector's read_timeout code, the second inside the very-slow watch
// window: the import does not stop. Each rests at least the existing very-slow rest, the search goes again from
// the same cursor, and the import finishes with the same windows as without the timeouts.
func TestHistoryAnchorSearchTimeoutRestsInsteadOfStopping(t *testing.T) {
	r := anchorTimeoutSource(historyReadTimeoutReason)
	ht := newHistoryTest(t, r.src)
	ht.plan(true, nil)
	ht.run()
	if stop, stopped := readStop(ht.e); stopped {
		t.Fatalf("stopped: %+v", stop)
	}
	st := readStatus(ht.data)[testSource]
	if st.State != "done" || st.LastStop != nil {
		t.Fatalf("status %+v", st)
	}
	if len(r.timeouts) != 2 || len(r.nextAfter) != 2 {
		t.Fatalf("timeouts %v, next searches %v", r.timeouts, r.nextAfter)
	}
	watch := r.timeouts[0].Add(historyVerySlowRest + historyVerySlowWatch)
	if !r.timeouts[1].Before(watch) {
		t.Fatalf("second timeout %v not inside the watch window ending %v", r.timeouts[1], watch)
	}
	for i := range r.timeouts {
		if rest := r.nextAfter[i].Sub(r.timeouts[i]); rest < historyVerySlowRest {
			t.Fatalf("rest after anchor timeout %d: %v, want at least %v", i+1, rest, historyVerySlowRest)
		}
		// The search goes on from the cursor it timed out on.
		if a, b := r.nextQuery[i], r.queries[i]; a.Cursor != b.Cursor || !a.Since.Equal(b.Since) || !a.Until.Equal(b.Until) {
			t.Fatalf("search after timeout %d asked %+v, timed out on %+v", i+1, a, b)
		}
	}
	if st.LastSlow == nil || st.LastSlow.Code != "very_slow_timeout" {
		t.Fatalf("last slow %+v", st.LastSlow)
	}
	if got := ht.kept("g"); !slices.Equal(got, r.windowsWant) {
		t.Fatalf("kept %v", got)
	}
	if s := ht.state("g"); s.State != history.HistoryDone {
		t.Fatalf("state %+v", s)
	}
}

// Two very slow anchor searches paced for any other reason still stop the import, as before.
func TestHistoryAnchorSearchVerySlowTwiceStillStops(t *testing.T) {
	for _, reason := range []string{"timeout", "rate_limited", ""} {
		t.Run("reason="+reason, func(t *testing.T) {
			r := anchorTimeoutSource(reason)
			ht := newHistoryTest(t, r.src)
			ht.plan(true, nil)
			ht.run()
			stop, stopped := readStop(ht.e)
			if !stopped || stop.Code != "very_slow_twice" {
				t.Fatalf("STOP %+v %v", stop, stopped)
			}
		})
	}
}
