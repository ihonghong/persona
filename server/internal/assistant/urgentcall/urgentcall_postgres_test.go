package urgentcall

// Real-Postgres regression tests for urgent-call gates, push-first escalation durability,
// CAS persistence for runtime and settings, freshness enforcement, and auto-tightening undo.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/answerlang"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

type pgTestHost struct {
	*proactiveTestHost
	database *db.DB
}

func (h *pgTestHost) Store() platform.Store { return h.database }

func openUrgentPG(t *testing.T) *db.DB {
	t.Helper()
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set: skipping Postgres urgentcall regression tests")
	}
	database, err := db.Open(t.Context(), dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	if err := database.TruncateForTest(t.Context()); err != nil {
		t.Fatal(err)
	}
	return database
}

func bootPGUrgent(t *testing.T, database *db.DB, loc *time.Location) (*Component, *pgTestHost) {
	t.Helper()
	_, inner := newProactiveTestEnv(t)
	inner.FakeBase.SetLocation(loc)
	h := &pgTestHost{proactiveTestHost: inner, database: database}
	return New(h), h
}

func seedUrgentPGSettings(t *testing.T, database *db.DB, mut func(*CallSettings)) {
	t.Helper()
	set := defaultSettings()
	set.Enabled = true
	set.Triggers[assistantwire.UrgentTriggerOncall] = assistantwire.UrgentCallTriggerConfig{
		Enabled: true, PushWindowMinutes: 3, MinSeverity: connectorwire.OncallSeverityP1,
		TrustedSenders: []string{"cli_example_oncall"},
	}
	if mut != nil {
		mut(&set)
	}
	if err := set.Check(); err != nil {
		t.Fatal(err)
	}
	if err := database.PutSetting(t.Context(), SettingsKey, set); err != nil {
		t.Fatal(err)
	}
}

func equalTrigger(a, b assistantwire.UrgentCallTriggerConfig) bool {
	return a.Enabled == b.Enabled && a.PushWindowMinutes == b.PushWindowMinutes && a.MinSeverity == b.MinSeverity &&
		slices.Equal(a.TrustedSenders, b.TrustedSenders) && slices.Equal(a.TrustedChats, b.TrustedChats)
}

func freshOncallInput(key string, sev connectorwire.OncallSeverity, sentAt time.Time) assistantwire.UrgentCallOncallInput {
	return assistantwire.UrgentCallOncallInput{
		ItemKey: key, Source: "larkcli", Title: "Example alert", Summary: "Example service errors",
		SenderApp: "cli_example_oncall", Chat: "oc_oncall", ChatName: "Example Oncall",
		Severity: sev, Assigned: true, SentAt: sentAt,
	}
}

func TestPGQuietHoursP1NeverRings(t *testing.T) {
	ctx := context.Background()
	loc := time.FixedZone("UTC+8", 8*3600)
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, func(s *CallSettings) {
		s.Quiet = &Quiet{Start: "23:00", End: "07:00"}
		s.OncallP0BreakQuiet = true
	})
	c, h := bootPGUrgent(t, database, loc)
	night := time.Date(2026, 12, 16, 23, 30, 0, 0, loc)
	c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:p1", connectorwire.OncallSeverityP1, night.Add(-time.Minute))}, night)
	c.processPendingEscalations(ctx, night.Add(3*time.Minute))
	if len(h.ringer.rings) != 0 {
		t.Fatalf("P1 rang during quiet hours: rings=%d", len(h.ringer.rings))
	}
	edge := time.Date(2026, 12, 17, 22, 57, 0, 0, loc)
	c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:p1-edge", connectorwire.OncallSeverityP1, edge.Add(-time.Minute))}, edge)
	c.processPendingEscalations(ctx, edge.Add(3*time.Minute))
	if len(h.ringer.rings) != 0 {
		t.Fatalf("P1 escalation due at quiet start rang: rings=%d", len(h.ringer.rings))
	}
	c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:p0", connectorwire.OncallSeverityP0, night.Add(-time.Minute))}, night)
	c.processPendingEscalations(ctx, night.Add(3*time.Minute))
	if len(h.ringer.rings) != 1 {
		t.Fatalf("P0 with quiet-hours override did not ring: rings=%d", len(h.ringer.rings))
	}
}

func TestPGDailyCapSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, func(s *CallSettings) { s.DailyCap = 2 })
	day := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
	for i, id := range []string{"call_cap_a", "call_cap_b"} {
		if err := database.InsertUrgentCall(ctx, db.UrgentCall{
			ID: id, MachineID: "hub-box", Conversation: "main_conv",
			Matter: "oncall:old" + id, Title: "t", Why: WhyRule, RuleID: "oncall", State: CallEnded, Attempt: 1,
			CreatedAt: day.Add(time.Duration(-3+i) * time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
	}
	c, h := bootPGUrgent(t, database, time.UTC)
	c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:cap", connectorwire.OncallSeverityP0, day.Add(-time.Minute))}, day)
	c.processPendingEscalations(ctx, day.Add(3*time.Minute))
	if len(h.ringer.rings) != 0 {
		t.Fatalf("cap of 2 with 2 calls today still rang after restart: rings=%d", len(h.ringer.rings))
	}
	if len(h.pushes) < 2 {
		t.Fatalf("capped escalation did not fall back to push: pushes=%d", len(h.pushes))
	}
}

func TestPGPendingEscalationSurvivesRestartAndDeduplicatesAcrossDays(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, nil)
	t0 := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	c1, h1 := bootPGUrgent(t, database, time.UTC)
	c1.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:restart", connectorwire.OncallSeverityP1, t0.Add(-time.Minute))}, t0)
	if len(h1.pushes) != 1 || len(h1.ringer.rings) != 0 {
		t.Fatalf("push first: pushes=%d rings=%d", len(h1.pushes), len(h1.ringer.rings))
	}
	c2, h2 := bootPGUrgent(t, database, time.UTC)
	if next := c2.processPendingEscalations(ctx, t0.Add(2*time.Minute)); !next.Equal(t0.Add(3 * time.Minute)) {
		t.Fatalf("restart lost escalation deadline: next=%v", next)
	}
	c2.processPendingEscalations(ctx, t0.Add(3*time.Minute))
	if len(h2.ringer.rings) != 1 {
		t.Fatalf("pending escalation after restart: rings=%d, want 1", len(h2.ringer.rings))
	}
	c3, h3 := bootPGUrgent(t, database, time.UTC)
	c3.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:restart", connectorwire.OncallSeverityP1, t0.Add(9*time.Minute))}, t0.Add(10*time.Minute))
	c3.processPendingEscalations(ctx, t0.Add(30*time.Minute))
	if len(h3.ringer.rings) != 0 {
		t.Fatalf("replayed alert rang again: rings=%d", len(h3.ringer.rings))
	}
	c4, h4 := bootPGUrgent(t, database, time.UTC)
	later := t0.Add(50 * time.Hour)
	c4.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:restart", connectorwire.OncallSeverityP1, later.Add(-time.Minute))}, later)
	c4.processPendingEscalations(ctx, later.Add(3*time.Minute))
	if len(h4.ringer.rings) != 0 {
		t.Fatalf("same item key 50h later rang again: rings=%d, want 0", len(h4.ringer.rings))
	}
}

func TestPGAutoTightenRestartAndUndo(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, func(s *CallSettings) { s.OncallP0BreakQuiet = true; s.DailyCap = 5 })
	now := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
	for _, id := range []string{"call_t1", "call_t2", "call_missed"} {
		state := CallEnded
		if id == "call_missed" {
			state = CallMissed
		}
		if err := database.InsertUrgentCall(ctx, db.UrgentCall{
			ID: id, MachineID: "hub-box", Conversation: "main_conv", Matter: "oncall:" + id,
			Title: "t", Why: WhyRule, RuleID: string(assistantwire.UrgentTriggerOncall), State: state, Attempt: 1, CreatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	c1, _ := bootPGUrgent(t, database, time.UTC)
	before, err := c1.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := c1.RecordCallFeedback(ctx, "call_t1", assistantwire.CallFeedbackPushEnough, now); err != nil || r.AutoTightened != nil {
		t.Fatalf("first answer tightened: %+v %v", r, err)
	}
	if r, err := c1.RecordCallFeedback(ctx, "call_t1", assistantwire.CallFeedbackPushEnough, now); err != nil || r.AutoTightened != nil {
		t.Fatalf("repeat answer on same call tightened: %+v %v", r, err)
	}
	c2, _ := bootPGUrgent(t, database, time.UTC)
	r, err := c2.RecordCallFeedback(ctx, "call_t2", assistantwire.CallFeedbackPushEnough, now)
	if err != nil || r.AutoTightened == nil || r.AutoTightened.Action != assistantwire.UrgentTightenSeverityP0Only {
		t.Fatalf("streak did not survive restart: %+v %v", r, err)
	}
	c3, _ := bootPGUrgent(t, database, time.UTC)
	tight, _ := c3.Settings(ctx)
	if tight.OncallTrigger().MinSeverity != connectorwire.OncallSeverityP0 || !tight.OncallP0BreakQuiet || !tight.Enabled ||
		tight.DailyCap != before.DailyCap || tight.OncallTrigger().PushWindowMinutes != before.OncallTrigger().PushWindowMinutes {
		t.Fatalf("tightening changed more than one step: %+v", tight)
	}
	undone, ok, err := c3.UndoAutoTighten(ctx, "oncall")
	if err != nil || !ok {
		t.Fatalf("undo: ok=%v err=%v", ok, err)
	}
	if !equalTrigger(undone.OncallTrigger(), before.OncallTrigger()) || undone.OncallP0BreakQuiet != before.OncallP0BreakQuiet ||
		undone.DailyCap != before.DailyCap || len(undone.AutoTightenings) != 0 {
		t.Fatalf("undo did not restore exactly: before=%+v after=%+v", before.OncallTrigger(), undone.OncallTrigger())
	}
	c4, _ := bootPGUrgent(t, database, time.UTC)
	persisted, _ := c4.Settings(ctx)
	if !equalTrigger(persisted.OncallTrigger(), before.OncallTrigger()) {
		t.Fatalf("undo not persisted: %+v", persisted.OncallTrigger())
	}
	if _, err := c4.RecordCallFeedback(ctx, "call_missed", assistantwire.CallFeedbackPushEnough, now); err == nil {
		t.Fatalf("feedback on missed call must be refused")
	}
}

type pgFlakyStore struct {
	*db.DB
	mu               sync.Mutex
	failRuntimeNext  int
	failSettingsNext int
	failCallsNext    int
	// onSettingsRead runs once, during the first urgent-call settings read that does not fail, as the owner acting
	// while the read is under way.
	onSettingsRead func()
	// onCallsRead and onRuntimeRead run once, during the next read of the day's calls or of the runtime state.
	onCallsRead, onRuntimeRead func()
	// holdSettingsRead takes the next urgent-call settings read: it runs during the read, which fails when it returns
	// true and otherwise reads the database (failSettingsNext is left as it is).
	holdSettingsRead func() bool
}

func (f *pgFlakyStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	f.mu.Lock()
	fail := false
	var during func()
	var hold func() bool
	switch key {
	case runtimeSettingsKey:
		if f.failRuntimeNext > 0 {
			f.failRuntimeNext--
			fail = true
		} else {
			during, f.onRuntimeRead = f.onRuntimeRead, nil
		}
	case SettingsKey:
		if f.holdSettingsRead != nil {
			hold, f.holdSettingsRead = f.holdSettingsRead, nil
		} else if f.failSettingsNext > 0 {
			f.failSettingsNext--
			fail = true
		} else {
			during, f.onSettingsRead = f.onSettingsRead, nil
		}
	}
	f.mu.Unlock()
	if hold != nil {
		fail = hold()
	}
	if fail {
		return false, context.DeadlineExceeded
	}
	if during != nil {
		during()
	}
	return f.DB.Setting(ctx, key, out)
}

func (f *pgFlakyStore) SettingWithRevision(ctx context.Context, key string, out any) (int64, bool, error) {
	f.mu.Lock()
	fail := false
	var during func()
	switch key {
	case runtimeSettingsKey:
		if f.failRuntimeNext > 0 {
			f.failRuntimeNext--
			fail = true
		} else {
			during, f.onRuntimeRead = f.onRuntimeRead, nil
		}
	case SettingsKey:
		if f.failSettingsNext > 0 {
			f.failSettingsNext--
			fail = true
		}
	}
	f.mu.Unlock()
	if fail {
		return 0, false, context.DeadlineExceeded
	}
	if during != nil {
		during()
	}
	return f.DB.SettingWithRevision(ctx, key, out)
}

func (f *pgFlakyStore) UrgentCallsSince(ctx context.Context, since time.Time) ([]db.UrgentCall, error) {
	f.mu.Lock()
	fail := false
	var during func()
	if f.failCallsNext > 0 {
		f.failCallsNext--
		fail = true
	} else {
		during, f.onCallsRead = f.onCallsRead, nil
	}
	f.mu.Unlock()
	if fail {
		return nil, errors.New("transient calls read failure")
	}
	if during != nil {
		during()
	}
	return f.DB.UrgentCallsSince(ctx, since)
}

type pgFlakyHost struct {
	*proactiveTestHost
	store *pgFlakyStore
	// duringMainConversation runs once, inside the next MainConversation, as the hub resolving the main conversation
	// while other events go on.
	duringMainConversation func()
	// duringPresence runs inside each look-up of a card's presence until it reports that it is done.
	duringPresence func(key string) (done bool)
}

func (h *pgFlakyHost) Presence(ctx context.Context, now time.Time, key string) assistantwire.UrgentCallPresence {
	if during := h.duringPresence; during != nil {
		h.duringPresence = nil
		if !during(key) {
			h.duringPresence = during
		}
	}
	return h.proactiveTestHost.Presence(ctx, now, key)
}

func (h *pgFlakyHost) Store() platform.Store { return h.store }

func (h *pgFlakyHost) MainConversation(ctx context.Context) (string, string) {
	if during := h.duringMainConversation; during != nil {
		h.duringMainConversation = nil
		during()
	}
	return h.proactiveTestHost.MainConversation(ctx)
}

func bootPGFlaky(t *testing.T, database *db.DB) (*Component, *pgFlakyHost) {
	t.Helper()
	_, inner := newProactiveTestEnv(t)
	h := &pgFlakyHost{proactiveTestHost: inner, store: &pgFlakyStore{DB: database}}
	return New(h), h
}

func pendingKeys(t *testing.T, c *Component) []string {
	t.Helper()
	rt, err := c.loadRuntime(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(rt.Pending))
	for _, p := range rt.Pending {
		keys = append(keys, p.Key)
	}
	return keys
}

func TestPGRuntimeReadErrorKeepsPendingEscalations(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, nil)
	c, h := bootPGFlaky(t, database)
	t0 := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:first", connectorwire.OncallSeverityP0, t0.Add(-time.Minute))}, t0)
	h.store.mu.Lock()
	h.store.failRuntimeNext = 1
	h.store.mu.Unlock()
	c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:second", connectorwire.OncallSeverityP0, t0)}, t0.Add(time.Minute))
	if keys := pendingKeys(t, c); len(keys) != 2 {
		t.Fatalf("after transient runtime read failure pending=%v, want both lark:first and lark:second", keys)
	}
}

func TestPGDueEscalationSurvivesFailedSettingsRead(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, nil)
	c, h := bootPGFlaky(t, database)
	t0 := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:due-settings", connectorwire.OncallSeverityP0, t0.Add(-time.Minute))}, t0)
	h.store.mu.Lock()
	h.store.failSettingsNext = 1
	h.store.mu.Unlock()
	next := c.processPendingEscalations(ctx, t0.Add(3*time.Minute))
	if next.IsZero() || !next.Equal(t0.Add(3*time.Minute+escalationRetryBackoff)) {
		t.Fatalf("expected backoff retry deadline, got %v", next)
	}
	c.processPendingEscalations(ctx, t0.Add(3*time.Minute+escalationRetryBackoff))
	if len(h.ringer.rings) != 1 {
		t.Fatalf("after one failed settings read: rings=%d pending=%v pushes=%d, want 1 ring",
			len(h.ringer.rings), pendingKeys(t, c), len(h.pushes)-1)
	}
}

func TestPGDueEscalationSurvivesFailedCallsReadAndFallsBackAfterMaxAttempts(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, nil)
	c, h := bootPGFlaky(t, database)
	t0 := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)
	c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:due-calls", connectorwire.OncallSeverityP0, t0.Add(-time.Minute))}, t0)
	h.store.mu.Lock()
	h.store.failCallsNext = 1
	h.store.mu.Unlock()
	c.processPendingEscalations(ctx, t0.Add(3*time.Minute))
	c.processPendingEscalations(ctx, t0.Add(3*time.Minute+escalationRetryBackoff))
	if len(h.ringer.rings) != 1 {
		t.Fatalf("after one failed calls read: rings=%d pending=%v, want 1 ring", len(h.ringer.rings), pendingKeys(t, c))
	}

	// Persistent failures past maxEscalationAttempts drop from pending and send a fallback P0 push.
	t1 := t0.Add(20 * time.Minute)
	c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:exhausted", connectorwire.OncallSeverityP0, t1.Add(-time.Minute))}, t1)
	pushesBefore := len(h.pushes)
	h.store.mu.Lock()
	h.store.failCallsNext = maxEscalationAttempts
	h.store.mu.Unlock()
	for i := range maxEscalationAttempts {
		c.processPendingEscalations(ctx, t1.Add(3*time.Minute+time.Duration(i)*escalationRetryBackoff))
	}
	if keys := pendingKeys(t, c); len(keys) != 0 {
		t.Fatalf("exhausted escalation remained pending: %v", keys)
	}
	if len(h.pushes) != pushesBefore+1 {
		t.Fatalf("exhausted escalation did not send fallback P0 push: pushesBefore=%d after=%d", pushesBefore, len(h.pushes))
	}
}

func TestPGConcurrentRuntimeWritersKeepAllUpdates(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, nil)
	const procs, each = 2, 30
	var wg sync.WaitGroup
	for p := range procs {
		c, _ := bootPGUrgent(t, database, time.UTC)
		for i := range each {
			wg.Add(1)
			go func() {
				defer wg.Done()
				c.saveContextPacket(ctx, assistantwire.OutboundCallContextPacket{
					CallID: assistantwire.UrgentCallID(fmt.Sprintf("call_p%d_%02d", p, i)), Title: "t",
				})
			}()
		}
	}
	wg.Wait()
	c, _ := bootPGUrgent(t, database, time.UTC)
	rt, err := c.loadRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rt.Packets) != procs*each || len(rt.PacketOrder) != procs*each {
		t.Fatalf("concurrent writers lost updates: packets=%d order=%d, want %d", len(rt.Packets), len(rt.PacketOrder), procs*each)
	}
}

func TestPGConcurrentSettingsCASPreservesRemovedTrustedSender(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, func(s *CallSettings) {
		tr := s.OncallTrigger()
		tr.TrustedSenders = []string{"cli_bot_a", "cli_bot_b"}
		s.Triggers[assistantwire.UrgentTriggerOncall] = tr
	})
	cPut, _ := bootPGUrgent(t, database, time.UTC)
	cRules, _ := bootPGUrgent(t, database, time.UTC)

	// Concurrently remove cli_bot_b via Settings PUT while adding rules via EditRules.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		cur, err := cPut.Settings(ctx)
		if err != nil {
			t.Errorf("Settings: %v", err)
			return
		}
		tr := cur.OncallTrigger()
		tr.TrustedSenders = []string{"cli_bot_a"}
		cur.Triggers[assistantwire.UrgentTriggerOncall] = tr
		body, _ := json.Marshal(cur)
		req := httptest.NewRequest(http.MethodPut, "/api/v1/assistant/urgent-call", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		cPut.putUrgentSettings(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("PUT status=%d body=%s", rec.Code, rec.Body.String())
		}
	}()
	go func() {
		defer wg.Done()
		for i := range 5 {
			if _, err := cRules.AddRule(ctx, fmt.Sprintf("r_cas_%d", i), fmt.Sprintf("Custom rule %d", i)); err != nil {
				t.Errorf("AddRule %d: %v", i, err)
			}
		}
	}()
	wg.Wait()

	final, err := cPut.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(final.OncallTrigger().TrustedSenders, "cli_bot_b") {
		t.Fatalf("removed trusted sender cli_bot_b was written back under concurrent rule edits: %v", final.OncallTrigger().TrustedSenders)
	}
}

func TestPGOncallGatesAndZeroSentAtPushesOnly(t *testing.T) {
	ctx := context.Background()
	day := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	night := time.Date(2026, 12, 16, 23, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		mut      func(*CallSettings)
		in       func(*assistantwire.UrgentCallOncallInput)
		presence assistantwire.UrgentCallPresence
		at       time.Time
		wantRing int
		wantPush int
	}{
		{name: "positive control", at: day, wantRing: 1, wantPush: 1},
		{name: "master switch off", mut: func(s *CallSettings) { s.Enabled = false }, at: day},
		{name: "oncall trigger off", mut: func(s *CallSettings) {
			tr := s.OncallTrigger()
			tr.Enabled = false
			s.Triggers[assistantwire.UrgentTriggerOncall] = tr
		}, at: day},
		{name: "whitelist empty", mut: func(s *CallSettings) {
			tr := s.OncallTrigger()
			tr.TrustedSenders = nil
			s.Triggers[assistantwire.UrgentTriggerOncall] = tr
		}, at: day},
		{name: "sender not in whitelist", in: func(in *assistantwire.UrgentCallOncallInput) { in.SenderApp = "cli_example_other" }, at: day},
		{name: "trusted sender outside trusted_chats", mut: func(s *CallSettings) {
			tr := s.OncallTrigger()
			tr.TrustedChats = []string{"oc_example_oncall_room"}
			s.Triggers[assistantwire.UrgentTriggerOncall] = tr
		}, at: day},
		{name: "external connector source", in: func(in *assistantwire.UrgentCallOncallInput) { in.Source = "lark" }, at: day},
		{name: "P1 below min severity P0", mut: func(s *CallSettings) {
			tr := s.OncallTrigger()
			tr.MinSeverity = connectorwire.OncallSeverityP0
			s.Triggers[assistantwire.UrgentTriggerOncall] = tr
		}, in: func(in *assistantwire.UrgentCallOncallInput) { in.Severity = connectorwire.OncallSeverityP1 }, at: day},
		{name: "not addressed", in: func(in *assistantwire.UrgentCallOncallInput) { in.Assigned, in.Mentioned = false, false }, at: day},
		{name: "replayed card sent 2h ago pushes only", in: func(in *assistantwire.UrgentCallOncallInput) { in.SentAt = day.Add(-2 * time.Hour) }, at: day, wantPush: 1},
		{name: "zero SentAt treated as stale and pushes only", in: func(in *assistantwire.UrgentCallOncallInput) { in.SentAt = time.Time{} }, at: day, wantPush: 1},
		{name: "at the computer", presence: assistantwire.UrgentCallPresence{DesktopActive: true}, at: day, wantPush: 2},
		{name: "in a meeting", presence: assistantwire.UrgentCallPresence{InMeeting: true}, at: day, wantPush: 2},
		{name: "handled in Persona meanwhile", presence: assistantwire.UrgentCallPresence{ItemHandled: true}, at: day, wantPush: 1},
		{name: "P0 in quiet hours with break-quiet default off", mut: func(s *CallSettings) {
			s.Quiet = &Quiet{Start: "22:00", End: "07:00"}
		}, at: night, wantPush: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := openUrgentPG(t)
			seedUrgentPGSettings(t, database, func(s *CallSettings) {
				if s.OncallP0BreakQuiet {
					t.Fatalf("P0 break-quiet is on by default")
				}
				if tc.mut != nil {
					tc.mut(s)
				}
			})
			c, h := bootPGUrgent(t, database, time.UTC)
			h.presence = tc.presence
			in := freshOncallInput("lark:gate", connectorwire.OncallSeverityP0, tc.at.Add(-time.Minute))
			if tc.in != nil {
				tc.in(&in)
			}
			c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{in}, tc.at)
			c.processPendingEscalations(ctx, tc.at.Add(5*time.Minute))
			if len(h.ringer.rings) != tc.wantRing {
				t.Fatalf("rings=%d want %d (pushes=%d)", len(h.ringer.rings), tc.wantRing, len(h.pushes))
			}
			if tc.wantPush > 0 && len(h.pushes) != tc.wantPush {
				t.Fatalf("pushes=%d want %d", len(h.pushes), tc.wantPush)
			}
		})
	}
}

type pgSettingEntry struct {
	actions []string
	get     func(context.Context) (string, error)
	prepare func(ctx context.Context, action string, raw json.RawMessage) (string, string, string, func(i18n.Lang) string, func(context.Context) (string, error), error)
}

func pgCollectSettingEntries(c *Component) map[string]pgSettingEntry {
	out := map[string]pgSettingEntry{}
	c.SettingEntries(func(key string, actions []string, get func(context.Context) (string, error),
		prepare func(ctx context.Context, action string, raw json.RawMessage) (string, string, string, func(i18n.Lang) string, func(context.Context) (string, error), error)) {
		out[key] = pgSettingEntry{actions: actions, get: get, prepare: prepare}
	})
	return out
}

func pgReadStoredSettings(t *testing.T, database *db.DB) CallSettings {
	t.Helper()
	var set CallSettings
	if _, err := database.Setting(t.Context(), SettingsKey, &set); err != nil {
		t.Fatal(err)
	}
	return set
}

func TestPGObserveSurvivesFailedSettingsRead(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, nil)
	c, h := bootPGFlaky(t, database)
	t0 := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	h.store.mu.Lock()
	h.store.failSettingsNext = 1
	h.store.mu.Unlock()
	c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:observe-settings", connectorwire.OncallSeverityP0, t0.Add(-time.Minute))}, t0)
	c.processPendingEscalations(ctx, t0.Add(4*time.Minute))
	if len(h.pushes) == 0 && len(pendingKeys(t, c)) == 0 && len(h.ringer.rings) == 0 {
		t.Fatalf("failed settings read while observing fresh trusted P0 card dropped it completely")
	}
	c.processPendingEscalations(ctx, t0.Add(8*time.Minute))
	if len(h.ringer.rings) != 1 {
		t.Fatalf("retried observation did not escalate to call: rings=%d pushes=%d pending=%v", len(h.ringer.rings), len(h.pushes), pendingKeys(t, c))
	}
}

func TestPGObserveSurvivesFailedRuntimeReadAndExhaustedSendsBodyFreePush(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, nil)
	c, h := bootPGFlaky(t, database)
	t0 := time.Date(2026, 12, 16, 13, 0, 0, 0, time.UTC)
	h.store.mu.Lock()
	h.store.failRuntimeNext = 2
	h.store.mu.Unlock()
	c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:observe-runtime", connectorwire.OncallSeverityP0, t0.Add(-time.Minute))}, t0)
	c.processPendingEscalations(ctx, t0.Add(4*time.Minute))
	if len(h.pushes) == 0 && len(pendingKeys(t, c)) == 0 && len(h.ringer.rings) == 0 {
		t.Fatalf("failed runtime reads while observing fresh trusted P0 card dropped it completely")
	}

	// Exhausting observation retries sends a generic body-free P0 fallback push without leaking card text.
	t.Run("exhausted retries send body-free P0 push", func(t *testing.T) {
		db2 := openUrgentPG(t)
		seedUrgentPGSettings(t, db2, nil)
		c2, h2 := bootPGFlaky(t, db2)
		t1 := time.Date(2026, 12, 16, 13, 30, 0, 0, time.UTC)
		in := freshOncallInput("lark:observe-exhausted", connectorwire.OncallSeverityP0, t1.Add(-time.Minute))
		in.Title, in.Summary, in.ChatName = "PrivateTitleABC", "PrivateSummaryABC", "PrivateChatABC"
		h2.store.mu.Lock()
		h2.store.failSettingsNext = maxObserveRetries
		h2.store.mu.Unlock()
		c2.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{in}, t1)
		for i := 1; i < maxObserveRetries; i++ {
			c2.processPendingEscalations(ctx, t1.Add(time.Duration(i)*observeRetryBackoff))
		}
		if len(h2.pushes) != 1 {
			t.Fatalf("exhausted observation retries did not send fallback P0 push: pushes=%d", len(h2.pushes))
		}
		fb := h2.pushes[0]
		if fb.Body != "" || strings.Contains(fb.Title, "PrivateTitleABC") || strings.Contains(fb.Title, "PrivateChatABC") {
			t.Fatalf("fallback push leaked card text: %+v", fb)
		}
	})
}

func TestPGUndoCardNamesConcreteEffect(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, func(s *CallSettings) {
		s.OncallP0BreakQuiet = true
		tr := s.OncallTrigger()
		tr.MinSeverity = connectorwire.OncallSeverityP0
		tr.PushWindowMinutes = OncallPushWindowMax
		s.Triggers[assistantwire.UrgentTriggerOncall] = tr
	})
	now := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
	for _, id := range []string{"call_q1", "call_q2"} {
		if err := database.InsertUrgentCall(ctx, db.UrgentCall{
			ID: id, MachineID: "hub-box", Conversation: "main_conv",
			Matter: "oncall:" + id, Title: "t", Why: WhyRule, RuleID: string(assistantwire.UrgentTriggerOncall),
			State: CallEnded, Attempt: 1, CreatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	c, _ := bootPGUrgent(t, database, time.UTC)
	_, _ = c.RecordCallFeedback(ctx, "call_q1", assistantwire.CallFeedbackPushEnough, now)
	r, err := c.RecordCallFeedback(ctx, "call_q2", assistantwire.CallFeedbackPushEnough, now)
	if err != nil || r.AutoTightened == nil || r.AutoTightened.Action != assistantwire.UrgentTightenQuietOverrideOff {
		t.Fatalf("setup: want quiet_override_off, got %+v %v", r, err)
	}
	e := pgCollectSettingEntries(c)[settings.UrgentCallAutoTighteningsKey]
	_, _, after, card, apply, err := e.prepare(ctx, "remove", json.RawMessage(fmt.Sprintf(`{"id":%q}`, r.AutoTightened.Entry)))
	if err != nil || card == nil || apply == nil {
		t.Fatalf("remove prepare: %v", err)
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		text := card(lang)
		if strings.Contains(text, "quiet_override_off") {
			t.Errorf("lang=%s undo card exposed raw internal enum: %q", lang, text)
		}
	}
	en := strings.ToLower(card(i18n.En) + " " + after)
	if !strings.Contains(en, "quiet hours") || !strings.Contains(en, "p0_break_quiet=true") {
		t.Errorf("undo card did not clearly state quiet-hours P0 effect: card=%q after=%q", card(i18n.En), after)
	}
	if _, err := apply(ctx); err != nil {
		t.Fatal(err)
	}
	if !pgReadStoredSettings(t, database).OncallP0BreakQuiet {
		t.Fatalf("undo did not turn break-quiet back on")
	}
}

func TestPGStaleUndoChangesNothing(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, func(s *CallSettings) {
		s.Rules = append(s.Rules, Rule{ID: "r_example", Text: "Example production outage"})
	})
	now := time.Date(2026, 12, 16, 16, 0, 0, 0, time.UTC)
	for i, rule := range []string{string(assistantwire.UrgentTriggerOncall), string(assistantwire.UrgentTriggerOncall), "r_example", "r_example"} {
		id := fmt.Sprintf("call_s%d", i)
		if err := database.InsertUrgentCall(ctx, db.UrgentCall{
			ID: id, MachineID: "hub-box", Conversation: "main_conv",
			Matter: "m:" + id, Title: "t", Why: WhyRule, RuleID: rule, State: CallEnded, Attempt: 1, CreatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	c, _ := bootPGUrgent(t, database, time.UTC)
	var first *assistantwire.UrgentCallAutoTighten
	for i := range 4 {
		r, err := c.RecordCallFeedback(ctx, fmt.Sprintf("call_s%d", i), assistantwire.CallFeedbackPushEnough, now)
		if err != nil {
			t.Fatal(err)
		}
		if r.AutoTightened != nil && first == nil {
			first = r.AutoTightened
		}
	}
	if _, ok, err := c.UndoAutoTightenEntry(ctx, first.Entry, ""); err != nil || !ok {
		t.Fatalf("first undo: %v %v", ok, err)
	}
	_, ok, err := c.UndoAutoTightenEntry(ctx, first.Entry, "")
	left := pgReadStoredSettings(t, database).AutoTightenings
	if err != nil || ok || len(left) != 1 {
		t.Fatalf("repeated undo of %s modified another tightening: ok=%v err=%v remaining=%+v", first.Entry, ok, err, left)
	}
}

func TestPGTrustedSendersRejectsInvalidValuesAndFormatsEmptyAsArray(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, nil)
	c, _ := bootPGUrgent(t, database, time.UTC)
	e := pgCollectSettingEntries(c)[settings.UrgentCallOncallTrustedSendersKey]

	var tooMany []string
	for i := range 40 {
		tooMany = append(tooMany, fmt.Sprintf("cli_bot_%02d", i))
	}
	for _, tc := range []struct {
		what string
		list []string
	}{
		{"empty and blank strings", []string{"", "   ", "cli_example_oncall"}},
		{"overlong entry", []string{"cli_example_oncall", "cli_" + strings.Repeat("x", 90)}},
		{"more than 32 entries", tooMany},
		{"1 MB entry", []string{strings.Repeat("y", 1<<20)}},
		{"human open_id", []string{"ou_example_peer"}},
	} {
		t.Run(tc.what, func(t *testing.T) {
			raw, _ := json.Marshal(tc.list)
			if _, _, _, _, _, err := e.prepare(ctx, "set", raw); err == nil {
				t.Errorf("%s: expected validation error, got nil", tc.what)
			}
		})
	}

	// Clearing trusted_senders renders [] (never null) in preview and card text.
	_, _, after, card, apply, err := e.prepare(ctx, "set", json.RawMessage(`[]`))
	if err != nil || after != "[]" || strings.Contains(card(i18n.En), "null") {
		t.Fatalf("empty list preview = %q card = %q err = %v, want []", after, card(i18n.En), err)
	}
	if _, err := apply(ctx); err != nil {
		t.Fatal(err)
	}
}

type pgLogCaptureHost struct {
	*pgFlakyHost
	mu    sync.Mutex
	lines []string
}

func (h *pgLogCaptureHost) Logf(format string, args ...any) {
	h.mu.Lock()
	h.lines = append(h.lines, fmt.Sprintf(format, args...))
	h.mu.Unlock()
}

func TestPGSettingChangesRequireOwnerCardAndLogsCarryNoCardText(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, nil)
	c1, _ := bootPGUrgent(t, database, time.UTC)
	c2, _ := bootPGUrgent(t, database, time.UTC)
	_, _, _, _, applyA, errA := pgCollectSettingEntries(c1)[settings.UrgentCallOncallP0BreakQuietKey].prepare(ctx, "set", json.RawMessage(`true`))
	_, _, _, _, applyB, errB := pgCollectSettingEntries(c2)[settings.UrgentCallOncallTrustedSendersKey].prepare(ctx, "set", json.RawMessage(`["cli_example_oncall","cli_example_second"]`))
	_, _, _, _, applyC, errC := pgCollectSettingEntries(c2)[settings.UrgentCallOncallPushWindowKey].prepare(ctx, "set", json.RawMessage(`4`))
	if errA != nil || errB != nil || errC != nil {
		t.Fatal(errA, errB, errC)
	}
	if pgReadStoredSettings(t, database).OncallP0BreakQuiet {
		t.Fatal("prepare must not mutate stored settings before approval card applies")
	}
	var wg sync.WaitGroup
	for _, fn := range []func(context.Context) (string, error){applyA, applyB, applyC} {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = fn(ctx) }()
	}
	wg.Wait()
	got := pgReadStoredSettings(t, database)
	if !got.OncallP0BreakQuiet || len(got.OncallTrigger().TrustedSenders) != 2 || got.OncallTrigger().PushWindowMinutes != 4 {
		t.Fatalf("concurrent setting writers lost updates: %+v", got)
	}

	// Verify logs never include card title, summary, chat name, or ticket.
	_, inner := bootPGFlaky(t, database)
	lh := &pgLogCaptureHost{pgFlakyHost: inner}
	lc := New(lh)
	t0 := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	secrets := []string{"SecretTitleXYZ", "SecretSummaryXYZ", "SecretChatXYZ", "TICKET-XYZ-9"}
	in := freshOncallInput("lark:privacy", connectorwire.OncallSeverityP0, t0.Add(-time.Minute))
	in.Title, in.Summary, in.ChatName, in.TicketRef = secrets[0], secrets[1], secrets[2], secrets[3]
	lc.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{in}, t0)
	lh.store.mu.Lock()
	lh.store.failCallsNext = 3
	lh.store.mu.Unlock()
	for i := range 4 {
		lc.processPendingEscalations(ctx, t0.Add(3*time.Minute+time.Duration(i)*escalationRetryBackoff))
	}
	lh.mu.Lock()
	defer lh.mu.Unlock()
	if len(lh.lines) == 0 {
		t.Fatal("expected urgent-call log lines")
	}
	for _, line := range lh.lines {
		for _, s := range secrets {
			if strings.Contains(line, s) {
				t.Errorf("log line leaked card text %q: %s", s, line)
			}
		}
	}
}

// pgRacingStore writes raced to the urgent-call settings just before the first settings compare-and-swap, as another
// writer would, and counts the compares.
type pgRacingStore struct {
	*db.DB
	raced    any
	compares int
}

func (r *pgRacingStore) CompareSettingRevision(ctx context.Context, key string, rev int64, value any) (int64, bool, error) {
	if key == SettingsKey {
		if r.compares++; r.compares == 1 {
			if err := r.DB.PutSetting(ctx, key, r.raced); err != nil {
				return 0, false, err
			}
		}
	}
	return r.DB.CompareSettingRevision(ctx, key, rev, value)
}

type pgRacingHost struct {
	*proactiveTestHost
	store *pgRacingStore
}

func (h *pgRacingHost) Store() platform.Store { return h.store }

// The owner's PUT replaces a stored document this version cannot read (one a newer version wrote before a rollback,
// say). Settings reads it as off and every incremental change refuses to build on it, so without the PUT nothing but
// the database could turn calls back on. The PUT still goes through the revision check, and the log says it replaced
// the stored value.
func TestPGOwnerPutReplacesInvalidStoredSettings(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		what   string
		stored any
	}{
		{"a daily cap out of range", map[string]any{"enabled": true, "daily_cap": urgentCapMax + 5, "retry_minutes": RetryDefault}},
		{"a field that does not decode", map[string]any{"enabled": "yes", "daily_cap": 3}},
		{"an array, not an object", []any{"not", "an", "object"}},
	} {
		t.Run(tc.what, func(t *testing.T) {
			database := openUrgentPG(t)
			if err := database.PutSetting(ctx, SettingsKey, tc.stored); err != nil {
				t.Fatal(err)
			}
			_, inner := newProactiveTestEnv(t)
			store := &pgRacingStore{DB: database, raced: tc.stored}
			c := New(&pgRacingHost{proactiveTestHost: inner, store: store})
			if c.On(ctx) {
				t.Fatal("setup: invalid stored settings should read as off")
			}
			_, _, _, _, apply, err := pgCollectSettingEntries(c)[settings.UrgentCallOncallP0BreakQuietKey].prepare(ctx, "set", json.RawMessage(`true`))
			if err == nil {
				if _, err = apply(ctx); err == nil {
					t.Fatal("an incremental change built on the invalid stored document")
				}
			}
			if store.compares != 0 {
				t.Fatalf("a refused incremental change compared revisions %d times", store.compares)
			}
			w := httptest.NewRecorder()
			body := `{"enabled":true,"daily_cap":3,"retry_minutes":5,"rules":[]}`
			c.putUrgentSettings(w, httptest.NewRequest(http.MethodPut, "/api/v1/assistant/urgent-call", strings.NewReader(body)))
			if set := pgReadStoredSettings(t, database); w.Code != http.StatusOK || !set.Enabled || set.DailyCap != 3 || !c.On(ctx) {
				t.Fatalf("the owner's PUT did not replace the invalid document: status %d, stored %+v", w.Code, set)
			}
			if store.compares != 2 {
				t.Errorf("PUT compared revisions %d times, want 2: it lost the race once, read again and wrote", store.compares)
			}
			if !slices.ContainsFunc(inner.logs, func(l string) bool { return strings.Contains(l, "were invalid") }) {
				t.Errorf("no log line says the invalid stored settings were replaced: %q", inner.logs)
			}
		})
	}
}

// More qualifying cards than the retry queue holds arrive while settings cannot be read. A card the full queue pushes
// out gets the body-free fallback push at once rather than vanishing, and one log line counts them without card text.
func TestPGObserveRetryQueueOverflowSendsFallback(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, nil)
	_, inner := bootPGFlaky(t, database)
	h := &pgLogCaptureHost{pgFlakyHost: inner}
	c := New(h)
	t0 := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	var items []assistantwire.UrgentCallOncallInput
	for i := range maxObserveRetryQueue + 6 {
		in := freshOncallInput(fmt.Sprintf("lark:burst-%02d", i), connectorwire.OncallSeverityP0, t0.Add(-time.Minute))
		in.Title, in.ChatName = "SecretTitleBurst", "SecretChatBurst"
		items = append(items, in)
	}
	h.store.mu.Lock()
	h.store.failSettingsNext = 1000
	h.store.mu.Unlock()
	c.ObserveOncallInbox(ctx, items, t0)
	if len(h.pushes) != 6 {
		t.Fatalf("the full queue pushed out 6 cards, got %d fallback pushes", len(h.pushes))
	}
	for i, n := range h.pushes {
		if n.Body != "" || n.Level != assistantwire.LevelP0 || n.RelatedKey != "oncall:observe_fallback:"+items[i].ItemKey {
			t.Errorf("fallback push %d = %+v, want a body-free P0 push for %s", i, n, items[i].ItemKey)
		}
	}
	for i := 1; i < maxObserveRetries; i++ {
		c.processPendingEscalations(ctx, t0.Add(time.Duration(i)*observeRetryBackoff))
	}
	pushed := map[string]bool{}
	for _, n := range h.pushes {
		pushed[strings.TrimPrefix(n.RelatedKey, "oncall:observe_fallback:")] = true
	}
	for _, in := range items {
		if !pushed[in.ItemKey] {
			t.Errorf("%s got neither a push nor a call", in.ItemKey)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !slices.ContainsFunc(h.lines, func(l string) bool { return strings.Contains(l, "queue full: 6 item(s)") }) {
		t.Errorf("no log line counts the pushed-out cards: %q", h.lines)
	}
	for _, line := range h.lines {
		if strings.Contains(line, "SecretTitleBurst") || strings.Contains(line, "SecretChatBurst") {
			t.Errorf("log line leaked card text: %s", line)
		}
	}
}

// A card the owner handles while it waits in the retry queue is not pushed when the retry runs: the queue holds the
// inbox state from when the read failed, so the retry looks the item up again first.
func TestPGObserveRetrySkipsCardHandledWhileQueued(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, nil)
	c, h := bootPGFlaky(t, database)
	t0 := time.Date(2026, 12, 16, 13, 0, 0, 0, time.UTC)
	h.store.mu.Lock()
	h.store.failSettingsNext = 1
	h.store.mu.Unlock()
	c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:handled-while-queued", connectorwire.OncallSeverityP0, t0.Add(-time.Minute))}, t0)
	if len(c.observeRetry) != 1 {
		t.Fatalf("setup: queue=%d, want the card queued", len(c.observeRetry))
	}
	h.presence = assistantwire.UrgentCallPresence{ItemHandled: true}
	c.processPendingEscalations(ctx, t0.Add(observeRetryBackoff))
	c.processPendingEscalations(ctx, t0.Add(5*time.Minute))
	if len(h.pushes) != 0 || len(h.ringer.rings) != 0 || len(c.observeRetry) != 0 || len(pendingKeys(t, c)) != 0 {
		t.Fatalf("a card handled while queued: pushes=%d rings=%d queue=%d pending=%v, want nothing", len(h.pushes), len(h.ringer.rings), len(c.observeRetry), pendingKeys(t, c))
	}
}

// Undoing an automatic tightening that turned a rule off names the rule by what it says, not by its id.
func TestPGUndoCardNamesTheRuleItTurnsBackOn(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, func(s *CallSettings) {
		s.Rules = append(s.Rules, Rule{ID: "r_example", Text: "Example production outage"})
	})
	now := time.Date(2026, 12, 16, 17, 0, 0, 0, time.UTC)
	for _, id := range []string{"call_r1", "call_r2"} {
		if err := database.InsertUrgentCall(ctx, db.UrgentCall{
			ID: id, MachineID: "hub-box", Conversation: "main_conv",
			Matter: "m:" + id, Title: "t", Why: WhyRule, RuleID: "r_example", State: CallEnded, Attempt: 1, CreatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	c, _ := bootPGUrgent(t, database, time.UTC)
	_, _ = c.RecordCallFeedback(ctx, "call_r1", assistantwire.CallFeedbackPushEnough, now)
	r, err := c.RecordCallFeedback(ctx, "call_r2", assistantwire.CallFeedbackPushEnough, now)
	if err != nil || r.AutoTightened == nil || r.AutoTightened.Action != assistantwire.UrgentTightenRuleDisabled {
		t.Fatalf("setup: want the rule turned off, got %+v %v", r, err)
	}
	_, _, _, card, _, err := pgCollectSettingEntries(c)[settings.UrgentCallAutoTighteningsKey].prepare(ctx, "remove", json.RawMessage(`{"rule_id":"r_example"}`))
	if err != nil || card == nil {
		t.Fatalf("remove prepare: %v", err)
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		if text := card(lang); !strings.Contains(text, "Example production outage") || strings.Contains(text, "r_example") {
			t.Errorf("lang=%s undo card = %q, want the rule's words and not its id", lang, text)
		}
	}
}

// A stored document that does not decode (one a newer version wrote before a rollback, say) reads as the defaults with
// calls off, like one that fails Check, and not as a store error: GET answers so Settings can open and the owner can
// replace it, persona_settings can list the rules, and a card that arrives meanwhile is not taken for a failed read,
// retried and ended with a fallback push.
func TestPGUndecodableStoredSettingsReadAsOff(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		what   string
		stored any
	}{
		{"a field of the wrong type", map[string]any{"enabled": "yes", "daily_cap": 3}},
		{"an array, not an object", []any{"not", "an", "object"}},
	} {
		t.Run(tc.what, func(t *testing.T) {
			database := openUrgentPG(t)
			if err := database.PutSetting(ctx, SettingsKey, tc.stored); err != nil {
				t.Fatal(err)
			}
			c, h := bootPGUrgent(t, database, time.UTC)
			if set, err := c.Settings(ctx); err != nil || set.Enabled {
				t.Fatalf("Settings = enabled %v, error %v; want the defaults, off, and no error", set.Enabled, err)
			}
			w := httptest.NewRecorder()
			c.getUrgentSettings(w, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/urgent-call", nil))
			if w.Code != http.StatusOK {
				t.Fatalf("GET = %d %s, want 200 so Settings opens", w.Code, strings.TrimSpace(w.Body.String()))
			}
			if summary, err := c.FormatRulesSummary(ctx); err != nil || !strings.Contains(summary, "Urgent calls are off") {
				t.Fatalf("FormatRulesSummary = %q, %v", summary, err)
			}
			t0 := time.Date(2026, 12, 17, 1, 0, 0, 0, time.UTC)
			untrusted := freshOncallInput("lark:undecodable-settings", connectorwire.OncallSeverityP0, t0.Add(-time.Minute))
			untrusted.SenderApp = "cli_untrusted_bot"
			c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{untrusted}, t0)
			for i := 1; i <= maxObserveRetries; i++ {
				c.processPendingEscalations(ctx, t0.Add(time.Duration(i)*observeRetryBackoff))
			}
			if len(c.observeRetry) != 0 || len(h.pushes) != 0 {
				t.Fatalf("a card arriving while the stored settings do not decode: queue=%d pushes=%d, want neither", len(c.observeRetry), len(h.pushes))
			}
		})
	}
}

// Only a found row's JSON decoding error makes the stored settings undecodable (read as off, replaced by the owner's
// PUT); a store that reports the row found with any other error has failed to read it.
func TestUndecodableIsOnlyAFoundRowsDecodingError(t *testing.T) {
	syntaxErr := json.Unmarshal([]byte("{"), &CallSettings{})
	for _, tc := range []struct {
		found bool
		err   error
		want  bool
	}{
		{true, &json.UnmarshalTypeError{Value: "string"}, true},
		{true, fmt.Errorf("decode: %w", &json.UnmarshalTypeError{Value: "array"}), true},
		{true, syntaxErr, true},
		{false, &json.UnmarshalTypeError{Value: "string"}, false},
		{true, context.DeadlineExceeded, false},
		{true, nil, false},
	} {
		if got := undecodable(tc.found, tc.err); got != tc.want {
			t.Errorf("undecodable(%v, %v) = %v, want %v", tc.found, tc.err, got, tc.want)
		}
	}
}

// The owner handles a card while its observation retry is reading the settings. The retry looks the card up again after
// that read, so it neither pushes the card nor schedules its call.
func TestPGObserveRetrySkipsCardHandledDuringItsSettingsRead(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, nil)
	c, h := bootPGFlaky(t, database)
	t0 := time.Date(2026, 12, 17, 3, 0, 0, 0, time.UTC)
	h.store.mu.Lock()
	h.store.failSettingsNext = 1
	h.store.onSettingsRead = func() { h.presence = assistantwire.UrgentCallPresence{ItemHandled: true} }
	h.store.mu.Unlock()
	c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:handled-during-read", connectorwire.OncallSeverityP0, t0.Add(-time.Minute))}, t0)
	if len(c.observeRetry) != 1 {
		t.Fatalf("setup: queue=%d, want the card queued", len(c.observeRetry))
	}
	c.processPendingEscalations(ctx, t0.Add(observeRetryBackoff))
	if len(h.pushes) != 0 || len(c.observeRetry) != 0 || len(pendingKeys(t, c)) != 0 {
		t.Fatalf("a card handled during its retry's settings read: pushes=%d queue=%d pending=%v, want nothing", len(h.pushes), len(c.observeRetry), pendingKeys(t, c))
	}
}

// A card the owner handled while it waited in the retry queue gets no fallback push when a burst pushes it out of the
// full queue: the fallback looks the card up again first, as a retry does.
func TestPGObserveRetryHandledCardPushedOutOfFullQueueGetsNoFallback(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, nil)
	c, h := bootPGFlaky(t, database)
	t0 := time.Date(2026, 12, 17, 4, 0, 0, 0, time.UTC)
	h.store.mu.Lock()
	h.store.failSettingsNext = 1000
	h.store.mu.Unlock()
	c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:handled-then-pushed-out", connectorwire.OncallSeverityP0, t0.Add(-time.Minute))}, t0)
	h.presence = assistantwire.UrgentCallPresence{ItemHandled: true}
	var burst []assistantwire.UrgentCallOncallInput
	for i := range maxObserveRetryQueue {
		burst = append(burst, freshOncallInput(fmt.Sprintf("lark:burst-after-handled-%02d", i), connectorwire.OncallSeverityP0, t0.Add(-time.Minute)))
	}
	c.ObserveOncallInbox(ctx, burst, t0.Add(10*time.Second))
	if slices.ContainsFunc(c.observeRetry, func(r pendingObserveRetry) bool { return r.input.ItemKey == "lark:handled-then-pushed-out" }) {
		t.Fatal("setup: the burst did not push the handled card out of the queue")
	}
	if len(h.pushes) != 0 {
		t.Fatalf("a handled card pushed out of the full queue got a fallback push: %+v", h.pushes)
	}
	if !slices.ContainsFunc(h.FakeBase.Logs(), func(l string) bool { return strings.Contains(l, "1 item(s) left the queue, 0 fallback push(es)") }) {
		t.Fatalf("the full-queue log does not say no fallback push went out: %q", h.FakeBase.Logs())
	}
}

// The owner handles a card while its observation retry reads the day's calls or the runtime state. The retry looks the
// card up after the calls read, before it writes anything, and once more just before its push and its log line, so it
// pushes nothing, leaves no escalation behind and never logs the card as queued.
func TestPGObserveRetrySkipsCardHandledDuringItsRuntimeWrite(t *testing.T) {
	for _, during := range []string{"calls_read", "runtime_read"} {
		t.Run(during, func(t *testing.T) {
			ctx := context.Background()
			database := openUrgentPG(t)
			seedUrgentPGSettings(t, database, nil)
			c, h := bootPGFlaky(t, database)
			t0 := time.Date(2026, 12, 17, 5, 0, 0, 0, time.UTC)
			handle := func() { h.presence = assistantwire.UrgentCallPresence{ItemHandled: true} }
			h.store.mu.Lock()
			h.store.failSettingsNext = 1
			if during == "calls_read" {
				h.store.onCallsRead = handle
			} else {
				h.store.onRuntimeRead = handle
			}
			h.store.mu.Unlock()
			c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:handled-during-"+during, connectorwire.OncallSeverityP0, t0.Add(-time.Minute))}, t0)
			if len(c.observeRetry) != 1 {
				t.Fatalf("setup: queue=%d, want the card queued", len(c.observeRetry))
			}
			c.processPendingEscalations(ctx, t0.Add(observeRetryBackoff))
			if len(h.pushes) != 0 || len(c.observeRetry) != 0 || len(pendingKeys(t, c)) != 0 {
				t.Fatalf("a card handled during its retry's %s: pushes=%d queue=%d pending=%v, want nothing", during, len(h.pushes), len(c.observeRetry), pendingKeys(t, c))
			}
			if slices.ContainsFunc(h.FakeBase.Logs(), func(l string) bool { return strings.Contains(l, "oncall queued") }) {
				t.Fatalf("a card handled during its retry's %s was logged as queued: %q", during, h.FakeBase.Logs())
			}
		})
	}
}

// Cards that fill the retry queue while a due retry is reading the settings do not push that retry out: it is out of
// the queue while it runs. So its card gets one push, not a fallback push followed by its own push (the read works) or
// by a second fallback after starting over at the first attempt (the read fails again).
func TestPGInFlightObserveRetryIsNotPushedOutOfTheQueue(t *testing.T) {
	for _, readWorks := range []bool{false, true} {
		t.Run(fmt.Sprintf("read_works=%v", readWorks), func(t *testing.T) {
			ctx := context.Background()
			database := openUrgentPG(t)
			seedUrgentPGSettings(t, database, nil)
			c, h := bootPGFlaky(t, database)
			t0 := time.Date(2026, 12, 17, 7, 0, 0, 0, time.UTC)
			const key = "lark:in-flight-retry"
			h.store.mu.Lock()
			h.store.failSettingsNext = 1000
			h.store.mu.Unlock()
			c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput(key, connectorwire.OncallSeverityP0, t0.Add(-time.Minute))}, t0)
			c.processPendingEscalations(ctx, t0.Add(observeRetryBackoff))
			if len(c.observeRetry) != 1 || c.observeRetry[0].attempts != 2 {
				t.Fatalf("setup: want the card queued at its second attempt, got %+v", c.observeRetry)
			}
			reading, release := make(chan struct{}), make(chan struct{})
			h.store.mu.Lock()
			h.store.holdSettingsRead = func() bool {
				close(reading)
				<-release
				return !readWorks
			}
			h.store.mu.Unlock()
			tRetry := t0.Add(2 * observeRetryBackoff)
			retried := make(chan struct{})
			go func() {
				defer close(retried)
				c.processPendingEscalations(ctx, tRetry)
			}()
			<-reading
			var burst []assistantwire.UrgentCallOncallInput
			for i := range maxObserveRetryQueue {
				burst = append(burst, freshOncallInput(fmt.Sprintf("lark:burst-during-retry-%02d", i), connectorwire.OncallSeverityP0, tRetry.Add(-30*time.Second)))
			}
			c.ObserveOncallInbox(ctx, burst, tRetry)
			close(release)
			<-retried
			if !readWorks {
				c.processPendingEscalations(ctx, tRetry.Add(observeRetryBackoff))
				c.processPendingEscalations(ctx, tRetry.Add(2*observeRetryBackoff))
			}
			var got []string
			for _, n := range h.pushes {
				if strings.HasSuffix(n.RelatedKey, ":"+key) {
					got = append(got, n.RelatedKey)
				}
			}
			want := "oncall:observe_fallback:" + key
			if readWorks {
				want = "oncall:" + key
			}
			if len(got) != 1 || got[0] != want {
				t.Fatalf("pushes for the card in flight: %q, want only %q", got, want)
			}
		})
	}
}

// pushesFor is the related keys of the pushes about the card key, in order.
func pushesFor(pushes []assistantwire.Notification, key string) []string {
	var out []string
	for _, n := range pushes {
		if strings.HasSuffix(n.RelatedKey, ":"+key) {
			out = append(out, n.RelatedKey)
		}
	}
	return out
}

// Freshness is judged when a card first enters the observation retry queue. A card queued 20 seconds inside the window
// is past it by its retry: while the store still fails, it keeps its attempts and ends in the fallback push; once the
// store works, it gets the push a stale card gets (no call). It never vanishes with no push.
func TestPGObserveRetryOfACardThatAgesPastFreshnessEndsInAPush(t *testing.T) {
	for _, tc := range []struct{ outage, want string }{
		{"settings_read_failed", "oncall:observe_fallback:"},
		{"runtime_read_failed", "oncall:observe_fallback:"},
		{"store_back_by_the_retry", "oncall:stale:"},
	} {
		t.Run(tc.outage, func(t *testing.T) {
			ctx := context.Background()
			database := openUrgentPG(t)
			seedUrgentPGSettings(t, database, nil)
			c, h := bootPGFlaky(t, database)
			t0 := time.Date(2026, 12, 17, 8, 0, 0, 0, time.UTC)
			const key = "lark:aging-past-freshness"
			h.store.mu.Lock()
			switch tc.outage {
			case "settings_read_failed":
				h.store.failSettingsNext = 1000
			case "runtime_read_failed":
				h.store.failRuntimeNext = 1000
			default:
				h.store.failSettingsNext = 1
			}
			h.store.mu.Unlock()
			c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput(key, connectorwire.OncallSeverityP0, t0.Add(-(maxOncallCardAge - 20*time.Second)))}, t0)
			if len(c.observeRetry) != 1 {
				t.Fatalf("setup: queue=%d, want the fresh card queued", len(c.observeRetry))
			}
			for i := 1; i <= maxObserveRetries; i++ {
				c.processPendingEscalations(ctx, t0.Add(time.Duration(i)*observeRetryBackoff))
			}
			if got := pushesFor(h.pushes, key); len(got) != 1 || got[0] != tc.want+key {
				t.Fatalf("a card queued fresh and retried past the window: pushes=%q queue=%d, want only %q", got, len(c.observeRetry), tc.want+key)
			}
			if len(c.observeRetry) != 0 {
				t.Fatalf("queue=%d after the card's push, want empty", len(c.observeRetry))
			}
			if tc.outage == "store_back_by_the_retry" {
				if pending := pendingKeys(t, c); len(pending) != 0 {
					t.Fatalf("a stale card got an escalation: %v", pending)
				}
			}
		})
	}
}

// While a card's observation retry is running, the inbox observes the same card again. If that observation fails too
// it leaves the card to the running retry instead of queuing it a second time (where a burst could push it out into a
// fallback push, followed by the retry's own push); if it gets through, the running retry, should its read fail, stops
// instead of going on to a fallback push. Either way the card gets one push.
func TestPGObservationOfACardWhoseRetryIsRunningGivesOnePush(t *testing.T) {
	for _, tc := range []struct {
		name             string
		observationWorks bool
		retryReadWorks   bool
		want             string
	}{
		{name: "both_fail", want: "oncall:observe_fallback:"},
		{name: "observation_fails_retry_works", retryReadWorks: true, want: "oncall:"},
		{name: "observation_works_retry_fails", observationWorks: true, want: "oncall:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			database := openUrgentPG(t)
			seedUrgentPGSettings(t, database, nil)
			c, h := bootPGFlaky(t, database)
			t0 := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
			const key = "lark:observed-while-retrying"
			card := freshOncallInput(key, connectorwire.OncallSeverityP0, t0.Add(-time.Minute))
			h.store.mu.Lock()
			h.store.failSettingsNext = 1000
			h.store.mu.Unlock()
			c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{card}, t0)
			c.processPendingEscalations(ctx, t0.Add(observeRetryBackoff))
			if len(c.observeRetry) != 1 || c.observeRetry[0].attempts != 2 {
				t.Fatalf("setup: want the card queued at its second attempt, got %+v", c.observeRetry)
			}
			reading, release := make(chan struct{}), make(chan struct{})
			h.store.mu.Lock()
			h.store.holdSettingsRead = func() bool {
				close(reading)
				<-release
				return !tc.retryReadWorks
			}
			h.store.mu.Unlock()
			tRetry := t0.Add(2 * observeRetryBackoff)
			retried := make(chan struct{})
			go func() {
				defer close(retried)
				c.processPendingEscalations(ctx, tRetry)
			}()
			<-reading
			if tc.observationWorks {
				h.store.mu.Lock()
				h.store.failSettingsNext = 0
				h.store.mu.Unlock()
			}
			c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{card}, tRetry)
			if !tc.observationWorks {
				var burst []assistantwire.UrgentCallOncallInput
				for i := range maxObserveRetryQueue {
					burst = append(burst, freshOncallInput(fmt.Sprintf("lark:burst-after-reobserve-%02d", i), connectorwire.OncallSeverityP0, tRetry.Add(-30*time.Second)))
				}
				c.ObserveOncallInbox(ctx, burst, tRetry)
			}
			close(release)
			<-retried
			c.processPendingEscalations(ctx, tRetry.Add(observeRetryBackoff))
			if got := pushesFor(h.pushes, key); len(got) != 1 || got[0] != tc.want+key {
				t.Fatalf("pushes for a card observed again while its retry ran: %q, want only %q", got, tc.want+key)
			}
			if !tc.observationWorks {
				// The retry has ended, so a new failed observation of the card queues it again.
				c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{card}, tRetry.Add(time.Minute))
				if !slices.ContainsFunc(c.observeRetry, func(r pendingObserveRetry) bool { return r.input.ItemKey == key }) {
					t.Fatalf("a failed observation after the retry ended did not queue the card: %+v", c.observeRetry)
				}
			}
		})
	}
}

// Another observation of a card can get through while the card's retry runs, after the retry has read its state. The
// retry then makes no push of its own: not the stale push for a card past the freshness window that both found (a
// stale card leaves no pending escalation for the later one to see), and not the fallback push of a retry whose last
// read failed, which another observation overtakes while the fallback looks up the main conversation. The card gets
// the one push the other observation sent. An observation that only finds the escalation the retry itself queued
// leaves the card to the retry, which still sends its push.
func TestPGRetryOvertakenByAnotherObservationMakesNoSecondPush(t *testing.T) {
	t.Run("stale_card_both_reads_work", func(t *testing.T) {
		ctx := context.Background()
		database := openUrgentPG(t)
		seedUrgentPGSettings(t, database, nil)
		c, h := bootPGFlaky(t, database)
		t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
		const key = "lark:stale-overtaken"
		card := freshOncallInput(key, connectorwire.OncallSeverityP0, t0.Add(-(maxOncallCardAge - 20*time.Second)))
		h.store.mu.Lock()
		h.store.failSettingsNext = 1
		h.store.mu.Unlock()
		c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{card}, t0)
		if len(c.observeRetry) != 1 {
			t.Fatalf("setup: queue=%d, want the fresh card queued", len(c.observeRetry))
		}
		reading, release := make(chan struct{}), make(chan struct{})
		h.store.mu.Lock()
		h.store.holdSettingsRead = func() bool {
			close(reading)
			<-release
			return false
		}
		h.store.mu.Unlock()
		tRetry := t0.Add(observeRetryBackoff)
		retried := make(chan struct{})
		go func() {
			defer close(retried)
			c.processPendingEscalations(ctx, tRetry)
		}()
		<-reading
		c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{card}, tRetry)
		close(release)
		<-retried
		if got := pushesFor(h.pushes, key); len(got) != 1 || got[0] != "oncall:stale:"+key {
			t.Fatalf("pushes for a stale card another observation pushed while its retry ran: %q, want only %q", got, "oncall:stale:"+key)
		}
	})

	t.Run("fallback_of_an_exhausted_retry", func(t *testing.T) {
		ctx := context.Background()
		database := openUrgentPG(t)
		seedUrgentPGSettings(t, database, nil)
		c, h := bootPGFlaky(t, database)
		t0 := time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC)
		const key = "lark:fallback-overtaken"
		card := freshOncallInput(key, connectorwire.OncallSeverityP0, t0.Add(-time.Minute))
		card.Machine, card.Conversation = "", ""
		h.store.mu.Lock()
		h.store.failSettingsNext = 1000
		h.store.mu.Unlock()
		c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{card}, t0)
		c.processPendingEscalations(ctx, t0.Add(observeRetryBackoff))
		if len(c.observeRetry) != 1 || c.observeRetry[0].attempts != 2 {
			t.Fatalf("setup: want the card queued at its second attempt, got %+v", c.observeRetry)
		}
		resolving, release := make(chan struct{}), make(chan struct{})
		h.duringMainConversation = func() {
			close(resolving)
			<-release
		}
		tRetry := t0.Add(2 * observeRetryBackoff)
		retried := make(chan struct{})
		go func() {
			defer close(retried)
			c.processPendingEscalations(ctx, tRetry)
		}()
		<-resolving
		h.store.mu.Lock()
		h.store.failSettingsNext = 0
		h.store.mu.Unlock()
		c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{card}, tRetry)
		close(release)
		<-retried
		if got := pushesFor(h.pushes, key); len(got) != 1 || got[0] != "oncall:"+key {
			t.Fatalf("pushes for a card another observation pushed during its retry's fallback: %q, want only %q", got, "oncall:"+key)
		}
		if pending := pendingKeys(t, c); len(pending) != 1 || pending[0] != key {
			t.Fatalf("pending escalations %v, want the one the other observation queued", pending)
		}
	})

	t.Run("other_observation_finds_the_retrys_escalation", func(t *testing.T) {
		ctx := context.Background()
		database := openUrgentPG(t)
		seedUrgentPGSettings(t, database, nil)
		c, h := bootPGFlaky(t, database)
		t0 := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
		const key = "lark:retry-escalation-found"
		card := freshOncallInput(key, connectorwire.OncallSeverityP0, t0.Add(-time.Minute))
		h.store.mu.Lock()
		h.store.failSettingsNext = 1
		h.store.mu.Unlock()
		c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{card}, t0)
		tRetry := t0.Add(observeRetryBackoff)
		// The retry has written its escalation and looks the card up before its push: the other observation runs then.
		h.duringPresence = func(k string) bool {
			if k != key || !slices.Contains(pendingKeys(t, c), key) {
				return false
			}
			c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{card}, tRetry)
			return true
		}
		c.processPendingEscalations(ctx, tRetry)
		if h.duringPresence != nil {
			t.Fatal("setup: the other observation never ran")
		}
		if got := pushesFor(h.pushes, key); len(got) != 1 || got[0] != "oncall:"+key {
			t.Fatalf("pushes for a card whose retry queued the escalation the other observation found: %q, want only %q", got, "oncall:"+key)
		}
		if pending := pendingKeys(t, c); len(pending) != 1 || pending[0] != key {
			t.Fatalf("pending escalations %v, want the retry's", pending)
		}
	})
}

// The undo card names a built-in rule it turns back on in the card's language, which need not be the owner's.
func TestPGUndoCardNamesBuiltinRuleInTheCardsLanguage(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, nil)
	now := time.Date(2026, 12, 17, 6, 0, 0, 0, time.UTC)
	for _, id := range []string{"call_b1", "call_b2"} {
		if err := database.InsertUrgentCall(ctx, db.UrgentCall{
			ID: id, MachineID: "hub-box", Conversation: "main_conv",
			Matter: "m:" + id, Title: "t", Why: WhyRule, RuleID: urgentMoneyLoss, State: CallEnded, Attempt: 1, CreatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	c, _ := bootPGUrgent(t, database, time.UTC)
	_, _ = c.RecordCallFeedback(ctx, "call_b1", assistantwire.CallFeedbackPushEnough, now)
	r, err := c.RecordCallFeedback(ctx, "call_b2", assistantwire.CallFeedbackPushEnough, now)
	if err != nil || r.AutoTightened == nil || r.AutoTightened.Action != assistantwire.UrgentTightenRuleDisabled {
		t.Fatalf("setup: want the built-in rule turned off, got %+v %v", r, err)
	}
	set, err := c.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(set.Rules, func(r Rule) bool { return r.ID == urgentMoneyLoss })
	if i < 0 || !set.Rules[i].Builtin || set.Rules[i].Text != "" {
		t.Fatalf("setup: want the built-in rule with its own words, got %+v", set.Rules)
	}
	_, _, _, card, _, err := pgCollectSettingEntries(c)[settings.UrgentCallAutoTighteningsKey].prepare(ctx, "remove", json.RawMessage(`{"rule_id":"money_loss"}`))
	if err != nil || card == nil {
		t.Fatalf("remove prepare: %v", err)
	}
	seen := map[string]i18n.Lang{}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		words := RuleText(set.Rules[i], answerlang.Of(string(lang)))
		if other, dup := seen[words]; dup {
			t.Fatalf("setup: the rule says the same in %s and %s: %q", other, lang, words)
		}
		seen[words] = lang
		if text := card(lang); !strings.Contains(text, words) || strings.Contains(text, urgentMoneyLoss) {
			t.Errorf("lang=%s undo card = %q, want the rule's words in that language %q and not its id", lang, text, words)
		}
	}
}
