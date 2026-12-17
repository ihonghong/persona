package voice

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
)

func TestMergeDeepSeekSpeechFormats(t *testing.T) {
	// Form pipeline with DeepSeek STT and TTS: URLs are used as configured, no /audio path is appended, the default
	// voice falls back to stella and the sample rate is 24000 regardless of tts_default_voice / tts_sample_rate.
	cfg, err := Merge(Sources{
		Form: json.RawMessage(`{
			"dialect": "pipeline",
			"url": "http://127.0.0.1:11434/v1",
			"default_model": "qwen2.5:7b",
			"stt_url": "https://api.deepseek.example/v1/tools/asr",
			"stt_format": "deepseek",
			"tts_url": "https://api.deepseek.example/v1/tools/tts",
			"tts_format": "deepseek",
			"tts_default_voice": "alloy",
			"tts_sample_rate": 16000
		}`),
		STTKey: "sk-stt",
		TTSKey: "sk-tts",
	})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if cfg.Setup != "" || len(cfg.Warnings) != 0 || len(cfg.Providers) != 1 {
		t.Fatalf("Merge deepseek pipeline = %+v", cfg)
	}
	p := cfg.Providers[0]
	if p.STTURL != "https://api.deepseek.example/v1/tools/asr" || p.STTFormat != SpeechFormatDeepSeek || p.STTKey != "sk-stt" {
		t.Fatalf("provider STT = %+v", p)
	}
	stt := cfg.STT()
	if !stt.Configured() || stt.URL() != "https://api.deepseek.example/v1/tools/asr" || stt.Format() != SpeechFormatDeepSeek {
		t.Fatalf("STT endpoint = %+v", stt)
	}
	tts := cfg.TTS()
	if !tts.Configured() || tts.SpeechURL() != "https://api.deepseek.example/v1/tools/tts" || tts.VoicesURL() != "" ||
		tts.Format() != SpeechFormatDeepSeek || tts.DefaultVoice() != deepSeekDefaultVoice || tts.SampleRate() != 24000 || tts.Key() != "sk-tts" {
		t.Fatalf("TTS endpoint = %+v", tts)
	}

	// hub.json carries both formats; a form value overrides the format without repeating the URL, and a pipeline
	// provider in hub.json inherits the top-level STT URL and its format.
	cfg, err = Merge(Sources{
		HubJSON: json.RawMessage(`{
			"providers": [{"id": "pipe", "url": "http://127.0.0.1:11434/v1", "dialect": "pipeline"}],
			"stt_url": "https://api.deepseek.example/v1/tools/asr",
			"stt_format": "deepseek",
			"tts_url": "https://hub-tts.example.com",
			"tts_format": "openai",
			"tts_default_voice": "tide"
		}`),
		Form: json.RawMessage(`{"tts_format":"deepseek"}`),
	})
	if err != nil {
		t.Fatalf("Merge hub.json: %v", err)
	}
	if len(cfg.Warnings) != 0 || len(cfg.Providers) != 1 {
		t.Fatalf("hub.json deepseek: cfg=%+v", cfg)
	}
	if p := cfg.Providers[0]; p.STTURL != "https://api.deepseek.example/v1/tools/asr" || p.STTFormat != SpeechFormatDeepSeek {
		t.Fatalf("hub.json pipeline provider = %+v", p)
	}
	if tts := cfg.TTS(); tts.SpeechURL() != "https://hub-tts.example.com" || tts.VoicesURL() != "" || tts.Format() != SpeechFormatDeepSeek || tts.DefaultVoice() != deepSeekTideVoice {
		t.Fatalf("form format override: TTS = %+v", tts)
	}

	// Old format (providers in the form) takes both formats too.
	cfg, err = Merge(Sources{
		Form: json.RawMessage(`{
			"providers": [{"id": "pipe", "url": "http://127.0.0.1:11434/v1", "dialect": "pipeline"}],
			"stt_url": "https://api.deepseek.example/v1/tools/asr",
			"stt_format": "deepseek",
			"tts_url": "https://api.deepseek.example/v1/tools/tts",
			"tts_format": "deepseek"
		}`),
	})
	if err != nil || !cfg.HasSTT() || !cfg.HasTTS() || cfg.STT().Format() != SpeechFormatDeepSeek || cfg.TTS().Format() != SpeechFormatDeepSeek ||
		cfg.Providers[0].STTFormat != SpeechFormatDeepSeek {
		t.Fatalf("old format deepseek: cfg=%+v err=%v", cfg, err)
	}
}

func TestMergeSpeechFormatBadValuesWarnAndUseOpenAI(t *testing.T) {
	// Invalid formats warn and behave as openai: URLs are derived the OpenAI-compatible way.
	cfg, err := Merge(Sources{
		Form: json.RawMessage(`{
			"dialect": "pipeline",
			"url": "http://127.0.0.1:11434/v1",
			"stt_url": "http://127.0.0.1:8000",
			"stt_format": "bogus",
			"tts_url": "https://tts.example.com",
			"tts_format": "bogus"
		}`),
	})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	stt, tts := cfg.STT(), cfg.TTS()
	if stt.URL() != "http://127.0.0.1:8000/v1/audio/transcriptions" || stt.Format() != SpeechFormatOpenAI ||
		tts.SpeechURL() != "https://tts.example.com/v1/audio/speech" || tts.VoicesURL() != "https://tts.example.com/v1/audio/voices" ||
		tts.Format() != SpeechFormatOpenAI {
		t.Fatalf("bad formats fell back wrong: stt=%+v tts=%+v", stt, tts)
	}
	for _, want := range []string{WarnSTTFormat, WarnTTSFormat} {
		if !slices.Contains(cfg.Warnings, want) {
			t.Errorf("missing warning %q in %v", want, cfg.Warnings)
		}
	}

	// An invalid stt_format on a hub.json provider warns and uses openai too.
	cfg, err = Merge(Sources{HubJSON: json.RawMessage(`{
		"providers": [{"id": "pipe", "url": "http://127.0.0.1:11434/v1", "dialect": "pipeline",
			"stt_url": "http://127.0.0.1:8000", "stt_format": "bogus"}],
		"tts_url": "https://tts.example.com"
	}`)})
	if err != nil {
		t.Fatalf("Merge hub.json: %v", err)
	}
	if p := cfg.Providers[0]; p.STTFormat != SpeechFormatOpenAI || p.STTURL != "http://127.0.0.1:8000/v1/audio/transcriptions" ||
		!slices.Contains(cfg.Warnings, WarnSTTFormat) {
		t.Fatalf("hub.json provider bad format: %+v warnings=%v", p, cfg.Warnings)
	}

	// DeepSeek URLs still need a valid http(s) URL: a bad stt_url disables STT with a warning, and Provider.validate
	// refuses it outright.
	if cfg, err := Merge(Sources{
		Form: json.RawMessage(`{"dialect":"pipeline","url":"http://127.0.0.1:11434/v1","stt_url":"ftp://127.0.0.1:8000","stt_format":"deepseek","tts_url":"http://127.0.0.1:8880"}`),
	}); err != nil || cfg.HasSTT() || cfg.Setup != SetupPipelineSTT || !slices.Contains(cfg.Warnings, WarnSTTURL) {
		t.Fatalf("bad deepseek stt_url should warn and disable STT: cfg=%+v err=%v", cfg, err)
	}
	if err := (&Provider{ID: "p", URL: "http://127.0.0.1:11434/v1", Dialect: DialectPipeline, STTURL: "ftp://127.0.0.1:8000", STTFormat: "deepseek"}).validate(); err == nil {
		t.Fatal("Provider.validate should refuse a non-http deepseek stt_url")
	}
	if cfg, err := Merge(Sources{
		HubJSON: json.RawMessage(`{"providers":[{"id":"rt","url":"wss://rt.example.com/v1/live"}]}`),
		Form: json.RawMessage(`{
			"dialect": "pipeline",
			"url": "http://127.0.0.1:11434/v1",
			"stt_url": "http://127.0.0.1:8000",
			"stt_format": "deepseek",
			"tts_url": "ftp://127.0.0.1:8880",
			"tts_format": "deepseek"
		}`),
	}); err != nil || cfg.HasTTS() || cfg.TTSFormat != SpeechFormatDeepSeek || !slices.Contains(cfg.Warnings, WarnTTSURL) {
		t.Fatalf("bad deepseek tts_url should warn and disable TTS: cfg=%+v err=%v", cfg, err)
	}
}

func TestDeepSeekSTTTranscription(t *testing.T) {
	type sttReq struct {
		method string
		path   string
		auth   string
		model  string
		wav    []byte
	}
	reqCh := make(chan sttReq, 4)
	sttSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/tools/asr" {
			http.NotFound(w, r)
			return
		}
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f, _, err := r.FormFile("file")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		wav, _ := io.ReadAll(f)
		_ = f.Close()
		reqCh <- sttReq{method: r.Method, path: r.URL.Path, auth: r.Header.Get("Authorization"), model: r.FormValue("model"), wav: wav}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"request_id":"r-1","text":"DeepSeek transcript","duration_ms":120}`)
	}))
	t.Cleanup(sttSrv.Close)

	cfg, err := Merge(Sources{
		Form: json.RawMessage(`{
			"dialect": "pipeline",
			"url": "http://127.0.0.1:11434/v1",
			"default_model": "qwen2.5:7b",
			"stt_url": ` + jsonQuote(sttSrv.URL+"/v1/tools/asr") + `,
			"stt_format": "deepseek",
			"tts_url": "http://127.0.0.1:8880"
		}`),
		STTKey: "sk-ds-stt",
	})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	pl, err := newPipelineLink(context.Background(), &cfg.Providers[0], "qwen2.5:7b")
	if err != nil {
		t.Fatalf("newPipelineLink: %v", err)
	}
	defer pl.CloseNow()
	link := pl.(*pipelineLink)
	if link.sttURL != sttSrv.URL+"/v1/tools/asr" {
		t.Fatalf("sttURL = %q, want the configured URL as is", link.sttURL)
	}

	text, err := link.transcribePCM(context.Background(), 16000, buildTestPCM(320, 100))
	if err != nil {
		t.Fatalf("transcribePCM: %v", err)
	}
	if text != "DeepSeek transcript" {
		t.Fatalf("text = %q", text)
	}
	select {
	case got := <-reqCh:
		if got.method != http.MethodPost || got.path != "/v1/tools/asr" || got.auth != "Bearer sk-ds-stt" || got.model != DefaultSTTModel {
			t.Fatalf("STT request = %+v", got)
		}
		if len(got.wav) <= 44 || string(got.wav[0:4]) != "RIFF" || string(got.wav[8:12]) != "WAVE" {
			t.Fatalf("STT did not receive a WAV upload (len=%d)", len(got.wav))
		}
		if sr := binary.LittleEndian.Uint32(got.wav[24:28]); sr != 16000 {
			t.Fatalf("WAV sample rate = %d, want 16000", sr)
		}
	default:
		t.Fatal("no STT request received")
	}
}

func TestDeepSeekTTSRequestAndPCM(t *testing.T) {
	var (
		mu     sync.Mutex
		bodies []map[string]any
		auths  []string
		paths  []string
		auth   string
		path   string
	)
	wantPCM := buildTestPCM(480, 250)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Errorf("decode body %q: %v", raw, err)
		}
		mu.Lock()
		bodies = append(bodies, m)
		auths = append(auths, r.Header.Get("Authorization"))
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "audio/pcm")
		_, _ = w.Write(wantPCM)
	}))
	t.Cleanup(srv.Close)

	cfg := Config{TTSURL: srv.URL + "/v1/tools/tts", TTSFormat: "deepseek", TTSKey: "sk-ds-tts"}
	ep := cfg.TTS()
	if !ep.Configured() || ep.Format() != SpeechFormatDeepSeek || ep.SpeechURL() != srv.URL+"/v1/tools/tts" || ep.VoicesURL() != "" ||
		ep.DefaultVoice() != deepSeekDefaultVoice || ep.SampleRate() != 24000 {
		t.Fatalf("TTS endpoint = %+v", ep)
	}
	cli := newTTSClient(ttsClientConfig{
		speechURL:   ep.SpeechURL(),
		apiKey:      ep.Key(),
		model:       ep.Model(),
		format:      ep.Format(),
		voice:       ep.DefaultVoice(),
		defaultRate: ep.SampleRate(),
		httpClient:  srv.Client(),
	})

	for _, tc := range []struct {
		text, voice string
		wantVoice   string
	}{
		{"你好", "", deepSeekDefaultVoice},
		{"Hello", "tide", deepSeekTideVoice},
	} {
		var gotPCM []byte
		var gotRate int
		if err := cli.streamPCM(context.Background(), tc.text, tc.voice, func(pcm []byte, rate int) error {
			gotPCM = append(gotPCM, pcm...)
			gotRate = rate
			return nil
		}); err != nil {
			t.Fatalf("streamPCM(%q): %v", tc.text, err)
		}
		if !bytes.Equal(gotPCM, wantPCM) {
			t.Fatalf("PCM mismatch: got %d bytes, want %d bytes", len(gotPCM), len(wantPCM))
		}
		if gotRate != 24000 {
			t.Fatalf("rate = %d, want 24000", gotRate)
		}
		mu.Lock()
		body := bodies[len(bodies)-1]
		auth, path = auths[len(auths)-1], paths[len(paths)-1]
		mu.Unlock()
		if len(body) != 3 || body["text"] != tc.text || body["voice_id"] != tc.wantVoice || body["format"] != "pcm" {
			t.Fatalf("request body = %v, want text, voice_id and format only", body)
		}
		if auth != "Bearer sk-ds-tts" || path != "/v1/tools/tts" {
			t.Fatalf("auth=%q path=%q", auth, path)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("requests = %d, want 2 (no refusal retries)", len(bodies))
	}
}

func TestDeepSeekTTSVoicesAndDefaultVoice(t *testing.T) {
	var asked int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		t.Errorf("unexpected network request to %s", r.URL.Path)
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	for _, tc := range []struct {
		name        string
		configured  string
		wantDefault string
	}{
		{"unset", "", deepSeekDefaultVoice},
		{"unknown voice falls back to stella", "alloy", deepSeekDefaultVoice},
		{"tide kept", "tide", deepSeekTideVoice},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{TTSURL: srv.URL + "/v1/tools/tts", TTSFormat: "deepseek", TTSDefaultVoice: tc.configured}
			ep := cfg.TTS()
			if ep.DefaultVoice() != tc.wantDefault {
				t.Fatalf("endpoint default voice = %q, want %q", ep.DefaultVoice(), tc.wantDefault)
			}
			cat := newTTSTestCatalog(cfg)
			v, err := cat.voices(context.Background(), "")
			if err != nil || v.Stale || v.Default != tc.wantDefault || ids(v) != "stella,tide" {
				t.Fatalf("voices = %+v err=%v", v, err)
			}
			if v.Voices[0].Gender != "female" || v.Voices[1].Gender != "male" {
				t.Fatalf("voice genders = %+v", v.Voices)
			}
		})
	}
	if asked != 0 {
		t.Fatalf("DeepSeek voices must not request the network: asked=%d", asked)
	}
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
