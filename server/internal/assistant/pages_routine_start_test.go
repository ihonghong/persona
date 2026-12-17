//go:build !assistant_shard || assistant_cards_views

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/schedule/scheduletest"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const pageRoutineRunWindow = 2 * time.Hour

// routineStartStore is the in-memory platform store plus only the page-grant reads this test slice uses. The embedded
// PageStore makes unrelated page methods fail loudly rather than silently giving a test a broader fixture than it needs.
type routineStartStore struct {
	platformtest.MemStore
	views.PageStore
	mu      sync.RWMutex
	pages   map[string]db.AssistantPageRow
	grants  map[string]bool
	pageErr error
}

func (s *routineStartStore) AssistantPage(_ context.Context, id string) (*db.AssistantPageRow, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.pageErr != nil {
		return nil, s.pageErr
	}
	p, ok := s.pages[id]
	if !ok {
		return nil, db.ErrAssistantPageNotFound
	}
	copy := p
	return &copy, nil
}

func (s *routineStartStore) HasAssistantPageDataGrant(_ context.Context, page, kind, ref string) (bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.grants[page+"\x00"+kind+"\x00"+ref], nil
}

func (s *routineStartStore) WithAssistantPageSlots(ctx context.Context, page, routine string, use func(context.Context, *db.AssistantPageRow, json.RawMessage) error) error {
	p, err := s.AssistantPage(ctx, page)
	if err != nil {
		return err
	}
	granted, err := s.HasAssistantPageDataGrant(ctx, page, db.AssistantPageGrantRoutine, routine)
	if err != nil || !granted || p.RoutineID != routine {
		return db.ErrPageSlotDenied
	}
	// A nil slot document is the real legacy grant: read/patch only the watch reading, never arbitrary items.
	return use(ctx, p, nil)
}

func (s *routineStartStore) putPage(page db.AssistantPageRow, granted bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pages == nil {
		s.pages = map[string]db.AssistantPageRow{}
	}
	if s.grants == nil {
		s.grants = map[string]bool{}
	}
	s.pages[page.ID] = page
	s.grants[page.ID+"\x00"+db.AssistantPageGrantRoutine+"\x00"+page.RoutineID] = granted
}

func (s *routineStartStore) pageState(id string) db.AssistantPageRow {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.pages[id]
}

func newRoutineStartService(t *testing.T) (*Service, *fakeHub, *routineStartStore) {
	t.Helper()
	st := &routineStartStore{}
	s, hub := newQuietServiceOn(t, st)
	setSettings(t, s, func(v *Settings) {
		on := true
		v.MachineID, v.MainMachineID, v.Dashboards = "server", "server", &on
	})
	return s, hub, st
}

func putRoutineStartFixture(t *testing.T, s *Service, st *routineStartStore, routine, page, session string, started time.Time) {
	t.Helper()
	st.putPage(db.AssistantPageRow{ID: page, RoutineID: routine, Status: db.AssistantPageActive, Version: 1,
		Watch: json.RawMessage(`{"question":"Status","display":"status"}`)}, true)
	sc, err := s.schedule().LockedSchedule(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	idx := sc.IndexLocked(routine)
	if idx < 0 {
		sc.Tasks = append(sc.Tasks, schedule.Task{
			ID: routine, Title: routine, Prompt: "Check the page.", Repeat: schedule.RepeatDaily, Time: "09:00",
			Enabled: true, Push: schedule.PushAsked, Inbox: schedule.InboxOff, PageID: page,
		})
		idx = len(sc.Tasks) - 1
	}
	task := &sc.Tasks[idx]
	task.RunMachineID, task.RunSessionID, task.LastSessionID, task.LastRun = "server", session, session, started
	if session != "" {
		sc.Runs = append(sc.Runs, schedule.ScheduleRun{
			ID: fmt.Sprintf("run_%s_%d", routine, len(sc.Runs)+1), Kind: "routine", RefID: routine,
			At: started, Status: schedule.RunOK, MachineID: "server", SessionID: session, Conversation: "new",
		})
	}
	sc.Mu.Unlock()
}

func routineAttestedContext(routine string) context.Context {
	return sessionauth.WithPageRoutineAttestation(context.Background(), true, routine)
}

func routineDiscovery(t *testing.T, s *Service, ctx context.Context, session, since string) (map[string]any, []proto.Tool) {
	t.Helper()
	out := s.sessionMCPToolsSince(ctx, "server", session, true, false, since)
	if out["error"] != nil {
		return out, nil
	}
	tools, ok := out["tools"].([]proto.Tool)
	if !ok {
		t.Fatalf("discovery has no full tool list: %+v", out)
	}
	return out, tools
}

func requireNarrowedRoutineTools(t *testing.T, s *Service, ctx context.Context, session, page string, tools []proto.Tool) {
	t.Helper()
	var pageTool *proto.Tool
	for i := range tools {
		switch tools[i].Name {
		case "notify_user", "inbox_post", "phone_notify", assistantwire.ArtifactToolName:
			t.Fatalf("routine discovery retained excluded tool %s", tools[i].Name)
		case views.PageToolName:
			pageTool = &tools[i]
		}
	}
	if pageTool == nil {
		t.Fatalf("routine discovery has no narrowed page tool: %v", routineStartToolNames(tools))
	}
	schema := string(pageTool.InputSchema)
	for _, action := range []string{"create", "update", "list", "remove"} {
		if strings.Contains(schema, fmt.Sprintf("%q", action)) {
			t.Fatalf("routine page schema contains %s: %s", action, schema)
		}
	}
	for _, action := range []string{"get", "patch"} {
		if !strings.Contains(schema, fmt.Sprintf("%q", action)) {
			t.Fatalf("routine page schema lacks %q: %s", action, schema)
		}
	}
	if !strings.Contains(schema, page) {
		t.Fatalf("routine page schema lacks bound page %q: %s", page, schema)
	}
	loaded := s.withToolLoading(ctx, session, tools, true)
	for _, tool := range loaded {
		if tool.Name == views.PageToolName && tool.DeferLoading {
			t.Fatal("routine page tool was deferred")
		}
	}
}

func requireRoutineDiscovery(t *testing.T, s *Service, ctx context.Context, session, page string) map[string]any {
	t.Helper()
	out, tools := routineDiscovery(t, s, ctx, session, "")
	if out["error"] != nil {
		t.Fatalf("routine discovery failed: %+v", out)
	}
	requireNarrowedRoutineTools(t, s, ctx, session, page, tools)
	return out
}

func beginRoutineStartForTest(t *testing.T, s *Service, routine string) (string, func()) {
	t.Helper()
	finish := s.beginAssistantStartSpace("server", "", "")
	id := s.beginPageRoutineStart(context.Background(), "server", StartParams{
		Origin: OriginTask, OriginRef: routine, MachineID: "server", TaskExecution: true,
	}, false)
	if id == "" {
		finish()
		t.Fatal("page routine did not create a pending start")
	}
	return id, finish
}

func finalizeRoutineStartForTest(t *testing.T, s *Service, st *routineStartStore, routine, page, session string, started time.Time) {
	t.Helper()
	putRoutineStartFixture(t, s, st, routine, page, session, started)
	s.originSet(context.Background(), "server", session, OriginTask, routine, "")
	s.pageRoutineRunRecorded(context.Background(), routine, "run_test", "server", session)
}

func newRoutineDiscoveryWatch(t *testing.T, s *Service, ctx context.Context, session string) *scheduletest.RevisionWatch {
	t.Helper()
	w := scheduletest.NewRevisionWatch(t, func(revision string) map[string]any {
		return s.sessionMCPToolsSince(ctx, "server", session, true, false, revision)
	})
	old := mcpToolsWatchEvent
	mcpToolsWatchEvent = func(event string) { w.Events <- event }
	t.Cleanup(func() { mcpToolsWatchEvent = old })
	return w
}

func TestPageRoutineFreshDiscoveryFirstEverAndFreshEachRun(t *testing.T) {
	for _, freshEachRun := range []bool{false, true} {
		name := "first_ever"
		if freshEachRun {
			name = "fresh_each_run"
		}
		t.Run(name, func(t *testing.T) {
			s, hub, st := newRoutineStartService(t)
			ctx := context.Background()
			routine, page, fresh := "rt_fresh", "pg_0000000000000001", "fresh-session"
			var old time.Time
			if freshEachRun {
				old = time.Now().Add(-time.Minute).UTC()
				putRoutineStartFixture(t, s, st, routine, page, "old-session", old)
				s.originSet(ctx, "server", "old-session", OriginTask, routine, "")
				hub.setSessions("server", proto.Session{SessionID: "conv1", Assistant: true}, proto.Session{SessionID: "old-session", Assistant: true})
			} else {
				putRoutineStartFixture(t, s, st, routine, page, "", time.Time{})
			}
			started := time.Now().UTC()
			sc, err := s.schedule().LockedSchedule(ctx)
			if err != nil {
				t.Fatal(err)
			}
			sc.Tasks[sc.IndexLocked(routine)].LastRun = started
			sc.Mu.Unlock()

			_, finish := beginRoutineStartForTest(t, s, routine)
			defer finish()
			attested := routineAttestedContext(routine)
			first := requireRoutineDiscovery(t, s, attested, fresh, page)
			revision, _ := first["revision"].(string)
			if revision == "" {
				t.Fatal("first discovery has no revision")
			}
			watched, watchedTools := routineDiscovery(t, s, attested, fresh, "an-older-revision")
			watchedRevision, _ := watched["revision"].(string)
			if watchedRevision == "" {
				t.Fatal("revision-aware pending discovery returned no revision")
			}
			requireNarrowedRoutineTools(t, s, attested, fresh, page, watchedTools)

			if _, _, _, _, err := s.pageRoutineGrant(attested, "server", fresh, routine, page, "get", page, false); err != nil {
				t.Fatalf("pending page get grant: %v", err)
			}
			if _, _, _, _, err := s.pageRoutineGrant(attested, "server", fresh, routine, page, "patch", page, false); err != nil {
				t.Fatalf("pending page patch grant: %v", err)
			}
			if _, _, _, _, err := s.pageRoutineGrant(attested, "server", fresh, routine, page, "get", "pg_ffffffffffffffff", false); err == nil {
				t.Fatal("pending run accessed another routine's page")
			}
			if freshEachRun {
				if _, _, _, _, err := s.pageRoutineGrant(ctx, "server", "old-session", routine, page, "get", page, false); err == nil || !strings.Contains(err.Error(), "not_current_run") {
					t.Fatalf("previous FreshEachRun session retained access: %v", err)
				}
			}

			finalizeRoutineStartForTest(t, s, st, routine, page, fresh, started)
			if pending := s.startingAssistants.PageRoutineStarts().PendingCount(); pending != 0 {
				t.Fatalf("durable run left %d pending starts", pending)
			}
			requireRoutineDiscovery(t, s, ctx, fresh, page)
		})
	}
}

func TestPageRoutineConcurrentStartsAndOldNodeAmbiguityRecover(t *testing.T) {
	s, _, st := newRoutineStartService(t)
	ctx := context.Background()
	putRoutineStartFixture(t, s, st, "rt_one", "pg_0000000000000002", "", time.Time{})
	putRoutineStartFixture(t, s, st, "rt_two", "pg_0000000000000003", "", time.Time{})
	_, finishOne := beginRoutineStartForTest(t, s, "rt_one")
	defer finishOne()
	_, finishTwo := beginRoutineStartForTest(t, s, "rt_two")
	defer finishTwo()

	failed, tools := routineDiscovery(t, s, ctx, "fresh-one", "")
	if failed["revision"] != nil || slices.Contains(routineStartToolNames(tools), views.PageToolName) {
		t.Fatalf("ambiguous old-node start became ordinary/cacheable page access: %+v", failed)
	}
	requireRoutineDiscovery(t, s, routineAttestedContext("rt_one"), "fresh-one", "pg_0000000000000002")
	requireRoutineDiscovery(t, s, routineAttestedContext("rt_two"), "fresh-two", "pg_0000000000000003")
	if out, _ := routineDiscovery(t, s, routineAttestedContext("rt_two"), "fresh-one", ""); out["error"] == nil {
		t.Fatal("one fresh start borrowed another start's attested routine")
	}

	finalizeRoutineStartForTest(t, s, st, "rt_one", "pg_0000000000000002", "fresh-one", time.Now().UTC())
	requireRoutineDiscovery(t, s, ctx, "fresh-one", "pg_0000000000000002")
	unknown, unknownTools := routineDiscovery(t, s, routineAttestedContext("rt_not_pending"), "unrecorded-routine", "")
	if unknown["revision"] != nil || slices.Contains(routineStartToolNames(unknownTools), views.PageToolName) {
		t.Fatalf("unrecorded attested routine fell through to ordinary/cacheable page access: %+v", unknown)
	}
}

func TestPageRoutineDiscoveryCursorFollowsGrantAndCurrentRun(t *testing.T) {
	s, _, st := newRoutineStartService(t)
	ctx := context.Background()
	routine, page := "rt_revision", "pg_0000000000000004"
	putRoutineStartFixture(t, s, st, routine, page, "current", time.Now().Add(-time.Minute).UTC())
	s.originSet(ctx, "server", "current", OriginTask, routine, "")
	allowed := requireRoutineDiscovery(t, s, ctx, "current", page)
	allowedRev, _ := allowed["revision"].(string)
	watcher := newRoutineDiscoveryWatch(t, s, ctx, "current")
	rotate := func(previous string, mutate func()) string {
		watcher.Start(previous)
		mutate()
		s.pageRoutineAccessChanged(ctx)
		return scheduletest.ChangedRevision(t, watcher.Await(), previous)
	}

	paused := st.pageState(page)
	pausedRev := rotate(allowedRev, func() { paused.Paused = true; st.putPage(paused, true) })
	_, pausedTools := routineDiscovery(t, s, ctx, "current", "older")
	if slices.Contains(routineStartToolNames(pausedTools), views.PageToolName) {
		t.Fatal("paused routine retained page tool")
	}
	restoredRev := rotate(pausedRev, func() { paused.Paused = false; st.putPage(paused, true) })
	if restoredRev == allowedRev {
		t.Fatal("restored grant reused the pre-pause revision")
	}
	revokedRev := rotate(restoredRev, func() { st.putPage(paused, false) })
	_, revokedTools := routineDiscovery(t, s, ctx, "current", "older")
	if slices.Contains(routineStartToolNames(revokedTools), views.PageToolName) {
		t.Fatal("revoked routine retained page tool")
	}
	grantRev := rotate(revokedRev, func() { st.putPage(paused, true) })

	watcher.Start(grantRev)
	_, finish := beginRoutineStartForTest(t, s, routine)
	defer finish()
	scheduletest.ChangedRevision(t, watcher.Await(), grantRev)
	if _, _, _, _, err := s.pageRoutineGrant(ctx, "server", "current", routine, page, "get", page, false); err == nil {
		t.Fatal("superseded run retained its grant")
	}
}

func TestPageRoutineDiscoveryCursorExpiresAndRestoresCurrentRun(t *testing.T) {
	s, _, st := newRoutineStartService(t)
	ctx := context.Background()
	routine, page := "rt_expiry", "pg_0000000000000008"
	putRoutineStartFixture(t, s, st, routine, page, "current", time.Now().UTC())
	s.originSet(ctx, "server", "current", OriginTask, routine, "")
	allowed := requireRoutineDiscovery(t, s, ctx, "current", page)
	allowedRev, _ := allowed["revision"].(string)
	setRunAt := func(at time.Time) {
		sc, err := s.schedule().LockedSchedule(ctx)
		if err != nil {
			t.Fatal(err)
		}
		sc.Tasks[sc.IndexLocked(routine)].LastRun = at
		for i := len(sc.Runs) - 1; i >= 0; i-- {
			if sc.Runs[i].RefID == routine && sc.Runs[i].SessionID == "current" {
				sc.Runs[i].At = at
				break
			}
		}
		sc.Mu.Unlock()
	}
	oldHeartbeat := mcpToolsHeartbeat
	mcpToolsHeartbeat = 20 * time.Millisecond
	t.Cleanup(func() { mcpToolsHeartbeat = oldHeartbeat })
	watcher := newRoutineDiscoveryWatch(t, s, ctx, "current")

	watcher.Start(allowedRev)
	setRunAt(time.Now().Add(-pageRoutineRunWindow - time.Minute).UTC())
	expired := watcher.Await()
	expiredRev := scheduletest.ChangedRevision(t, expired, allowedRev)
	expiredTools, _ := expired["tools"].([]proto.Tool)
	if slices.Contains(routineStartToolNames(expiredTools), views.PageToolName) {
		t.Fatal("expired current run retained page tool")
	}

	watcher.Drain()
	watcher.Start(expiredRev)
	setRunAt(time.Now().UTC())
	s.pageRoutineAccessChanged(ctx)
	restored := watcher.Await()
	restoredRev := scheduletest.ChangedRevision(t, restored, expiredRev)
	restoredTools, _ := restored["tools"].([]proto.Tool)
	requireNarrowedRoutineTools(t, s, ctx, "current", page, restoredTools)

	// Recovery is not a one-time latch: a later run with no current grant loses the narrowed tool again.
	watcher.Drain()
	watcher.Start(restoredRev)
	setRunAt(time.Now().Add(-pageRoutineRunWindow - time.Minute).UTC())
	s.pageRoutineAccessChanged(ctx)
	missing := watcher.Await()
	scheduletest.ChangedRevision(t, missing, restoredRev)
	missingTools, _ := missing["tools"].([]proto.Tool)
	if slices.Contains(routineStartToolNames(missingTools), views.PageToolName) {
		t.Fatal("post-recovery missing grant retained page tool")
	}
}

func TestPageRoutineFailedIdentityReadIsNotCacheableAndRecovers(t *testing.T) {
	s, _, st := newRoutineStartService(t)
	ctx := context.Background()
	routine, page := "rt_identity", "pg_0000000000000005"
	putRoutineStartFixture(t, s, st, routine, page, "", time.Time{})
	s.originSet(ctx, "server", "current", OriginTask, routine, "")
	s.origins.mu.Lock()
	s.origins.loaded = false
	s.origins.mu.Unlock()

	st.FailKey(originsKey, errors.New("identity store canary must not be logged"))
	failed := s.sessionMCPToolsSince(ctx, "server", "current", true, false, "")
	if failed["error"] == nil || failed["revision"] != nil || failed["tools"] != nil {
		t.Fatalf("identity failure became a cacheable list with revision %v", failed["revision"])
	}
	st.FailKey(originsKey, nil)
	// Once the current run is durable, the very next healthy read must return the narrowed list; no TTL or unrelated
	// notification is needed after the failed, revision-less reply.
	putRoutineStartFixture(t, s, st, routine, page, "current", time.Now().UTC())
	requireRoutineDiscovery(t, s, ctx, "current", page)
}

func TestPageRoutineAuthorizationLogsOnlyMetadata(t *testing.T) {
	st := &routineStartStore{}
	var mu sync.Mutex
	var lines []string
	s, hub := newQuietServiceWithOpts(t, st, shortSuperviseTimings, Options{Logf: func(format string, args ...any) {
		mu.Lock()
		lines = append(lines, fmt.Sprintf(format, args...))
		mu.Unlock()
	}})
	setSettings(t, s, func(v *Settings) {
		on := true
		v.MachineID, v.MainMachineID, v.Dashboards = "server", "server", &on
	})
	putRoutineStartFixture(t, s, st, "rt_logs", "pg_0000000000000006", "old", time.Now().Add(-3*time.Hour).UTC())
	s.originSet(context.Background(), "server", "old", OriginTask, "rt_logs", "")
	hub.setSessions("server", proto.Session{SessionID: "conv1", Assistant: true}, proto.Session{SessionID: "old", Assistant: true})
	_, _, _, _, err := s.pageRoutineGrant(context.Background(), "server", "old", "rt_logs", "pg_0000000000000006", "patch", "pg_0000000000000006", false)
	if err == nil {
		t.Fatal("expired run unexpectedly authorized")
	}
	putRoutineStartFixture(t, s, st, "rt_logs", "pg_0000000000000006", "current", time.Now().UTC())
	s.originSet(context.Background(), "server", "current", OriginTask, "rt_logs", "")
	hub.setSessions("server", proto.Session{SessionID: "conv1", Assistant: true}, proto.Session{SessionID: "current", Assistant: true})
	st.mu.Lock()
	st.pageErr = errors.New("read failed: reading-body-canary saved-state-canary token-canary")
	st.mu.Unlock()
	if _, _, _, _, err := s.pageRoutineGrant(context.Background(), "server", "current", "rt_logs", "pg_0000000000000006", "get", "pg_0000000000000006", false); err == nil {
		t.Fatal("page read failure unexpectedly authorized")
	}

	mu.Lock()
	defer mu.Unlock()
	joined := strings.Join(lines, "\n")
	for _, want := range []string{
		"operation=patch", "outcome=denied", "reason=not_current_run", "outcome=unavailable reason=page_read",
		"routine_id=rt_logs", "page_id=pg_0000000000000006", "machine_id=server", "session_id=old",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("authorization log lacks %q: %s", want, joined)
		}
	}
	for _, canary := range []string{"reading-body-canary", "saved-state-canary", "token-canary"} {
		if strings.Contains(joined, canary) {
			t.Fatalf("authorization log contains sensitive canary %q: %s", canary, joined)
		}
	}
}

func TestPageRoutinePendingStartBeforeStartTaskConversationReturns(t *testing.T) {
	s, hub, st := newRoutineStartService(t)
	ctx := context.Background()
	routine, page, session := "rt_blocked", "pg_0000000000000007", "fresh-preassigned"
	started := time.Now().UTC()
	putRoutineStartFixture(t, s, st, routine, page, "", time.Time{})
	sc, err := s.schedule().LockedSchedule(ctx)
	if err != nil {
		t.Fatal(err)
	}
	task := sc.Tasks[sc.IndexLocked(routine)]
	task.LastRun = started
	sc.Mu.Unlock()

	entered, release := make(chan struct{}), make(chan struct{})
	hub.mu.Lock()
	hub.beforeAssistantSend = func() {
		close(entered)
		<-release
	}
	hub.mu.Unlock()
	type startResult struct {
		sess proto.Session
		err  error
	}
	startedCall := make(chan startResult, 1)
	go func() {
		sess, err := s.startTaskConversation(ctx, task, "Check the page.", schedule.TaskExecution{MachineID: "server", Launcher: "claude"}, session)
		startedCall <- startResult{sess: sess, err: err}
	}()
	select {
	case <-entered:
	case result := <-startedCall:
		t.Fatalf("start ended before assistant.send: session=%+v err=%v", result.sess, result.err)
	case <-time.After(10 * time.Second):
		t.Fatal("start did not reach blocked assistant.send")
	}
	hub.setSessions("server", proto.Session{SessionID: "conv1", Assistant: true}, proto.Session{SessionID: session, Assistant: true})
	requireRoutineDiscovery(t, s, ctx, session, page)
	close(release)
	result := <-startedCall
	if result.err != nil || result.sess.SessionID != session {
		t.Fatalf("startTaskConversation = (%+v, %v)", result.sess, result.err)
	}
	finalizeRoutineStartForTest(t, s, st, routine, page, session, started)
	requireRoutineDiscovery(t, s, ctx, session, page)
}

func TestPageRoutineRecoversPendingStartFromDelayedDispatch(t *testing.T) {
	s, _, st := newRoutineStartService(t)
	ctx := context.Background()
	routine, page, session, runID := "rt_restart", "pg_0000000000000010", "fresh-restart", "run_restart"
	started := time.Now().UTC()
	putRoutineStartFixture(t, s, st, routine, page, "", started)
	if err := s.schedule().UpdateDelayedWaits(ctx, func(doc *schedule.DelayedWaitDoc) (bool, error) {
		doc.Waits = []schedule.DelayedWait{{
			ID: "wait_restart", Kind: schedule.DelayedScheduledDispatch, At: started,
			Dispatch: &schedule.ScheduledRunDispatch{TaskID: routine, RunID: runID, PromptRunID: runID,
				RunAt: started, StartedAt: started, RunMachineID: "server", RunSessionID: session},
		}}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	requireRoutineDiscovery(t, s, routineAttestedContext(routine), session, page)
	_, _, _, writerRunID, err := s.pageRoutineGrant(ctx, "server", session, routine, page, "patch", page, false)
	if err != nil || writerRunID != runID {
		t.Fatalf("recovered writer run ID = %q, err=%v; want %q", writerRunID, err, runID)
	}
}

func routineStartToolNames(tools []proto.Tool) []string {
	out := make([]string, len(tools))
	for i, tool := range tools {
		out[i] = tool.Name
	}
	return out
}
