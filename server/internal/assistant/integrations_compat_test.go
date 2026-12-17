package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// assertIntegrationsGAProfile is a load sanity check for channel-routing tests:
// the profile reads successfully, carries the manager identity and no longer
// emits the retired integrations_v2 boolean.
func assertIntegrationsGAProfile(t *testing.T, s *Service) {
	t.Helper()
	w, view := permissionSettingsRequest(t, s, http.MethodGet, "/api/v1/assistant", s.managerIdentity(), "full", "")
	if w.Code != http.StatusOK || view.Manager != s.managerIdentity() {
		t.Fatalf("GET /api/v1/assistant: %d %s", w.Code, w.Body)
	}
	assertProfileWireAbsent(t, w, "integrations_v2")
}

func TestIntegrationsV2ShellRetired(t *testing.T) {
	check := func(t *testing.T, newStore func(*testing.T) Store) {
		for _, tc := range []struct{ name, stored string }{
			{"unset", ""}, {"off", "false"}, {"on", "true"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				st := newStore(t)
				f := newFakeHub().withMachine()
				s := newServiceOn(t, f, st)
				if tc.stored != "" {
					putRawSetting(t, s, settingsKey, `{"integrations_v2":`+tc.stored+`}`)
				}
				w, _ := permissionSettingsRequest(t, s, http.MethodGet, "/api/v1/assistant", s.managerIdentity(), "full", "")
				if w.Code != http.StatusOK {
					t.Fatalf("GET /api/v1/assistant: %d %s", w.Code, w.Body)
				}
				assertProfileWireAbsent(t, w, "integrations_v2")

				// The retired write check is gone: an explicit false or a stale
				// expected value no longer raises configuration_conflict /
				// integrations_v2_graduated. The L3 rollback value is preserved.
				for _, patch := range []string{
					`{"integrations_v2":false}`,
					`{"integrations_v2":true,"expected_integrations_v2":false}`,
					`{"integrations_v2":null}`,
					`{"integrations_v2":true,"expected_integrations_v2":true}`,
				} {
					pw, _ := permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant", s.managerIdentity(), "full", patch)
					if pw.Code != http.StatusOK {
						t.Fatalf("PUT %s: %d %s", patch, pw.Code, pw.Body)
					}
					assertProfileWireAbsent(t, pw, "integrations_v2")
					var saved map[string]json.RawMessage
					if ok, err := st.Setting(t.Context(), settingsKey, &saved); !ok || err != nil || string(saved["integrations_v2"]) != tc.stored {
						t.Fatalf("PUT %s stored flag=%s, want %s (found=%t err=%v)", patch, saved["integrations_v2"], tc.stored, ok, err)
					}
				}
			})
		}
	}
	t.Run("memory", func(t *testing.T) { check(t, func(*testing.T) Store { return &memStore{} }) })
	t.Run("postgres", func(t *testing.T) {
		check(t, func(t *testing.T) Store { return openChannelDB(t, newMigratedDatabase(t, db.ManagerSet)) })
	})
}

// Malformed types and role restrictions still apply to the retained storage field.
func TestIntegrationsV2ShellWriteValidation(t *testing.T) {
	s := newServiceOn(t, newFakeHub().withMachine(), &memStore{})
	for _, tc := range []struct {
		manager, role, patch string
		status               int
	}{
		{s.managerIdentity(), "answer", `{"integrations_v2":false}`, http.StatusForbidden},
		{s.managerIdentity(), "full", `{"integrations_v2":"false"}`, http.StatusBadRequest},
	} {
		w, _ := permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant", tc.manager, tc.role, tc.patch)
		if w.Code != tc.status {
			t.Errorf("validation for %s (role=%s): %d %s, want %d", tc.patch, tc.role, w.Code, w.Body, tc.status)
		}
	}
	if saved, ok := s.savedSettings(t.Context()); !ok || saved.IntegrationsV2 != nil {
		t.Fatal("a rejected patch changed the saved integrations_v2 preference")
	}
}

// TestIntegrationsGALegacyClientKeepsChannelRouting verifies that older clients
// omitting thread_mode and thread_idle_hours on PUT /api/v1/channels/{id} never clear saved routing
// settings or active thread bindings.
func TestIntegrationsGALegacyClientKeepsChannelRouting(t *testing.T) {
	st := &memStore{}
	f := newFakeHub().withMachine()
	f.setSessions("server",
		proto.Session{SessionID: "m1", MachineID: "server", Assistant: true},
		proto.Session{SessionID: "c1", MachineID: "server", Assistant: true},
	)
	f.answerApp(AppChannels, ChannelsList, func(json.RawMessage) (any, error) {
		return map[string]any{"channels": []channel.View{{
			ID: "examplechat", Name: "Example Chat", Kind: channel.KindIM, Source: channel.SourcePlugin,
			Installed: true, Enabled: true, State: channel.StateConnected,
			Capabilities: channel.Capabilities{MaxText: 4000, Threads: true, Push: true, Asks: channel.AsksText},
		}}}, nil
	})
	f.answerApp(AppChannels, ChannelsEnable, func(json.RawMessage) (any, error) {
		return map[string]any{}, nil
	})

	s := newServiceOn(t, f, st)
	setSettings(t, s, func(v *Settings) {
		v.MachineID = "server"
		v.Main = "m1"
	})
	// Save routing configuration and seed an active thread binding.
	rec := channelAPIRequest(t, s, http.MethodPut, "/api/v1/channels/examplechat", "full",
		`{"thread_mode":"per_group_and_topic","thread_idle_hours":18}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("seed PUT: %d %s", rec.Code, rec.Body.String())
	}
	routeKey := channelGroupRouteKey("oc_keep_me")
	if !s.seedThreadBinding("examplechat", routeKey, "server", "c1") {
		t.Fatal("failed to bind channel thread")
	}

	partialBodies := []string{
		`{"enabled":true}`,
		`{"target":{"kind":"conversation","machine_id":"server","session_id":"c1"}}`,
		`{"features":{"sync":true}}`,
		`{"target":{"kind":"main"}}`,
		`{}`,
	}

	for _, body := range partialBodies {
		d := channelUpdateDetail(t, channelAPIRequest(t, s, http.MethodPut, "/api/v1/channels/examplechat", "full", body))
		if d.ThreadMode != channel.ThreadModePerGroupAndTopic || d.ThreadIdleHours != 18 {
			t.Fatalf("partial PUT %s clobbered config: mode=%q idle=%d", body, d.ThreadMode, d.ThreadIdleHours)
		}
		if got := boundThreadFor(s, "examplechat", routeKey); got != "c1" {
			t.Fatalf("partial PUT %s clobbered thread binding: got %q, want c1", body, got)
		}
	}

	// Verify everything survived store reload intact.
	reloaded := newServiceOn(t, f, st)
	d := getChannelDetail(t, reloaded, "examplechat")
	if d.ThreadMode != channel.ThreadModePerGroupAndTopic || d.ThreadIdleHours != 18 {
		t.Fatalf("after reload: mode=%q idle=%d, want per_group_and_topic/18", d.ThreadMode, d.ThreadIdleHours)
	}
	if got := boundThreadFor(reloaded, "examplechat", routeKey); got != "c1" {
		t.Fatalf("after reload: thread binding = %q, want c1", got)
	}
	if d.Target == nil || !reflect.DeepEqual(*d.Target, channel.Target{Kind: channel.TargetMain}) {
		t.Fatalf("after reload: target = %+v, want main", d.Target)
	}
}

// TestIntegrationsGALegacyPluginThreadOnlyMatrix verifies that legacy channel plugins emitting only
// m.Thread (never chat_id/chat_kind/topic_id) keep their opaque routes as configured, including /new.
func TestIntegrationsGALegacyPluginThreadOnlyMatrix(t *testing.T) {
	cases := []struct {
		name          string
		capThreads    bool
		mode          channel.ThreadMode
		wantDedicated bool
	}{
		{"unset_cap_threads_on", true, "", true},
		{"unset_cap_threads_off", false, "", false},
		{"channel_default", true, channel.ThreadModeChannelDefault, false},
		{"per_group_and_topic_cap_on", true, channel.ThreadModePerGroupAndTopic, true},
		{"per_group_and_topic_cap_off", false, channel.ThreadModePerGroupAndTopic, true},
		{"per_topic_cap_on", true, channel.ThreadModePerTopic, true},
		{"per_topic_cap_off", false, channel.ThreadModePerTopic, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, f, sent := threadsChannelService(t, tc.capThreads)
			if tc.mode != "" {
				rec := channelAPIRequest(t, s, http.MethodPut, "/api/v1/channels/examplechat", "full",
					fmt.Sprintf(`{"thread_mode":%q}`, tc.mode))
				if rec.Code != http.StatusOK {
					t.Fatalf("PUT mode: %d %s", rec.Code, rec.Body.String())
				}
			}

			// Validate legacy wire payload (no chat_id/chat_kind/topic_id) against channel.receive schema
			// and deliver through the live ChannelReceive admission path.
			receive := func(raw json.RawMessage) {
				t.Helper()
				if err := s.ChannelReceive(t.Context(), ChannelReceive{Channel: "examplechat", Message: raw}); err != nil {
					t.Fatal(err)
				}
				waitAdmissionDrained(t, s)
			}
			rawMsg := json.RawMessage(`{"id":"leg_1","text":"hello from legacy plugin","thread":"legacy:thread_42"}`)
			wirePayload := fmt.Sprintf(`{"contribution":"examplechat","message":%s}`, rawMsg)
			if err := wire.ValidateParams("channel.receive", json.RawMessage(wirePayload)); err != nil {
				t.Fatalf("legacy channel.receive rejected by schema: %v", err)
			}
			receive(rawMsg)

			if !tc.wantDedicated {
				if f.sent() != 0 || lastSendOnceSession(f) != "m1" || boundThread(s, "legacy:thread_42") != "" {
					t.Fatalf("expected default target m1: starts=%d session=%q bound=%q", f.sent(), lastSendOnceSession(f), boundThread(s, "legacy:thread_42"))
				}
				return
			}

			sess := boundThread(s, "legacy:thread_42")
			if f.sent() != 1 || sess == "" || sess == "m1" {
				t.Fatalf("expected dedicated thread session: starts=%d session=%q", f.sent(), sess)
			}
			registerAssistantSession(f, sess)

			// Second message with same legacy m.Thread continues the same conversation.
			receive(json.RawMessage(`{"id":"leg_2","text":"follow-up from legacy plugin","thread":"legacy:thread_42"}`))
			if f.sent() != 1 || lastSendOnceSession(f) != sess {
				t.Fatalf("legacy follow-up: starts=%d session=%q want %q", f.sent(), lastSendOnceSession(f), sess)
			}

			// /new in legacy thread resets only that thread binding without moving default channel target.
			receive(json.RawMessage(`{"id":"leg_new","text":"/new","thread":"legacy:thread_42"}`))
			if boundThread(s, "legacy:thread_42") != "" {
				t.Fatal("/new did not unbind legacy thread")
			}
			if rt, err := s.channelTarget(context.Background(), "examplechat"); err != nil || !rt.main {
				t.Fatalf("/new moved channel default target: %+v %v", rt, err)
			}
			wantNote := i18n.T(s.botLang(context.Background()), "assistant-channels_plugin.thread_next_is_new")
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(*sent) == 0 || !strings.Contains((*sent)[len(*sent)-1]["text"].(string), wantNote) {
				t.Fatalf("/new reply = %+v, want %q", *sent, wantNote)
			}
		})
	}
}
