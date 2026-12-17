package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/startops"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func durableManager(d *db.DB, h peer) *assistant.Service {
	return assistant.New(assistant.Options{Hub: h, Store: func() assistant.Store { return d }, Modules: []modapi.Module{}})
}

func changeMain(t *testing.T, s *assistant.Service, id string) error {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/api/v1/assistant", strings.NewReader(`{"main":"`+id+`"}`))
	req.Header.Set(assistantwire.RoleHeader, "full")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		return fmt.Errorf("select main: %d %s", w.Code, w.Body)
	}
	return nil
}

func TestMainStartSelectionPostgres(t *testing.T) {
	const body = `{"prompt":"hello","main":true}`
	for _, tc := range []struct {
		name    string
		late    bool
		choices []string
		want    string
	}{
		{"unchanged", true, nil, "started"},
		{"legacy receipt", true, nil, "original"},
		{"unrelated edit", true, nil, "started"},
		{"changed", true, []string{"chosen"}, "chosen"},
		{"cleared", true, []string{"-"}, ""},
		{"changed back", true, []string{"chosen", "original"}, "original"},
		{"reselected", true, []string{"original"}, "original"},
		{"direct success after change", false, []string{"chosen"}, "chosen"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, d := t.Context(), database(t)
			grouptest.Put(t, d, settings.ProfileKey, assistant.Settings{MachineID: "first", Main: "original", MainMachineID: "first", PinnedDirectionsMigrated: true})
			var sends, probes atomic.Int32
			h := peer{Node: grouptest.Inventory("first", "original", "chosen")}
			choose := func() {
				for _, id := range tc.choices {
					if err := changeMain(t, durableManager(d, h), id); err != nil {
						t.Error(err)
					}
				}
			}
			h.respond = func(p assistant.DeviceCall) (string, error) {
				switch p.Method {
				case assistantwire.DeviceAssistantSend:
					sends.Add(1)
					if tc.late {
						return "", rpc.ErrDropped
					}
					choose()
					return `{"session_id":"started"}`, nil
				case proto.MethodStartStatus:
					probes.Add(1)
					return `{"state":"started","session_id":"started"}`, nil
				}
				return `{"ok":false}`, nil
			}
			w := post(ctx, durableManager(d, h), op, "phone", body)
			if tc.late {
				if w.Code != http.StatusBadGateway {
					t.Fatalf("lost reply = %d %s", w.Code, w.Body)
				}
				choose()
				if tc.name == "legacy receipt" || tc.name == "unrelated edit" {
					var cfg assistant.Settings
					if _, err := d.Setting(ctx, settings.ProfileKey, &cfg); err != nil {
						t.Fatal(err)
					}
					if tc.name == "legacy receipt" {
						cfg.MainSelection = ""
					} else {
						cfg.OwnerAliases = []string{"owner"}
					}
					grouptest.Put(t, d, settings.ProfileKey, cfg)
				}
				w = post(ctx, durableManager(d, h), op, "phone", body)
			}
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"session_id":"started"`) {
				t.Fatalf("receipt = %d %s", w.Code, w.Body)
			}
			row, err := d.AssistantStartOp(ctx, op)
			var wantProbes int32
			if tc.late {
				wantProbes = 1
			}
			if err != nil || row == nil || row.State != db.AssistantStartOpDone || sends.Load() != 1 || probes.Load() != wantProbes {
				t.Fatalf("row=%+v err=%v sends=%d probes=%d", row, err, sends.Load(), probes.Load())
			}
			var route struct {
				Main string `json:"main"`
			}
			if _, err := d.Setting(ctx, settings.ProfileKey, &route); err != nil || route.Main != tc.want {
				t.Fatalf("main = %q, want %q, err=%v", route.Main, tc.want, err)
			}
		})
	}
}

func TestDeferredStartRecoveryPostgres(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx, d := t.Context(), database(t)
	const (
		interrupted = "11111111-1111-4111-8111-111111111111"
		recorded    = "22222222-2222-4222-8222-222222222222"
		dropped     = "33333333-3333-4333-8333-333333333333"
		oldMain     = "55555555-5555-4555-8555-555555555555"
		staleMain   = "44444444-4444-4444-8444-444444444444"
	)
	var sends, probes atomic.Int32
	h := peer{Node: grouptest.Inventory("first", "chosen"), respond: func(p assistant.DeviceCall) (string, error) {
		switch p.Method {
		case proto.MethodStartStatus:
			probes.Add(1)
		case assistantwire.DeviceAssistantSend:
			sends.Add(1)
			var req struct {
				Message   string `json:"client_msg_id"`
				Operation string `json:"op_id"`
			}
			if err := json.Unmarshal(p.Params, &req); err != nil || req.Operation != "" || req.Message != op && req.Message != dropped {
				t.Errorf("unexpected queued dispatch %+v: %v", req, err)
			}
			if req.Message == dropped {
				return "", rpc.ErrDropped
			}
			return `{"session_id":"queued-session"}`, nil
		}
		return `{"ok":false}`, nil
	}}
	admit := func(s *assistant.Service, id, want string) {
		t.Helper()
		body := prompt
		if id == staleMain {
			body = `{"prompt":"hello","main":true}`
		}
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/assistant/conversations?defer_start="+id, strings.NewReader(body))
		r.Header.Set(assistantwire.DeviceIDHeader, "phone")
		r.Header.Set(startops.OpIDHeader, legacy)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"state":"`+want+`"`) || want == "queued" && strings.Contains(w.Body.String(), `"session":`) {
			t.Fatalf("admit %s: %d %s", id, w.Code, w.Body)
		}
	}
	first := durableManager(d, h)
	claim := func(id string) *db.AssistantTurn {
		t.Helper()
		row, err := d.ClaimAssistantTurn(ctx)
		if err != nil || row == nil || row.ID != id {
			t.Fatalf("claim %s: %+v %v", id, row, err)
		}
		return row
	}
	admit(first, interrupted, "queued")
	lost := claim(interrupted)
	admit(first, recorded, "queued")
	checkpoint := []byte(`{"session":{"session_id":"confirmed","machine_id":"first"}}`)
	if err := d.SettleAssistantTurn(ctx, *claim(recorded), "recording", checkpoint, 0); err != nil {
		t.Fatal(err)
	}
	claim(recorded)
	if err := d.RecoverAssistantTurns(ctx, time.Now().Add(time.Minute), time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := d.SettleAssistantTurn(ctx, *lost, "done", checkpoint, 0); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{op, dropped, staleMain} {
		admit(first, id, "queued")
	}
	// A pre-upgrade queue row never recorded which main the user selected.
	if _, err := d.EnqueueAssistantTurn(ctx, db.AssistantTurn{ID: oldMain, DeviceID: "phone", Digest: "old",
		Input: []byte(`{"start":{"start":{"main":true,"text":"old request"}}}`)}); err != nil {
		t.Fatal(err)
	}
	if sends.Load() != 0 {
		t.Fatal("admission executed a start")
	}
	if err := changeMain(t, first, "chosen"); err != nil {
		t.Fatal(err)
	}
	next := durableManager(d, h)
	run, cancel := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() { defer close(stopped); next.Run(run) }()
	defer func() { cancel(); <-stopped }()
	poll := time.NewTicker(20 * time.Millisecond)
	defer poll.Stop()
	deadline := time.Now().Add(20 * time.Second)
	for id, want := range map[string]string{interrupted: "unknown", recorded: "done", op: "done", dropped: "unknown", staleMain: "failed", oldMain: "failed"} {
		for {
			row, err := d.AssistantTurn(ctx, id)
			if err != nil || row == nil || time.Now().After(deadline) {
				t.Fatalf("turn %s want %s: %+v %v", id, want, row, err)
			}
			if row.State == want {
				if id == recorded && !strings.Contains(string(row.Result), "confirmed") {
					t.Fatalf("lost checkpoint: %s", row.Result)
				}
				break
			}
			<-poll.C
		}
		if id != oldMain {
			admit(next, id, want)
		}
	}
	if sends.Load() != 2 || probes.Load() != 0 {
		t.Fatalf("sends=%d probes=%d", sends.Load(), probes.Load())
	}
	for _, id := range []proto.StartOpID{op, dropped, legacy} {
		if receipt, err := d.AssistantStartOp(ctx, id); err != nil || receipt != nil {
			t.Fatalf("unexpected start receipt: %+v %v", receipt, err)
		}
	}
}

func TestLegacyStartUnknownDoesNotProbePostgres(t *testing.T) {
	d := database(t)
	var sends, probes atomic.Int32
	h := peer{Node: grouptest.Inventory("first"), respond: func(p assistant.DeviceCall) (string, error) {
		if p.Method == assistantwire.DeviceAssistantSend {
			sends.Add(1)
			return "", rpc.ErrDropped
		}
		if p.Method == proto.MethodStartStatus {
			probes.Add(1)
		}
		return "{}", nil
	}}
	w := post(t.Context(), durableManager(d, h), "", "phone", prompt)
	if w.Code != http.StatusBadGateway || sends.Load() != 1 || probes.Load() != 0 || !strings.Contains(w.Body.String(), `"retryable":false`) {
		t.Fatalf("legacy start %d %s sends=%d probes=%d", w.Code, w.Body, sends.Load(), probes.Load())
	}
}
