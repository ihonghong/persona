package closeoutgate

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
)

// FollowUp is the neutral live state of one follow-up to-do used by the
// finding coverage rules. Fields are unexported and built through NewFollowUp
// so the package adds no exported-field record.
type FollowUp struct {
	id         string
	parentID   string
	partOf     string
	title      string
	notes      string
	doneBy     string
	doneWhen   []string
	criteria   []db.TodoCriterion
	after      []string
	doneAt     *time.Time
	cancelled  bool
	concern    bool
	startError string
	supervised bool
}

// NewFollowUp builds the follow-up fact set.
func NewFollowUp(id, parentID, partOf, title, notes, doneBy, startError string, doneWhen []string,
	criteria []db.TodoCriterion, after []string, doneAt *time.Time, cancelled, concern, supervised bool) FollowUp {
	return FollowUp{id: id, parentID: parentID, partOf: partOf, title: title, notes: notes, doneBy: doneBy,
		doneWhen: doneWhen, criteria: criteria, after: after, doneAt: doneAt, cancelled: cancelled, concern: concern,
		startError: startError, supervised: supervised}
}

func (f FollowUp) usable() bool {
	return f.id != f.parentID && !f.concern && !f.cancelled && f.startError == "" && f.supervised
}

// HandoffBound reports whether the follow-up is structurally tied to the
// finding's exact next action.
func (f FollowUp) HandoffBound(next string) bool {
	if !f.usable() {
		return false
	}
	return f.partOf == f.parentID || taskapp.FindingDoneWhenHas(f.doneWhen, next) ||
		taskapp.FindingTextBinding(f.title, next) || taskapp.FindingTextBinding(f.notes, next)
}

// CompletedMet reports whether a finished follow-up proves the exact next
// action, matching the root's completedFollowUpActionMet.
func (f FollowUp) CompletedMet(next string) bool {
	if f.doneAt == nil || !f.usable() || !f.HandoffBound(next) {
		return false
	}
	if taskapp.FindingDoneWhenHas(f.doneWhen, next) {
		return taskapp.FindingActionMet(f.criteria, next)
	}
	return f.doneBy == db.DoneByReview && taskapp.FindingCriteriaSupervisorMet(f.criteria)
}

// OpenCovered reports whether an open follow-up may satisfy a finding, with
// the park-strand guard: a child listed in After strands the parent unless the
// parent is already done.
func (f FollowUp) OpenCovered(parentDone bool, next string) bool {
	if !f.usable() || !f.HandoffBound(next) {
		return false
	}
	if f.doneAt != nil {
		return f.CompletedMet(next)
	}
	return !containsString(f.after, f.parentID) || parentDone
}

// StaleResolved reports whether a follow-up resolves a stale confirmed finding:
// it must be finished and prove the exact next action, unless it was cancelled
// with a recorded owner abandonment (abandoned is computed by the root via the
// durable decision store).
func (f FollowUp) StaleResolved(next string, abandoned bool) bool {
	if f.doneAt == nil {
		return false
	}
	return f.CompletedMet(next) || f.cancelled && abandoned
}

// BoundNote returns the note suffix the auto-bind writes when a follow-up
// lacks the exact next action in its notes. Empty when already bound.
func BoundNote(existing, next string) string {
	if taskapp.FindingTextBinding(existing, next) {
		return ""
	}
	notes := strings.TrimRight(existing, "\n")
	if notes == "" {
		return "Finding: " + next
	}
	return notes + "\nFinding: " + next
}

// containsString reports whether xs contains want.
func containsString(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}
