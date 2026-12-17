//persona:layer library
package deepseekspeech

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The built-in DeepSeek speech extension, `personad deepseek-speech`
// (docs/extensions/deepseek-speech.md): one DeepSeek API key for hub meeting
// transcription, dictation, reading meeting answers aloud, and the voice
// extension's DeepSeek pipeline call upstream. The audio and text pass through;
// the key comes from the hub, sealed there.

const (
	ExtensionID               = "deepseek-speech"
	TranscriptionContribution = "deepseek"
	SpeechContribution        = "deepseek"
	SecretKey                 = "key"
	SecretChatKey             = "chat_key"
)

const (
	voiceStella           = "stella"
	voiceTide             = "tide"
	defaultVADSilenceMS   = 700
	minVADSilenceMS       = 200
	maxVADSilenceMS       = 3000
	defaultLiveWindowS    = 15
	minLiveWindowS        = 3
	maxLiveWindowS        = 110
	ttsSampleRate         = 24000
	maxASRSeconds         = 120
	maxASRBytes           = 8 << 20
	maxTTSBillingChars    = 10000
	setupKey              = "key"
	speechHeaderAudioRate = "X-Persona-Audio-Rate"
)

// The service's fixed speech endpoints; tests point them at a fake.
var (
	deepSeekASRURL = "https://api.deepseek.com/v1/tools/asr"
	deepSeekTTSURL = "https://api.deepseek.com/v1/tools/tts"
)

type settingsForm struct {
	Voice    string           `json:"voice"`
	Advanced advancedSettings `json:"advanced"`
}

type advancedSettings struct {
	VADSilenceMS int `json:"vad_silence_ms"`
	LiveWindowS  int `json:"live_window_s"`
}

func parseForm(raw json.RawMessage) settingsForm {
	var f settingsForm
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &f)
	}
	return f
}

func (f settingsForm) voice() string {
	if strings.EqualFold(strings.TrimSpace(f.Voice), voiceTide) {
		return voiceTide
	}
	return voiceStella
}

func (f settingsForm) vadSilence() time.Duration {
	ms := f.Advanced.VADSilenceMS
	if ms < minVADSilenceMS || ms > maxVADSilenceMS {
		ms = defaultVADSilenceMS
	}
	return time.Duration(ms) * time.Millisecond
}

func (f settingsForm) liveWindow() time.Duration {
	s := f.Advanced.LiveWindowS
	if s < minLiveWindowS || s > maxLiveWindowS {
		s = defaultLiveWindowS
	}
	return time.Duration(s) * time.Second
}

// Plugin is one run of the extension with fixed settings and optional API key.
type Plugin struct {
	form   settingsForm
	key    string
	lang   string
	logger *log.Logger
	client *http.Client
	active map[string][]string
	board  board
	jobs   atomic.Int64
	speaks atomic.Int64
	tests  atomic.Int64
}

func newPlugin(form settingsForm, key string, lang string, logger *log.Logger) *Plugin {
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	return &Plugin{
		form:   form,
		key:    strings.TrimSpace(key),
		lang:   language(lang, "en"),
		logger: logger,
		client: &http.Client{},
	}
}

func (pl *Plugin) logf(format string, args ...any) { pl.logger.Printf(format, args...) }

func (pl *Plugin) on(point, cid string) bool {
	if pl.active == nil {
		return true
	}
	return slices.Contains(pl.active[point], cid)
}

func (pl *Plugin) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /transcription/{cid}/info", pl.serveTranscriptionInfo)
	mux.HandleFunc("GET /transcription/{cid}/ws", pl.serveTranscriptionWS)
	mux.HandleFunc("GET /speech/{cid}/info", pl.serveSpeechInfo)
	mux.HandleFunc("POST /speech/{cid}/speak", pl.serveSpeak)
	return mux
}

func roleHeaderValues(h http.Header) []string {
	roles := h.Values(wire.HeaderRole)
	var merged []string
	for k, vals := range h {
		if k == wire.HeaderRole || !strings.EqualFold(k, wire.HeaderRole) {
			continue
		}
		if merged == nil {
			merged = append([]string(nil), roles...)
		}
		merged = append(merged, vals...)
	}
	if merged != nil {
		return merged
	}
	return roles
}

func fullCaller(w http.ResponseWriter, r *http.Request) bool {
	roles := roleHeaderValues(r.Header)
	if len(roles) == 0 {
		return true
	}
	if len(roles) != 1 || strings.TrimSpace(roles[0]) != "full" {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "only a full device or the manager", "code": "forbidden"})
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func Program() ext.Program {
	pl := newPlugin(settingsForm{}, "", "en", log.New(io.Discard, "", 0))
	return ext.Program{
		ID: ExtensionID, Version: "1.0.0", Manifest: Manifest,
		Init: func(ctx context.Context, init *ext.Init, hub *ext.Hub) (map[string]any, error) {
			pl.form = parseForm(init.InitializeParams.Config)
			pl.key = strings.TrimSpace(init.InitializeParams.Secrets[SecretKey])
			pl.lang = language(init.Hub.Locale, pl.lang)
			pl.active = init.InitializeParams.Active
			pl.board.load(ext.Env().Data, fingerprint(pl.key, pl.form))
			return nil, nil
		},
		Namespaces: map[string]ext.Handler{"settings": pl.settings},
		UI:         map[string]ext.Page{StatusPage: {Render: pl.renderStatus, Action: pl.statusAction}},
		HTTP:       pl.Handler(),
	}
}

func Run(_ context.Context, _ string) error {
	if len(os.Args) > 1 && os.Args[1] == "manifest" {
		_, err := os.Stdout.Write(Manifest)
		return err
	}
	if ext.Env().Socket == "" {
		return errors.New("missing extension HTTP socket")
	}
	ext.Main(Program())
	return nil
}

func (pl *Plugin) settings(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method != "check" {
		return nil, ext.UnknownMethod("settings." + method)
	}
	var p wire.SettingsCheckParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &ext.Error{Code: "invalid_params", Message: err.Error()}
	}
	ctx, cancel := context.WithTimeout(ctx, checkMost)
	defer cancel()
	client := pl.client
	if p.Proxy != "" {
		client = ext.SettingsCheckClient(p)
	}
	return pl.checkSettings(ctx, parseForm(p.Config), p.Secrets[SecretKey], client), nil
}

func since(t time.Time) time.Duration { return time.Since(t).Round(10 * time.Millisecond) }
