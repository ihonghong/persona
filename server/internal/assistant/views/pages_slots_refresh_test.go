package views

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

type blockedRefreshStore struct {
	PageStore
	entered chan struct{}
	release chan struct{}
}

type refreshBarrier struct {
	committed chan struct{}
	resume    chan struct{}
}

func newRefreshBarrier() refreshBarrier {
	return refreshBarrier{make(chan struct{}), make(chan struct{})}
}

func (barrier refreshBarrier) pause(ctx context.Context) {
	close(barrier.committed)
	select {
	case <-barrier.resume:
	case <-ctx.Done():
	}
}

func waitRefresh[T any](t *testing.T, ctx context.Context, signal <-chan T) T {
	t.Helper()
	select {
	case result := <-signal:
		return result
	case <-ctx.Done():
		t.Fatal("refresh barrier timed out")
		panic("unreachable")
	}
}

type refreshCommitStore struct {
	*db.DB
	revoke, mark, patch refreshBarrier
}

func (store refreshCommitStore) RevokeAssistantPageData(ctx context.Context, id, kind, ref string) (bool, error) {
	changed, err := store.DB.RevokeAssistantPageData(ctx, id, kind, ref)
	if err == nil {
		store.revoke.pause(ctx)
	}
	return changed, err
}

func (store refreshCommitStore) WithAssistantPageSlots(ctx context.Context, id, routine string, use func(context.Context, *db.AssistantPageRow, json.RawMessage) error) error {
	err := store.DB.WithAssistantPageSlots(ctx, id, routine, use)
	if err == nil {
		if barrier, ok := ctx.Value(refreshBarrier{}).(refreshBarrier); ok {
			barrier.pause(ctx)
		}
	}
	return err
}

func grantStreak(t *testing.T, service *Component, id string) {
	t.Helper()
	menu := mustPage(t, service, id, wire.UIRequest{Action: "persona.slots"}).View
	for _, button := range menu.Sections[0].Items {
		if strings.Contains(button.Title, "(number)") {
			mustPage(t, service, id, wire.UIRequest{Action: button.Action.ID, State: menu.State})
			return
		}
	}
	t.Fatal("no streak grant")
}

func pendingSlotMark(t *testing.T, ctx context.Context, display bool) (*Component, refreshSlotHost, refreshCommitStore, *db.AssistantPageRow, chan struct{}, chan error) {
	t.Helper()
	_, host, database := pagesTestService(t)
	page := keptWatchPage(t, database, "Totals", "heart", `{"display":"number","question":"Count"}`, runPageView, false, false, time.Now())
	page, _, err := database.BindAssistantPageRoutine(ctx, page.ID, "routine", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	store := refreshCommitStore{database, newRefreshBarrier(), newRefreshBarrier(), newRefreshBarrier()}
	host.store = store
	runner := refreshSlotHost{slotHost{host, page.ID}, make(chan struct{}, 3), make(chan struct{}, 3)}
	service := New(runner)
	t.Cleanup(func() { service.cancelPageRefresh(page.ID) })
	grantStreak(t, service, page.ID)
	blocked := blockedRefreshStore{store, make(chan struct{}), make(chan struct{})}
	request := pageRequest{s: service, st: blocked, device: "old", l: i18n.En, version: 10, loc: time.UTC, now: time.Now()}
	done := make(chan error, 1)
	if display {
		ctx = context.WithValue(ctx, refreshBarrier{}, store.mark)
	}
	go func() {
		result, err := request.pageRefresh(ctx, page)
		if err == nil && result.Toast != "Checking now…" {
			err = errors.New(result.Toast)
		}
		done <- err
	}()
	waitRefresh(t, ctx, blocked.entered)
	return service, runner, store, page, blocked.release, done
}

func TestPageSlotGrantDuringRevokeCleanup(t *testing.T) {
	for _, order := range []string{"old mark first", "new mark first"} {
		t.Run(order, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			service, runner, store, page, resume, marked := pendingSlotMark(t, ctx, false)
			request := pageRequest{s: service, st: store}
			revoked := make(chan error, 1)
			go func() { revoked <- request.revokePageSlots(ctx, page) }()
			waitRefresh(t, ctx, store.revoke.committed)
			grantStreak(t, service, page.ID)
			finishOld := func() {
				t.Helper()
				close(resume)
				if err := waitRefresh(t, ctx, marked); !errors.Is(err, db.ErrPageSlotDenied) {
					t.Errorf("revoked mark: %v", err)
				}
			}
			if order == "old mark first" {
				finishOld()
			}
			result, err := pagesUI(t, service, page.ID, wire.UIRequest{Action: "persona.refresh"})
			if err != nil || result.Toast != "Checking now…" {
				t.Errorf("immediate refresh: %q, %v", result.Toast, err)
			} else {
				waitRefresh(t, ctx, runner.ready)
			}
			if order == "new mark first" {
				finishOld()
			}
			close(store.revoke.resume)
			if err := waitRefresh(t, ctx, revoked); err != nil {
				t.Fatal(err)
			}
			assertSlotWatcher(t, ctx, service, store.DB, page.ID, "phone")
		})
	}
}

type grantWaitContext struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (ctx *grantWaitContext) Done() <-chan struct{} {
	ctx.once.Do(func() { close(ctx.waiting) })
	return ctx.Context.Done()
}

func TestPageSlotGrantWaitsForCommittedRevoke(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	service, runner, store, page, resume, marked := pendingSlotMark(t, ctx, false)
	current, err := store.AssistantPage(ctx, page.ID)
	if err != nil {
		t.Fatal(err)
	}
	refresh := &service.pages.events.refresh
	release, err := refresh.lockSlotChange(ctx, page.ID, pageBinding(page), true)
	if err != nil {
		t.Fatal(err)
	}
	defer release(false)
	if changed, err := store.DB.RevokeAssistantPageData(ctx, page.ID, db.AssistantPageGrantRoutine, page.RoutineID); err != nil || !changed {
		t.Fatalf("revoke: %v", err)
	}
	waitingRefreshID(t, service, page)
	waiter := &grantWaitContext{Context: ctx, waiting: make(chan struct{})}
	grant := pageRequest{s: service, st: store, device: "phone", l: i18n.En, version: 10, loc: time.UTC, now: time.Now(),
		state: PageState{Form: "slots", V: current.Version}}
	choice := slotChoiceID(current, pageSlots{Items: map[string]string{"streak": "metric"}})
	granted := make(chan error, 1)
	go func() {
		_, err := grant.pageSlotAction(waiter, current, "persona.slot", choice)
		granted <- err
	}()
	waitRefresh(t, ctx, waiter.waiting)
	if exists, err := store.HasAssistantPageDataGrant(ctx, page.ID, db.AssistantPageGrantRoutine, page.RoutineID); err != nil || exists {
		t.Fatalf("grant crossed the pending revoke: %v", err)
	}
	release(true)
	if err := waitRefresh(t, ctx, granted); err != nil {
		t.Fatal(err)
	}
	if result := mustPage(t, service, page.ID, wire.UIRequest{Action: "persona.refresh"}); result.Toast != "Checking now…" {
		t.Fatal(result.Toast)
	}
	waitRefresh(t, ctx, runner.ready)
	release(true)
	close(resume)
	if err := waitRefresh(t, ctx, marked); !errors.Is(err, db.ErrPageSlotDenied) {
		t.Fatalf("old mark returned %v", err)
	}
	assertSlotWatcher(t, ctx, service, store.DB, page.ID, "phone")
}

func assertSlotWatcher(t *testing.T, ctx context.Context, service *Component, database *db.DB, id, device string) {
	t.Helper()
	current, err := database.AssistantPage(ctx, id)
	if err != nil || current.RefreshAskedAt == nil || current.RefreshDevice != device {
		t.Fatalf("missing mark for %s: %v", device, err)
	}
	if state, _, watching, ok := service.PageRefreshOf(id); !ok || !watching || state != RefreshStateChecking {
		t.Fatal("pending DB mark without a live watcher")
	}
}

func patchStreak(ctx context.Context, service *Component, id, value string) error {
	_, err := service.ToolPage(ctx, "server", "slot-run", PageJSON(map[string]any{
		"action": "patch", "id": id, "items": []any{map[string]any{"type": "metric", "key": "streak", "label": "Count", "value": value}},
	}))
	return err
}

func TestPageSlotDisplayCommitBeforeMark(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	service, runner, store, page, resume, marked := pendingSlotMark(t, ctx, true)
	patched := make(chan error, 1)
	go func() {
		patched <- patchStreak(context.WithValue(ctx, refreshBarrier{}, store.patch), service, page.ID, "42")
	}()
	waitRefresh(t, ctx, store.patch.committed)
	close(resume)
	waitRefresh(t, ctx, store.mark.committed)
	close(store.patch.resume)
	if err := waitRefresh(t, ctx, patched); err != nil {
		t.Fatal(err)
	}
	close(store.mark.resume)
	if err := waitRefresh(t, ctx, marked); err != nil {
		t.Errorf("valid mark rejected: %v", err)
	} else {
		waitRefresh(t, ctx, runner.ready)
	}
	assertSlotWatcher(t, ctx, service, store.DB, page.ID, "old")
	if err := patchStreak(ctx, service, page.ID, "43"); err != nil {
		t.Fatal(err)
	}
	waitRefresh(t, ctx, runner.stopped)
	current, err := store.AssistantPage(ctx, page.ID)
	if err != nil || current.RefreshAskedAt != nil || current.RefreshDevice != "" {
		t.Fatalf("post-mark write did not clear mark: %v", err)
	}
	if result := mustPage(t, service, page.ID, wire.UIRequest{Action: "persona.refresh"}); result.Toast != "Checking now…" {
		t.Fatal(result.Toast)
	}
	waitRefresh(t, ctx, runner.ready)
}

func TestPageSlotDisplayCommitAfterMark(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	service, runner, store, page, resume, marked := pendingSlotMark(t, ctx, true)
	close(resume)
	waitRefresh(t, ctx, store.mark.committed)
	if err := patchStreak(ctx, service, page.ID, "42"); err != nil {
		t.Fatal(err)
	}
	close(store.mark.resume)
	if err := waitRefresh(t, ctx, marked); err != nil {
		t.Fatalf("completed mark rejected: %v", err)
	}
	if _, _, _, ok := service.PageRefreshOf(page.ID); ok {
		t.Fatal("completed mark still active")
	}
	restart := func() {
		t.Helper()
		if result := mustPage(t, service, page.ID, wire.UIRequest{Action: "persona.refresh"}); result.Toast != "Checking now…" {
			t.Fatal(result.Toast)
		}
		waitRefresh(t, ctx, runner.ready)
		assertSlotWatcher(t, ctx, service, store.DB, page.ID, "phone")
	}
	restart()
	patched := make(chan error, 1)
	go func() {
		patched <- patchStreak(context.WithValue(ctx, refreshBarrier{}, store.patch), service, page.ID, "43")
	}()
	waitRefresh(t, ctx, store.patch.committed)
	close(store.revoke.resume)
	mustPage(t, service, page.ID, wire.UIRequest{Action: revokeAction(t, service, page.ID)})
	waitRefresh(t, ctx, runner.stopped)
	grantStreak(t, service, page.ID)
	restart()
	close(store.patch.resume)
	if err := waitRefresh(t, ctx, patched); err != nil {
		t.Fatal(err)
	}
	assertSlotWatcher(t, ctx, service, store.DB, page.ID, "phone")
}

func TestPageSlotAbortCommittedMark(t *testing.T) {
	for _, action := range []string{"cancel", "revoke and regrant", "same device and timestamp"} {
		t.Run(action, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			service, runner, store, page, resume, marked := pendingSlotMark(t, ctx, true)
			close(resume)
			waitRefresh(t, ctx, store.mark.committed)
			first, err := store.AssistantPage(ctx, page.ID)
			if err != nil || first.RefreshAskedAt == nil || first.RefreshDevice != "old" || first.RefreshID == "" {
				t.Fatalf("mark did not commit: %v", err)
			}
			switch action {
			case "cancel":
				service.cancelPageRefresh(page.ID)
			case "revoke and regrant":
				close(store.revoke.resume)
				mustPage(t, service, page.ID, wire.UIRequest{Action: revokeAction(t, service, page.ID)})
				grantStreak(t, service, page.ID)
			case "same device and timestamp":
				service.cancelPageRefresh(page.ID)
				if _, changed, err := store.ClearAssistantPageRefresh(ctx, page.ID, time.Now()); err != nil || !changed {
					t.Fatal("could not retire first mark", err)
				}
				next := pageRequest{s: service, st: store, device: first.RefreshDevice, l: i18n.En, version: 10, loc: time.UTC, now: *first.RefreshAskedAt}
				if result, err := next.pageRefresh(ctx, page); err != nil || result.Toast != "Checking now…" {
					t.Fatalf("replacement failed: %q %v", result.Toast, err)
				}
				waitRefresh(t, ctx, runner.ready)
			}
			close(store.mark.resume)
			if err := waitRefresh(t, ctx, marked); !errors.Is(err, db.ErrPageSlotDenied) {
				t.Fatalf("aborted mark returned %v", err)
			}
			if action == "same device and timestamp" {
				assertSlotWatcher(t, ctx, service, store.DB, page.ID, first.RefreshDevice)
				return
			}
			current, err := store.AssistantPage(ctx, page.ID)
			if err != nil || current.RefreshAskedAt != nil || current.RefreshDevice != "" || current.RefreshID != "" {
				t.Fatalf("aborted mark left a pending refresh: %v", err)
			}
			if state := New(runner).pageRefreshStatusFor(current, nil, nil, time.Now()); state != "" {
				t.Fatalf("after restart: %s", state)
			}
			if result := mustPage(t, service, page.ID, wire.UIRequest{Action: "persona.refresh"}); result.Toast != "Checking now…" {
				t.Fatal(result.Toast)
			}
			waitRefresh(t, ctx, runner.ready)
			assertSlotWatcher(t, ctx, service, store.DB, page.ID, "phone")
		})
	}
}

func (store blockedRefreshStore) WithAssistantPageSlots(ctx context.Context, id, routine string, use func(context.Context, *db.AssistantPageRow, json.RawMessage) error) error {
	close(store.entered)
	select {
	case <-store.release:
		return store.PageStore.WithAssistantPageSlots(ctx, id, routine, use)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func waitingRefreshID(t *testing.T, service *Component, page *db.AssistantPageRow) int64 {
	t.Helper()
	refresh := &service.pages.events.refresh
	refresh.mu.Lock()
	defer refresh.mu.Unlock()
	if refresh.active[page.ID] != nil {
		t.Fatal("unverified request occupied the active slot")
	}
	for entry, id := range refresh.waiting {
		if id == page.ID && entry.binding == pageBinding(page) && entry.mark == nil {
			return entry.id
		}
	}
	t.Fatal("missing request at the binding barrier")
	return 0
}

func TestPageSlotRefreshRevokeBeforeMark(t *testing.T) {
	t.Run("regrant after late mark", func(t *testing.T) { checkLateRefresh(t, false) })
	t.Run("new watcher before late mark", func(t *testing.T) { checkLateRefresh(t, true) })
}

func checkLateRefresh(t *testing.T, restartFirst bool) {
	_, host, database := pagesTestService(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	page := keptWatchPage(t, database, "Totals", "heart", `{"display":"number","question":"Count"}`, runPageView, false, false, time.Now())
	id := page.ID
	page, _, err := database.BindAssistantPageRoutine(ctx, id, "routine", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	grant := func() {
		t.Helper()
		_, err := database.GrantAssistantPageSlots(ctx, db.AssistantPageGrantRow{
			PageID: id, GranteeKind: db.AssistantPageGrantRoutine, GranteeRef: "routine",
			CreatedAt: page.UpdatedAt, Slots: json.RawMessage(`{"items":{"streak":"metric"}}`),
		}, page.Version)
		if err != nil {
			t.Fatal(err)
		}
	}
	grant()
	runner := refreshSlotHost{slotHost{host, id}, make(chan struct{}, 2), make(chan struct{}, 2)}
	service := New(runner)
	defer service.cancelPageRefresh(id)
	store := blockedRefreshStore{database, make(chan struct{}), make(chan struct{})}
	request := pageRequest{s: service, st: store, device: "old", l: i18n.En, version: 10, loc: time.UTC, now: time.Now()}
	done := make(chan error, 1)
	go func() {
		_, err := request.pageRefresh(ctx, page)
		done <- err
	}()
	select {
	case <-store.entered:
	case <-ctx.Done():
		t.Fatal("did not reach mark")
	}
	oldRun := waitingRefreshID(t, service, page)
	refresh := &service.pages.events.refresh
	mustPage(t, service, id, wire.UIRequest{Action: revokeAction(t, service, id)})
	if _, _, _, ok := service.PageRefreshOf(id); ok {
		t.Fatal("revoked watcher remains active")
	}
	restart := func() {
		t.Helper()
		grant()
		if result := mustPage(t, service, id, wire.UIRequest{Action: "persona.refresh"}); result.Toast != "Checking now…" {
			t.Fatalf("refresh after regrant: %s", result.Toast)
		}
		select {
		case <-runner.ready:
		case <-ctx.Done():
			t.Fatal("new watcher did not start")
		}
	}
	if restartFirst {
		restart()
	}
	before, err := database.AssistantPage(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	close(store.release)
	select {
	case err := <-done:
		if !errors.Is(err, db.ErrPageSlotDenied) || !pagesRefused(err, http.StatusForbidden) {
			t.Errorf("stale mark returned %v", err)
		}
	case <-ctx.Done():
		t.Fatal("late mark blocked")
	}
	after, err := database.AssistantPage(ctx, id)
	if err != nil || !after.UpdatedAt.Equal(before.UpdatedAt) || after.RefreshDevice != before.RefreshDevice ||
		!reflect.DeepEqual(after.RefreshAskedAt, before.RefreshAskedAt) {
		t.Fatalf("late mark changed persisted state: %v", err)
	}
	if !restartFirst {
		if after.RefreshAskedAt != nil || after.RefreshDevice != "" {
			t.Fatal("pending mark after revoke")
		}
		if _, err := pagesUI(t, service, id, wire.UIRequest{Action: "persona.refresh"}); !pagesRefused(err, http.StatusForbidden) {
			t.Fatalf("missing grant: %v", err)
		}
		if _, _, _, ok := service.PageRefreshOf(id); ok {
			t.Fatal("failed mark left an active watcher")
		}
		restart()
	}
	service.clearPageRefreshDB(id, "routine", oldRun)
	current, err := database.AssistantPage(ctx, id)
	if err != nil || current.RefreshAskedAt == nil || current.RefreshDevice != "phone" {
		t.Fatalf("stale cleanup cleared the new refresh: %v", err)
	}
	if state, _, watching, ok := service.PageRefreshOf(id); !ok || !watching || state != RefreshStateChecking {
		t.Fatal("late mark interfered with the new watcher")
	}
	refresh.mu.Lock()
	defer refresh.mu.Unlock()
	if len(refresh.window[id]) != 1 {
		t.Fatal("only the successful refresh should count toward the rate limit")
	}
}
