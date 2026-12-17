package extmgr

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

func needsDeepSeekSpeechModule(t *testing.T) builtinext.StandardExtension {
	t.Helper()
	for _, program := range builtinext.StandardExtensions(moduleswitch.Set{}) {
		if program.Module == deepSeekSpeechID {
			return program
		}
	}
	t.Skip("the deepseek-speech module is not in this build")
	return builtinext.StandardExtension{}
}

func TestNoDeepSeekSpeechWithoutItsModule(t *testing.T) {
	h := newTestManager(t)
	if _, ok := builtinext.LookupProgram(deepSeekSpeechID); ok {
		h.SyncModules(moduleswitch.Off(deepSeekSpeechID))
	}
	h.store = newExtensionStore()
	startTestExtensions(t, h)
	if p := h.extensions.reg.Get(deepSeekSpeechID); p != nil {
		t.Fatalf("unexpected registration when module off: %+v", p.Record)
	}
	if h.IsTranscriptionContribution(deepSeekSpeechID + "/deepseek") {
		t.Fatal("transcription contribution exposed while module off")
	}
}

func TestDeepSeekSpeechManifestAndLocales(t *testing.T) {
	program := needsDeepSeekSpeechModule(t)
	m, err := extension.Parse(program.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	if m.ID != deepSeekSpeechID {
		t.Fatalf("manifest ID=%q, want %q", m.ID, deepSeekSpeechID)
	}
	if !m.SettingsCheck || !slices.Equal(m.Activation(), []string{extension.OnStartup}) {
		t.Fatalf("unexpected settings_check/activation: %+v", m)
	}
	if !slices.Equal(m.Permissions.Network, []string{"api.deepseek.com"}) {
		t.Fatalf("network permissions=%v", m.Permissions.Network)
	}
	if len(m.Permissions.Hub) != 0 || m.Permissions.FullHub() {
		t.Fatalf("hub permissions=%v full=%v, want none", m.Permissions.Hub, m.Permissions.FullHub())
	}
	if !m.Runtime.SpeaksRPC() || !m.Runtime.HTTP {
		t.Fatalf("runtime=%+v", m.Runtime)
	}
	if !slices.Equal(m.Items("transcription"), []string{"deepseek"}) ||
		!slices.Equal(m.Items("speech"), []string{"deepseek"}) ||
		!slices.Equal(m.Items("ui"), []string{"status"}) {
		t.Fatalf("contributes=%v", m.Contributions())
	}
	schema, err := extension.ParseSchema(m.Configuration)
	if err != nil {
		t.Fatal(err)
	}
	if schema == nil || len(schema.Fields) == 0 {
		t.Fatal("missing configuration schema")
	}
	for _, ok := range []string{
		`{}`,
		`{"voice":"tide","chat_model":"deepseek-v4.1-flash"}`,
		`{"voice":"stella","advanced":{"chat_url":"https://opencode.ai/zen/go","chat_headers":"{\"x-opencode-session\":\"voice-call\"}","chat_extra":"{\"reasoning_effort\":\"none\"}","vad_silence_ms":500,"live_window_s":110}}`,
	} {
		if err := schema.Check(json.RawMessage(ok)); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{
		`{"voice":"alloy"}`,
		`{"chat_model":"has space"}`,
		`{"advanced":{"live_window_s":111}}`,
		`{"advanced":{"chat_url":"ftp://example.com"}}`,
		`{"advanced":{"chat_extra":{}}}`,
		`{"key":"in the config"}`,
	} {
		if err := schema.Check(json.RawMessage(bad)); err == nil {
			t.Errorf("%s: accepted", bad)
		}
	}
	if len(m.Secrets) != 2 || m.Secrets[0].Name != "key" || m.Secrets[0].Required || m.Secrets[0].Hint != extension.HintLast4 ||
		m.Secrets[1].Name != "chat_key" || m.Secrets[1].Required || m.Secrets[1].Hint != extension.HintLast4 {
		t.Fatalf("unexpected secrets spec: %+v", m.Secrets)
	}
	names := map[string]string{}
	for _, lang := range i18n.Langs {
		raw, ok := program.Locales[string(lang)]
		if !ok {
			t.Fatalf("missing locale %s", lang)
		}
		tr, err := extension.ParseTranslation(raw)
		if err != nil {
			t.Fatalf("parse locale %s: %v", lang, err)
		}
		if tr.Name == "" || tr.Description == "" || tr.UI["status"] == "" {
			t.Fatalf("incomplete locale %s: %+v", lang, tr)
		}
		if tr.Configuration["voice"].Choices["stella"] == "" || tr.Configuration["voice"].Choices["tide"] == "" ||
			tr.Configuration["advanced"].Properties["chat_url"].Title == "" ||
			tr.Configuration["advanced"].Properties["chat_headers"].Title == "" ||
			tr.Configuration["advanced"].Properties["chat_extra"].Title == "" ||
			tr.Configuration["advanced"].Properties["live_window_s"].Title == "" ||
			tr.Secrets["key"].Title == "" || tr.Secrets["chat_key"].Title == "" {
			t.Fatalf("incomplete configuration translations %s: %+v", lang, tr)
		}
		names[string(lang)] = tr.Name
	}
	for lang, want := range map[string]string{
		"en":      "DeepSeek Speech",
		"zh-Hans": "DeepSeek 语音",
		"ja":      "DeepSeek 音声",
	} {
		if names[lang] != want {
			t.Errorf("locale %s name=%q, want %q", lang, names[lang], want)
		}
	}
}

// Off until turned on; without a key the program runs and reports setup key for both contributions, and the voice
// extension receives no DeepSeek upstream yet.
func TestDeepSeekSpeechSetupWithoutKey(t *testing.T) {
	needsDeepSeekSpeechModule(t)
	if runtime.GOOS == "windows" {
		t.Skip("the extension socket path in the test data directory exceeds Windows' 107-byte Unix socket limit")
	}
	h := newTestManager(t)
	h.store = newExtensionStore()
	startTestExtensions(t, h)
	h.extensions.sandboxes.noDefault = true

	p := h.extensions.reg.SnapshotExact(deepSeekSpeechID)
	if p == nil {
		t.Fatal("deepseek-speech not registered")
	}
	if p.Record.Enabled {
		t.Fatal("deepseek-speech must be off by default")
	}
	if !p.SpeechAllowed() {
		t.Fatal("deepseek-speech should satisfy SpeechAllowed without x-speech-provider")
	}
	ctx := t.Context()
	if raw := h.extensions.voiceDeepSeekSpec(ctx, true); raw != nil {
		t.Fatalf("upstream derived while extension is off: %s", raw)
	}

	if err := h.extensions.reg.SetEnabled(ctx, deepSeekSpeechID, true, "test"); err != nil {
		t.Fatal(err)
	}
	waitLong(t, "deepseek-speech running", func() bool {
		info, err := h.TranscriptionInfo(ctx, deepSeekSpeechID+"/deepseek")
		return err == nil && info.Protocol == 1 && info.Setup == "key"
	})
	if raw := h.extensions.voiceDeepSeekSpec(ctx, true); raw != nil {
		t.Fatalf("upstream derived without a key: %s", raw)
	}

	mux, tok := h.routes(), h.cfg.Token
	req := httptest.NewRequest(http.MethodGet, "/api/v1/extensions/"+deepSeekSpeechID+"/speech/deepseek/info", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("speech info status=%d body=%s", rec.Code, rec.Body.String())
	}
	var info map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	if info["protocol"] != 1.0 || info["rate"] != 24000.0 || info["setup"] != "key" {
		t.Fatalf("speech info=%v", info)
	}
}

// With the extension on with settings and key, the built-in voice extension gets PERSONA_VOICE_DEEPSEEK_CONFIG with
// the form's chat settings and the sealed keys (the state only shows "set"), needs no setup of its own, and loses the
// upstream when the extension is switched off or its key cleared.
func TestVoiceGetsTheDeepSeekUpstream(t *testing.T) {
	needsDeepSeekSpeechModule(t)
	needsVoiceModule(t)
	h := newTestManager(t)
	h.store = newExtensionStore()
	startTestExtensions(t, h)
	ctx := context.Background()
	reg := h.extensions.reg
	reg.SettingsCheck = nil // this test seeds settings directly, without the extension program's network check

	if err := reg.SetEnabled(ctx, deepSeekSpeechID, true, "test"); err != nil {
		t.Fatal(err)
	}
	cfg := json.RawMessage(`{
		"voice": "tide",
		"chat_model": "deepseek-v4.1-flash",
		"advanced": {
			"chat_url": "https://opencode.ai/zen/go",
			"chat_headers": "{\"x-opencode-session\":\"voice-call\"}",
			"chat_extra": "{\"reasoning_effort\":\"none\"}"
		}
	}`)
	if err := reg.SetConfig(ctx, deepSeekSpeechID, cfg, "test"); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetSecret(ctx, deepSeekSpeechID, "key", "sk-main-0123456789", "test"); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetSecret(ctx, deepSeekSpeechID, "chat_key", "sk-chat-9876543210", "test"); err != nil {
		t.Fatal(err)
	}

	vp := reg.Get(voiceExtensionID)
	if setup, warns := h.extensions.voiceState(ctx, vp); setup != "" || len(warns) != 0 {
		t.Fatalf("with the DeepSeek key: setup %q, warnings %v", setup, warns)
	}
	raw := h.extensions.voiceDeepSeekSpec(ctx, true)
	var got struct {
		Key         string          `json:"key"`
		ChatKey     string          `json:"chat_key"`
		Voice       string          `json:"voice"`
		ChatURL     string          `json:"chat_url"`
		ChatModel   string          `json:"chat_model"`
		ChatHeaders json.RawMessage `json:"chat_headers"`
		ChatExtra   json.RawMessage `json:"chat_extra"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("PERSONA_VOICE_DEEPSEEK_CONFIG = %s (%v)", raw, err)
	}
	if got.Key != "sk-main-0123456789" || got.ChatKey != "sk-chat-9876543210" || got.Voice != "tide" ||
		got.ChatURL != "https://opencode.ai/zen/go" || got.ChatModel != "deepseek-v4.1-flash" ||
		!strings.Contains(string(got.ChatHeaders), "x-opencode-session") ||
		!strings.Contains(string(got.ChatExtra), "reasoning_effort") {
		t.Fatalf("PERSONA_VOICE_DEEPSEEK_CONFIG = %s", raw)
	}
	state := h.extensions.voiceDeepSeekSpec(ctx, false)
	if state == nil || strings.Contains(string(state), "sk-main") || strings.Contains(string(state), "sk-chat") ||
		!strings.Contains(string(state), `"key":"set"`) || !strings.Contains(string(state), `"chat_key":"set"`) {
		t.Fatalf("state spec = %s", state)
	}

	env := envOf(t, h, voiceExtensionID)
	if env["PERSONA_VOICE_DEEPSEEK_CONFIG"] != string(raw) {
		t.Fatalf("voice env PERSONA_VOICE_DEEPSEEK_CONFIG = %q, want %q", env["PERSONA_VOICE_DEEPSEEK_CONFIG"], raw)
	}
	if !h.extensions.voiceStaysBuiltin(ctx, vp) {
		t.Fatal("the voice extension would move to its package and lose the DeepSeek upstream")
	}

	if err := reg.SetEnabled(ctx, deepSeekSpeechID, false, "test"); err != nil {
		t.Fatal(err)
	}
	if raw := h.extensions.voiceDeepSeekSpec(ctx, true); raw != nil {
		t.Fatalf("switched off: %s", raw)
	}
	if setup, _ := h.extensions.voiceState(ctx, vp); setup == "" {
		t.Fatal("voice extension needs nothing after the DeepSeek upstream disappeared")
	}
	if h.extensions.voiceStaysBuiltin(ctx, vp) {
		t.Fatal("kept built-in with nothing only it is given")
	}
}
