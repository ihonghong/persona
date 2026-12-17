package deepseekspeech

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestFormDefaultsAndClamping(t *testing.T) {
	f := parseForm(nil)
	if f.voice() != "stella" {
		t.Fatalf("unexpected defaults: voice=%q", f.voice())
	}
	if f.vadSilence() != 700*time.Millisecond || f.liveWindow() != 15*time.Second {
		t.Fatalf("unexpected vad defaults: %v %v", f.vadSilence(), f.liveWindow())
	}

	custom := parseForm(json.RawMessage(`{
		"voice": "tide",
		"advanced": {"vad_silence_ms": 500, "live_window_s": 90}
	}`))
	if custom.voice() != "tide" {
		t.Fatalf("unexpected custom values: %+v", custom)
	}
	if custom.vadSilence() != 500*time.Millisecond || custom.liveWindow() != 90*time.Second {
		t.Fatalf("unexpected custom vad: %v %v", custom.vadSilence(), custom.liveWindow())
	}

	outOfRange := parseForm(json.RawMessage(`{"voice": "alloy", "advanced": {"vad_silence_ms": 50, "live_window_s": 500}}`))
	if outOfRange.voice() != "stella" || outOfRange.vadSilence() != 700*time.Millisecond || outOfRange.liveWindow() != 15*time.Second {
		t.Fatalf("out-of-range values did not fall back to defaults: voice=%q vad=%v win=%v",
			outOfRange.voice(), outOfRange.vadSilence(), outOfRange.liveWindow())
	}
	maxed := parseForm(json.RawMessage(`{"advanced": {"live_window_s": 110}}`))
	if maxed.liveWindow() != 110*time.Second {
		t.Fatalf("live window 110s clamped to %v", maxed.liveWindow())
	}
}

func TestBillingChars(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		{"", 0},
		{"好", 2},
		{"Hi", 2},
		{"你好", 4},
		{"你好, hi", 8},
	}
	for _, tc := range cases {
		if got := billingChars(tc.in); got != tc.want {
			t.Errorf("billingChars(%q) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestMessageCatalogsParity(t *testing.T) {
	en := messages["en"]
	if len(en) == 0 {
		t.Fatal("en message catalog is empty")
	}
	for _, lang := range []string{"zh-Hans", "ja"} {
		cat := messages[lang]
		for k := range en {
			if cat[k] == "" {
				t.Errorf("messages[%s] missing key %q", lang, k)
			}
		}
		for k := range cat {
			if en[k] == "" {
				t.Errorf("messages[%s] has extra key %q", lang, k)
			}
		}
	}
}

func TestRoleHeaderGuard(t *testing.T) {
	pl := newPlugin(settingsForm{}, "", "en", nil)
	h := pl.Handler()

	for _, tc := range []struct {
		name   string
		header map[string][]string
		want   int
	}{
		{"manager without role", nil, http.StatusOK},
		{"full device", map[string][]string{"X-Persona-Role": {"full"}}, http.StatusOK},
		{"answer-only device", map[string][]string{"X-Persona-Role": {"answer"}}, http.StatusForbidden},
		{"duplicate mixed role", map[string][]string{"X-Persona-Role": {"full", "answer"}}, http.StatusForbidden},
		{"non-canonical denied role", map[string][]string{"x-persona-role": {"answer"}}, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/transcription/deepseek/info", nil)
			for k, vals := range tc.header {
				req.Header[k] = vals
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status=%d, want %d (body=%s)", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}
