//go:build !assistant_shard || assistant_cards_views

package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/db"
)

// This is the optional schedule-host port the scheduler can assert without importing the assistant root.
type pageRoutineRunEvidencePort interface {
	PageRoutineRunEvidence(context.Context, Task, ScheduleRun) (string, db.AssistantPageWriter, time.Time, int64)
}

var _ pageRoutineRunEvidencePort = (*Component)(nil)

type pageRunEvidenceHost struct {
	*roundTrackingTestHost
	store PageRoutineRunStore
}

func (h *pageRunEvidenceHost) PageRoutineRunStore() PageRoutineRunStore { return h.store }

type pageRunEvidenceStore struct {
	platformtest.MemStore
	PageRoutineRunStore

	page        *db.AssistantPageRow
	pageErr     error
	readings    []db.AssistantPageReadingRow
	readingsErr error
	version     *db.AssistantPageVersionRow
	versionErr  error

	pageCalls, readingCalls, versionCalls int
}

var _ PageRoutineRunStore = (*pageRunEvidenceStore)(nil)

func (s *pageRunEvidenceStore) AssistantPage(context.Context, string) (*db.AssistantPageRow, error) {
	s.pageCalls++
	if s.pageErr != nil {
		return nil, s.pageErr
	}
	if s.page == nil {
		return nil, nil
	}
	out := *s.page
	out.View = append(json.RawMessage(nil), s.page.View...)
	out.Watch = append(json.RawMessage(nil), s.page.Watch...)
	return &out, nil
}

func (s *pageRunEvidenceStore) AssistantPageReadings(context.Context, string, int) ([]db.AssistantPageReadingRow, error) {
	s.readingCalls++
	if s.readingsErr != nil {
		return nil, s.readingsErr
	}
	out := append([]db.AssistantPageReadingRow(nil), s.readings...)
	for i := range out {
		out[i].Reading = append(json.RawMessage(nil), s.readings[i].Reading...)
	}
	return out, nil
}

func (s *pageRunEvidenceStore) AssistantPageVersion(context.Context, string, int64) (*db.AssistantPageVersionRow, error) {
	s.versionCalls++
	if s.versionErr != nil {
		return nil, s.versionErr
	}
	if s.version == nil {
		return nil, nil
	}
	out := *s.version
	out.View = append(json.RawMessage(nil), s.version.View...)
	return &out, nil
}

type pageRunEvidenceFixture struct {
	component *Component
	store     *pageRunEvidenceStore
	task      Task
	run       ScheduleRun
	start     time.Time
}

func newPageRunEvidenceFixture(watch bool) *pageRunEvidenceFixture {
	start := time.Date(2026, 12, 9, 10, 11, 12, 123456789, time.UTC)
	const pageID = "pg_00000000000000e1"
	page := &db.AssistantPageRow{ID: pageID, Status: db.AssistantPageActive, RoutineID: "rt_page", Version: 7}
	if watch {
		page.Watch = json.RawMessage(`{"question":"watch-question-canary","display":"status"}`)
	}
	store := &pageRunEvidenceStore{page: page}
	if watch {
		store.readings = []db.AssistantPageReadingRow{{
			ID: 1, PageID: pageID, Reading: json.RawMessage(`{"status":"problem","text":"reading-canary"}`),
			Note: "note-canary", ByKind: db.AssistantPageByRoutine, ByMachine: "server", BySession: "session-1", ByRunID: "run-1",
			At: start.UTC().Truncate(time.Microsecond),
		}}
	} else {
		store.version = &db.AssistantPageVersionRow{
			PageID: pageID, Version: page.Version, View: json.RawMessage(`{"secret":"view-canary"}`),
			By: db.AssistantPageWriter{Kind: db.AssistantPageByRoutine, Machine: "server", Session: "session-1", RunID: "run-1", Device: "device-canary", Note: "note-canary"},
			At: start.UTC().Truncate(time.Microsecond),
		}
	}
	component := New(&pageRunEvidenceHost{roundTrackingTestHost: &roundTrackingTestHost{runCtx: context.Background()}, store: store})
	return &pageRunEvidenceFixture{
		component: component, store: store, start: start,
		task: Task{ID: "rt_page", PageID: pageID, RunMachineID: "server"},
		run:  ScheduleRun{ID: "run-1", RefID: "rt_page", At: start, MachineID: "server", SessionID: "session-1"},
	}
}

func TestWatchPageRoutineRunEvidence(t *testing.T) {
	tests := []struct {
		name             string
		prepare          func(*pageRunEvidenceFixture)
		want             string
		wantPageCalls    int
		wantReadingCalls int
		wantVersion      int64
	}{
		{name: "current at run start database precision", want: "current", wantPageCalls: 1, wantReadingCalls: 1, wantVersion: 7},
		{name: "current later reading", prepare: func(f *pageRunEvidenceFixture) { f.store.readings[0].At = f.start.Add(time.Second) }, want: "current", wantPageCalls: 1, wantReadingCalls: 1, wantVersion: 7},
		{name: "run Of fallback", prepare: func(f *pageRunEvidenceFixture) { f.run.At = time.Time{}; f.run.Of = f.start }, want: "current", wantPageCalls: 1, wantReadingCalls: 1, wantVersion: 7},
		{name: "no reading", prepare: func(f *pageRunEvidenceFixture) { f.store.readings = nil }, want: "missing", wantPageCalls: 1, wantReadingCalls: 1, wantVersion: 7},
		{name: "same writer before run", prepare: func(f *pageRunEvidenceFixture) { f.store.readings[0].At = f.start.Add(-time.Microsecond) }, want: "missing", wantPageCalls: 1, wantReadingCalls: 1, wantVersion: 7},
		{name: "page missing", prepare: func(f *pageRunEvidenceFixture) { f.store.pageErr = db.ErrAssistantPageNotFound }, want: "missing", wantPageCalls: 1},
		{name: "page nil", prepare: func(f *pageRunEvidenceFixture) { f.store.page = nil }, want: "missing", wantPageCalls: 1},
		{name: "page unreadable", prepare: func(f *pageRunEvidenceFixture) { f.store.pageErr = errors.New("page secret") }, want: "unreadable", wantPageCalls: 1},
		{name: "readings unreadable", prepare: func(f *pageRunEvidenceFixture) { f.store.readingsErr = errors.New("reading secret") }, want: "unreadable", wantPageCalls: 1, wantReadingCalls: 1, wantVersion: 7},
		{name: "wrong writer kind", prepare: func(f *pageRunEvidenceFixture) { f.store.readings[0].ByKind = db.AssistantPageByAgent }, want: "superseded", wantPageCalls: 1, wantReadingCalls: 1, wantVersion: 7},
		{name: "wrong writer machine", prepare: func(f *pageRunEvidenceFixture) { f.store.readings[0].ByMachine = "other-machine" }, want: "superseded", wantPageCalls: 1, wantReadingCalls: 1, wantVersion: 7},
		{name: "wrong writer session", prepare: func(f *pageRunEvidenceFixture) { f.store.readings[0].BySession = "other-session" }, want: "superseded", wantPageCalls: 1, wantReadingCalls: 1, wantVersion: 7},
		{name: "earlier run in reused session", prepare: func(f *pageRunEvidenceFixture) { f.store.readings[0].ByRunID = "run-earlier" }, want: "superseded", wantPageCalls: 1, wantReadingCalls: 1, wantVersion: 7},
		{name: "zero reading time", prepare: func(f *pageRunEvidenceFixture) { f.store.readings[0].At = time.Time{} }, want: "unreadable", wantPageCalls: 1, wantReadingCalls: 1, wantVersion: 7},
		{name: "wrong reading page", prepare: func(f *pageRunEvidenceFixture) { f.store.readings[0].PageID = "pg_00000000000000e2" }, want: "unreadable", wantPageCalls: 1, wantReadingCalls: 1, wantVersion: 7},
		{name: "wrong page identity", prepare: func(f *pageRunEvidenceFixture) { f.store.page.ID = "pg_00000000000000e2" }, want: "unreadable", wantPageCalls: 1, wantVersion: 7},
		{name: "run belongs to another routine", prepare: func(f *pageRunEvidenceFixture) { f.run.RefID = "rt_other" }, want: "superseded"},
		{name: "run id unknown", prepare: func(f *pageRunEvidenceFixture) { f.run.ID = "" }, want: "unreadable"},
		{name: "run start unknown", prepare: func(f *pageRunEvidenceFixture) { f.run.At = time.Time{}; f.run.Of = time.Time{} }, want: "unreadable"},
		{name: "run session unknown", prepare: func(f *pageRunEvidenceFixture) { f.run.SessionID = "" }, want: "unreadable"},
		{name: "run machine unknown", prepare: func(f *pageRunEvidenceFixture) { f.run.MachineID = ""; f.task.RunMachineID = "" }, want: "unreadable"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newPageRunEvidenceFixture(true)
			if tc.prepare != nil {
				tc.prepare(f)
			}
			status, writer, at, version := f.component.PageRoutineRunEvidence(context.Background(), f.task, f.run)
			if status != tc.want || version != tc.wantVersion {
				t.Fatalf("evidence status/version = %s/%d, want %s/%d", status, version, tc.want, tc.wantVersion)
			}
			if f.store.pageCalls != tc.wantPageCalls || f.store.readingCalls != tc.wantReadingCalls || f.store.versionCalls != 0 {
				t.Fatalf("reads: page=%d readings=%d versions=%d, want %d/%d/0", f.store.pageCalls, f.store.readingCalls, f.store.versionCalls, tc.wantPageCalls, tc.wantReadingCalls)
			}
			if writer.Note != "" || writer.Device != "" {
				t.Fatal("evidence writer exposed private note or device metadata")
			}
			if tc.want == "current" {
				if writer.Kind != db.AssistantPageByRoutine || writer.Machine != "server" || writer.Session != "session-1" || writer.RunID != "run-1" {
					t.Fatalf("current writer = %+v, want exact run", writer)
				}
				if at.IsZero() || at.Nanosecond()%1000 != 0 {
					t.Fatalf("current evidence time = %s, want PostgreSQL microsecond precision", at)
				}
			}
		})
	}
}

func TestViewOnlyPageRoutineRunEvidence(t *testing.T) {
	tests := []struct {
		name             string
		prepare          func(*pageRunEvidenceFixture)
		want             string
		wantPageCalls    int
		wantVersionCalls int
		wantVersion      int64
	}{
		{name: "current version names run", want: "current", wantPageCalls: 1, wantVersionCalls: 1, wantVersion: 7},
		{name: "current version after run start", prepare: func(f *pageRunEvidenceFixture) { f.store.version.At = f.start.Add(time.Second) }, want: "current", wantPageCalls: 1, wantVersionCalls: 1, wantVersion: 7},
		{name: "same writer version before run", prepare: func(f *pageRunEvidenceFixture) { f.store.version.At = f.start.Add(-time.Microsecond) }, want: "missing", wantPageCalls: 1, wantVersionCalls: 1, wantVersion: 7},
		{name: "version missing", prepare: func(f *pageRunEvidenceFixture) { f.store.versionErr = db.ErrAssistantPageVersionNotFound }, want: "missing", wantPageCalls: 1, wantVersionCalls: 1, wantVersion: 7},
		{name: "version nil", prepare: func(f *pageRunEvidenceFixture) { f.store.version = nil }, want: "missing", wantPageCalls: 1, wantVersionCalls: 1, wantVersion: 7},
		{name: "page missing", prepare: func(f *pageRunEvidenceFixture) { f.store.pageErr = db.ErrAssistantPageNotFound }, want: "missing", wantPageCalls: 1},
		{name: "page unreadable", prepare: func(f *pageRunEvidenceFixture) { f.store.pageErr = errors.New("page secret") }, want: "unreadable", wantPageCalls: 1},
		{name: "version unreadable", prepare: func(f *pageRunEvidenceFixture) { f.store.versionErr = errors.New("version secret") }, want: "unreadable", wantPageCalls: 1, wantVersionCalls: 1, wantVersion: 7},
		{name: "wrong writer kind", prepare: func(f *pageRunEvidenceFixture) { f.store.version.By.Kind = db.AssistantPageByAgent }, want: "superseded", wantPageCalls: 1, wantVersionCalls: 1, wantVersion: 7},
		{name: "wrong writer machine", prepare: func(f *pageRunEvidenceFixture) { f.store.version.By.Machine = "other-machine" }, want: "superseded", wantPageCalls: 1, wantVersionCalls: 1, wantVersion: 7},
		{name: "wrong writer session", prepare: func(f *pageRunEvidenceFixture) { f.store.version.By.Session = "other-session" }, want: "superseded", wantPageCalls: 1, wantVersionCalls: 1, wantVersion: 7},
		{name: "earlier run in reused session", prepare: func(f *pageRunEvidenceFixture) { f.store.version.By.RunID = "run-earlier" }, want: "superseded", wantPageCalls: 1, wantVersionCalls: 1, wantVersion: 7},
		{name: "version does not match page", prepare: func(f *pageRunEvidenceFixture) { f.store.version.Version-- }, want: "unreadable", wantPageCalls: 1, wantVersionCalls: 1, wantVersion: 7},
		{name: "zero version time", prepare: func(f *pageRunEvidenceFixture) { f.store.version.At = time.Time{} }, want: "unreadable", wantPageCalls: 1, wantVersionCalls: 1, wantVersion: 7},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newPageRunEvidenceFixture(false)
			if tc.prepare != nil {
				tc.prepare(f)
			}
			status, writer, at, version := f.component.PageRoutineRunEvidence(context.Background(), f.task, f.run)
			if status != tc.want || version != tc.wantVersion {
				t.Fatalf("evidence status/version = %s/%d, want %s/%d", status, version, tc.want, tc.wantVersion)
			}
			if f.store.pageCalls != tc.wantPageCalls || f.store.versionCalls != tc.wantVersionCalls || f.store.readingCalls != 0 {
				t.Fatalf("reads: page=%d versions=%d readings=%d, want %d/%d/0", f.store.pageCalls, f.store.versionCalls, f.store.readingCalls, tc.wantPageCalls, tc.wantVersionCalls)
			}
			if writer.Note != "" || writer.Device != "" {
				t.Fatal("evidence writer exposed private note or device metadata")
			}
			if tc.want == "current" {
				if writer.Kind != db.AssistantPageByRoutine || writer.Machine != "server" || writer.Session != "session-1" || writer.RunID != "run-1" {
					t.Fatalf("current writer = %+v, want exact run", writer)
				}
				if at.IsZero() || at.Nanosecond()%1000 != 0 {
					t.Fatalf("current evidence time = %s, want PostgreSQL microsecond precision", at)
				}
			}
		})
	}
}

func TestPageRoutineRunEvidenceWithoutPageStoreIsUnreadable(t *testing.T) {
	f := newPageRunEvidenceFixture(true)
	component := New(&roundTrackingTestHost{runCtx: context.Background()})
	status, writer, at, version := component.PageRoutineRunEvidence(context.Background(), f.task, f.run)
	if status != "unreadable" || writer != (db.AssistantPageWriter{}) || !at.IsZero() || version != 0 {
		t.Fatalf("evidence without page store = %s/%+v/%s/%d, want unreadable with empty metadata", status, writer, at, version)
	}
}
