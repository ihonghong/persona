package voice

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestDeepSeekProviderFromConfig(t *testing.T) {
	const key = "sk-main-key-0123456789"
	const chatKey = "sk-chat-key-0123456789"
	raw := json.RawMessage(`{
		"key": "` + key + `",
		"chat_key": "` + chatKey + `",
		"voice": "tide",
		"chat_url": "https://opencode.ai/zen/go",
		"chat_model": "deepseek-v4.1-flash",
		"chat_headers": "{\"x-opencode-session\":\"voice-call\",\"Authorization\":\"ignored\"}",
		"chat_extra": "{\"reasoning_effort\":\"none\"}"
	}`)
	cfg, err := Merge(Sources{DeepSeek: raw})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if len(cfg.Providers) != 1 || cfg.Setup != "" {
		t.Fatalf("cfg=%+v", cfg)
	}
	p := cfg.Providers[0]
	if p.ID != "deepseek" || p.Name != "DeepSeek" || p.Dialect != DialectPipeline {
		t.Fatalf("provider identity: %+v", p)
	}
	if p.URL != "https://opencode.ai/zen/go/v1/chat/completions" || p.Key != chatKey {
		t.Fatalf("chat upstream: url=%q key=%q", p.URL, p.Key)
	}
	if !slices.Equal(p.Models, []string{"deepseek-v4.1-flash"}) || p.DefaultModel != "deepseek-v4.1-flash" {
		t.Fatalf("models: %+v %q", p.Models, p.DefaultModel)
	}
	if p.STTURL != "https://api.deepseek.com/v1/tools/asr" || p.STTFormat != SpeechFormatDeepSeek || p.STTKey != key {
		t.Fatalf("stt: url=%q format=%q key=%q", p.STTURL, p.STTFormat, p.STTKey)
	}
	if p.TTSURL != "https://api.deepseek.com/v1/tools/tts" || p.TTSFormat != SpeechFormatDeepSeek ||
		p.TTSDefaultVoice != "tide" || p.ttsCredential != key {
		t.Fatalf("tts: url=%q format=%q voice=%q key=%q", p.TTSURL, p.TTSFormat, p.TTSDefaultVoice, p.ttsCredential)
	}
	if len(p.ChatHeaders) != 1 || p.ChatHeaders["x-opencode-session"] != "voice-call" {
		t.Fatalf("chat headers: %v", p.ChatHeaders)
	}
	var extra map[string]any
	if err := json.Unmarshal(p.ChatExtra, &extra); err != nil || extra["reasoning_effort"] != "none" {
		t.Fatalf("chat extra: %s (%v)", p.ChatExtra, err)
	}
	if tts, err := cfg.TTSFor(t.Context(), &p); err != nil || !tts.Configured() || tts.Format() != SpeechFormatDeepSeek ||
		tts.SpeechURL() != p.TTSURL || tts.DefaultVoice() != "tide" || tts.Key() != key {
		t.Fatalf("resolved call tts: %+v (%v)", tts, err)
	}
}

// With chat_key set (for example an OpenCode Go chat endpoint), synthesis still authenticates with the main DeepSeek
// key while chat requests carry chat_key.
func TestDeepSeekChatKeyDiffersFromTTSKey(t *testing.T) {
	const key = "sk-deepseek-main-key"
	const chatKey = "sk-chat-provider-key"
	ttsAuth := make(chan string, 1)
	ttsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ttsAuth <- r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "audio/pcm")
		_, _ = w.Write(buildTestPCM(480, 250))
	}))
	t.Cleanup(ttsSrv.Close)
	chatAuth := make(chan string, 1)
	chatSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		chatAuth <- r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(chatSrv.Close)

	p, err := DeepSeekProviderFromConfig(json.RawMessage(`{
		"key": "` + key + `",
		"chat_key": "` + chatKey + `",
		"chat_url": "` + chatSrv.URL + `"
	}`))
	if err != nil {
		t.Fatalf("DeepSeekProviderFromConfig: %v", err)
	}
	p.TTSURL = ttsSrv.URL + "/v1/tools/tts"
	cfg := Config{Providers: []Provider{p}}

	ep, err := cfg.TTSFor(t.Context(), &cfg.Providers[0])
	if err != nil || !ep.Configured() || ep.Key() != key {
		t.Fatalf("TTSFor = %+v, %v, want the DeepSeek key", ep, err)
	}
	client := newTTSClient(ttsClientConfig{
		speechURL: ep.SpeechURL(), apiKey: ep.Key(), model: ep.Model(), format: ep.Format(),
		voice: ep.DefaultVoice(), defaultRate: ep.SampleRate(), logf: t.Logf,
	})
	defer client.closeIdle()
	if err := client.streamPCM(t.Context(), "你好", ep.DefaultVoice(), func([]byte, int) error { return nil }); err != nil {
		t.Fatalf("streamPCM: %v", err)
	}
	if got := <-ttsAuth; got != "Bearer "+key {
		t.Fatalf("TTS Authorization = %q, want the DeepSeek key", got)
	}

	up, err := newPipelineLink(t.Context(), &cfg.Providers[0], "deepseek-flash")
	if err != nil {
		t.Fatalf("newPipelineLink: %v", err)
	}
	defer up.CloseNow()
	res, err := up.(*pipelineLink).doChatRequest(t.Context(), "deepseek-flash",
		[]pipelineChatMessage{{Role: "user", Content: "hi"}}, nil)
	if err != nil {
		t.Fatalf("doChatRequest: %v", err)
	}
	_ = res.Body.Close()
	if got := <-chatAuth; got != "Bearer "+chatKey {
		t.Fatalf("chat Authorization = %q, want chat_key", got)
	}
}

func TestDeepSeekProviderDefaults(t *testing.T) {
	cfg, err := Merge(Sources{DeepSeek: json.RawMessage(`{"key":"sk-only-key"}`)})
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.Providers[0]
	if p.URL != "https://api.deepseek.com/v1/chat/completions" || p.Key != "sk-only-key" {
		t.Fatalf("default chat: url=%q key=%q", p.URL, p.Key)
	}
	if p.DefaultModel != "deepseek-flash" || !slices.Equal(p.Models, []string{"deepseek-flash"}) {
		t.Fatalf("default model: %q %v", p.DefaultModel, p.Models)
	}
	if p.TTSDefaultVoice != "stella" || p.STTKey != "sk-only-key" || p.ttsCredential != "sk-only-key" {
		t.Fatalf("defaults: voice=%q sttKey=%q ttsKey=%q", p.TTSDefaultVoice, p.STTKey, p.ttsCredential)
	}
	var extra map[string]map[string]string
	if err := json.Unmarshal(p.ChatExtra, &extra); err != nil || extra["thinking"]["type"] != "disabled" {
		t.Fatalf("default chat extra: %s (%v)", p.ChatExtra, err)
	}

	// An explicit empty chat_extra means none; an unknown voice falls back to stella.
	cfg2, err := Merge(Sources{DeepSeek: json.RawMessage(`{"key":"k","voice":"alloy","chat_extra":"","chat_headers":""}`)})
	if err != nil {
		t.Fatal(err)
	}
	p2 := cfg2.Providers[0]
	if p2.TTSDefaultVoice != "stella" || len(p2.ChatExtra) != 0 || len(p2.ChatHeaders) != 0 {
		t.Fatalf("explicit empty: voice=%q extra=%s headers=%v", p2.TTSDefaultVoice, p2.ChatExtra, p2.ChatHeaders)
	}
}

func TestDeepSeekProviderAppearsInModelList(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"deepseek-flash"}]}`))
	}))
	defer srv.Close()

	volc, ok := VolcProvider("Volcengine", "volc-key")
	if !ok {
		t.Fatal("VolcProvider failed")
	}
	volcRaw, _ := json.Marshal(volc)
	deepSeekRaw := json.RawMessage(`{"key":"ds-key","chat_url":"` + srv.URL + `","voice":"tide"}`)
	cfg, err := Merge(Sources{Volc: volcRaw, DeepSeek: deepSeekRaw})
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Providers) != 2 || cfg.Providers[0].ID != VolcProviderID || cfg.Providers[1].ID != DeepSeekProviderID {
		t.Fatalf("providers=%+v", cfg.Providers)
	}
	cat := &catalog{cfg: &cfg, logf: func(string, ...any) {}}
	models, def, err := cat.models(t.Context(), cat.logf)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(models))
	for _, m := range models {
		ids = append(ids, m.ID)
	}
	if !slices.Contains(ids, "volc/"+volcModelID()) || !slices.Contains(ids, "deepseek/deepseek-flash") {
		t.Fatalf("model list=%v, want Volcengine and DeepSeek models", ids)
	}
	if def != "volc/"+volcModelID() {
		t.Fatalf("default model=%q, want volc model first", def)
	}
	for _, m := range models {
		if m.ID == "deepseek/deepseek-flash" && !strings.Contains(m.Name, "DeepSeek") {
			t.Fatalf("DeepSeek model name=%q, want provider name", m.Name)
		}
	}
}

// Non-string, null and empty chat_headers entries are dropped one by one with the chat_headers warning, keeping the
// valid entries, instead of discarding the whole set.
func TestDeepSeekChatHeadersLenient(t *testing.T) {
	cfg, err := Merge(Sources{DeepSeek: json.RawMessage(`{
		"key": "sk-test-key",
		"chat_headers": {"x-opencode-session":"s","x-n":1,"x-z":null,"x-e":""}
	}`)})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if !slices.Contains(cfg.Warnings, WarnChatHeaders) {
		t.Fatalf("warnings = %v, want %s", cfg.Warnings, WarnChatHeaders)
	}
	if len(cfg.Providers) != 1 {
		t.Fatalf("providers = %+v", cfg.Providers)
	}
	headers := cfg.Providers[0].ChatHeaders
	if len(headers) != 1 || headers["x-opencode-session"] != "s" {
		t.Fatalf("chat headers = %v, want only x-opencode-session", headers)
	}
}

func volcModelID() string {
	p, _ := VolcProvider("", "k")
	return p.DefaultModel
}
