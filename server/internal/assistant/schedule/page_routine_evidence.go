package schedule

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

type PageRoutineRunStore interface {
	AssistantPage(context.Context, string) (*db.AssistantPageRow, error)
	AssistantPageReadings(context.Context, string, int) ([]db.AssistantPageReadingRow, error)
	AssistantPageVersion(context.Context, string, int64) (*db.AssistantPageVersionRow, error)
}

type PageRoutineRunStoreHost interface {
	PageRoutineRunStore() PageRoutineRunStore
}

func (c *Component) PageRoutineRunStore() (PageRoutineRunStore, bool) {
	host, ok := c.host.(PageRoutineRunStoreHost)
	if !ok {
		return nil, false
	}
	store := host.PageRoutineRunStore()
	return store, store != nil
}

// pageRoutineRunWriteStatus is a string alias: application code adds no named primitive type to the ratchet.
type pageRoutineRunWriteStatus = string

const (
	pageRoutineRunCurrent    pageRoutineRunWriteStatus = "current"
	pageRoutineRunMissing    pageRoutineRunWriteStatus = "missing"
	pageRoutineRunSuperseded pageRoutineRunWriteStatus = "superseded"
	pageRoutineRunUnreadable pageRoutineRunWriteStatus = "unreadable"
)

// PageRoutineRunEvidence is the scheduler's narrow page-evidence port. Status is current only when the latest
// persisted effect required for the page belongs to run; otherwise it is missing, superseded or unreadable. Writer,
// at and version are non-private evidence for structured scheduler logs. Writer never carries a note or device.
//
// A watch page requires its latest reading to be a routine write by run's canonical machine/session at or after its
// start. A view-only routine instead uses the current page version's stored writer and time. Neither path reads or
// returns page content, and neither writes or retries anything.
func (c *Component) PageRoutineRunEvidence(ctx context.Context, task Task, run ScheduleRun) (status string, writer db.AssistantPageWriter, at time.Time, version int64) {
	state, writer, at, version := c.pageRoutineRunEvidence(ctx, task, run)
	return string(state), writer, at, version
}

func (c *Component) pageRoutineRunEvidence(ctx context.Context, task Task, run ScheduleRun) (pageRoutineRunWriteStatus, db.AssistantPageWriter, time.Time, int64) {
	if task.PageID == "" {
		return pageRoutineRunMissing, db.AssistantPageWriter{}, time.Time{}, 0
	}
	if run.RefID != task.ID {
		return pageRoutineRunSuperseded, db.AssistantPageWriter{}, time.Time{}, 0
	}
	if run.ID == "" {
		return pageRoutineRunUnreadable, db.AssistantPageWriter{}, time.Time{}, 0
	}
	startedAt := run.At
	if startedAt.IsZero() {
		startedAt = run.Of
	}
	if startedAt.IsZero() {
		return pageRoutineRunUnreadable, db.AssistantPageWriter{}, time.Time{}, 0
	}
	startedAt = startedAt.UTC().Truncate(time.Microsecond)
	machine := cmp.Or(run.MachineID, task.RunMachineID)
	if machine == "" || run.SessionID == "" {
		return pageRoutineRunUnreadable, db.AssistantPageWriter{}, time.Time{}, 0
	}

	st, ok := c.PageRoutineRunStore()
	if !ok {
		return pageRoutineRunUnreadable, db.AssistantPageWriter{}, time.Time{}, 0
	}
	page, err := st.AssistantPage(ctx, task.PageID)
	if errors.Is(err, db.ErrAssistantPageNotFound) {
		return pageRoutineRunMissing, db.AssistantPageWriter{}, time.Time{}, 0
	}
	if err != nil {
		return pageRoutineRunUnreadable, db.AssistantPageWriter{}, time.Time{}, 0
	}
	if page == nil {
		return pageRoutineRunMissing, db.AssistantPageWriter{}, time.Time{}, 0
	}
	if page.ID != task.PageID {
		return pageRoutineRunUnreadable, db.AssistantPageWriter{}, time.Time{}, page.Version
	}
	if hasNonNullJSON(page.Watch) {
		return c.watchPageRoutineRunEvidence(ctx, st, page, machine, run.SessionID, run.ID, startedAt)
	}
	return c.viewPageRoutineRunEvidence(ctx, st, page, machine, run.SessionID, run.ID, startedAt)
}

func (c *Component) watchPageRoutineRunEvidence(ctx context.Context, st PageRoutineRunStore, page *db.AssistantPageRow, machine, session, runID string, startedAt time.Time) (pageRoutineRunWriteStatus, db.AssistantPageWriter, time.Time, int64) {
	rows, err := st.AssistantPageReadings(ctx, page.ID, 1)
	if err != nil {
		return pageRoutineRunUnreadable, db.AssistantPageWriter{}, time.Time{}, page.Version
	}
	if len(rows) == 0 {
		return pageRoutineRunMissing, db.AssistantPageWriter{}, time.Time{}, page.Version
	}
	latest := rows[0]
	writer := pageRoutineRunWriter(latest.ByKind, latest.ByMachine, latest.BySession, latest.ByRunID)
	if latest.PageID != page.ID || latest.At.IsZero() {
		return pageRoutineRunUnreadable, writer, time.Time{}, page.Version
	}
	at := latest.At.UTC().Truncate(time.Microsecond)
	if at.Before(startedAt) {
		return pageRoutineRunMissing, writer, at, page.Version
	}
	if latest.ByKind != db.AssistantPageByRoutine || latest.ByMachine != machine || latest.BySession != session || latest.ByRunID != runID {
		return pageRoutineRunSuperseded, writer, at, page.Version
	}
	return pageRoutineRunCurrent, writer, at, page.Version
}

func (c *Component) viewPageRoutineRunEvidence(ctx context.Context, st PageRoutineRunStore, page *db.AssistantPageRow, machine, session, runID string, startedAt time.Time) (pageRoutineRunWriteStatus, db.AssistantPageWriter, time.Time, int64) {
	current, err := st.AssistantPageVersion(ctx, page.ID, page.Version)
	if errors.Is(err, db.ErrAssistantPageVersionNotFound) {
		return pageRoutineRunMissing, db.AssistantPageWriter{}, time.Time{}, page.Version
	}
	if err != nil {
		return pageRoutineRunUnreadable, db.AssistantPageWriter{}, time.Time{}, page.Version
	}
	if current == nil {
		return pageRoutineRunMissing, db.AssistantPageWriter{}, time.Time{}, page.Version
	}
	writer := pageRoutineRunWriter(current.By.Kind, current.By.Machine, current.By.Session, current.By.RunID)
	if current.PageID != page.ID || current.Version != page.Version || current.At.IsZero() {
		return pageRoutineRunUnreadable, writer, time.Time{}, page.Version
	}
	at := current.At.UTC().Truncate(time.Microsecond)
	if at.Before(startedAt) {
		return pageRoutineRunMissing, writer, at, page.Version
	}
	if current.By.Kind != db.AssistantPageByRoutine || current.By.Machine != machine || current.By.Session != session || current.By.RunID != runID {
		return pageRoutineRunSuperseded, writer, at, page.Version
	}
	return pageRoutineRunCurrent, writer, at, page.Version
}

func hasNonNullJSON(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

func pageRoutineRunWriter(kind, machine, session, runID string) db.AssistantPageWriter {
	return db.AssistantPageWriter{Kind: kind, Machine: machine, Session: session, RunID: runID}
}

// LatestPageRoutineRun returns the machine, session, run ID and start time of task's latest started run. sameMachine is
// the caller's physical-machine identity predicate, including any aliases known to its device registry.
func LatestPageRoutineRun(runs []ScheduleRun, sending bool, task Task, sameMachine func(string, string) bool) (machine, session, runID string, startedAt time.Time, ok bool) {
	for i := len(runs) - 1; i >= 0; i-- {
		r := runs[i]
		if r.RefID != task.ID || r.Status == RunSkipped || r.SessionID == "" || r.Conversation == "source" {
			continue
		}
		at := r.At
		if at.IsZero() {
			at = r.Of
		}
		// While a resumed run is mid-dispatch, task.LastRun has already advanced ahead of the previous run's history entry.
		if sending && task.LastRun.After(at) && r.SessionID == task.RunSessionID &&
			(r.MachineID == "" || task.RunMachineID == "" || sameMachine(r.MachineID, task.RunMachineID)) {
			at = task.LastRun
		}
		return cmp.Or(r.MachineID, task.RunMachineID), r.SessionID, r.ID, at, true
	}
	if !task.LastRun.IsZero() {
		sess := cmp.Or(task.LastSessionID, task.RunSessionID)
		if sess != "" {
			return task.RunMachineID, sess, "", task.LastRun, true
		}
	}
	return "", "", "", time.Time{}, false
}
