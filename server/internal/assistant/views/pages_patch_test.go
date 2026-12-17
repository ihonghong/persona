package views

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/db"
)

const (
	patchTitleCanary   = "page-title-canary-5f27d1"
	patchReadingCanary = "reading-body-canary-88ac40"
	patchNoteCanary    = "reading-note-canary-19bd73"
	patchAlertCanary   = "alert-text-canary-63ce28"
	patchSecretCanary  = "store-secret-canary-f140a6"
)

type pagePatchStore struct {
	platformtest.MemStore
	PageStore

	mu       sync.Mutex
	page     db.AssistantPageRow
	readings []db.AssistantPageReadingRow

	addErr           error
	pageRead         func(*db.AssistantPageRow) (*db.AssistantPageRow, error)
	readingsRead     func([]db.AssistantPageReadingRow) ([]db.AssistantPageReadingRow, error)
	addPageMutate    func(*db.AssistantPageRow)
	readingTransform func(json.RawMessage) json.RawMessage

	updates                                                        []db.AssistantPageUpdate
	adds                                                           []db.NewAssistantPageReading
	pageCalls, readingCalls, clearRefreshCalls, evaluateAlertCalls int
}

var _ PageStore = (*pagePatchStore)(nil)

func clonePatchPage(p db.AssistantPageRow) *db.AssistantPageRow {
	out := p
	out.View = append(json.RawMessage(nil), p.View...)
	out.Watch = append(json.RawMessage(nil), p.Watch...)
	return &out
}

func clonePatchReadings(rows []db.AssistantPageReadingRow) []db.AssistantPageReadingRow {
	out := append([]db.AssistantPageReadingRow(nil), rows...)
	for i := range out {
		out[i].Reading = append(json.RawMessage(nil), rows[i].Reading...)
	}
	return out
}

func (s *pagePatchStore) UpdateAssistantPage(_ context.Context, update db.AssistantPageUpdate) (*db.AssistantPageRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.updates = append(s.updates, update)
	next := s.page
	if len(update.View) > 0 {
		next.View = append(json.RawMessage(nil), update.View...)
	}
	next.Version++
	next.UpdatedAt = update.At.UTC().Truncate(time.Microsecond)
	next.ContentAt = next.UpdatedAt
	s.page = next
	return clonePatchPage(next), nil
}

func (s *pagePatchStore) AddAssistantPageReading(_ context.Context, reading db.NewAssistantPageReading) (*db.AssistantPageRow, *db.AssistantPageReadingRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.adds = append(s.adds, reading)
	if s.addErr != nil {
		return nil, nil, s.addErr
	}
	next := s.page
	next.ClearedRefresh = s.page.RefreshMark()
	next.RefreshAskedAt, next.RefreshDevice, next.RefreshID = nil, "", ""
	next.UpdatedAt = reading.At.UTC().Truncate(time.Microsecond)
	next.ContentAt = next.UpdatedAt
	if s.addPageMutate != nil {
		s.addPageMutate(&next)
	}
	s.page = next
	stored := append(json.RawMessage(nil), reading.Reading...)
	if s.readingTransform != nil {
		stored = s.readingTransform(stored)
	}
	row := db.AssistantPageReadingRow{
		ID: int64(len(s.readings) + 1), PageID: reading.PageID, Reading: stored,
		AlertText: reading.AlertText, Note: reading.Note, ByKind: reading.ByKind,
		ByMachine: reading.ByMachine, BySession: reading.BySession, ByRunID: reading.ByRunID, At: next.ContentAt,
	}
	var previous *db.AssistantPageReadingRow
	if len(s.readings) > 0 {
		previous = &clonePatchReadings(s.readings)[0]
	}
	s.readings = append([]db.AssistantPageReadingRow{row}, s.readings...)
	return clonePatchPage(next), previous, nil
}

func (s *pagePatchStore) WithAssistantPageReading(ctx context.Context, write func(context.Context) (*db.AssistantPageRow, error)) error {
	_, err := write(ctx)
	return err
}

func (s *pagePatchStore) PatchAssistantPage(ctx context.Context, update db.AssistantPageUpdate, apply db.ApplyPagePatch, alert string, _, _ []byte) (*db.AssistantPageRow, bool, error) {
	view, reading, err := apply(s.page.View, s.page.Watch)
	if err != nil {
		return nil, false, err
	}
	update.View = view
	row, err := s.UpdateAssistantPage(ctx, update)
	if err != nil || len(reading) == 0 {
		return row, false, err
	}
	row, _, err = s.AddAssistantPageReading(ctx, db.NewAssistantPageReading{
		PageID: update.ID, Reading: reading, AlertText: alert, Note: update.By.Note, At: update.At,
		ByKind: update.By.Kind, ByMachine: update.By.Machine, BySession: update.By.Session, ByRunID: update.By.RunID,
	})
	return row, false, err
}

func (s *pagePatchStore) AssistantPage(_ context.Context, _ string) (*db.AssistantPageRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pageCalls++
	current := clonePatchPage(s.page)
	if s.pageRead != nil {
		return s.pageRead(current)
	}
	return current, nil
}

func (s *pagePatchStore) AssistantPageReadings(_ context.Context, _ string, _ int) ([]db.AssistantPageReadingRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.readingCalls++
	rows := clonePatchReadings(s.readings)
	if s.readingsRead != nil {
		return s.readingsRead(rows)
	}
	return rows, nil
}

func (s *pagePatchStore) ClearAssistantPageRefresh(_ context.Context, _ string, _ time.Time) (*db.AssistantPageRow, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clearRefreshCalls++
	return clonePatchPage(s.page), true, nil
}

func (s *pagePatchStore) EvaluateAssistantPageAlert(_ context.Context, _ string, _ bool, _ time.Duration, _ time.Time) (*db.AssistantPageRow, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.evaluateAlertCalls++
	return clonePatchPage(s.page), false, nil
}

type pagePatchFixture struct {
	component *Component
	store     *pagePatchStore
	hub       *fakeHub
	page      *db.AssistantPageRow
	writer    db.AssistantPageWriter
}

func newPagePatchFixture(t *testing.T) *pagePatchFixture {
	t.Helper()
	page := db.AssistantPageRow{
		ID: "pg_0000000000000001", Status: db.AssistantPageActive, Title: patchTitleCanary,
		OwnerKind: db.AssistantPageOwnerMain, RoutineID: "rt_patch", Version: 7,
		Watch:     json.RawMessage(`{"question":"watch-question-canary-71bd","display":"status","alert":{"when":"status","value":"problem"}}`),
		View:      json.RawMessage(`{"fallback":"Status","sections":[{"key":"main","items":[{"type":"text","key":"summary","text":"before"}]}]}`),
		UpdatedAt: time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC),
		ContentAt: time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC),
	}
	st := &pagePatchStore{page: page}
	hub := newFakeHub()
	component := newComponent(t, hub, st)
	return &pagePatchFixture{
		component: component, store: st, hub: hub, page: clonePatchPage(page),
		writer: db.AssistantPageWriter{Kind: db.AssistantPageByRoutine, Machine: "server", Session: "run-session-1", RunID: "run-1"},
	}
}

func (f *pagePatchFixture) input() pageToolInput {
	return pageToolInput{
		ID: f.page.ID, Reading: json.RawMessage(`{"text":"` + patchReadingCanary + `","status":"problem"}`),
		AlertText: patchAlertCanary, Note: patchNoteCanary,
	}
}

func (f *pagePatchFixture) armRefresh() {
	asked := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	f.store.page.RefreshAskedAt = &asked
	f.store.page.RefreshDevice = "fixture-device"
	f.store.page.RefreshID = "fixture-refresh"
	f.component.pages.events.refresh.active = map[string]*pageRefreshEntry{
		f.page.ID: {id: 1, mark: f.store.page.RefreshMark(), state: RefreshStateChecking, tapAt: asked},
	}
}

func decodePagePatchResult(t *testing.T, raw string) struct {
	ID        string    `json:"id"`
	Version   int64     `json:"version"`
	UpdatedAt time.Time `json:"updated_at"`
	Reading   bool      `json:"reading"`
	Patched   int       `json:"patched"`
} {
	t.Helper()
	var out struct {
		ID        string    `json:"id"`
		Version   int64     `json:"version"`
		UpdatedAt time.Time `json:"updated_at"`
		Reading   bool      `json:"reading"`
		Patched   int       `json:"patched"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("decode patch result: %v", err)
	}
	return out
}

func TestSemanticPageReadingEqualPreservesLargeIntegers(t *testing.T) {
	a := json.RawMessage(`{"n":9007199254740992}`)
	b := json.RawMessage(`{"n":9007199254740993}`)
	equal, err := semanticPageReadingEqual(a, b)
	if err != nil || equal {
		t.Fatalf("adjacent large integers compared equal: equal=%v err=%v", equal, err)
	}
	equal, err = semanticPageReadingEqual(json.RawMessage(`{"a":1,"n":9007199254740992}`), json.RawMessage(`{ "n":9007199254740992, "a":1 }`))
	if err != nil || !equal {
		t.Fatalf("semantic JSON equality lost object ordering tolerance: equal=%v err=%v", equal, err)
	}
}

func TestPagePatchReadingOnlyVerifiedWithoutVersionIncrement(t *testing.T) {
	f := newPagePatchFixture(t)
	f.armRefresh()
	// PostgreSQL JSONB and another encoder may choose different object order and whitespace. Acceptance is semantic.
	f.store.readingTransform = func(json.RawMessage) json.RawMessage {
		return json.RawMessage(`{"text":"` + patchReadingCanary + `", "status":"problem"}`)
	}
	beforeVersion := f.page.Version
	raw, err := f.component.pagePatch(context.Background(), f.store, f.page, f.writer, f.input())
	if err != nil {
		t.Fatalf("page patch: %v", err)
	}
	out := decodePagePatchResult(t, raw)
	if out.ID != f.page.ID || out.Version != beforeVersion || !out.Reading || out.Patched != 0 {
		t.Fatalf("patch result identity/version/flags = %+v", out)
	}
	if len(f.store.updates) != 0 || len(f.store.adds) != 1 {
		t.Fatalf("write calls: updates=%d readings=%d, want 0 and exactly 1", len(f.store.updates), len(f.store.adds))
	}
	if f.store.pageCalls != 1 || f.store.readingCalls != 1 {
		t.Fatalf("readback calls: page=%d readings=%d, want exactly 1 each (alert must not re-read)", f.store.pageCalls, f.store.readingCalls)
	}
	if f.store.page.Version != beforeVersion {
		t.Fatalf("stored version = %d, want unchanged %d", f.store.page.Version, beforeVersion)
	}
	latest := f.store.readings[0]
	if !out.UpdatedAt.Equal(f.store.page.UpdatedAt) || !out.UpdatedAt.Equal(f.store.page.ContentAt) || !out.UpdatedAt.Equal(latest.At) {
		t.Fatalf("response/readback/reading timestamps differ: response=%s updated=%s content=%s reading=%s", out.UpdatedAt, f.store.page.UpdatedAt, f.store.page.ContentAt, latest.At)
	}
	if latest.ByKind != db.AssistantPageByRoutine || latest.ByMachine != f.writer.Machine || latest.BySession != f.writer.Session {
		t.Fatalf("latest writer = %q/%q/%q, want current routine run", latest.ByKind, latest.ByMachine, latest.BySession)
	}
	equal, err := semanticPageReadingEqual(f.store.adds[0].Reading, latest.Reading)
	if err != nil || !equal {
		t.Fatalf("stored reading is not semantically current: equal=%t err=%v", equal, err)
	}
	if f.store.clearRefreshCalls != 1 || f.store.evaluateAlertCalls != 1 {
		t.Fatalf("verified side effects: clear_refresh=%d evaluate_alert=%d, want 1 each", f.store.clearRefreshCalls, f.store.evaluateAlertCalls)
	}
	if _, _, _, ok := f.component.PageRefreshOf(f.page.ID); ok {
		t.Fatal("verified reading did not clear the pending manual refresh")
	}
}

func TestPagePatchCombinedItemsAndReadingIncrementsVersionOnce(t *testing.T) {
	f := newPagePatchFixture(t)
	in := f.input()
	in.Items = json.RawMessage(`[{"type":"text","key":"summary","text":"after"}]`)
	beforeVersion := f.page.Version
	raw, err := f.component.pagePatch(context.Background(), f.store, f.page, f.writer, in)
	if err != nil {
		t.Fatalf("combined page patch: %v", err)
	}
	out := decodePagePatchResult(t, raw)
	if out.Version != beforeVersion+1 || out.Patched != 1 || !out.Reading {
		t.Fatalf("combined patch result = %+v, want one version increment, one item and reading", out)
	}
	if len(f.store.updates) != 1 || len(f.store.adds) != 1 {
		t.Fatalf("write calls: updates=%d readings=%d, want exactly 1 each", len(f.store.updates), len(f.store.adds))
	}
	if f.store.page.Version != beforeVersion+1 || f.store.updates[0].Expected != 0 {
		t.Fatalf("stored version=%d update expected=%d, want %d and the default unversioned patch", f.store.page.Version, f.store.updates[0].Expected, beforeVersion+1)
	}
	latest := f.store.readings[0]
	if !out.UpdatedAt.Equal(f.store.page.UpdatedAt) || !out.UpdatedAt.Equal(f.store.page.ContentAt) || !out.UpdatedAt.Equal(latest.At) {
		t.Fatalf("combined patch timestamps differ: response=%s updated=%s content=%s reading=%s", out.UpdatedAt, f.store.page.UpdatedAt, f.store.page.ContentAt, latest.At)
	}
	if f.store.pageCalls != 1 || f.store.readingCalls != 1 || f.store.clearRefreshCalls != 1 || f.store.evaluateAlertCalls != 1 {
		t.Fatalf("combined verification/side effects: page=%d readings=%d clear=%d evaluate=%d", f.store.pageCalls, f.store.readingCalls, f.store.clearRefreshCalls, f.store.evaluateAlertCalls)
	}
}

func TestPagePatchReadbackFailuresDoNotSucceedAlertOrRewrite(t *testing.T) {
	readError := func(*db.AssistantPageRow) (*db.AssistantPageRow, error) {
		return nil, errors.New("read failed " + patchSecretCanary)
	}
	mutatePage := func(fn func(*db.AssistantPageRow)) func(*db.AssistantPageRow) (*db.AssistantPageRow, error) {
		return func(current *db.AssistantPageRow) (*db.AssistantPageRow, error) {
			fn(current)
			return current, nil
		}
	}
	mutateReading := func(fn func(*db.AssistantPageReadingRow)) func([]db.AssistantPageReadingRow) ([]db.AssistantPageReadingRow, error) {
		return func(rows []db.AssistantPageReadingRow) ([]db.AssistantPageReadingRow, error) {
			fn(&rows[0])
			return rows, nil
		}
	}
	tests := []struct {
		name             string
		items            bool
		addErr           error
		addPageMutate    func(*db.AssistantPageRow)
		pageRead         func(*db.AssistantPageRow) (*db.AssistantPageRow, error)
		readingsRead     func([]db.AssistantPageReadingRow) ([]db.AssistantPageReadingRow, error)
		wantLog          string
		wantPageReads    int
		wantReadingReads int
	}{
		{name: "page read error", pageRead: readError, wantLog: "write_status=unreadable reason=page_read_failed", wantPageReads: 1},
		{name: "page not found", pageRead: func(*db.AssistantPageRow) (*db.AssistantPageRow, error) { return nil, db.ErrAssistantPageNotFound }, wantLog: "write_status=missing reason=page_missing", wantPageReads: 1},
		{name: "page no row", pageRead: func(*db.AssistantPageRow) (*db.AssistantPageRow, error) { return nil, nil }, wantLog: "write_status=missing reason=page_missing", wantPageReads: 1},
		{name: "reading write returned incremented version", addPageMutate: func(p *db.AssistantPageRow) { p.Version++ }, wantLog: "write_status=unreadable reason=write_version_mismatch", wantPageReads: 1},
		{name: "page version superseded", pageRead: mutatePage(func(p *db.AssistantPageRow) { p.Version++ }), wantLog: "write_status=superseded reason=page_version_superseded", wantPageReads: 1},
		{name: "page updated at mismatch", pageRead: mutatePage(func(p *db.AssistantPageRow) { p.UpdatedAt = p.UpdatedAt.Add(-time.Microsecond) }), wantLog: "write_status=unreadable reason=page_updated_mismatch", wantPageReads: 1},
		{name: "page content at superseded", pageRead: mutatePage(func(p *db.AssistantPageRow) { p.ContentAt = p.ContentAt.Add(time.Microsecond) }), wantLog: "write_status=superseded reason=page_content_superseded", wantPageReads: 1},
		{name: "readings read error", readingsRead: func([]db.AssistantPageReadingRow) ([]db.AssistantPageReadingRow, error) {
			return nil, errors.New("read failed " + patchSecretCanary)
		}, wantLog: "write_status=unreadable reason=reading_read_failed", wantPageReads: 1, wantReadingReads: 1},
		{name: "no latest reading", readingsRead: func([]db.AssistantPageReadingRow) ([]db.AssistantPageReadingRow, error) { return nil, nil }, wantLog: "write_status=missing reason=reading_missing", wantPageReads: 1, wantReadingReads: 1},
		{name: "same writer wrong content", readingsRead: mutateReading(func(r *db.AssistantPageReadingRow) {
			r.Reading = json.RawMessage(`{"status":"ok","text":"different-reading-canary"}`)
		}), wantLog: "write_status=unreadable reason=reading_content_mismatch", wantPageReads: 1, wantReadingReads: 1},
		{name: "wrong timestamp", readingsRead: mutateReading(func(r *db.AssistantPageReadingRow) { r.At = r.At.Add(-time.Microsecond) }), wantLog: "write_status=missing reason=reading_timestamp_mismatch", wantPageReads: 1, wantReadingReads: 1},
		{name: "wrong writer kind", readingsRead: mutateReading(func(r *db.AssistantPageReadingRow) { r.ByKind = db.AssistantPageByAgent }), wantLog: "write_status=superseded reason=reading_superseded", wantPageReads: 1, wantReadingReads: 1},
		{name: "wrong writer machine", readingsRead: mutateReading(func(r *db.AssistantPageReadingRow) { r.ByMachine = "other-machine" }), wantLog: "write_status=superseded reason=reading_superseded", wantPageReads: 1, wantReadingReads: 1},
		{name: "wrong writer session", readingsRead: mutateReading(func(r *db.AssistantPageReadingRow) { r.BySession = "other-session" }), wantLog: "write_status=superseded reason=reading_superseded", wantPageReads: 1, wantReadingReads: 1},
		{name: "newer different writer", readingsRead: mutateReading(func(r *db.AssistantPageReadingRow) { r.At = r.At.Add(time.Second); r.BySession = "newer-session" }), wantLog: "write_status=superseded reason=reading_superseded", wantPageReads: 1, wantReadingReads: 1},
		{name: "malformed stored reading", readingsRead: mutateReading(func(r *db.AssistantPageReadingRow) { r.Reading = json.RawMessage(`{`) }), wantLog: "write_status=unreadable reason=reading_unreadable", wantPageReads: 1, wantReadingReads: 1},
		{name: "commit unknown reading error", addErr: errors.New("commit unknown " + patchSecretCanary)},
		{name: "item committed then reading failed", items: true, addErr: errors.New("commit unknown " + patchSecretCanary)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newPagePatchFixture(t)
			f.armRefresh()
			f.store.addErr = tc.addErr
			f.store.addPageMutate = tc.addPageMutate
			f.store.pageRead = tc.pageRead
			f.store.readingsRead = tc.readingsRead
			in := f.input()
			if tc.items {
				in.Items = json.RawMessage(`[{"type":"text","key":"summary","text":"after"}]`)
			}
			raw, err := f.component.pagePatch(context.Background(), f.store, f.page, f.writer, in)
			if err == nil || raw != "" {
				t.Fatal("unverified patch returned success")
			}
			wantUpdates := 0
			if tc.items {
				wantUpdates = 1
			}
			if len(f.store.updates) != wantUpdates || len(f.store.adds) != 1 {
				t.Fatalf("write attempts: updates=%d want %d, readings=%d want exactly 1", len(f.store.updates), wantUpdates, len(f.store.adds))
			}
			if f.store.pageCalls != tc.wantPageReads || f.store.readingCalls != tc.wantReadingReads {
				t.Fatalf("read attempts: page=%d want %d, readings=%d want %d", f.store.pageCalls, tc.wantPageReads, f.store.readingCalls, tc.wantReadingReads)
			}
			if f.store.clearRefreshCalls != 0 || f.store.evaluateAlertCalls != 0 {
				t.Fatalf("unverified side effects: clear_refresh=%d evaluate_alert=%d", f.store.clearRefreshCalls, f.store.evaluateAlertCalls)
			}
			if _, _, _, ok := f.component.PageRefreshOf(f.page.ID); !ok {
				t.Fatal("unverified reading cleared the pending manual refresh")
			}
			if waiting, _ := f.component.PageEventWaiting(f.page.ID); waiting {
				t.Fatal("unverified reading published page refresh/content success")
			}
			logs := strings.Join(f.hub.base.Logs(), "\n")
			if tc.wantLog != "" && !strings.Contains(logs, tc.wantLog) {
				t.Fatalf("structured acceptance log does not contain %q", tc.wantLog)
			}
			for _, canary := range []string{patchTitleCanary, patchReadingCanary, patchNoteCanary, patchAlertCanary, patchSecretCanary, "different-reading-canary", "watch-question-canary-71bd"} {
				if strings.Contains(logs, canary) {
					t.Fatalf("structured acceptance logs contain canary %q", canary)
				}
			}
			if tc.addErr == nil {
				message := err.Error()
				if !strings.HasPrefix(message, "readback_unavailable:") && !strings.HasPrefix(message, "verification_failed:") {
					t.Fatal("readback failure did not return a safe verification error")
				}
				for _, canary := range []string{patchReadingCanary, patchNoteCanary, patchAlertCanary, patchSecretCanary} {
					if strings.Contains(message, canary) {
						t.Fatal("verification error contains sensitive input or raw store detail")
					}
				}
			}
		})
	}
}
