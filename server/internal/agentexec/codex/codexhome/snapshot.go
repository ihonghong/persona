package codexhome

import "time"

// SnapshotFacts is the lock-captured state the rollout-snapshot failure
// classifier and the snapshot-reuse gates decide from. The node gathers these
// under its index lock; the core stays free of maps, pointers and locks.
type SnapshotFacts struct {
	now            time.Time
	refreshStarted time.Time
	grace          time.Duration
	scanBudget     time.Duration

	hasScan    bool
	scanOK     bool
	scanAbsent bool
	freshUntil time.Time

	hasProbe bool
	hasRun   bool
	runStart time.Time
	// sameIndexRun reports the scan run is the one the refresh itself started.
	sameIndexRun bool
}

// NewSnapshotFacts builds the classifier facts.
func NewSnapshotFacts(
	now, refreshStarted time.Time,
	grace, scanBudget time.Duration,
	hasScan, scanOK, scanAbsent bool,
	freshUntil time.Time,
	hasProbe, hasRun bool,
	runStart time.Time,
	sameIndexRun bool,
) SnapshotFacts {
	return SnapshotFacts{
		now: now, refreshStarted: refreshStarted, grace: grace, scanBudget: scanBudget,
		hasScan: hasScan, scanOK: scanOK, scanAbsent: scanAbsent, freshUntil: freshUntil,
		hasProbe: hasProbe, hasRun: hasRun, runStart: runStart, sameIndexRun: sameIndexRun,
	}
}

// ClassifySnapshotFailure returns the stable reason a rollout refresh cannot
// serve its snapshot, or "" when the snapshot is usable. The order matters and
// mirrors the node's original switch: an over-grace refresh wins, then the
// index scan's own state, then a running probe/run.
func ClassifySnapshotFailure(f SnapshotFacts) string {
	if f.now.Sub(f.refreshStarted) >= f.grace {
		return ReasonRefreshPastGrace
	}
	if !f.hasScan {
		return ReasonNoIndexSnapshot
	}
	if !f.scanOK {
		return ReasonSnapshotFailed
	}
	if f.scanAbsent {
		return ReasonSnapshotAbsent
	}
	if f.hasProbe {
		return ReasonProbeRunning
	}
	if !f.hasRun {
		if !f.now.Before(f.freshUntil) {
			return ReasonSnapshotExpired
		}
		return ""
	}
	if !f.sameIndexRun && f.now.Sub(f.runStart) >= f.scanBudget {
		return ReasonStall
	}
	return ""
}

// VerifiedHome reports whether the index scan has a completed, present home
// and no probe is running for it.
func VerifiedHome(scanOK, scanAbsent, hasProbe bool) bool {
	return scanOK && !scanAbsent && !hasProbe
}

// CanUseSnapshotForScan gates reusing a rollout snapshot for a scan run: the
// home must be verified, the run must still be the observed one and its age
// inside the grace period.
func CanUseSnapshotForScan(verified, sameRun bool, runAge, grace time.Duration) bool {
	return verified && sameRun && runAge < grace
}

// CanUseSnapshotForBusyCache gates snapshot reuse while the rollout cache lock
// is held: brief contention inside the grace is tolerable, but a contention
// that outlasts grace or a scan run past grace is not.
func CanUseSnapshotForBusyCache(verified bool, held, runAge, grace time.Duration, hasRun bool) bool {
	return verified && held < grace && (!hasRun || runAge < grace)
}
