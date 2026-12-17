package quotaroute

import (
	"math"
	"sync"
	"time"
)

// Candidate is one of a tier's candidates as the ranker sees it.
type Candidate struct {
	// index is the candidate's position in the tier's declared order.
	index int
	// usable: the launcher can start on the target computer. An unusable candidate is never ranked.
	usable bool
	// e is the candidate's efficiency cost (lower is better), before quota weighs in.
	e float64
	// r, state and the rest are its pool's score (PoolScore), after any quality hold.
	r           float64
	state       string
	protectOnly bool
}

// NewCandidate is the candidate at index of the tier's declared order: whether its launcher can start, its
// efficiency cost e and its pool's score.
func NewCandidate(index int, usable bool, e float64, score PoolScore) Candidate {
	return Candidate{index: index, usable: usable, e: e, r: score.r, state: score.state, protectOnly: score.protectOnly}
}

// Reasons Rank gives for its answer.
const (
	RankUnavailable = "unavailable" // no candidate is usable
	RankWait        = "wait"        // every usable candidate is blocked: the caller queues until one recovers
	RankFallback    = "fallback"    // a judgment tier fell back to a candidate held only by a protection line
	RankChosen      = "chosen"
)

// Ranking is Rank's answer.
type Ranking struct {
	// index is the chosen candidate's index, -1 when none is.
	index  int
	reason string
	// totals are each candidate's total score in the order given, NaN for one that was not ranked.
	totals []float64
}

// Index is the chosen candidate's index, -1 when none is.
func (r Ranking) Index() int { return r.index }

// Reason is RankUnavailable, RankWait, RankFallback or RankChosen.
func (r Ranking) Reason() string { return r.reason }

// Totals are each candidate's total score in the order given, NaN for one that was not ranked.
func (r Ranking) Totals() []float64 { return r.totals }

// Total is a candidate's total score, lower is better: its efficiency cost raised by how little routing score it
// has. At r = 100 it is e, at r = 0 it is e × (1 + lambda).
func Total(e, r float64, p Params) float64 {
	return e * (1 + p.lambda*(1-clamp(r, 0, 100)/100))
}

// Rank chooses among a tier's candidates. Candidates that are ok compete first and hot ones only when none is ok;
// within the layer the lowest total wins, a total within the tie band (3 % by default) of it goes to the higher routing score, and
// what is still level keeps the declared order.
//
// When every usable candidate is blocked, an execution tier waits (RankWait) rather than start work on quota that is
// gone. A judgment tier, whose candidates are only the ones its owner listed, may instead fall back to a candidate
// that nothing but a protection line holds back, ranked the same way; with none of those it waits too.
func Rank(cands []Candidate, class string, p Params) Ranking {
	out := Ranking{index: -1, reason: RankUnavailable, totals: make([]float64, len(cands))}
	var ok, hot, held []int
	usable := false
	for i, c := range cands {
		out.totals[i] = math.NaN()
		if !c.usable {
			continue
		}
		usable = true
		switch c.state {
		case StateOK:
			ok = append(ok, i)
		case StateHot:
			hot = append(hot, i)
		default:
			if c.protectOnly {
				held = append(held, i)
			}
			continue
		}
		out.totals[i] = round2(Total(c.e, c.r, p))
	}
	if !usable {
		return out
	}
	layer, reason := ok, RankChosen
	if len(layer) == 0 {
		layer = hot
	}
	if len(layer) == 0 && class == ClassJudgment && len(held) > 0 {
		layer, reason = held, RankFallback
		for _, i := range held {
			out.totals[i] = round2(Total(cands[i].e, cands[i].r, p))
		}
	}
	if len(layer) == 0 {
		out.reason = RankWait
		return out
	}
	least := math.Inf(1)
	for _, i := range layer {
		least = min(least, out.totals[i])
	}
	chosen := -1
	for _, i := range layer {
		if out.totals[i] > least*(1+p.tieBand) {
			continue
		}
		if chosen < 0 || cands[i].r > cands[chosen].r || cands[i].r == cands[chosen].r && cands[i].index < cands[chosen].index {
			chosen = i
		}
	}
	out.index, out.reason = cands[chosen].index, reason
	return out
}

// QualityHeld reports whether a candidate's record on a tier is below the quality line: at least
// the quality line's sample count and a first-pass rate under its first-pass rate.
func QualityHeld(samples int, firstPass float64, p Params) bool {
	return p.qualityMinSamples > 0 && samples >= p.qualityMinSamples && firstPass < p.qualityFirstPass
}

// QualityBook remembers quality holds, so that one lasts the hold term of Params and then lets the candidate be tried
// again. The zero value is ready to use. It is kept in memory: a restart starts the holds afresh. It never grows
// past qualityHoldsMost candidates, and forgets one qualityHoldKeep after its hold ended.
type QualityBook struct {
	mu    sync.Mutex
	holds map[string]qualityHold
	swept time.Time
}

type qualityHold struct {
	until time.Time
	// samples is the sample count the hold was started on, lowered as old samples leave the window they are counted
	// over: only a count above it is a new sample.
	samples int
}

const (
	// qualityHoldsMost bounds the candidates a book remembers.
	qualityHoldsMost = 1024
	// qualityHoldKeep is how long a hold is remembered after it ended: longer than the window samples are counted
	// over, so by then the samples it was started on have left it.
	qualityHoldKeep = 15 * 24 * time.Hour
	// qualitySweepEvery is how often the book looks for holds to forget.
	qualitySweepEvery = time.Hour
)

// Held reports whether the candidate named key is on a quality hold at now, given its sample count and first-pass
// rate on the tier. A candidate below the line is held for the hold term of Params. When the hold runs out it competes
// again until a new sample arrives; if its record is still below the line then, a new hold begins. A count that only
// fell, because old samples left the window, is no new sample.
func (b *QualityBook) Held(key string, samples int, firstPass float64, now time.Time, p Params) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sweep(now)
	if !QualityHeld(samples, firstPass, p) {
		delete(b.holds, key)
		return false
	}
	h, known := b.holds[key]
	if known && now.Before(h.until) {
		return true
	}
	if known && samples <= h.samples {
		// The hold ran out and nothing new was measured: let it be tried. The count is followed down, so the next
		// sample is told from the ones the hold was started on.
		h.samples = samples
		b.holds[key] = h
		return false
	}
	if b.holds == nil {
		b.holds = map[string]qualityHold{}
	}
	if !known && len(b.holds) >= qualityHoldsMost {
		b.forgetOldest()
	}
	b.holds[key] = qualityHold{until: now.Add(p.qualityHoldFor), samples: samples}
	return true
}

// sweep forgets, at most once every qualitySweepEvery, the holds that ended more than qualityHoldKeep ago. The
// caller holds the lock.
func (b *QualityBook) sweep(now time.Time) {
	if !b.swept.IsZero() && now.Sub(b.swept) < qualitySweepEvery {
		return
	}
	b.swept = now
	for key, h := range b.holds {
		if now.Sub(h.until) > qualityHoldKeep {
			delete(b.holds, key)
		}
	}
}

// forgetOldest drops the hold that ended, or will end, first. The caller holds the lock.
func (b *QualityBook) forgetOldest() {
	oldest, found := "", false
	for key, h := range b.holds {
		if !found || h.until.Before(b.holds[oldest].until) || h.until.Equal(b.holds[oldest].until) && key < oldest {
			oldest, found = key, true
		}
	}
	if found {
		delete(b.holds, oldest)
	}
}

// Peek is Held without starting or ending a hold: what a view shows.
func (b *QualityBook) Peek(key string, samples int, firstPass float64, now time.Time, p Params) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !QualityHeld(samples, firstPass, p) {
		return false
	}
	h, known := b.holds[key]
	return !known || now.Before(h.until) || samples > h.samples
}
