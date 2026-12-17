package voice

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// A provider without ExternalTTS keeps the global streaming TTS; Volcengine (ExternalTTS false) ignores it; a
// pipeline provider's own TTS (DeepSeek format) wins over a different global TTS; and a pipeline provider with no
// TTS of its own warns only when the global TTS is not configured either.
func TestTTSForProviderRules(t *testing.T) {
	const globalTTS = "https://global-tts.example.com"

	// 普通 realtime 服务商未设 ExternalTTS：照旧使用全局外接合成。
	cfg, err := Merge(Sources{HubJSON: json.RawMessage(`{
		"providers": [{"id":"rt","url":"wss://rt.example.com/v1/live","models":["m1"]}],
		"tts_url": "https://global-tts.example.com", "tts_default_voice": "af_heart"
	}`)})
	if err != nil {
		t.Fatalf("Merge realtime: %v", err)
	}
	rt := &cfg.Providers[0]
	if rt.ExternalTTS != nil {
		t.Fatalf("realtime provider ExternalTTS = %v, want nil", *rt.ExternalTTS)
	}
	if ep, err := cfg.TTSFor(t.Context(), rt); err != nil || !ep.Configured() || ep.SpeechURL() != globalTTS+"/v1/audio/speech" || ep.DefaultVoice() != "af_heart" {
		t.Fatalf("realtime TTSFor = %+v, %v, want global TTS", ep, err)
	}

	// Volcengine speaks for itself: a global TTS is not used.
	volc, ok := VolcProvider("", "test-key-0123")
	if !ok || volc.ExternalTTS == nil || *volc.ExternalTTS {
		t.Fatalf("VolcProvider ExternalTTS = %v, want false", volc.ExternalTTS)
	}
	if ep, err := cfg.TTSFor(t.Context(), &volc); err != nil || ep.Configured() {
		t.Fatalf("volc TTSFor = %+v, %v, want none", ep, err)
	}

	// 级联服务商自己的 DeepSeek TTS：优先于不同的全局 TTS，且不报缺 TTS。
	cfg, err = Merge(Sources{HubJSON: json.RawMessage(`{
		"providers": [{
			"id": "pipe", "url": "http://127.0.0.1:11434/v1", "dialect": "pipeline", "models": ["m1"],
			"stt_url": "http://127.0.0.1:8000",
			"tts_url": "https://api.deepseek.example/v1/tools/tts", "tts_format": "deepseek",
			"tts_default_voice": "tide"
		}],
		"tts_url": "https://global-tts.example.com", "tts_default_voice": "af_heart"
	}`)})
	if err != nil {
		t.Fatalf("Merge pipeline own TTS: %v", err)
	}
	if len(cfg.Warnings) != 0 {
		t.Fatalf("pipeline own TTS warnings = %v", cfg.Warnings)
	}
	pipe := &cfg.Providers[0]
	ep, err := cfg.TTSFor(t.Context(), pipe)
	if err != nil || !ep.Configured() || ep.SpeechURL() != "https://api.deepseek.example/v1/tools/tts" || ep.VoicesURL() != "" ||
		ep.Format() != SpeechFormatDeepSeek || ep.DefaultVoice() != deepSeekTideVoice || ep.SampleRate() != 24000 {
		t.Fatalf("pipeline TTSFor = %+v, %v, want its own deepseek endpoint", ep, err)
	}
	if g := cfg.TTS(); g.SpeechURL() != globalTTS+"/v1/audio/speech" || g.DefaultVoice() != "af_heart" {
		t.Fatalf("global TTS changed: %+v", g)
	}

	// No own TTS and no global TTS with a pipeline provider: missing-TTS warning; with global TTS: none.
	cfg, err = Merge(Sources{HubJSON: json.RawMessage(`{
		"providers": [{"id":"pipe","url":"http://127.0.0.1:11434/v1","dialect":"pipeline","models":["m1"],"stt_url":"http://127.0.0.1:8000"}]
	}`)})
	if err != nil {
		t.Fatalf("Merge pipeline without TTS: %v", err)
	}
	if !slices.Contains(cfg.Warnings, WarnPipelineNoTTS) {
		t.Fatalf("pipeline without any TTS warnings = %v, want %s", cfg.Warnings, WarnPipelineNoTTS)
	}
	cfg, err = Merge(Sources{HubJSON: json.RawMessage(`{
		"providers": [{"id":"pipe","url":"http://127.0.0.1:11434/v1","dialect":"pipeline","models":["m1"],"stt_url":"http://127.0.0.1:8000"}],
		"tts_url": "https://global-tts.example.com"
	}`)})
	if err != nil {
		t.Fatalf("Merge pipeline with global TTS: %v", err)
	}
	if slices.Contains(cfg.Warnings, WarnPipelineNoTTS) {
		t.Fatalf("pipeline with global TTS must not warn %s: %v", WarnPipelineNoTTS, cfg.Warnings)
	}
	if ep, err := cfg.TTSFor(t.Context(), &cfg.Providers[0]); err != nil || ep.SpeechURL() != globalTTS+"/v1/audio/speech" {
		t.Fatalf("pipeline fallback TTSFor = %+v, %v", ep, err)
	}
}

// Global TTS configured but the call is on Volcengine: the call keeps its own audio, does not request text-only,
// and never contacts the global TTS endpoint.
func TestVolcCallIgnoresGlobalTTS(t *testing.T) {
	var ttsCalls atomic.Int32
	ttsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ttsCalls.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(ttsSrv.Close)

	turn := volcFrames(t, "turn")
	up := newFakeUpstream(t, func(u *fakeUpstream, c *websocket.Conn, f map[string]any) {
		switch f["type"] {
		case "session.create":
			u.send(c, turn[0])
		case "input_audio_buffer.append":
			if u.count(func(g map[string]any) bool { return g["type"] == "input_audio_buffer.append" }) == 1 {
				for _, g := range turn[1:] {
					u.send(c, g)
				}
			}
		}
	})
	p, _ := VolcProvider("", "test-key-0123")
	p.URL = up.url()
	pl := testPlugin(t, Config{Providers: []Provider{p}, TTSURL: ttsSrv.URL, TTSDefaultVoice: "af_heart"}, agentHub(t).server(t))
	a := dialApp(t, pl, boundStart("a1", nil))
	ready := a.until(ofType("ready"))
	if v, ok := ready["streaming_tts"]; !ok || v != false {
		t.Fatalf("volc ready.streaming_tts = %v (present=%v), want false", v, ok)
	}
	start := up.next("session.create")["session"].(map[string]any)
	if start["model"] != volcModel || start["audio"].(map[string]any)["output"] == nil {
		t.Fatalf("volc session.create = %v, want its own audio output", start)
	}
	a.speak(200*time.Millisecond, true)
	up.next("input_audio_buffer.append")
	a.until(finalLine("user", "wombat-heard what is on today"))
	a.until(func(f map[string]any) bool {
		return f["type"] == "transcript" && f["role"] == "assistant" && strings.Contains(f["text"].(string), "heron-said")
	})
	a.heardAudio()
	if got := ttsCalls.Load(); got != 0 {
		t.Fatalf("global TTS endpoint was called %d times for a Volcengine call", got)
	}
}

// A plain realtime provider (ExternalTTS unset) with a global TTS still uses the streaming TTS bridge.
func TestRealtimeProviderKeepsGlobalTTS(t *testing.T) {
	hub := newFakeHub(t)
	up := newFakeUpstream(t, func(u *fakeUpstream, c *websocket.Conn, f map[string]any) {
		if f["type"] == "session.update" {
			u.send(c, map[string]any{"type": "session.updated", "session": map[string]any{"output_modalities": []string{"text"}}})
		}
	})
	pl := testPlugin(t, Config{
		Providers:       []Provider{{ID: "rt", URL: up.url(), Dialect: DialectRealtime, Models: []string{"m1"}, Tools: new(false)}},
		TTSURL:          "https://global-tts.example.com",
		TTSDefaultVoice: "af_heart",
	}, hub.server(t))
	a := dialApp(t, pl, map[string]any{"type": "start", "model": "rt/m1"})
	ready := a.until(ofType("ready"))
	if ready["streaming_tts"] != true || ready["output_rate"] != float64(24000) {
		t.Fatalf("realtime ready = %v, want streaming_tts=true output_rate=24000", ready)
	}
	sess := up.next("session.update")["session"].(map[string]any)
	if mods, _ := sess["output_modalities"].([]any); len(mods) != 1 || mods[0] != "text" {
		t.Fatalf("realtime output_modalities = %v, want [text]", sess["output_modalities"])
	}
}

// A pipeline provider's own DeepSeek streaming TTS is used for calls (even when the global TTS is different): STT and
// chat still go to the provider's endpoints and the speech request goes to the provider's TTS URL with the DeepSeek
// request shape, never to the global TTS endpoint.
func TestPipelineProviderOwnDeepSeekTTS(t *testing.T) {
	hub := agentHub(t)

	var (
		globalCalls atomic.Int32
		globalSrv   = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			globalCalls.Add(1)
			http.NotFound(w, r)
		}))
	)
	t.Cleanup(globalSrv.Close)

	type speechHit struct {
		path string
		body map[string]any
	}
	speechCh := make(chan speechHit, 8)
	providerTTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		speechCh <- speechHit{path: r.URL.Path, body: body}
		w.Header().Set("Content-Type", "audio/pcm")
		w.Header().Set("X-Audio-Sample-Rate", "24000")
		_, _ = w.Write(taggedPCM(960, 2200))
	}))
	t.Cleanup(providerTTS.Close)

	sttSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/audio/transcriptions" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"text":"Hello local pipeline"}`)
	}))
	t.Cleanup(sttSrv.Close)

	chatSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		writeSSEData(w, flusher, map[string]any{
			"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "content": "Hi there! "}}},
		})
		writeSSEData(w, flusher, map[string]any{
			"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": "Pipeline voice works."}}},
		})
		writeSSEData(w, flusher, map[string]any{
			"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
		})
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	t.Cleanup(chatSrv.Close)

	cfg, err := Merge(Sources{HubJSON: json.RawMessage(fmt.Sprintf(`{
		"providers": [{
			"id": "pipe", "url": %q, "dialect": "pipeline", "default_model": "qwen2.5:7b",
			"stt_url": %q, "stt_model": "faster-whisper",
			"tts_url": %q, "tts_format": "deepseek", "tts_default_voice": "tide"
		}],
		"tts_url": %q, "tts_default_voice": "af_heart"
	}`, chatSrv.URL+"/v1", sttSrv.URL+"/v1", providerTTS.URL+"/v1/tools/tts", globalSrv.URL))})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if len(cfg.Warnings) != 0 {
		t.Fatalf("cfg warnings = %v", cfg.Warnings)
	}
	pl := testPlugin(t, cfg, hub.server(t))
	a := dialApp(t, pl, boundStart("a1", map[string]any{"voice": "tide"}))
	ready := a.until(ofType("ready"))
	if ready["streaming_tts"] != true || ready["output_rate"] != float64(24000) {
		t.Fatalf("ready = %v, want streaming_tts=true output_rate=24000", ready)
	}

	voiced := pcmTone(320, 3000)
	silent := make([]byte, 640)
	for range 20 {
		if err := a.c.Write(context.Background(), websocket.MessageBinary, voiced); err != nil {
			t.Fatal(err)
		}
	}
	for range 38 {
		if err := a.c.Write(context.Background(), websocket.MessageBinary, silent); err != nil {
			t.Fatal(err)
		}
	}

	select {
	case hit := <-speechCh:
		if hit.path != "/v1/tools/tts" {
			t.Fatalf("speech path = %q, want /v1/tools/tts", hit.path)
		}
		if hit.body["voice_id"] != deepSeekTideVoice || hit.body["format"] != "pcm" || hit.body["text"] == "" {
			t.Fatalf("deepseek speech body = %v", hit.body)
		}
		if len(hit.body) != 3 {
			t.Fatalf("deepseek speech body keys = %v, want text, voice_id and format only", hit.body)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for provider TTS request")
	}
	if got := globalCalls.Load(); got != 0 {
		t.Fatalf("global TTS endpoint was called %d times, want 0", got)
	}
	a.heardAudio()
}

// chat_headers reserves Authorization, Content-Type and Accept, and chat_extra is a JSON object whose reserved
// request fields never override the pipeline's own; bad values warn and are ignored.
func TestPipelineChatHeadersAndExtra(t *testing.T) {
	// Config validation: reserved headers and non-object chat_extra warn and are ignored.
	cfg, err := Merge(Sources{HubJSON: json.RawMessage(`{
		"providers": [{
			"id": "pipe", "url": "http://127.0.0.1:11434/v1", "dialect": "pipeline", "models": ["m1"],
			"stt_url": "http://127.0.0.1:8000",
			"chat_headers": {"x-opencode-session":"sess-1","Authorization":"Bearer evil","Content-Type":"text/plain","Accept":"*/*"},
			"chat_extra": {"reasoning_effort":"none","thinking":{"type":"disabled"}}
		}]
	}`)})
	if err != nil {
		t.Fatalf("Merge chat config: %v", err)
	}
	if !slices.Contains(cfg.Warnings, WarnChatHeaders) {
		t.Fatalf("warnings = %v, want %s", cfg.Warnings, WarnChatHeaders)
	}
	p := cfg.Providers[0]
	if !slices.Equal(mapKeys(p.ChatHeaders), []string{"x-opencode-session"}) || p.ChatHeaders["x-opencode-session"] != "sess-1" {
		t.Fatalf("validated chat_headers = %v", p.ChatHeaders)
	}
	var extra map[string]json.RawMessage
	if err := json.Unmarshal(p.ChatExtra, &extra); err != nil || string(extra["reasoning_effort"]) != `"none"` {
		t.Fatalf("validated chat_extra = %s (%v)", p.ChatExtra, err)
	}

	badCfg, err := Merge(Sources{HubJSON: json.RawMessage(`{
		"providers": [{
			"id": "pipe", "url": "http://127.0.0.1:11434/v1", "dialect": "pipeline", "models": ["m1"],
			"stt_url": "http://127.0.0.1:8000", "chat_extra": ["not", "an", "object"]
		}]
	}`)})
	if err != nil {
		t.Fatalf("Merge bad chat_extra: %v", err)
	}
	if !slices.Contains(badCfg.Warnings, WarnChatExtra) || len(badCfg.Providers[0].ChatExtra) != 0 {
		t.Fatalf("bad chat_extra warnings=%v extra=%s, want warning and ignored", badCfg.Warnings, badCfg.Providers[0].ChatExtra)
	}

	// Request path: headers sent, reserved headers and fields never overridden, chat_extra merged.
	type captured struct {
		header http.Header
		body   map[string]any
	}
	gotCh := make(chan captured, 4)
	chatSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("decode request body %q: %v", raw, err)
		}
		gotCh <- captured{header: r.Header.Clone(), body: body}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(chatSrv.Close)

	cfg, err = Merge(Sources{HubJSON: json.RawMessage(fmt.Sprintf(`{
		"providers": [{
			"id": "pipe", "url": %q, "dialect": "pipeline", "models": ["m1"], "key": "sk-llm",
			"stt_url": %q,
			"chat_headers": {"x-opencode-session":"sess-1","Authorization":"Bearer evil","Content-Type":"text/plain","Accept":"*/*"},
			"chat_extra": {"reasoning_effort":"none","thinking":{"type":"disabled"},"model":"evil","messages":[],"stream":false,"tools":[]}
		}]
	}`, chatSrv.URL+"/v1", chatSrv.URL+"/v1/audio/transcriptions"))})
	if err != nil {
		t.Fatalf("Merge request config: %v", err)
	}
	up, err := newPipelineLink(context.Background(), &cfg.Providers[0], "qwen2.5:7b")
	if err != nil {
		t.Fatalf("newPipelineLink: %v", err)
	}
	defer up.CloseNow()
	link := up.(*pipelineLink)
	res, err := link.doChatRequest(context.Background(), "qwen2.5:7b",
		[]pipelineChatMessage{{Role: "user", Content: "hi"}},
		[]pipelineChatTool{{Type: "function", Function: pipelineChatFunction{Name: "delegate_task"}}})
	if err != nil {
		t.Fatalf("doChatRequest: %v", err)
	}
	_ = res.Body.Close()

	got := <-gotCh
	if got.header.Get("X-Opencode-Session") != "sess-1" {
		t.Fatalf("x-opencode-session = %q", got.header.Get("X-Opencode-Session"))
	}
	if got.header.Get("Authorization") != "Bearer sk-llm" || got.header.Get("Content-Type") != "application/json" ||
		got.header.Get("Accept") != "text/event-stream" {
		t.Fatalf("reserved headers = auth:%q content-type:%q accept:%q",
			got.header.Get("Authorization"), got.header.Get("Content-Type"), got.header.Get("Accept"))
	}
	if got.body["reasoning_effort"] != "none" {
		t.Fatalf("chat_extra reasoning_effort missing: %v", got.body)
	}
	thinking, _ := got.body["thinking"].(map[string]any)
	if thinking["type"] != "disabled" {
		t.Fatalf("chat_extra thinking = %v", got.body["thinking"])
	}
	if got.body["model"] != "qwen2.5:7b" || got.body["stream"] != true {
		t.Fatalf("reserved body fields overridden: %v", got.body)
	}
	if msgs, _ := got.body["messages"].([]any); len(msgs) != 1 || msgs[0].(map[string]any)["content"] != "hi" {
		t.Fatalf("messages = %v", got.body["messages"])
	}
	if tools, _ := got.body["tools"].([]any); len(tools) != 1 || tools[0].(map[string]any)["type"] != "function" {
		t.Fatalf("tools = %v", got.body["tools"])
	}

	// Even a directly constructed Provider (not validated) cannot override reserved headers/fields at request time,
	// and a non-object chat_extra is ignored.
	direct := &Provider{
		ID:      "pipe",
		Dialect: DialectPipeline,
		URL:     chatSrv.URL + "/v1",
		Key:     "sk-llm",
		STTURL:  chatSrv.URL + "/v1/audio/transcriptions",
		ChatHeaders: map[string]string{
			"Authorization": "Bearer evil", "Content-Type": "text/plain", "Accept": "*/*", "X-Custom": "ok",
		},
		ChatExtra: json.RawMessage(`["not","object"]`),
	}
	up2, err := newPipelineLink(context.Background(), direct, "m1")
	if err != nil {
		t.Fatalf("newPipelineLink direct: %v", err)
	}
	defer up2.CloseNow()
	res, err = up2.(*pipelineLink).doChatRequest(context.Background(), "m1",
		[]pipelineChatMessage{{Role: "user", Content: "yo"}}, nil)
	if err != nil {
		t.Fatalf("doChatRequest direct: %v", err)
	}
	_ = res.Body.Close()
	got = <-gotCh
	if got.header.Get("Authorization") != "Bearer sk-llm" || got.header.Get("Content-Type") != "application/json" ||
		got.header.Get("Accept") != "text/event-stream" || got.header.Get("X-Custom") != "ok" {
		t.Fatalf("direct headers = auth:%q ct:%q accept:%q custom:%q",
			got.header.Get("Authorization"), got.header.Get("Content-Type"), got.header.Get("Accept"), got.header.Get("X-Custom"))
	}
	if len(got.body) != 3 {
		t.Fatalf("direct body = %v, want model, messages, stream only", got.body)
	}
}

func mapKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// A form without stt_format/tts_format keeps hub.json's deepseek formats; an explicit form value wins (#34189 review).
func TestReview34216FormSpeechFormatKeepsHubJSON(t *testing.T) {
	hub := json.RawMessage(`{
		"providers": [{"id":"pipe","url":"http://127.0.0.1:11434/v1","dialect":"pipeline","models":["m1"]}],
		"stt_url": "https://stt.example.com/v1/tools/asr", "stt_format": "deepseek",
		"tts_url": "https://tts.example.com/v1/tools/tts", "tts_format": "deepseek"
	}`)
	cfg, err := Merge(Sources{HubJSON: hub, Form: json.RawMessage(`{"owner":"form owner"}`)})
	if err != nil {
		t.Fatalf("Merge form without formats: %v", err)
	}
	if cfg.STTFormat != SpeechFormatDeepSeek || cfg.TTSFormat != SpeechFormatDeepSeek ||
		cfg.Providers[0].STTFormat != SpeechFormatDeepSeek {
		t.Fatalf("form without formats: stt=%q tts=%q provider stt=%q, want deepseek from hub.json",
			cfg.STTFormat, cfg.TTSFormat, cfg.Providers[0].STTFormat)
	}
	if ep, err := cfg.TTSFor(t.Context(), &cfg.Providers[0]); err != nil || ep.Format() != SpeechFormatDeepSeek {
		t.Fatalf("TTSFor = %+v, %v, want deepseek from hub.json", ep, err)
	}

	cfg, err = Merge(Sources{HubJSON: hub, Form: json.RawMessage(`{"stt_format":"openai","tts_format":"openai"}`)})
	if err != nil {
		t.Fatalf("Merge form with openai: %v", err)
	}
	if cfg.STTFormat != SpeechFormatOpenAI || cfg.TTSFormat != SpeechFormatOpenAI ||
		cfg.Providers[0].STTFormat != SpeechFormatOpenAI {
		t.Fatalf("form with openai: stt=%q tts=%q provider stt=%q, want the form's openai",
			cfg.STTFormat, cfg.TTSFormat, cfg.Providers[0].STTFormat)
	}
	if ep, err := cfg.TTSFor(t.Context(), &cfg.Providers[0]); err != nil || ep.Format() != SpeechFormatOpenAI {
		t.Fatalf("TTSFor = %+v, %v, want the form's openai", ep, err)
	}
}

// A provider's own tts_url authenticates with the provider's credential (key, key_file or key_command): both the
// speech request and the voices list carry it (#34189 review).
func TestReview34216ProviderTTSUsesProviderCredential(t *testing.T) {
	var mu sync.Mutex
	var voicesAuth, speechAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/audio/voices":
			mu.Lock()
			voicesAuth = r.Header.Get("Authorization")
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"voices":["v1"],"default":"v1"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/audio/speech":
			mu.Lock()
			speechAuth = r.Header.Get("Authorization")
			mu.Unlock()
			w.Header().Set("Content-Type", "audio/pcm")
			w.Header().Set("X-Audio-Sample-Rate", "24000")
			_, _ = w.Write(taggedPCM(480, 1000))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	cfg, err := Merge(Sources{HubJSON: json.RawMessage(fmt.Sprintf(`{
		"providers": [{"id":"pipe","url":"http://127.0.0.1:11434/v1","dialect":"pipeline","models":["m1"],
			"key":"sk-provider-key","stt_url":"http://127.0.0.1:8000","tts_url":%q}]
	}`, srv.URL))})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	ep, err := cfg.TTSFor(t.Context(), &cfg.Providers[0])
	if err != nil || !ep.Configured() || ep.Key() != "sk-provider-key" {
		t.Fatalf("TTSFor = %+v, %v, want the provider's key", ep, err)
	}
	if _, err := getTTSVoices(t.Context(), ep); err != nil {
		t.Fatalf("getTTSVoices: %v", err)
	}
	client := newTTSClient(ttsClientConfig{
		speechURL: ep.SpeechURL(), apiKey: ep.Key(), model: ep.Model(), format: ep.Format(),
		voice: ep.DefaultVoice(), defaultRate: ep.SampleRate(), noLanguage: !ep.SendLanguage(), logf: t.Logf,
	})
	defer client.closeIdle()
	if err := client.streamPCM(t.Context(), "hi", "v1", func([]byte, int) error { return nil }); err != nil {
		t.Fatalf("streamPCM: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if voicesAuth != "Bearer sk-provider-key" || speechAuth != "Bearer sk-provider-key" {
		t.Fatalf("Authorization voices=%q speech=%q, want Bearer sk-provider-key", voicesAuth, speechAuth)
	}
}

// Non-string chat_headers entries are dropped with a warning instead of failing the whole configuration; valid
// headers still go on Chat Completions requests (#34189 review).
func TestReview34216ChatHeadersNonStringTolerated(t *testing.T) {
	type captured struct{ header http.Header }
	gotCh := make(chan captured, 1)
	chatSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCh <- captured{header: r.Header.Clone()}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(chatSrv.Close)

	cfg, err := Merge(Sources{HubJSON: json.RawMessage(fmt.Sprintf(`{
		"providers": [{
			"id": "pipe", "url": %q, "dialect": "pipeline", "models": ["m1"], "key": "sk-llm",
			"stt_url": %q,
			"chat_headers": {"x-session": 123, "x-ok": "yes", "x-flag": true}
		}]
	}`, chatSrv.URL+"/v1", chatSrv.URL+"/v1/audio/transcriptions"))})
	if err != nil {
		t.Fatalf("Merge chat_headers with non-string values: %v", err)
	}
	if !slices.Contains(cfg.Warnings, WarnChatHeaders) {
		t.Fatalf("warnings = %v, want %s", cfg.Warnings, WarnChatHeaders)
	}
	if !slices.Equal(mapKeys(cfg.Providers[0].ChatHeaders), []string{"x-ok"}) || cfg.Providers[0].ChatHeaders["x-ok"] != "yes" {
		t.Fatalf("chat_headers = %v, want only x-ok", cfg.Providers[0].ChatHeaders)
	}
	up, err := newPipelineLink(t.Context(), &cfg.Providers[0], "m1")
	if err != nil {
		t.Fatalf("newPipelineLink: %v", err)
	}
	defer up.CloseNow()
	res, err := up.(*pipelineLink).doChatRequest(t.Context(), "m1",
		[]pipelineChatMessage{{Role: "user", Content: "hi"}}, nil)
	if err != nil {
		t.Fatalf("doChatRequest: %v", err)
	}
	_ = res.Body.Close()
	got := <-gotCh
	if got.header.Get("X-Ok") != "yes" || got.header.Get("X-Session") != "" || got.header.Get("X-Flag") != "" {
		t.Fatalf("chat headers = %v, want only x-ok sent", got.header)
	}
}

// Null and empty chat_headers entries are dropped with a warning; valid headers still go on Chat Completions
// requests (#34256 review).
func TestReview34256NullChatHeader(t *testing.T) {
	type captured struct{ header http.Header }
	gotCh := make(chan captured, 1)
	chatSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCh <- captured{header: r.Header.Clone()}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(chatSrv.Close)

	cfg, err := Merge(Sources{HubJSON: json.RawMessage(fmt.Sprintf(`{
		"providers": [{
			"id": "pipe", "url": %q, "dialect": "pipeline", "models": ["m1"], "key": "sk-llm",
			"stt_url": %q,
			"chat_headers": {"x-a":null,"x-b":"","x-c":"ok"}
		}]
	}`, chatSrv.URL+"/v1", chatSrv.URL+"/v1/audio/transcriptions"))})
	if err != nil {
		t.Fatalf("Merge chat_headers with null and empty values: %v", err)
	}
	if !slices.Contains(cfg.Warnings, WarnChatHeaders) {
		t.Fatalf("warnings = %v, want %s", cfg.Warnings, WarnChatHeaders)
	}
	if !slices.Equal(mapKeys(cfg.Providers[0].ChatHeaders), []string{"x-c"}) || cfg.Providers[0].ChatHeaders["x-c"] != "ok" {
		t.Fatalf("chat_headers = %v, want only x-c", cfg.Providers[0].ChatHeaders)
	}
	up, err := newPipelineLink(t.Context(), &cfg.Providers[0], "m1")
	if err != nil {
		t.Fatalf("newPipelineLink: %v", err)
	}
	defer up.CloseNow()
	res, err := up.(*pipelineLink).doChatRequest(t.Context(), "m1",
		[]pipelineChatMessage{{Role: "user", Content: "hi"}}, nil)
	if err != nil {
		t.Fatalf("doChatRequest: %v", err)
	}
	_ = res.Body.Close()
	got := <-gotCh
	if got.header.Get("X-C") != "ok" || got.header.Get("X-A") != "" || got.header.Get("X-B") != "" {
		t.Fatalf("chat headers = %v, want only x-c sent", got.header)
	}
}

// A pipeline provider with external_tts false speaks with its own audio, so missing external TTS is not warned
// (#34189 review).
func TestReview34216ExternalTTSFalseNoMissingTTSWarning(t *testing.T) {
	cfg, err := Merge(Sources{HubJSON: json.RawMessage(`{
		"providers": [{"id":"pipe","url":"http://127.0.0.1:11434/v1","dialect":"pipeline","models":["m1"],
			"stt_url":"http://127.0.0.1:8000","external_tts":false}]
	}`)})
	if err != nil {
		t.Fatalf("Merge external_tts false: %v", err)
	}
	if slices.Contains(cfg.Warnings, WarnPipelineNoTTS) {
		t.Fatalf("external_tts false warned %s: %v", WarnPipelineNoTTS, cfg.Warnings)
	}
	cfg, err = Merge(Sources{HubJSON: json.RawMessage(`{
		"providers": [{"id":"pipe","url":"http://127.0.0.1:11434/v1","dialect":"pipeline","models":["m1"],
			"stt_url":"http://127.0.0.1:8000","external_tts":true}]
	}`)})
	if err != nil {
		t.Fatalf("Merge external_tts true: %v", err)
	}
	if !slices.Contains(cfg.Warnings, WarnPipelineNoTTS) {
		t.Fatalf("external_tts true warnings = %v, want %s", cfg.Warnings, WarnPipelineNoTTS)
	}
}
