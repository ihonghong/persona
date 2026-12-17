package codexhome

import "time"

// Unavailable reason codes the home index reports on a rejected bounded check.
// They are stable wire/log values shared with the node's codexHomeFailure rows.
const (
	ReasonCacheBusy         = "rollout_cache_busy"
	ReasonNoRolloutSnapshot = "no_rollout_snapshot"
	ReasonRefreshPastGrace  = "refresh_past_grace"
	ReasonNoIndexSnapshot   = "no_home_snapshot"
	ReasonSnapshotFailed    = "snapshot_failed"
	ReasonSnapshotAbsent    = "snapshot_absent"
	ReasonSnapshotExpired   = "snapshot_expired"
	ReasonProbeRunning      = "probe_running"
	ReasonStall             = "scan_or_probe_stalled"
	ReasonListBudgetSpent   = "list_budget_exhausted"
	ReasonWorkerSlotsBusy   = "worker_slots_busy"
	ReasonError             = "home_error"
	ReasonAbsent            = "home_absent"
)

// Default scan/list budgets and the rollout snapshot grace, mirrored from the
// node constants so the pure decisions and the node scheduler agree.
const (
	DefaultScanWait = 100 * time.Millisecond
	DefaultListWait = 300 * time.Millisecond
	DefaultGrace    = 15 * time.Second
	PaneReadRetry   = 5 * time.Second
	PaneMaxInflight = 2
	PaneReadSlots   = 8
	ScanSlots       = 16
	TitleWarmSlots  = ScanSlots
	GoalSyncTimeout = 30 * time.Second
	GoalWait        = 15 * time.Second
	GoalPauseMin    = "0.172.0"
	GoalStartMin    = "0.169.0"
)

// Budget returns d when positive, otherwise the default. A zero configured
// budget means "use the production default"; negative values never occur.
func Budget(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// AbsentBackoff is the recheck delay for a home confirmed absent. The default
// home is rechecked quickly (before first Codex use); non-default homes back
// off by miss count so vanished temporary directories do not churn scan slots.
// sameDefault says home is the node's default Codex home.
func AbsentBackoff(sameDefault bool, misses int) time.Duration {
	if sameDefault || misses <= 1 {
		return time.Second
	}
	switch misses {
	case 2:
		return 5 * time.Second
	case 3:
		return 15 * time.Second
	default:
		return 60 * time.Second
	}
}

// CompletedReason classifies a finished scan's failure reason. A failed scan
// is an error; a clean completion carries no reason.
func CompletedReason(ok bool) string {
	if !ok {
		return ReasonError
	}
	return ""
}

// WaitReason reports why a bounded wait for a scan/probe run gave up: the
// caller's deadline was already spent when the budget expired (the list budget
// is exhausted), or the run overran its scan budget and is stalled.
func WaitReason(started, deadline time.Time, scanWait time.Duration) string {
	if deadline.Before(started.Add(scanWait)) {
		return ReasonListBudgetSpent
	}
	return ReasonStall
}

// Overdue reports whether a run started at started has waited at least budget.
// A zero start means there is no run.
func Overdue(started time.Time, now time.Time, budget time.Duration) bool {
	return !started.IsZero() && now.Sub(started) >= budget
}

// ElapsedMS is the non-negative elapsed milliseconds from started to now.
func ElapsedMS(now, started time.Time) int64 {
	if started.IsZero() {
		return 0
	}
	return max(0, now.Sub(started).Milliseconds())
}
