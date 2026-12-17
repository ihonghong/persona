package taskapp

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	taskprojection "github.com/nwverse/persona/server/internal/assistant/task/projection"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/assistant/usagelimit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// FindListedSession finds the row in list with SessionID == id, else the unique row whose Aliases name id.
func FindListedSession(list []proto.Session, id string) (proto.Session, bool) {
	var aliasMatch proto.Session
	aliases := 0
	for _, c := range list {
		if c.SessionID == id {
			return c, true
		}
		if slices.Contains(c.Aliases(), id) {
			aliasMatch = c
			aliases++
		}
	}
	if aliases == 1 {
		return aliasMatch, true
	}
	return proto.Session{}, false
}

// FastDoneSessionReady checks the pure session-level prerequisites for fast done-report settlement.
func FastDoneSessionReady(
	c proto.Session,
	now time.Time,
	hasPendingInput, queuedOut, hasTurnError, rateLimited, limitWaiting bool,
) bool {
	if c.Starting || c.Status != proto.StatusDone && c.Status != proto.StatusIdle ||
		c.State == proto.StateNeedsYou || c.PendingInteractions > 0 ||
		c.State == proto.StateWorking && !c.BackgroundWorking ||
		len(c.Queued) > 0 || c.QueuedRelayed > 0 || hasPendingInput || queuedOut ||
		c.PendingSwitch != nil || c.PendingEffort != nil || c.BypassPending || c.UltracodePending ||
		strings.TrimSpace(c.TurnError) != "" || c.TurnErrorKind != "" || c.TurnErrorResumes ||
		rateLimited || limitWaiting || hasTurnError || taskprojection.AliveBackgroundWork(c, now) {
		return false
	}
	if w := c.Work; w != nil && w.Phase == proto.WorkBlocked &&
		((w.On == proto.WaitUser && !w.Deferred) || (w.On == proto.WaitTransient && !w.WakeAt.IsZero())) {
		return false
	}
	return true
}

// CleanlyStoppedAgent reports whether c is cleanly idle/unread with no active work, queue, loop, or wake.
func CleanlyStoppedAgent(c proto.Session) bool {
	w := c.Work
	return (c.State == proto.StateIdle || c.State == proto.StateUnread) &&
		(c.Status == proto.StatusIdle || c.Status == proto.StatusDone) &&
		!c.Starting && c.PendingInteractions == 0 && !c.AwaitsReply &&
		len(c.Queued) == 0 && c.Loop == nil && !c.TurnErrorResumes &&
		!c.BackgroundWorking && !c.BackgroundWaiting && !todoruntime.BackgroundRunning(c) &&
		(w == nil || w.Phase != proto.WorkBlocked && w.InteractionID == "" && w.WakeAt.IsZero())
}

func laterTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// EvaluateStuckTask decides whether a supervised task is stuck at now and returns (cause, since, key, minutes, ok).
func EvaluateStuckTask(
	failedStart, cancelled, hasDoneAt, hasWaits, starting bool,
	doneAt time.Time,
	createdAt time.Time,
	reopenedAt *time.Time,
	state string,
	parkUntil time.Time,
	handled, progressAt, supProgressAt time.Time,
	agentCount int,
	linkedAt []time.Time,
	agents []proto.Session,
	now time.Time,
	failedLookback, stuckAfter time.Duration,
) (cause string, since time.Time, key string, minutes int, ok bool) {
	if cancelled {
		return "", time.Time{}, "", 0, false
	}
	if failedStart {
		if now.Sub(doneAt) > failedLookback || state == "accepted" || state == "cancelled" || handled.After(doneAt) {
			return "", time.Time{}, "", 0, false
		}
		stamp := doneAt.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
		return "failed", doneAt, "failed@" + stamp + "@" + stamp, int(now.Sub(doneAt).Minutes()), true
	}
	if hasDoneAt {
		return "", time.Time{}, "", 0, false
	}
	clock := laterTime(laterTime(createdAt, handled), progressAt)
	if reopenedAt != nil {
		clock = laterTime(clock, *reopenedAt)
	}
	switch state {
	case "", reviewReworkState:
	case parkedState:
		if parkUntil.IsZero() || parkUntil.After(now) {
			return "", time.Time{}, "", 0, false
		}
		clock = laterTime(clock, parkUntil.Add(stuckAfter))
	default:
		return "", time.Time{}, "", 0, false
	}
	if hasWaits || starting {
		return "", time.Time{}, "", 0, false
	}
	if !supProgressAt.IsZero() {
		clock = laterTime(clock, supProgressAt)
	}
	for _, at := range linkedAt {
		clock = laterTime(clock, at)
	}
	working := false
	for _, c := range agents {
		if taskprojection.DefersStuckWatch(c, now, state == parkedState) || usagelimit.Waiting(c, now) {
			return "", time.Time{}, "", 0, false
		}
		clock = laterTime(clock, taskprojection.LastSessionProgress(c))
		working = working || c.State == proto.StateWorking
	}
	if now.Sub(clock) < stuckAfter {
		return "", time.Time{}, "", 0, false
	}
	cause = "no_progress"
	switch {
	case agentCount == 0:
		cause = "not_started"
	case !working:
		cause = "stopped"
	}
	return cause, clock, cause + "@" + clock.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano), int(now.Sub(clock).Minutes()), true
}

// EvaluateTaskOrphan computes the orphan reason, key, since, anchor machine/session, and error detail.
func EvaluateTaskOrphan(
	count int,
	agentAt func(i int) (machine, session string, listed bool, c proto.Session, why string),
) (reason, key, machine, session, detail string, since time.Time, ok bool) {
	if count == 0 {
		return "", "", "", "", "", time.Time{}, false
	}
	rank := map[string]int{"error": 3, "offline": 2, "closed": 1}
	ids := make([]string, 0, count)
	var moved time.Time
	for i := range count {
		m, sid, listed, c, why := agentAt(i)
		if why == "" {
			return "", "", "", "", "", time.Time{}, false
		}
		ids = append(ids, m+"/"+sid)
		if listed && c.UpdatedAt.After(moved) {
			moved = c.UpdatedAt
		}
		if rank[why] > rank[reason] {
			reason, machine, session, detail = why, m, sid, ""
			if why == "error" {
				detail = textfmt.Clip(textfmt.OneLine(c.TurnError), 160)
			}
		}
	}
	slices.Sort(ids)
	return reason, "orphaned:" + strings.Join(ids, ",") + "@" + moved.UTC().Format(time.RFC3339), machine, session, detail, moved.UTC(), true
}

// SessionHasCommitProgress reports whether c's text or activity indicates git commit/push progress.
func SessionHasCommitProgress(c proto.Session) bool {
	combined := strings.ToLower(c.LastText + " " + c.Activity)
	for _, kw := range []string{"pushed", "push ", "commit", "committed", "git push"} {
		if strings.Contains(combined, kw) {
			return true
		}
	}
	return strings.Contains(combined, "提交") || strings.Contains(combined, "推送") // i18n-ignore: matches agent transcript output
}

// SessionResumableAfterOutage reports whether a listed session can safely accept an automatic recovery wake.
func SessionResumableAfterOutage(c proto.Session, closed, invalidArg bool) bool {
	if c.Assistant || c.Starting {
		return true
	}
	if closed || c.Status == proto.StatusOffline || c.Status == proto.StatusInterrupted ||
		c.State == proto.StateNeedsYou || c.PendingInteractions > 0 {
		return false
	}
	if c.TurnError != "" && (c.TurnErrorKind != proto.TurnErrorTransient || invalidArg) &&
		!proto.SilentTurnKind(c.TurnErrorKind) {
		return false
	}
	return true
}

// UnresumableReason formats why a node-recovery target cannot be woken automatically.
func UnresumableReason(listed, closed, rebooted bool, c proto.Session) string {
	switch {
	case !listed:
		if rebooted {
			return "session missing after node reboot"
		}
		return "session not listed after reconnect"
	case c.Status == proto.StatusInterrupted:
		return "terminal process interrupted by node reboot"
	case closed || c.Status == proto.StatusOffline:
		return "agent tab or process closed"
	case c.State == proto.StateNeedsYou || c.PendingInteractions > 0:
		return "agent waits on an approval/question card"
	case c.TurnError != "":
		return "agent stopped on error: " + textfmt.Clip(textfmt.OneLine(c.TurnError), 120)
	default:
		return "agent cannot resume automatically"
	}
}

// NodeMatchTokens collects distinct normalized machine identifiers for cross-node waiter matching.
func NodeMatchTokens(machineID, machineName, hostname string) []string {
	var out []string
	for _, raw := range []string{machineID, machineName, hostname} {
		v := strings.ToLower(strings.TrimSpace(raw))
		if len(v) < 2 || slices.Contains(out, v) {
			continue
		}
		out = append(out, v)
	}
	return out
}

// MatchesNodeTokens reports whether text mentions any token in tokens (case-insensitive).
func MatchesNodeTokens(text string, tokens []string) bool {
	if text == "" || len(tokens) == 0 {
		return false
	}
	lower := strings.ToLower(text)
	for _, tok := range tokens {
		if strings.Contains(lower, tok) {
			return true
		}
	}
	return false
}

// WaitingOnNodeStep checks whether an agent on another machine is waiting on work tied to tokens.
func WaitingOnNodeStep(c proto.Session, tokens []string) (string, bool) {
	if len(tokens) == 0 {
		return "", false
	}
	for bg := range c.BlockingBackground() {
		if MatchesNodeTokens(bg.Command, tokens) || MatchesNodeTokens(bg.Description, tokens) {
			label := cmp.Or(strings.TrimSpace(bg.Description), strings.TrimSpace(bg.Command), string(bg.Kind))
			return fmt.Sprintf("background %s %q", cmp.Or(string(bg.Kind), "task"), textfmt.Clip(textfmt.OneLine(label), 120)), true
		}
	}
	if c.Work != nil && (c.Work.Phase == proto.WorkBlocked || c.Work.Wait != "" || c.Work.Line != "") {
		if MatchesNodeTokens(c.Work.Wait, tokens) || MatchesNodeTokens(c.Work.Line, tokens) {
			label := cmp.Or(strings.TrimSpace(c.Work.Wait), strings.TrimSpace(c.Work.Line))
			return fmt.Sprintf("waiting on %q", textfmt.Clip(textfmt.OneLine(label), 120)), true
		}
	}
	if MatchesNodeTokens(c.Activity, tokens) && (c.BackgroundWorking || c.BackgroundWaiting || c.State == proto.StateWorking) {
		return fmt.Sprintf("step %q", textfmt.Clip(textfmt.OneLine(c.Activity), 120)), true
	}
	return "", false
}

// SessionNeedsFreeze reports whether an active session on a reconnecting node should be paused before coverage checks.
func SessionNeedsFreeze(c proto.Session, closed bool) bool {
	if c.Assistant || closed || c.Status == proto.StatusOffline || c.Status == proto.StatusInterrupted {
		return false
	}
	return c.Status == proto.StatusWorking || c.State == proto.StateWorking ||
		c.BackgroundWorking || c.BackgroundWaiting || c.BlockingBackgroundCount() > 0
}

// DetectDivergingProgress reports whether both the returning node's agent and a replacement agent on another node
// made conflicting progress/commits during the outage.
func DetectDivergingProgress(
	oldMachine, oldSession, oldStep string, oldListed bool, oldSess proto.Session,
	otherMachine, otherSession, otherTitle string, otherLinkedAt time.Time, otherListed bool, otherSess proto.Session,
	outageStart time.Time,
) (string, bool) {
	if !oldListed || !otherListed {
		return "", false
	}
	oldProgressed := !outageStart.IsZero() && oldSess.UpdatedAt.After(outageStart)
	otherProgressed := !outageStart.IsZero() && (otherSess.UpdatedAt.After(outageStart) || otherLinkedAt.After(outageStart))
	if !oldProgressed || !otherProgressed {
		return "", false
	}
	sameBranch := oldSess.Branch != "" && otherSess.Branch != "" && oldSess.Branch == otherSess.Branch
	if !sameBranch && !(SessionHasCommitProgress(oldSess) && SessionHasCommitProgress(otherSess)) {
		return "", false
	}
	branchNote := ""
	if sameBranch {
		branchNote = fmt.Sprintf("on branch %s ", oldSess.Branch)
	}
	oldNote := textfmt.Clip(textfmt.OneLine(cmp.Or(oldSess.LastText, oldSess.Activity, oldStep)), 120)
	otherNote := textfmt.Clip(textfmt.OneLine(cmp.Or(otherSess.LastText, otherSess.Activity, otherTitle)), 120)
	return fmt.Sprintf("%sboth %s/%s (%s) and %s/%s (%s) made progress/commits; supervisor must choose which side to keep",
		branchNote, oldMachine, oldSession, oldNote, otherMachine, otherSession, otherNote), true
}

// AffectedStepSummary summarizes what step a node-recovery target was running.
func AffectedStepSummary(stage string, c proto.Session, machineName string, isWaiter bool) string {
	for bg := range c.BlockingBackground() {
		label := cmp.Or(strings.TrimSpace(bg.Description), strings.TrimSpace(bg.Command), string(bg.Kind))
		return fmt.Sprintf("background %s %q", cmp.Or(string(bg.Kind), "task"), textfmt.Clip(textfmt.OneLine(label), 120))
	}
	if c.Work != nil && (c.Work.Wait != "" || c.Work.Line != "") {
		return textfmt.Clip(textfmt.OneLine(cmp.Or(c.Work.Wait, c.Work.Line)), 120)
	}
	if c.Plan != nil && strings.TrimSpace(c.Plan.Current) != "" {
		return textfmt.Clip(textfmt.OneLine(c.Plan.Current), 120)
	}
	if strings.TrimSpace(c.Activity) != "" {
		return textfmt.Clip(textfmt.OneLine(c.Activity), 120)
	}
	if strings.TrimSpace(stage) != "" {
		return "stage " + stage
	}
	if strings.TrimSpace(c.LastText) != "" {
		return textfmt.Clip(textfmt.OneLine(c.LastText), 120)
	}
	if isWaiter {
		return fmt.Sprintf("background job waiting on node %s", machineName)
	}
	return fmt.Sprintf("in-flight step on node %s", machineName)
}

// RecoveryEventHeader describes a node reconnect/reboot event in one line.
func RecoveryEventHeader(machineName string, rebooted bool, outageMin int) string {
	if rebooted {
		if outageMin > 0 {
			return fmt.Sprintf("node %s rebooted and reconnected after %dm offline", machineName, outageMin)
		}
		return fmt.Sprintf("node %s rebooted and reconnected", machineName)
	}
	return fmt.Sprintf("node %s reconnected after %dm offline", machineName, outageMin)
}

// FormatRecoveryWakeMessage formats the wake message sent to a resumable agent after node recovery.
func FormatRecoveryWakeMessage(machineName string, rebooted bool, outageMin int, step string, isWaiter bool) string {
	header := RecoveryEventHeader(machineName, rebooted, outageMin)
	if isWaiter {
		return fmt.Sprintf("[Node recovery] Target %s. Your %s may have been interrupted and its results lost during the outage. Check the remote state, re-submit any dropped job, and continue the task.",
			header, step)
	}
	return fmt.Sprintf("[Node recovery] Host %s. Your %s and any background commands, Monitors, or tunnels may have been interrupted or lost. Verify local state, re-submit dropped work, and continue.",
		header, step)
}

// EvaluateAgentGone returns the orphan reason ("offline", "closed", "error", or "") for one agent.
func EvaluateAgentGone(reachable, listed bool, connected time.Time, reconnectWait time.Duration, c proto.Session, closed, wakePending bool, now time.Time) string {
	if !reachable {
		return "offline"
	}
	if !connected.IsZero() && now.Sub(connected) < reconnectWait {
		return ""
	}
	if !listed {
		return "closed"
	}
	switch {
	case c.Assistant || c.Starting || !closed:
		return ""
	case c.State == proto.StateNeedsYou || c.PendingInteractions > 0 || len(c.Queued) > 0:
		return ""
	case wakePending || usagelimit.Waiting(c, now):
		return ""
	case c.TurnError != "" && !proto.SilentTurnKind(c.TurnErrorKind):
		return "error"
	}
	return "closed"
}

// QuietTurnKind classifies an outputless turn as TurnErrorStopped, TurnErrorNoOutput, or "".
func QuietTurnKind(items []proto.Item, stopped bool) string {
	none, userStopped := turnread.WithoutOutput(items)
	switch {
	case !none:
		return ""
	case stopped:
		return proto.TurnErrorStopped
	case userStopped:
		return ""
	}
	return proto.TurnErrorNoOutput
}

// ClassifyRecoveryCoverage determines whether work on a returning node was already covered elsewhere
// or diverged in conflict. Returns kind (0=not covered, 1=covered, 2=conflict), by, and conflict detail.
func ClassifyRecoveryCoverage(
	done, cancelled bool,
	doneReason, prState, prURL string,
	outageStart time.Time,
	otherCount int,
	otherAt func(i int) (machine, session, title string, linkedAt time.Time, isWaiter, listed bool, sess proto.Session),
	onNodeCount int,
	onNodeAt func(i int) (machine, session, step string, linkedAt time.Time, listed bool, sess proto.Session),
) (kind int, by, detail string) {
	if done {
		if cancelled {
			return 1, "task cancelled", ""
		}
		return 1, cmp.Or(doneReason, "task completed"), ""
	}
	if prState == "merged" {
		return 1, "merged PR " + prURL, ""
	}
	bestIdx := -1
	var bestLinked time.Time
	for i := range otherCount {
		_, _, _, linkedAt, isWaiter, _, _ := otherAt(i)
		if isWaiter {
			continue
		}
		if bestIdx < 0 || linkedAt.After(bestLinked) {
			bestIdx, bestLinked = i, linkedAt
		}
	}
	if bestIdx < 0 {
		return 0, "", ""
	}
	om, osid, otitle, olinked, _, olisted, osess := otherAt(bestIdx)
	tookOver := false
	for i := range onNodeCount {
		_, _, _, linkedAt, _, _ := onNodeAt(i)
		if olinked.After(linkedAt) || !outageStart.IsZero() && olinked.After(outageStart) ||
			olisted && !outageStart.IsZero() && osess.UpdatedAt.After(outageStart) {
			tookOver = true
			break
		}
	}
	if !tookOver {
		return 0, "", ""
	}
	for i := range onNodeCount {
		m, sid, step, _, listed, sess := onNodeAt(i)
		if d, conflict := DetectDivergingProgress(m, sid, step, listed, sess, om, osid, otitle, olinked, olisted, osess, outageStart); conflict {
			return 2, "", d
		}
	}
	return 1, om + "/" + osid, ""
}

// TaskReportedDone reports whether c submitted a current-round done report on a non-waiting task.
func TaskReportedDone(
	waiting bool,
	hasSup bool,
	progressKind string,
	progressAt, supUpdatedAt time.Time,
	progressMachine, progressSession string,
	reopenedAt *time.Time,
	c proto.Session,
) (time.Time, bool) {
	if waiting || !hasSup || progressKind != "done" || progressAt.IsZero() || progressAt.Before(supUpdatedAt) {
		return time.Time{}, false
	}
	if progressMachine == "" || progressSession == "" || progressMachine != c.MachineID || progressSession != c.SessionID {
		return time.Time{}, false
	}
	if reopenedAt != nil && progressAt.Before(*reopenedAt) {
		return time.Time{}, false
	}
	return progressAt, true
}

// TrackClosedTurnLog records entry in an LRU slice capped at capSize; returns true on first sighting.
func TrackClosedTurnLog[T comparable](logs *[]T, entry T, capSize int) bool {
	s := *logs
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == entry {
			copy(s[i:], s[i+1:])
			s[len(s)-1] = entry
			return false
		}
	}
	if len(s) == capSize {
		s = slices.Delete(s, 0, 1)
	}
	*logs = append(s, entry)
	return true
}
