package deepseekspeech

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestSpeechInfoAndSpeak(t *testing.T) {
	origTTS := deepSeekTTSURL
	t.Cleanup(func() { deepSeekTTSURL = origTTS })

	var (
		gotAuth string
		gotBody map[string]any
	)
	pcmPayload := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/tools/tts" {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "audio/pcm")
		// Split across an odd-byte boundary to verify sample alignment.
		_, _ = w.Write(pcmPayload[:3])
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		_, _ = w.Write(pcmPayload[3:])
	}))
	defer srv.Close()
	deepSeekTTSURL = srv.URL + "/v1/tools/tts"

	pl := newPlugin(settingsForm{Voice: "tide"}, "sk-test-key-0123456789", "en", nil)
	h := pl.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/speech/deepseek/info", nil))
	var info wire.SpeechInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || info.Protocol != 1 || info.Rate != 24000 || info.Setup != "" {
		t.Fatalf("unexpected info: %d %+v", rec.Code, info)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/deepseek/speak", bytes.NewBufferString(`{"text":"Hello from Persona","voice":"stella"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("speak status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Content-Type") != "audio/pcm" || rec.Header().Get(speechHeaderAudioRate) != "24000" {
		t.Fatalf("unexpected headers: %+v", rec.Header())
	}
	if !bytes.Equal(rec.Body.Bytes(), pcmPayload) {
		t.Fatalf("pcm=%x, want %x", rec.Body.Bytes(), pcmPayload)
	}
	if gotAuth != "Bearer sk-test-key-0123456789" {
		t.Fatalf("Authorization=%q", gotAuth)
	}
	if len(gotBody) != 3 || gotBody["text"] != "Hello from Persona" || gotBody["voice_id"] != "stella" || gotBody["format"] != "pcm" {
		t.Fatalf("unexpected upstream request: %v", gotBody)
	}

	// No voice override: the configured voice is used.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/deepseek/speak", bytes.NewBufferString(`{"text":"Hi"}`)))
	if rec.Code != http.StatusOK || gotBody["voice_id"] != "tide" {
		t.Fatalf("default voice: code=%d body=%v", rec.Code, gotBody)
	}
	// Unknown voice override falls back to the configured voice.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/deepseek/speak", bytes.NewBufferString(`{"text":"Hi","voice":"alloy"}`)))
	if rec.Code != http.StatusOK || gotBody["voice_id"] != "tide" {
		t.Fatalf("unknown voice override: code=%d body=%v", rec.Code, gotBody)
	}
}

func TestSpeechSetupAndErrors(t *testing.T) {
	origTTS := deepSeekTTSURL
	t.Cleanup(func() { deepSeekTTSURL = origTTS })

	pl := newPlugin(settingsForm{}, "", "en", nil)
	rec := httptest.NewRecorder()
	pl.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/speech/deepseek/info", nil))
	var info wire.SpeechInfo
	_ = json.Unmarshal(rec.Body.Bytes(), &info)
	if info.Setup != setupKey || info.Rate != 24000 {
		t.Fatalf("no-key info=%+v", info)
	}
	rec = httptest.NewRecorder()
	pl.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/deepseek/speak", bytes.NewBufferString(`{"text":"Hi"}`)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no-key speak status=%d, want 503", rec.Code)
	}

	empty := newPlugin(settingsForm{}, "k", "en", nil)
	rec = httptest.NewRecorder()
	empty.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/deepseek/speak", bytes.NewBufferString(`{"text":"   "}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty text status=%d, want 400", rec.Code)
	}

	for _, tc := range []struct {
		upStatus   int
		wantStatus int
		wantCode   string
	}{
		{http.StatusUnauthorized, http.StatusBadGateway, "upstream_forbidden"},
		{http.StatusTooManyRequests, http.StatusServiceUnavailable, "upstream_unavailable"},
		{http.StatusInternalServerError, http.StatusBadGateway, "upstream_failed"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.upStatus)
			_, _ = w.Write([]byte(`{"error":{"message":"upstream problem"}}`))
		}))
		deepSeekTTSURL = srv.URL + "/v1/tools/tts"
		p := newPlugin(settingsForm{}, "bad-key", "en", nil)
		rec := httptest.NewRecorder()
		p.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/deepseek/speak", bytes.NewBufferString(`{"text":"Hello"}`)))
		srv.Close()
		var errBody map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &errBody)
		if rec.Code != tc.wantStatus || errBody["code"] != tc.wantCode {
			t.Errorf("upstream %d -> (%d, %q), want (%d, %q)", tc.upStatus, rec.Code, errBody["code"], tc.wantStatus, tc.wantCode)
		}
		if strings.Contains(rec.Body.String(), "bad-key") {
			t.Errorf("error body leaked the key: %s", rec.Body.String())
		}
	}

	// Empty 200 answer -> no_audio.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	deepSeekTTSURL = srv.URL + "/v1/tools/tts"
	p := newPlugin(settingsForm{}, "k", "en", nil)
	rec = httptest.NewRecorder()
	p.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/deepseek/speak", bytes.NewBufferString(`{"text":"Hello"}`)))
	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("empty audio status=%d, want 504", rec.Code)
	}

	// Over 10000 billing characters is refused before any request.
	tooLong := strings.Repeat("好", 5001) // 10002 billing characters
	if err := synthesize(t.Context(), nil, srv.URL, "k", "stella", tooLong, func(int, []byte) error { return nil }); err == nil || kindOf(err) != failFailed {
		t.Fatalf("long text err=%v, want failed", err)
	}
}
