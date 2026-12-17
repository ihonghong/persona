package urgentcall

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/wireids"
)

type memCallStore struct {
	calls map[string]db.UrgentCall
}

func newMemCallStore() *memCallStore { return &memCallStore{calls: map[string]db.UrgentCall{}} }

func (m *memCallStore) InsertUrgentCall(_ context.Context, c db.UrgentCall) error {
	m.calls[c.ID] = c
	return nil
}

func (m *memCallStore) UrgentCall(_ context.Context, id string) (db.UrgentCall, bool, error) {
	c, ok := m.calls[id]
	return c, ok, nil
}

func (m *memCallStore) UrgentCallsSince(_ context.Context, since time.Time) ([]db.UrgentCall, error) {
	var out []db.UrgentCall
	for _, c := range m.calls {
		if !c.CreatedAt.Before(since) {
			out = append(out, c)
		}
	}
	return out, nil
}

func (m *memCallStore) UrgentCallsDue(_ context.Context, now time.Time) ([]db.UrgentCall, time.Time, error) {
	var due []db.UrgentCall
	var next time.Time
	for _, c := range m.calls {
		if c.NextAt == nil {
			continue
		}
		if !c.NextAt.After(now) {
			due = append(due, c)
		} else if next.IsZero() || c.NextAt.Before(next) {
			next = *c.NextAt
		}
	}
	return due, next, nil
}

func (m *memCallStore) UpdateUrgentCall(_ context.Context, c db.UrgentCall) (bool, error) {
	cur, ok := m.calls[c.ID]
	if !ok || cur.Version != c.Version {
		return false, nil
	}
	c.Version++
	m.calls[c.ID] = c
	return true, nil
}

type fakeStoreWithCalls struct {
	platform.Store
	*memCallStore
}

type fakeRinger struct {
	rings   []assistantwire.CallRing
	devices int
}

func (r *fakeRinger) CallRing(_ context.Context, c assistantwire.CallRing) (assistantwire.CallRingResult, error) {
	r.rings = append(r.rings, c)
	if r.devices == 0 {
		return assistantwire.CallRingResult{Reason: assistantwire.CallNoPhone}, nil
	}
	return assistantwire.CallRingResult{Devices: r.devices}, nil
}

type proactiveTestHost struct {
	fakeHost
	store    *fakeStoreWithCalls
	ringer   *fakeRinger
	presence assistantwire.UrgentCallPresence
	pushes   []assistantwire.Notification
	logs     []string
}

func newProactiveTestEnv(t *testing.T) (*Component, *proactiveTestHost) {
	t.Helper()
	base := platformtest.NewBase(t)
	st := &fakeStoreWithCalls{Store: base.Store(), memCallStore: newMemCallStore()}
	h := &proactiveTestHost{
		fakeHost: fakeHost{base},
		store:    st,
		ringer:   &fakeRinger{devices: 1},
	}
	return New(h), h
}

func (h *proactiveTestHost) Store() platform.Store { return h.store }

func (h *proactiveTestHost) Ringer() CallRinger { return h.ringer }

func (h *proactiveTestHost) Presence(context.Context, time.Time, string) assistantwire.UrgentCallPresence {
	return h.presence
}

func (h *proactiveTestHost) MainConversation(context.Context) (string, string) {
	return "hub-box", "main_conv"
}

func (h *proactiveTestHost) PushResult(_ context.Context, n assistantwire.Notification) (assistantwire.NotifyResult, error) {
	h.pushes = append(h.pushes, n)
	nDev := 1
	return assistantwire.NotifyResult{Devices: &nDev}, nil
}

func (h *proactiveTestHost) Logf(format string, args ...any) {
	h.logs = append(h.logs, format)
	h.FakeBase.Logf(format, args...)
}

func TestEvaluateOncallGates(t *testing.T) {
	loc := time.FixedZone("SGT", 8*3600)
	daytime := time.Date(2026, 12, 16, 14, 0, 0, 0, loc)
	nighttime := time.Date(2026, 12, 16, 23, 30, 0, 0, loc)

	baseSet := func() CallSettings {
		set := defaultSettings()
		set.Enabled = true
		set.Triggers = map[assistantwire.UrgentCallTriggerID]assistantwire.UrgentCallTriggerConfig{
			assistantwire.UrgentTriggerOncall: {
				Enabled:           true,
				PushWindowMinutes: 3,
				MinSeverity:       connectorwire.OncallSeverityP1,
				TrustedSenders:    []string{"cli_example_oncall"},
			},
		}
		return set
	}
	baseIn := func() assistantwire.UrgentCallOncallInput {
		return assistantwire.UrgentCallOncallInput{
			ItemKey:   "lark:oc_oncall:100",
			Source:    "larkcli",
			Title:     "Oncall Notice",
			Summary:   "Example service 5xx spike",
			SenderApp: "cli_example_oncall",
			Chat:      "oc_oncall",
			ChatName:  "Oncall Notice",
			Severity:  connectorwire.OncallSeverityP1,
			Assigned:  true,
			Mentioned: false,
			SentAt:    daytime.Add(-1 * time.Minute),
		}
	}

	t.Run("master switch off", func(t *testing.T) {
		set := baseSet()
		set.Enabled = false
		if ok, why := EvaluateOncall(set, baseIn(), assistantwire.UrgentCallPresence{}, nil, daytime, loc); ok || why != SkipOff {
			t.Fatalf("got ok=%v why=%q, want false/%s", ok, why, SkipOff)
		}
	})

	t.Run("oncall trigger off", func(t *testing.T) {
		set := baseSet()
		trig := set.OncallTrigger()
		trig.Enabled = false
		set.Triggers[assistantwire.UrgentTriggerOncall] = trig
		if ok, why := EvaluateOncall(set, baseIn(), assistantwire.UrgentCallPresence{}, nil, daytime, loc); ok || why != SkipTriggerOff {
			t.Fatalf("got ok=%v why=%q, want false/%s", ok, why, SkipTriggerOff)
		}
	})

	t.Run("severity P0 and P1 allowed, P1 blocked when tightened to P0 only, empty blocked", func(t *testing.T) {
		set := baseSet()
		inP0 := baseIn()
		inP0.Severity = connectorwire.OncallSeverityP0
		if ok, why := EvaluateOncall(set, inP0, assistantwire.UrgentCallPresence{}, nil, daytime, loc); !ok || why != "" {
			t.Fatalf("P0 got ok=%v why=%q, want true", ok, why)
		}
		if ok, why := EvaluateOncall(set, baseIn(), assistantwire.UrgentCallPresence{}, nil, daytime, loc); !ok || why != "" {
			t.Fatalf("P1 got ok=%v why=%q, want true", ok, why)
		}
		trig := set.OncallTrigger()
		trig.MinSeverity = connectorwire.OncallSeverityP0
		set.Triggers[assistantwire.UrgentTriggerOncall] = trig
		if ok, why := EvaluateOncall(set, baseIn(), assistantwire.UrgentCallPresence{}, nil, daytime, loc); ok || why != SkipSeverityFiltered {
			t.Fatalf("P1 under P0-only got ok=%v why=%q, want %s", ok, why, SkipSeverityFiltered)
		}
		inEmpty := baseIn()
		inEmpty.Severity = ""
		if ok, why := EvaluateOncall(set, inEmpty, assistantwire.UrgentCallPresence{}, nil, daytime, loc); ok || why != SkipSeverityFiltered {
			t.Fatalf("empty severity got ok=%v why=%q, want %s", ok, why, SkipSeverityFiltered)
		}
	})

	t.Run("assignee or mention required", func(t *testing.T) {
		set := baseSet()
		in := baseIn()
		in.Assigned, in.Mentioned = false, false
		if ok, why := EvaluateOncall(set, in, assistantwire.UrgentCallPresence{}, nil, daytime, loc); ok || why != SkipNotAddressed {
			t.Fatalf("unaddressed got ok=%v why=%q, want %s", ok, why, SkipNotAddressed)
		}
		in.Mentioned = true
		if ok, why := EvaluateOncall(set, in, assistantwire.UrgentCallPresence{}, nil, daytime, loc); !ok || why != "" {
			t.Fatalf("mentioned got ok=%v why=%q, want true", ok, why)
		}
	})

	t.Run("at-computer and in-meeting suppression", func(t *testing.T) {
		set := baseSet()
		if ok, why := EvaluateOncall(set, baseIn(), assistantwire.UrgentCallPresence{DesktopActive: true}, nil, daytime, loc); ok || why != SkipAtComputer {
			t.Fatalf("at computer got ok=%v why=%q, want %s", ok, why, SkipAtComputer)
		}
		if ok, why := EvaluateOncall(set, baseIn(), assistantwire.UrgentCallPresence{InMeeting: true}, nil, daytime, loc); ok || why != SkipInMeeting {
			t.Fatalf("in meeting got ok=%v why=%q, want %s", ok, why, SkipInMeeting)
		}
	})

	t.Run("quiet hours with and without P0 switch", func(t *testing.T) {
		set := baseSet()
		set.Quiet = &Quiet{Start: "23:00", End: "07:00"}
		set.OncallP0BreakQuiet = false
		inP0 := baseIn()
		inP0.Severity = connectorwire.OncallSeverityP0
		inP0.SentAt = nighttime.Add(-1 * time.Minute)
		inP1 := baseIn()
		inP1.SentAt = nighttime.Add(-1 * time.Minute)

		if ok, why := EvaluateOncall(set, inP0, assistantwire.UrgentCallPresence{}, nil, nighttime, loc); ok || why != SkipQuiet {
			t.Fatalf("P0 quiet off got ok=%v why=%q, want %s", ok, why, SkipQuiet)
		}
		if ok, why := EvaluateOncall(set, inP1, assistantwire.UrgentCallPresence{}, nil, nighttime, loc); ok || why != SkipQuiet {
			t.Fatalf("P1 quiet off got ok=%v why=%q, want %s", ok, why, SkipQuiet)
		}

		set.OncallP0BreakQuiet = true
		if ok, why := EvaluateOncall(set, inP0, assistantwire.UrgentCallPresence{}, nil, nighttime, loc); !ok || why != "" {
			t.Fatalf("P0 quiet override on got ok=%v why=%q, want true", ok, why)
		}
		if ok, why := EvaluateOncall(set, inP1, assistantwire.UrgentCallPresence{}, nil, nighttime, loc); ok || why != SkipQuiet {
			t.Fatalf("P1 quiet override on got ok=%v why=%q, want %s", ok, why, SkipQuiet)
		}
	})

	t.Run("trusted source, built-in larkcli only, and freshness gates", func(t *testing.T) {
		set := baseSet()
		trig := set.OncallTrigger()
		trig.TrustedSenders = nil
		set.Triggers[assistantwire.UrgentTriggerOncall] = trig
		if ok, why := EvaluateOncall(set, baseIn(), assistantwire.UrgentCallPresence{}, nil, daytime, loc); ok || why != SkipNoTrustedSource {
			t.Fatalf("empty trusted_senders got ok=%v why=%q, want %s", ok, why, SkipNoTrustedSource)
		}

		set = baseSet()
		untrusted := baseIn()
		untrusted.SenderApp = "cli_other_bot"
		if ok, why := EvaluateOncall(set, untrusted, assistantwire.UrgentCallPresence{}, nil, daytime, loc); ok || why != SkipUntrustedSource {
			t.Fatalf("untrusted sender got ok=%v why=%q, want %s", ok, why, SkipUntrustedSource)
		}

		external := baseIn()
		external.Source = "lark"
		if ok, why := EvaluateOncall(set, external, assistantwire.UrgentCallPresence{}, nil, daytime, loc); ok || why != SkipNoRule {
			t.Fatalf("non-larkcli external source got ok=%v why=%q, want %s", ok, why, SkipNoRule)
		}

		stale := baseIn()
		stale.SentAt = daytime.Add(-30 * time.Minute)
		if ok, why := EvaluateOncall(set, stale, assistantwire.UrgentCallPresence{}, nil, daytime, loc); ok || why != SkipStale {
			t.Fatalf("stale card got ok=%v why=%q, want %s", ok, why, SkipStale)
		}
	})

	t.Run("daily cap", func(t *testing.T) {
		set := baseSet()
		set.DailyCap = 2
		recent := []db.UrgentCall{
			{ID: "c1", Why: WhyRule, Matter: "m1", State: CallEnded, CreatedAt: daytime.Add(-2 * time.Hour)},
			{ID: "c2", Why: WhyRule, Matter: "m2", State: CallEnded, CreatedAt: daytime.Add(-1 * time.Hour)},
		}
		if ok, why := EvaluateOncall(set, baseIn(), assistantwire.UrgentCallPresence{}, recent, daytime, loc); ok || why != SkipCap {
			t.Fatalf("daily cap got ok=%v why=%q, want %s", ok, why, SkipCap)
		}
	})
}

func TestOncallPushWindowAndEscalationLifecycle(t *testing.T) {
	c, h := newProactiveTestEnv(t)
	st := h.store
	ctx := context.Background()

	set := defaultSettings()
	set.Enabled = true
	set.Triggers[assistantwire.UrgentTriggerOncall] = assistantwire.UrgentCallTriggerConfig{
		Enabled:           true,
		PushWindowMinutes: 3,
		MinSeverity:       connectorwire.OncallSeverityP1,
		TrustedSenders:    []string{"cli_example_oncall"},
	}
	if err := st.PutSetting(ctx, SettingsKey, set); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{{
		ItemKey:   "lark:oc_idx:42",
		Source:    "larkcli",
		Title:     "Oncall Notice",
		Summary:   "High error rate https://internal.invalid/alert/42 by Alice",
		SenderApp: "cli_example_oncall",
		Chat:      "oc_idx",
		ChatName:  "Oncall Notice",
		TicketRef: "INC-42",
		Severity:  connectorwire.OncallSeverityP0,
		Assigned:  true,
		SentAt:    t0,
	}}, t0)

	// Push first, no ring yet.
	if len(h.pushes) != 1 || len(h.ringer.rings) != 0 {
		t.Fatalf("at t0: pushes=%d rings=%d, want 1 push and 0 rings", len(h.pushes), len(h.ringer.rings))
	}
	// Privacy check: logs must never contain message text, names, or URLs.
	for _, line := range h.logs {
		if strings.Contains(line, "Alice") || strings.Contains(line, "https://") || strings.Contains(line, "High error rate") {
			t.Fatalf("log leaked private content: %q", line)
		}
	}

	// Before 3-minute window elapses: still no ring.
	next := c.processPendingEscalations(ctx, t0.Add(2*time.Minute))
	if len(h.ringer.rings) != 0 || !next.Equal(t0.Add(3*time.Minute)) {
		t.Fatalf("at +2m: rings=%d next=%v", len(h.ringer.rings), next)
	}

	// At 3-minute mark while away: escalates to outbound call with context packet.
	c.processPendingEscalations(ctx, t0.Add(3*time.Minute))
	if len(h.ringer.rings) != 1 {
		t.Fatalf("at +3m: rings=%d, want 1", len(h.ringer.rings))
	}
	ringID := h.ringer.rings[0].ID.String()
	rt, _ := c.loadRuntime(ctx)
	pkt, ok := rt.Packets[ringID]
	if !ok || pkt.Purpose != assistantwire.OutboundPurposeOncall || pkt.FallbackAfterMS != DefaultRealtimeFallbackMS {
		t.Fatalf("unexpected context packet: ok=%v pkt=%+v", ok, pkt)
	}
	if strings.Contains(pkt.OpeningLine, "https://") {
		t.Fatalf("opening line kept raw URL: %q", pkt.OpeningLine)
	}

	// Second item handled within window must NOT escalate to a call.
	t1 := t0.Add(20 * time.Minute)
	c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{{
		ItemKey:   "lark:oc_idx:43",
		Source:    "larkcli",
		SenderApp: "cli_example_oncall",
		Chat:      "oc_idx",
		ChatName:  "Oncall Notice",
		Summary:   "Handled quickly",
		Severity:  connectorwire.OncallSeverityP1,
		Assigned:  true,
		SentAt:    t1,
	}}, t1)
	h.presence.ItemHandled = true
	c.processPendingEscalations(ctx, t1.Add(3*time.Minute))
	if len(h.ringer.rings) != 1 {
		t.Fatalf("handled item escalated: rings=%d, want 1", len(h.ringer.rings))
	}
}

func TestAutoTighteningAndUndo(t *testing.T) {
	c, h := newProactiveTestEnv(t)
	st := h.store
	ctx := context.Background()

	set := defaultSettings()
	set.Enabled = true
	set.Triggers[assistantwire.UrgentTriggerOncall] = assistantwire.UrgentCallTriggerConfig{
		Enabled:           true,
		PushWindowMinutes: 3,
		MinSeverity:       connectorwire.OncallSeverityP1,
	}
	if err := st.PutSetting(ctx, SettingsKey, set); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
	insert := func(id string) {
		_ = st.InsertUrgentCall(ctx, db.UrgentCall{
			ID: id, MachineID: "hub-box", Conversation: "main_conv", Matter: "oncall:" + id,
			Title: "P1 oncall", Why: WhyRule, RuleID: string(assistantwire.UrgentTriggerOncall),
			State: CallEnded, Attempt: 1, CreatedAt: now,
		})
	}
	for _, id := range []string{"call_a", "call_b", "call_c", "call_d", "call_e"} {
		insert(id)
	}

	// 1st push_enough does not tighten.
	r1, err := c.RecordCallFeedback(ctx, "call_a", assistantwire.CallFeedbackPushEnough, now)
	if err != nil || r1.AutoTightened != nil {
		t.Fatalf("after 1st push_enough: err=%v tightened=%+v", err, r1.AutoTightened)
	}
	// worth_it resets the streak.
	if _, err := c.RecordCallFeedback(ctx, "call_b", assistantwire.CallFeedbackWorthIt, now); err != nil {
		t.Fatal(err)
	}
	// Next single push_enough still does not tighten.
	r3, err := c.RecordCallFeedback(ctx, "call_c", assistantwire.CallFeedbackPushEnough, now)
	if err != nil || r3.AutoTightened != nil {
		t.Fatalf("after reset + 1 push_enough: err=%v tightened=%+v", err, r3.AutoTightened)
	}
	// 2nd consecutive push_enough tightens oncall to P0 only.
	r4, err := c.RecordCallFeedback(ctx, "call_d", assistantwire.CallFeedbackPushEnough, now)
	if err != nil || r4.AutoTightened == nil || r4.AutoTightened.Action != assistantwire.UrgentTightenSeverityP0Only {
		t.Fatalf("after 2nd consecutive push_enough: err=%v res=%+v", err, r4)
	}
	gotSet, _ := c.Settings(ctx)
	if gotSet.OncallTrigger().MinSeverity != connectorwire.OncallSeverityP0 || len(gotSet.AutoTightenings) != 1 {
		t.Fatalf("settings after tighten = %+v", gotSet)
	}

	// Undo via HTTP route restores P1 and clears the auto-tightening entry.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/urgent-call/undo-tighten", bytes.NewBufferString(`{"rule_id":"oncall"}`))
	req.Header.Set("X-Persona-Role", "full")
	c.postUrgentUndoTighten(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("undo status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Settings CallSettings `json:"settings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Settings.OncallTrigger().MinSeverity != connectorwire.OncallSeverityP1 || len(resp.Settings.AutoTightenings) != 0 {
		t.Fatalf("settings after undo = %+v", resp.Settings)
	}
}

func TestReusableOutboundCallForFutureReportCallback(t *testing.T) {
	c, h := newProactiveTestEnv(t)
	st := h.store
	ctx := context.Background()

	now := time.Date(2026, 12, 16, 16, 0, 0, 0, time.UTC)
	call, pkt, res, err := c.StartOutboundCall(ctx, st, assistantwire.OutboundCallContextPacket{
		Purpose:        assistantwire.OutboundPurposeReport,
		Title:          "Log check finished",
		OpeningLine:    "Your agent finished pulling the IndexService logs. Error rate is back to normal.",
		Reason:         "Post-hangup report ready",
		MachineID:      wireids.MachineID("dev-box"),
		ConversationID: wireids.ConversationID("conv_report"),
	}, WhyRule, "report:1", now)
	if err != nil || res.Devices != 1 {
		t.Fatalf("StartOutboundCall err=%v res=%+v", err, res)
	}
	if call.ID == "" || pkt.Purpose != assistantwire.OutboundPurposeReport || pkt.FallbackAfterMS != DefaultRealtimeFallbackMS {
		t.Fatalf("unexpected report call/packet: call=%+v pkt=%+v", call, pkt)
	}
}

func TestSettingsValidationPushWindowBounds(t *testing.T) {
	for _, bad := range []int{1, 6, -1} {
		set := defaultSettings()
		set.Triggers[assistantwire.UrgentTriggerOncall] = assistantwire.UrgentCallTriggerConfig{
			Enabled:           true,
			PushWindowMinutes: bad,
			MinSeverity:       connectorwire.OncallSeverityP1,
		}
		if err := set.Check(); err == nil {
			t.Fatalf("push_window_minutes=%d should be rejected", bad)
		}
	}
	for _, good := range []int{2, 3, 4, 5} {
		set := defaultSettings()
		set.Triggers[assistantwire.UrgentTriggerOncall] = assistantwire.UrgentCallTriggerConfig{
			Enabled:           true,
			PushWindowMinutes: good,
			MinSeverity:       connectorwire.OncallSeverityP1,
		}
		if err := set.Check(); err != nil {
			t.Fatalf("push_window_minutes=%d rejected: %v", good, err)
		}
	}
}
