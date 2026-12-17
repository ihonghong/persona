package deepseekspeech

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestSettingsCheckAndStatusPage(t *testing.T) {
	origTTS := deepSeekTTSURL
	t.Cleanup(func() { deepSeekTTSURL = origTTS })

	t.Run("empty key passes without network calls", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()
		deepSeekTTSURL = srv.URL
		pl := newPlugin(settingsForm{}, "", "en", nil)
		res := pl.checkSettings(t.Context(), settingsForm{}, "", srv.Client())
		if !res.Ok || res.Error != "" || calls.Load() != 0 {
			t.Fatalf("empty key check: %+v calls=%d", res, calls.Load())
		}
	})

	t.Run("saving a key probes one short synthesis and reuses an ok result", func(t *testing.T) {
		const key = "sk-deepseek-test-key-0123456789"
		var calls atomic.Int32
		var gotAuth string
		var gotBody map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			gotAuth = r.Header.Get("Authorization")
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			w.Header().Set("Content-Type", "audio/pcm")
			_, _ = w.Write([]byte{1, 2, 3, 4})
		}))
		defer srv.Close()
		deepSeekTTSURL = srv.URL + "/v1/tools/tts"

		pl := newPlugin(settingsForm{Voice: "tide"}, key, "en", nil)
		pl.board.load(t.TempDir(), fingerprint(key, pl.form))
		res := pl.checkSettings(t.Context(), settingsForm{Voice: "tide"}, key, srv.Client())
		if !res.Ok || res.Error != "" {
			t.Fatalf("checkSettings failed: %+v", res)
		}
		if calls.Load() != 1 || gotAuth != "Bearer "+key {
			t.Fatalf("calls=%d auth=%q", calls.Load(), gotAuth)
		}
		if gotBody["text"] != probeText || gotBody["voice_id"] != "tide" || gotBody["format"] != "pcm" {
			t.Fatalf("probe request=%v", gotBody)
		}
		_, tts := pl.board.get()
		if tts == nil || !tts.OK {
			t.Fatalf("board state=%+v", tts)
		}
		// Same key and voice already succeeded: no new request.
		res = pl.checkSettings(t.Context(), settingsForm{Voice: "tide"}, key, srv.Client())
		if !res.Ok || calls.Load() != 1 {
			t.Fatalf("second check: %+v calls=%d", res, calls.Load())
		}
	})

	t.Run("401 refusal returns localized message in en, zh-Hans and ja without the key", func(t *testing.T) {
		const key = "sk-secret-do-not-leak-0123456789"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid api key"}}`))
		}))
		defer srv.Close()
		deepSeekTTSURL = srv.URL + "/v1/tools/tts"

		for _, tc := range []struct {
			lang string
			want string
		}{
			{"en", "refused this API Key"},
			{"zh-Hans", "拒绝了这个 API Key"},
			{"ja", "拒否されました"},
		} {
			pl := newPlugin(settingsForm{}, "", tc.lang, nil)
			res := pl.checkSettings(t.Context(), settingsForm{}, key, srv.Client())
			if res.Ok || !strings.Contains(res.Error, tc.want) {
				t.Errorf("lang %s: got %+v, want substring %q", tc.lang, res, tc.want)
			}
			if strings.Contains(res.Error, key) {
				t.Errorf("lang %s: error leaked the key: %q", tc.lang, res.Error)
			}
		}
	})

	t.Run("status page renders unconfigured and tested states and rate-limits test button", func(t *testing.T) {
		origInterval := testInterval
		testInterval = time.Hour
		t.Cleanup(func() { testInterval = origInterval })

		unconfigured := newPlugin(settingsForm{}, "", "en", nil)
		v, err := unconfigured.renderStatus(t.Context(), &ext.UIRequest{Locale: "en"})
		if err != nil || len(v.Sections) != 1 || v.Sections[0].Items[0].Key != "need_key" {
			t.Fatalf("unconfigured view=%+v err=%v", v, err)
		}

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "audio/pcm")
			_, _ = w.Write([]byte{1, 2, 3, 4})
		}))
		defer srv.Close()
		deepSeekTTSURL = srv.URL + "/v1/tools/tts"

		pl := newPlugin(settingsForm{}, "sk-deepseek-test-key", "en", nil)
		pl.client = srv.Client()
		pl.board.load(t.TempDir(), fingerprint("sk-deepseek-test-key", pl.form))

		act, err := pl.statusAction(t.Context(), &ext.UIRequest{Locale: "en", Action: "test"})
		if err != nil {
			t.Fatal(err)
		}
		if act.Toast != message("en", "toast_ok") || pl.tests.Load() != 1 {
			t.Fatalf("first test action: toast=%q tests=%d", act.Toast, pl.tests.Load())
		}
		if len(act.View.Sections) != 1 || act.View.Sections[0].Items[1].Badge == nil || act.View.Sections[0].Items[1].Badge.Tone != "positive" {
			t.Fatalf("unexpected connected view: %+v", act.View)
		}

		// Immediate second press is rate-limited (no extra probe).
		act2, err := pl.statusAction(t.Context(), &ext.UIRequest{Locale: "en", Action: "test"})
		if err != nil || pl.tests.Load() != 1 || act2.Toast != "" {
			t.Fatalf("rate-limited press: tests=%d toast=%q err=%v", pl.tests.Load(), act2.Toast, err)
		}

		// Verify settings RPC handler handles settings.check.
		rawParams, _ := json.Marshal(wire.SettingsCheckParams{
			Config:  json.RawMessage(`{"voice":"stella"}`),
			Secrets: map[string]string{SecretKey: "sk-deepseek-test-key"},
		})
		rpcRes, err := pl.settings(t.Context(), "check", rawParams)
		if err != nil {
			t.Fatal(err)
		}
		checkRes, ok := rpcRes.(wire.SettingsCheckResult)
		if !ok || !checkRes.Ok {
			t.Fatalf("rpc check result=%+v", rpcRes)
		}
	})
}
