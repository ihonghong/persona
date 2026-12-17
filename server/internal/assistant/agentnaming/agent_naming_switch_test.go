package agentnaming

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// switchingNamingHost is a naming host that runs onCall before each node call.
type switchingNamingHost struct {
	Host
	onCall func(method string)
}

func (m *switchingNamingHost) Call(ctx context.Context, device, method string, params, out any) error {
	if m.onCall != nil {
		m.onCall(method)
	}
	return m.Host.Call(ctx, device, method, params, out)
}

// Agent session naming switched off while a background attempt is under way does not count against the session, so
// switched back on it is named; switched off, on and off again, a desktop start and a requested name follow each
// switch without extra node or model calls.
func TestAgentNamingSwitchesOffMidCallAndBackAndForth(t *testing.T) {
	ctx := context.Background()

	t.Run("mid_flight_switch_off_does_not_burn_failures", func(t *testing.T) {
		s, f, calls := namingFixtureAN1(t, func(w http.ResponseWriter, r *http.Request) {
			namingReplyAN1(w, "Fix PDF export")
		})
		flipped := false
		s.host = &switchingNamingHost{
			Host: s.host,
			onCall: func(method string) {
				if method == assistantwire.DeviceSessionItems && !flipped {
					flipped = true
					_ = s.host.Store().PutSetting(ctx, models.PurposeDisabledKey, []string{assistantwire.PurposeAgentNaming})
				}
			},
		}

		c := f.sessions["server"][0]
		now := time.Now().Truncate(time.Second)
		if ok := s.TryName(ctx, "server", c, now); !ok {
			t.Fatalf("expected TryName to run mid-flight attempt")
		}
		if calls.Load() != 0 {
			t.Fatalf("expected 0 model calls after mid-flight switch-off, got %d", calls.Load())
		}
		rec := ledgerRecordAN1(s, Key("server", c.SessionID))
		if rec.Failures != 0 || rec.LastFailure != "" {
			t.Fatalf("mid-flight switch-off burned failures or recorded failure: %+v", rec)
		}

		// Re-enable and advance past the 10m lease: session must now be named cleanly.
		if err := s.host.Store().PutSetting(ctx, models.PurposeDisabledKey, []string{}); err != nil {
			t.Fatal(err)
		}
		if !s.TryName(ctx, "server", c, now.Add(15*time.Minute)) || calls.Load() != 1 || s.DisplayName("server", c) != "Fix PDF export" {
			t.Fatalf("session did not recover after mid-flight switch-off: calls=%d name=%q rec=%+v",
				calls.Load(), s.DisplayName("server", c), ledgerRecordAN1(s, Key("server", c.SessionID)))
		}
	})

	t.Run("off_on_off_cycle_on_manual_autoname_and_desktop_start", func(t *testing.T) {
		s, f, calls := namingFixtureAN1(t, func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			namingReplyAN1(w, "Fix PDF export")
		})
		setDisabled := func(ids ...string) {
			t.Helper()
			if err := s.host.Store().PutSetting(ctx, models.PurposeDisabledKey, ids); err != nil {
				t.Fatal(err)
			}
		}
		// 1. Off -> manual autoname returns 409 model_switched_off with 0 node/model calls.
		setDisabled(assistantwire.PurposeAgentNaming)
		_, err := s.requestAgentName(ctx, "server", "s1")
		var refusal *agentNameRefusal
		if !errors.As(err, &refusal) || refusal.code != "model_switched_off" || refusal.status != http.StatusConflict {
			t.Fatalf("off: expected 409 model_switched_off, got %v", err)
		}
		// 2. On -> manual autoname succeeds.
		setDisabled()
		res, err := s.requestAgentName(ctx, "server", "s1")
		if err != nil || res.Title != "Fix PDF export" || calls.Load() != 1 {
			t.Fatalf("on: res=%+v err=%v calls=%d", res, err, calls.Load())
		}
		// 3. Off again -> desktop start and manual autoname both stop before calling node or model.
		setDisabled(assistantwire.PurposeAgentNaming)
		f.mu.Lock()
		nodeCallsBefore := len(f.calls)
		f.sessions["server"] = append(f.sessions["server"], proto.Session{
			SessionID: "s3", Title: "Fix the PDF export", UpdatedAt: time.Now(),
		})
		f.mu.Unlock()
		s.NameDesktopStart("server", assistantwire.StartedSession{SessionID: "s3", NameFrom: "Fix the PDF export"})
		s.agentNames.runs.Wait()
		_, err = s.requestAgentName(ctx, "server", "s3")
		if !errors.As(err, &refusal) || refusal.code != "model_switched_off" {
			t.Fatalf("off again: expected 409 model_switched_off, got %v", err)
		}
		f.mu.Lock()
		nodeCallsAfter := len(f.calls)
		f.mu.Unlock()
		if calls.Load() != 1 || nodeCallsAfter != nodeCallsBefore {
			t.Fatalf("off again: made extra model (%d) or node (%d) calls", calls.Load()-1, nodeCallsAfter-nodeCallsBefore)
		}
	})
}
