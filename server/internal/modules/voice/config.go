// Package voice is the built-in voice plugin (`personad voice`, docs/extensions/extensions.md "Built-in voice extension"): full-duplex voice
// conversations in the app over a realtime service that speaks the GPT-Live wire. The hub starts it like any plugin
// and relays /api/v1/plugins/<id>/… to the HTTP server it serves on PERSONA_PLUGIN_SOCKET.
//
// One plugin can have several upstreams (providers): each is a /v1/live endpoint, its dialect, its credential. The
// models of all of them make one list, and the model the app picks decides which upstream a conversation goes to.
package voice

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// Dialects of the GPT-Live wire.
const (
	// DialectLive: the public GPT-Live API (session.start, session.input_audio.append, session.delegation.created +
	// response.event{function_call}, session.commentary.append), also served by deployments that speak it for their
	// own models. Function tools are declared in the session.
	DialectLive = "live"
	// DialectCodex: what Codex speaks to gpt-live-1-codex (codex-rs "frameless bidi", OpenAI-Alpha: quicksilver=v2):
	// session.update, input_audio.append, delegation.created{item} and delegation.context.append. No function tools:
	// the model hands work over as delegations.
	DialectCodex = "codex"
	// DialectRealtime: the OpenAI Realtime v2 WebSocket wire (/v1/realtime, gpt-realtime / gpt-realtime-mini):
	// session.update, input_audio_buffer.append, response.audio.delta / response.output_audio.delta,
	// conversation.item.create and response.create.
	DialectRealtime = "realtime"
	// DialectFake: no service at all, for development (fake.go; hub.json only, never the settings form): what the app
	// types is handed over as it is, and what the model would be told comes back as its words.
	DialectFake = "fake"
	// DialectVolc: Volcengine's realtime dialogue, Seeduplex (volc_wire.go, #1229): session.create, the key as
	// X-Api-Key, input_audio_buffer.append, conversation.item.create, response.function_call_arguments.done. Its upstream
	// comes from the Volcengine Speech extension's key (VolcProvider), not from the settings form.
	DialectVolc = "volc"
	// DialectPipeline: cascaded OpenAI-compatible STT (/v1/audio/transcriptions) + streaming Chat Completions
	// (/v1/chat/completions) + streaming TTS (tts_url) over HTTP/HTTPS (pipeline_wire.go, pipeline_link.go, #32085).
	DialectPipeline = "pipeline"
)

// Config is the plugin's configuration: the upstreams of the hub.json entry the hub took over and of the settings
// form, merged (Merge, docs/assistant/voice.md "Configurable GPT-Live upstream"); a hand-run plugin's is given whole (the old format).
type Config struct {
	Providers []Provider `json:"providers"`
	// Default is the model a conversation uses when the app names none ("<provider>/<model>"); empty: the first
	// provider's default.
	Default string `json:"default,omitempty"`
	// Owner is how the voice model calls the user; Notes is appended to its instructions.
	Owner string `json:"owner,omitempty"`
	Notes string `json:"notes,omitempty"`
	// ArchiveMachine is the computer (its machine id) each call's lines are written to as a Markdown file when the
	// call ends, into ArchiveDir there (default DefaultArchiveDir); empty: calls are not archived (archive.go, #13249).
	ArchiveMachine string `json:"archive_machine,omitempty"`
	ArchiveDir     string `json:"archive_dir,omitempty"`
	// STT endpoint settings for DialectPipeline (#32085): OpenAI-compatible /v1/audio/transcriptions.
	// STTKey comes only from extension secrets (never JSON).
	STTURL    string `json:"stt_url,omitempty"`
	STTModel  string `json:"stt_model,omitempty"`
	STTFormat string `json:"stt_format,omitempty"`
	STTKey    string `json:"-"`
	// Streaming TTS endpoint settings (#17843, tts_config.go): empty TTSURL leaves calls on the upstream's own audio.
	// TTSKey comes only from extension secrets (never JSON).
	TTSURL          string `json:"tts_url,omitempty"`
	TTSModel        string `json:"tts_model,omitempty"`
	TTSFormat       string `json:"tts_format,omitempty"`
	TTSDefaultVoice string `json:"tts_default_voice,omitempty"`
	TTSSampleRate   int    `json:"tts_sample_rate,omitempty"`
	TTSSendLanguage *bool  `json:"tts_send_language,omitempty"`
	TTSKey          string `json:"-"`
	// The avatar stage's settings (#29340, avatar_config.go): empty AvatarURL leaves calls without an avatar. The
	// service's key and the room's API key and secret come only from extension secrets (never JSON).
	AvatarURL           string `json:"avatar_url,omitempty"`
	AvatarDialect       string `json:"avatar_dialect,omitempty"`
	AvatarID            string `json:"avatar_id,omitempty"`
	AvatarRoomURL       string `json:"avatar_room_url,omitempty"`
	AvatarVideo         string `json:"avatar_video,omitempty"`
	AvatarKey           string `json:"-"`
	AvatarRoomAPIKey    string `json:"-"`
	AvatarRoomAPISecret string `json:"-"`
	// Hybrid listening (#33626, avatar_listen.go): AvatarListen turns on a second, listen-only session on avatar calls
	// (off by default: it is billed by wall-clock time); it opens only for a model in AvatarListenModels, the models
	// verified to stay silent as listeners ("<model>" or "<provider>/<model>"; empty: none, so the switch alone opens
	// nothing). Both are the form's only, as the rest of the avatar's settings.
	AvatarListen       bool     `json:"avatar_listen,omitempty"`
	AvatarListenModels []string `json:"avatar_listen_models,omitempty"`

	// DataDir is the extension's own data directory (PERSONA_EXTENSION_DATA, which the host makes for it), where it
	// keeps what the avatar service last declared across restarts (avatar_controls_kept.go); "" keeps nothing.
	DataDir string `json:"-"`
	// Setup is what is missing before a conversation can start when no upstream is usable (SetupURLAndKey, SetupKey,
	// SetupURL, SetupPipelineSTT, SetupPipelineTTS, SetupPipelineSTTAndTTS); "" when one is. The plugin runs either way.
	Setup string `json:"-"`
	// Warnings are settings that were not taken (WarnFormIDTaken, WarnFormNoKey, WarnDefaultUnknown, WarnArchiveDir,
	// WarnSTTURL, WarnSTTModel, WarnPipelineNoSTT, WarnPipelineNoTTS, WarnTTSURL, WarnTTSModel, WarnTTSDefaultVoice,
	// WarnTTSSampleRate, WarnChatHeaders, WarnChatExtra, and the avatar's WarnAvatar…).
	Warnings []string `json:"-"`

	stt    STTEndpoint
	tts    TTSEndpoint
	avatar AvatarEndpoint
}

// What a configuration without a usable upstream lacks (Config.Setup).
const (
	SetupURLAndKey         = "url_and_key"          // the form has neither the service's address nor its key
	SetupKey               = "key"                  // the form has the address, not its key
	SetupURL               = "url"                  // the form has a key (or pipeline dialect) but no address
	SetupPipelineSTT       = "pipeline_stt"         // pipeline dialect needs stt_url
	SetupPipelineTTS       = "pipeline_tts"         // pipeline dialect needs tts_url
	SetupPipelineSTTAndTTS = "pipeline_stt_and_tts" // pipeline dialect needs both stt_url and tts_url
)

// Settings that were not taken (Config.Warnings).
const (
	WarnFormIDTaken    = "form_id_taken"   // hub.json has an upstream of id custom: the form's is left out
	WarnFormNoKey      = "form_no_key"     // the form has an address without its key while hub.json's upstreams serve
	WarnDefaultUnknown = "default_unknown" // hub.json's default names no upstream: the first upstream's default instead
	WarnArchiveDir     = "archive_dir"     // archive_dir is neither ~/… nor absolute: calls are not archived
	WarnSTTURL         = "stt_url"         // stt_url is not a valid http(s) URL: pipeline STT is disabled
	WarnSTTModel       = "stt_model"       // stt_model is malformed: "whisper-1" is used instead
	WarnSTTFormat      = "stt_format"      // stt_format is not openai or deepseek: openai is used instead
	WarnPipelineNoSTT  = "pipeline_no_stt" // pipeline dialect lacks a valid stt_url
	WarnPipelineNoTTS  = "pipeline_no_tts" // pipeline dialect lacks a valid tts_url
	WarnChatHeaders    = "chat_headers"    // chat_headers has a reserved or invalid header: ignored
	WarnChatExtra      = "chat_extra"      // chat_extra is not a JSON object: ignored
)

// FormProvider is the id of the settings form's upstream: its models are "custom/<model>".
const FormProvider = "custom"

// GatewayProvider is the id of the upstream derived from a quota gateway extension's settings when configured with an API key.
const GatewayProvider = "gateway"

// Form is the built-in extension's settings form (its manifest's configuration, extmgr/voice_extension.go): one upstream
// and how the model talks; the upstream's key is the extension's secret "key".
type Form struct {
	URL          string   `json:"url"`
	Name         string   `json:"name"`
	Dialect      string   `json:"dialect"`
	Models       []string `json:"models"`
	DefaultModel string   `json:"default_model"`
	InputRate    int      `json:"input_rate"`
	Owner        string   `json:"owner"`
	Notes        string   `json:"notes"`
	// ArchiveMachine, ArchiveDir: Config's (archive.go).
	ArchiveMachine string `json:"archive_machine"`
	ArchiveDir     string `json:"archive_dir"`
	// STT endpoint settings for DialectPipeline (#32085).
	STTURL    string `json:"stt_url"`
	STTModel  string `json:"stt_model"`
	STTFormat string `json:"stt_format"`
	// Streaming TTS endpoint settings (#17843, tts_config.go).
	TTSURL          string `json:"tts_url"`
	TTSModel        string `json:"tts_model"`
	TTSFormat       string `json:"tts_format"`
	TTSDefaultVoice string `json:"tts_default_voice"`
	TTSSampleRate   int    `json:"tts_sample_rate"`
	TTSSendLanguage *bool  `json:"tts_send_language,omitempty"`
	// The avatar stage's settings (#29340, avatar_config.go).
	AvatarURL     string `json:"avatar_url"`
	AvatarDialect string `json:"avatar_dialect"`
	AvatarID      string `json:"avatar_id"`
	AvatarRoomURL string `json:"avatar_room_url"`
	AvatarVideo   string `json:"avatar_video"`
	// Hybrid listening's switch and its verified models (#33626, avatar_listen.go).
	AvatarListen       bool     `json:"avatar_listen"`
	AvatarListenModels []string `json:"avatar_listen_models"`
}

// Sources are where the built-in extension's settings come from (docs/assistant/voice.md "How the extension receives config").
type Sources struct {
	// Form is the settings form (PERSONA_EXTENSION_CONFIG), Key, STTKey and TTSKey its secrets (PERSONA_EXTENSION_SECRETS).
	Form   json.RawMessage
	Key    string
	STTKey string
	TTSKey string
	// The avatar's secrets (#29340): the service's key and the room's API key and secret.
	AvatarKey, AvatarRoomAPIKey, AvatarRoomAPISecret string
	// HubJSON is the config of the hub.json entry the hub took over (PERSONA_VOICE_HUB_CONFIG): providers, default,
	// owner, notes, archive, and TTS settings (never secrets).
	HubJSON json.RawMessage
	// Gateway is an upstream provider derived from a quota gateway extension's settings
	// (PERSONA_VOICE_GATEWAY_CONFIG) when the extension has a gateway_url and an API key.
	Gateway json.RawMessage
	// Volc is the upstream the Volcengine Speech extension's key gives (PERSONA_VOICE_VOLC_CONFIG, VolcProvider).
	Volc json.RawMessage
	// DeepSeek is the upstream the DeepSeek Speech extension's settings and key give
	// (PERSONA_VOICE_DEEPSEEK_CONFIG, DeepSeekProviderFromConfig).
	DeepSeek json.RawMessage
}

// Merge makes one configuration of the sources: hub.json's upstreams first, then the form's (id custom) once it has
// an address and a key; the form's owner and notes over hub.json's. A form holding providers is the old format (a
// plugin run by hand, or hub.json's config given as the plugin's own): taken whole. No usable upstream is not an
// error: Setup says what is missing.
func Merge(s Sources) (Config, error) {
	var c Config
	form := bytes.TrimSpace(s.Form)
	if len(form) > 0 {
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(form, &keys); err != nil {
			return Config{}, fmt.Errorf("config: %w", err)
		}
		if _, old := keys["providers"]; old {
			if err := json.Unmarshal(form, &c); err != nil {
				return Config{}, fmt.Errorf("config: %w", err)
			}
			if strings.TrimSpace(c.STTURL) != "" {
				c.STTKey = strings.TrimSpace(s.STTKey)
			}
			if strings.TrimSpace(c.TTSURL) != "" {
				c.TTSKey = strings.TrimSpace(s.TTSKey)
			}
			c.AvatarKey, c.AvatarRoomAPIKey, c.AvatarRoomAPISecret = s.AvatarKey, s.AvatarRoomAPIKey, s.AvatarRoomAPISecret
			return c, c.validate()
		}
	}
	if raw := bytes.TrimSpace(s.HubJSON); len(raw) > 0 {
		if err := json.Unmarshal(raw, &c); err != nil {
			return Config{}, fmt.Errorf("hub.json config: %w", err)
		}
		if err := c.validateProviders(); err != nil {
			return Config{}, fmt.Errorf("hub.json %w", err)
		}
	}
	var f Form
	if len(form) > 0 {
		if err := json.Unmarshal(form, &f); err != nil {
			return Config{}, fmt.Errorf("config: %w", err)
		}
	}
	c.Owner, c.Notes = firstNonEmpty(f.Owner, c.Owner), firstNonEmpty(f.Notes, c.Notes)
	c.ArchiveMachine, c.ArchiveDir = firstNonEmpty(strings.TrimSpace(f.ArchiveMachine), c.ArchiveMachine), firstNonEmpty(strings.TrimSpace(f.ArchiveDir), c.ArchiveDir)
	if err := c.validateArchive(); err != nil {
		return Config{}, err
	}
	formSTTURL := strings.TrimSpace(f.STTURL)
	c.STTURL = firstNonEmpty(formSTTURL, strings.TrimSpace(c.STTURL))
	c.STTModel = firstNonEmpty(strings.TrimSpace(f.STTModel), strings.TrimSpace(c.STTModel))
	c.STTFormat = firstNonEmpty(strings.TrimSpace(f.STTFormat), strings.TrimSpace(c.STTFormat))
	// The stt_key secret is bound to the settings form's stt_url origin; only attach it when the form supplies stt_url.
	if formSTTURL != "" {
		c.STTKey = strings.TrimSpace(s.STTKey)
	}
	c.validateSTT()
	formTTSURL := strings.TrimSpace(f.TTSURL)
	c.TTSURL = firstNonEmpty(formTTSURL, strings.TrimSpace(c.TTSURL))
	c.TTSModel = firstNonEmpty(strings.TrimSpace(f.TTSModel), strings.TrimSpace(c.TTSModel))
	c.TTSFormat = firstNonEmpty(strings.TrimSpace(f.TTSFormat), strings.TrimSpace(c.TTSFormat))
	c.TTSDefaultVoice = firstNonEmpty(strings.TrimSpace(f.TTSDefaultVoice), strings.TrimSpace(c.TTSDefaultVoice))
	if f.TTSSampleRate != 0 {
		c.TTSSampleRate = f.TTSSampleRate
	}
	if f.TTSSendLanguage != nil {
		v := *f.TTSSendLanguage
		c.TTSSendLanguage = &v
	}
	// The tts_key secret is bound to the settings form's tts_url origin; only attach it when the form supplies tts_url.
	if formTTSURL != "" {
		c.TTSKey = strings.TrimSpace(s.TTSKey)
	}
	c.validateTTS()
	// The avatar is the form's only: its secrets are the extension's, and nothing of it comes from hub.json.
	c.AvatarURL, c.AvatarDialect, c.AvatarID, c.AvatarRoomURL, c.AvatarVideo = f.AvatarURL, f.AvatarDialect, f.AvatarID, f.AvatarRoomURL, f.AvatarVideo
	c.AvatarKey, c.AvatarRoomAPIKey, c.AvatarRoomAPISecret = s.AvatarKey, s.AvatarRoomAPIKey, s.AvatarRoomAPISecret
	c.AvatarListen, c.AvatarListenModels = f.AvatarListen, f.AvatarListenModels
	c.validateAvatar()
	c.attachPipelineEndpoints()
	fromHubJSON := len(c.Providers) > 0
	var pipelineMissingSTT, pipelineMissingTTS bool
	switch {
	case f.URL == "":
	case slices.ContainsFunc(c.Providers, func(p Provider) bool { return p.ID == FormProvider }):
		c.Warnings = append(c.Warnings, WarnFormIDTaken)
	case s.Key == "" && !allowsKeylessForm(f.Dialect, f.URL):
		if fromHubJSON {
			c.Warnings = append(c.Warnings, WarnFormNoKey)
		}
	default:
		p := Provider{ID: FormProvider, Name: f.Name, URL: f.URL, Dialect: f.Dialect, Key: s.Key, Models: f.Models,
			DefaultModel: f.DefaultModel, InputRate: f.InputRate}
		if f.Dialect == DialectPipeline && c.HasSTT() {
			stt := c.STT()
			p.STTURL, p.STTModel, p.STTFormat, p.STTKey = stt.URL(), stt.Model(), stt.Format(), stt.Key()
		}
		if err := p.validate(); err != nil {
			return Config{}, fmt.Errorf("settings form: %w", err)
		}
		if p.Dialect == DialectPipeline && (!c.HasSTT() || !c.HasTTS()) {
			pipelineMissingSTT = !c.HasSTT()
			pipelineMissingTTS = !c.HasTTS()
		} else {
			c.Providers = append(c.Providers, p)
		}
	}
	for _, given := range []struct {
		what string
		raw  json.RawMessage
	}{{"gateway", s.Gateway}, {"volc", s.Volc}} {
		raw := bytes.TrimSpace(given.raw)
		if len(raw) == 0 {
			continue
		}
		var up Provider
		if err := json.Unmarshal(raw, &up); err != nil {
			return Config{}, fmt.Errorf("%s config: %w", given.what, err)
		}
		if err := up.validate(); err != nil {
			return Config{}, fmt.Errorf("%s %w", given.what, err)
		}
		if !slices.ContainsFunc(c.Providers, func(p Provider) bool { return p.ID == up.ID }) {
			c.Providers = append(c.Providers, up)
		}
	}
	if raw := bytes.TrimSpace(s.DeepSeek); len(raw) > 0 {
		up, err := DeepSeekProviderFromConfig(raw)
		if err != nil {
			return Config{}, fmt.Errorf("deepseek %w", err)
		}
		if !slices.ContainsFunc(c.Providers, func(p Provider) bool { return p.ID == up.ID }) {
			if up.chatHeadersDropped && !slices.Contains(c.Warnings, WarnChatHeaders) {
				c.Warnings = append(c.Warnings, WarnChatHeaders)
			}
			c.Providers = append(c.Providers, up)
		}
	}
	if len(c.Providers) > 0 {
		if pipelineMissingSTT && !slices.Contains(c.Warnings, WarnPipelineNoSTT) {
			c.Warnings = append(c.Warnings, WarnPipelineNoSTT)
		}
		if pipelineMissingTTS && !slices.Contains(c.Warnings, WarnPipelineNoTTS) {
			c.Warnings = append(c.Warnings, WarnPipelineNoTTS)
		}
	}
	if c.Default != "" {
		if id, _, ok := splitModel(c.Default); !ok || !slices.ContainsFunc(c.Providers, func(p Provider) bool { return p.ID == id }) {
			c.Default = ""
			if len(c.Providers) > 0 {
				c.Warnings = append(c.Warnings, WarnDefaultUnknown)
			}
		}
	}
	if len(c.Providers) == 0 {
		switch {
		case pipelineMissingSTT && pipelineMissingTTS:
			c.Setup = SetupPipelineSTTAndTTS
		case pipelineMissingSTT:
			c.Setup = SetupPipelineSTT
		case pipelineMissingTTS:
			c.Setup = SetupPipelineTTS
		case f.URL == "" && (s.Key != "" || f.Dialect == DialectPipeline):
			c.Setup = SetupURL
		case f.URL != "":
			c.Setup = SetupKey
		default:
			c.Setup = SetupURLAndKey
		}
	}
	return c, nil
}

// Provider is one upstream realtime service.
type Provider struct {
	ID      string `json:"id"`             // a-z0-9_-, the prefix of its model ids
	Name    string `json:"name,omitempty"` // shown after the model's name when there are several providers
	URL     string `json:"url"`            // the session socket: wss://<host>/v1/live
	Dialect string `json:"dialect,omitempty"`
	// The credential, sent as Authorization: Bearer: Key itself, the first line of KeyFile, or what KeyCommand (sh -c)
	// prints. A command is run again for every conversation, so a credential renewed elsewhere is picked up.
	Key        string `json:"key,omitempty"`
	KeyFile    string `json:"key_file,omitempty"`
	KeyCommand string `json:"key_command,omitempty"`
	// SSH dials the service through that machine (`ssh -W host:port <ssh>`): for a hub machine that cannot reach it.
	// TLS still runs end to end from here.
	SSH string `json:"ssh,omitempty"`
	// Models offered; empty lists the service's own (live: GET <url>/models) or the dialect's default.
	Models       []string `json:"models,omitempty"`
	DefaultModel string   `json:"default_model,omitempty"`
	// Tools (live dialect): declare Persona's function tools in session.start. Some services hand work over only
	// through a declared function (docs/lessons/voice.md "Other behavior"); the public GPT-Live API refuses
	// session.tools, and without them the model's client delegations go to the Persona main conversation, as with the
	// codex dialect. Unset (the settings form's upstream, #1420) is auto: declared, and a service that refuses them as
	// it starts the session gets the session again without them, which the plugin then remembers for that provider.
	// true or false (hub.json) decides it, with no fallback.
	Tools *bool `json:"tools,omitempty"`
	// InputRate is the microphone's sample rate (16000 or 24000); 0 is the dialect's (live 16000, codex 24000).
	InputRate int `json:"input_rate,omitempty"`
	// STTURL, STTModel, STTFormat and STTKey (secret only) configure the transcription endpoint for DialectPipeline.
	STTURL    string `json:"stt_url,omitempty"`
	STTModel  string `json:"stt_model,omitempty"`
	STTFormat string `json:"stt_format,omitempty"`
	STTKey    string `json:"-"`

	// TTSURL, TTSModel, TTSFormat, TTSDefaultVoice and TTSSampleRate configure this provider's own streaming TTS
	// endpoint (docs/assistant/voice.md "Streaming TTS"); its requests carry the provider's own credential (Key,
	// KeyFile or KeyCommand, resolved for each call as for its upstream). An empty TTSURL falls back to the global TTS
	// settings unless ExternalTTS is false: the upstream then speaks with its own audio (Volcengine) and the global
	// external TTS does not replace it.
	TTSURL          string `json:"tts_url,omitempty"`
	TTSModel        string `json:"tts_model,omitempty"`
	TTSFormat       string `json:"tts_format,omitempty"`
	TTSDefaultVoice string `json:"tts_default_voice,omitempty"`
	TTSSampleRate   int    `json:"tts_sample_rate,omitempty"`
	ExternalTTS     *bool  `json:"external_tts,omitempty"`

	// ChatHeaders are extra HTTP headers sent on DialectPipeline Chat Completions requests; Authorization, Content-Type
	// and Accept are never overridden. ChatExtra is a JSON object whose top-level fields are merged into each chat
	// request body; model, messages, stream and tools are never overridden.
	ChatHeaders map[string]string `json:"chat_headers,omitempty"`
	ChatExtra   json.RawMessage   `json:"chat_extra,omitempty"`

	// ttsCredential is the Bearer credential for this provider's own streaming TTS when it differs from the upstream's
	// credential (Key, KeyFile or KeyCommand): code sets it for the DeepSeek Speech upstream, whose STT and TTS use
	// the main DeepSeek key even when chat_key names another chat key. Never read from or written to JSON.
	ttsCredential string

	// chatHeadersDropped records that decoded chat_headers held a non-string, null or empty entry, so validation
	// warns.
	chatHeadersDropped bool
}

// UnmarshalJSON decodes a provider, reading chat_headers leniently: an entry whose value is not a JSON string, is
// null, or is empty is dropped and validation records WarnChatHeaders, instead of a decode error stopping the
// extension.
func (p *Provider) UnmarshalJSON(data []byte) error {
	type plain Provider
	raw := struct {
		*plain
		ChatHeaders json.RawMessage `json:"chat_headers"`
	}{plain: (*plain)(p)}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	p.ChatHeaders, p.chatHeadersDropped = nil, false
	if trimmed := bytes.TrimSpace(raw.ChatHeaders); len(trimmed) == 0 || string(trimmed) == "null" {
		return nil
	}
	var entries map[string]json.RawMessage
	if err := json.Unmarshal(raw.ChatHeaders, &entries); err != nil || entries == nil {
		p.chatHeadersDropped = true
		return nil
	}
	p.ChatHeaders, p.chatHeadersDropped = lenientChatHeaders(entries)
	return nil
}

// lenientChatHeaders reads chat_headers entries one by one: an entry whose value is not a JSON string, is null or is
// empty is dropped and reported, while the other entries are kept.
func lenientChatHeaders(entries map[string]json.RawMessage) (map[string]string, bool) {
	headers := make(map[string]string, len(entries))
	dropped := false
	for k, v := range entries {
		var s string
		if string(bytes.TrimSpace(v)) == "null" || json.Unmarshal(v, &s) != nil || s == "" {
			dropped = true
			continue
		}
		headers[k] = s
	}
	if len(headers) == 0 {
		return nil, dropped
	}
	return headers, dropped
}

var (
	providerIDPattern = lazyre.New(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	modelPattern      = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
	voicePattern      = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
)

// LoadConfig reads the settings the hub hands the plugin (docs/assistant/voice.md "How the extension receives config"): the settings form in
// PERSONA_EXTENSION_CONFIG, its key in PERSONA_EXTENSION_SECRETS, the config of the hub.json entry the hub took over
// in PERSONA_VOICE_HUB_CONFIG. The former PERSONA_PLUGIN_* names are read too.
func LoadConfig() (Config, error) {
	var secrets map[string]string
	if raw := strings.TrimSpace(extensionEnv("SECRETS")); raw != "" {
		if err := json.Unmarshal([]byte(raw), &secrets); err != nil {
			return Config{}, errors.New("PERSONA_EXTENSION_SECRETS is not a JSON object of strings")
		}
	}
	cfg, err := Merge(Sources{Form: json.RawMessage(extensionEnv("CONFIG")), Key: secrets["key"], STTKey: secrets["stt_key"], TTSKey: secrets["tts_key"],
		AvatarKey: secrets["avatar_key"], AvatarRoomAPIKey: secrets["avatar_room_api_key"],
		AvatarRoomAPISecret: secrets["avatar_room_api_secret"],
		HubJSON:             json.RawMessage(identity.Getenv("PERSONA_VOICE_HUB_CONFIG")),
		Gateway:             json.RawMessage(identity.Getenv("PERSONA_VOICE_GATEWAY_CONFIG")),
		Volc:                json.RawMessage(identity.Getenv("PERSONA_VOICE_VOLC_CONFIG")),
		DeepSeek:            json.RawMessage(identity.Getenv("PERSONA_VOICE_DEEPSEEK_CONFIG"))})
	cfg.DataDir = extensionEnv("DATA")
	return cfg, err
}

// isLoopbackHost reports whether h is a loopback host on this machine (127.0.0.1, localhost or ::1).
func isLoopbackHost(h string) bool {
	switch strings.ToLower(strings.TrimSuffix(strings.Trim(strings.TrimSpace(h), "[]"), ".")) {
	case "127.0.0.1", "localhost", "::1":
		return true
	}
	return false
}

// GatewayLiveURL converts a quota gateway_url (https:// or loopback http://127.0.0.1 / localhost / [::1])
// into its /v1/live WebSocket URL. Returns "", false for invalid or non-loopback http:// URLs.
func GatewayLiveURL(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.Hostname() == "" || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	var scheme string
	switch strings.ToLower(u.Scheme) {
	case "https":
		scheme = "wss"
	case "http":
		if !isLoopbackHost(u.Hostname()) {
			return "", false
		}
		scheme = "ws"
	default:
		return "", false
	}
	basePath := strings.TrimRight(u.Path, "/")
	for _, suffix := range []string{"/openai/v1", "/backend-api/codex", "/v1"} {
		if strings.HasSuffix(basePath, suffix) {
			basePath = strings.TrimSuffix(basePath, suffix)
			break
		}
	}
	return scheme + "://" + u.Host + basePath + "/v1/live", true
}

// GatewayProviderFromConfig builds a voice Provider from a quota gateway extension's configuration and gateway_key when
// gateway_url is valid and key_kind is "api" (management keys cannot authenticate model/realtime routes).
func GatewayProviderFromConfig(config json.RawMessage, name, key string) (Provider, bool) {
	key = strings.TrimSpace(key)
	if key == "" {
		return Provider{}, false
	}
	var c struct {
		URL  string `json:"gateway_url"`
		Kind string `json:"key_kind"`
	}
	if err := json.Unmarshal(config, &c); err != nil || c.Kind != "api" {
		return Provider{}, false
	}
	liveURL, ok := GatewayLiveURL(c.URL)
	if !ok {
		return Provider{}, false
	}
	if name = strings.TrimSpace(name); name == "" {
		name = "Gateway"
	}
	return Provider{
		ID:           GatewayProvider,
		Name:         name,
		URL:          liveURL,
		Dialect:      DialectCodex,
		Key:          key,
		Models:       []string{"gpt-live-1-codex"},
		DefaultModel: "gpt-live-1-codex",
		InputRate:    24000,
	}, true
}

// extensionEnv is PERSONA_EXTENSION_<name>, else its former PERSONA_PLUGIN_<name> name.
func extensionEnv(name string) string {
	if v, ok := identity.LookupEnv("PERSONA_EXTENSION_" + name); ok {
		return v
	}
	return identity.Getenv("PERSONA_PLUGIN_" + name)
}

// validate holds a whole configuration (the old format) to having an upstream, each of them sound.
func (c *Config) validate() error {
	if len(c.Providers) == 0 {
		return errors.New("config: no providers")
	}
	if err := c.validateArchive(); err != nil {
		return err
	}
	c.validateSTT()
	c.validateTTS()
	c.validateAvatar()
	if err := c.validateProviders(); err != nil {
		return err
	}
	c.attachPipelineEndpoints()
	return nil
}

// attachPipelineEndpoints inherits top-level STT settings onto DialectPipeline providers that do not declare their own
// stt_url, and records warnings when a configured pipeline provider lacks STT or streaming TTS.
func (c *Config) attachPipelineEndpoints() {
	var missingSTT, missingTTS bool
	for i := range c.Providers {
		p := &c.Providers[i]
		if p.Dialect != DialectPipeline {
			continue
		}
		if p.STTURL == "" && c.HasSTT() {
			stt := c.STT()
			p.STTURL = stt.URL()
			if p.STTModel == "" {
				p.STTModel = stt.Model()
			}
			p.STTFormat = stt.Format()
			p.STTKey = stt.Key()
		}
		if p.STTURL == "" {
			missingSTT = true
		}
		if p.TTSURL == "" && !c.HasTTS() && (p.ExternalTTS == nil || *p.ExternalTTS) {
			missingTTS = true
		}
	}
	if missingSTT && !slices.Contains(c.Warnings, WarnPipelineNoSTT) {
		c.Warnings = append(c.Warnings, WarnPipelineNoSTT)
	}
	if missingTTS && !slices.Contains(c.Warnings, WarnPipelineNoTTS) {
		c.Warnings = append(c.Warnings, WarnPipelineNoTTS)
	}
}

// cleanArchiveDir normalizes a non-empty archive_dir (~, ~/…, or /…) for remote file writes.
// It returns "", false when d is relative or contains any ".." path segment.
func cleanArchiveDir(d string) (string, bool) {
	d = strings.TrimSpace(d)
	var root, rest string
	switch {
	case d == "~":
		return "~", true
	case strings.HasPrefix(d, "~/"):
		root, rest = "~", d[2:]
	case strings.HasPrefix(d, "/"):
		root, rest = "/", d[1:]
	default:
		return "", false
	}
	var parts []string
	for _, seg := range strings.Split(rest, "/") {
		switch seg {
		case "", ".":
			continue
		case "..":
			return "", false
		default:
			parts = append(parts, seg)
		}
	}
	if len(parts) == 0 {
		return root, true
	}
	if root == "/" {
		return "/" + strings.Join(parts, "/"), true
	}
	return "~/" + strings.Join(parts, "/"), true
}

// validateArchive: the archive's folder is in the home (~ or ~/…) or absolute, with no ".." segments, as the
// computer's file writes take it; any other turns the archive off (WarnArchiveDir) and leaves the rest of the
// configuration as it is.
func (c *Config) validateArchive() error {
	c.ArchiveMachine, c.ArchiveDir = strings.TrimSpace(c.ArchiveMachine), strings.TrimSpace(c.ArchiveDir)
	if c.ArchiveDir == "" {
		return nil
	}
	clean, ok := cleanArchiveDir(c.ArchiveDir)
	if !ok {
		c.ArchiveMachine, c.ArchiveDir = "", ""
		c.Warnings = append(c.Warnings, WarnArchiveDir)
		return nil
	}
	c.ArchiveDir = clean
	return nil
}

// validateProviders checks each upstream and that no two share an id.
func (c *Config) validateProviders() error {
	seen := map[string]bool{}
	for i := range c.Providers {
		p := &c.Providers[i]
		if _, ok := normalizeSpeechFormat(p.STTFormat); !ok {
			c.Warnings = append(c.Warnings, WarnSTTFormat)
		}
		if _, ok := normalizeSpeechFormat(p.TTSFormat); !ok {
			c.Warnings = append(c.Warnings, WarnTTSFormat)
		}
		c.validateProviderChat(p)
		if err := p.validate(); err != nil {
			return err
		}
		if seen[p.ID] {
			return fmt.Errorf("config: provider %s twice", p.ID)
		}
		seen[p.ID] = true
	}
	return nil
}

// validateProviderChat drops reserved or malformed chat_headers and a chat_extra that is not a JSON object, recording
// a warning when anything was left out.
func (c *Config) validateProviderChat(p *Provider) {
	if p.chatHeadersDropped || len(p.ChatHeaders) > 0 {
		clean := make(map[string]string, len(p.ChatHeaders))
		skipped := p.chatHeadersDropped
		for k, v := range p.ChatHeaders {
			if reservedChatHeader(k) || !validHeaderName(k) || !validHeaderValue(v) {
				skipped = true
				continue
			}
			clean[k] = v
		}
		if len(clean) == 0 {
			p.ChatHeaders = nil
		} else {
			p.ChatHeaders = clean
		}
		p.chatHeadersDropped = skipped
		if skipped && !slices.Contains(c.Warnings, WarnChatHeaders) {
			c.Warnings = append(c.Warnings, WarnChatHeaders)
		}
	}
	if raw := bytes.TrimSpace(p.ChatExtra); len(raw) > 0 {
		if string(raw) == "null" {
			p.ChatExtra = nil
			return
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
			p.ChatExtra = nil
			if !slices.Contains(c.Warnings, WarnChatExtra) {
				c.Warnings = append(c.Warnings, WarnChatExtra)
			}
			return
		}
		p.ChatExtra = append(json.RawMessage(nil), raw...)
	}
}

// reservedChatHeader reports whether k is a header the pipeline sets itself and chat_headers may not override.
func reservedChatHeader(k string) bool {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "authorization", "content-type", "accept":
		return true
	}
	return false
}

// validHeaderName reports whether s is a non-empty HTTP header field name (RFC 7230 token).
func validHeaderName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			continue
		}
		if strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c)) {
			continue
		}
		return false
	}
	return true
}

// validHeaderValue reports whether s has no character an HTTP header value cannot carry.
func validHeaderValue(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == 0x7f || (c < 0x20 && c != '\t') {
			return false
		}
	}
	return true
}

// validate checks one upstream and fills in its dialect.
func (p *Provider) validate() error {
	if !providerIDPattern.MatchString(p.ID) {
		return fmt.Errorf("config: provider id %q: a-z0-9_-, at most 32", p.ID)
	}
	if p.Dialect == "" {
		if u, err := url.Parse(p.URL); err == nil && strings.HasSuffix(strings.TrimRight(u.Path, "/"), "/realtime") {
			p.Dialect = DialectRealtime
		} else {
			p.Dialect = DialectLive
		}
	}
	if p.Dialect != DialectLive && p.Dialect != DialectCodex && p.Dialect != DialectRealtime && p.Dialect != DialectFake && p.Dialect != DialectVolc && p.Dialect != DialectPipeline {
		return fmt.Errorf("config: provider %s: dialect %q (live, codex, realtime, volc, pipeline or fake)", p.ID, p.Dialect)
	}
	switch p.Dialect {
	case DialectFake:
		if p.URL != "" || p.SSH != "" {
			return fmt.Errorf("config: provider %s: the fake dialect connects nowhere (no url, no ssh)", p.ID)
		}
	case DialectPipeline:
		chatURL, _, ok := DerivePipelineChatURL(p.URL)
		if !ok {
			return fmt.Errorf("config: provider %s: url must be http:// or https://", p.ID)
		}
		p.URL = chatURL
		p.STTFormat, _ = normalizeSpeechFormat(p.STTFormat)
		if p.STTURL != "" {
			sttURL, ok := deriveSTTURL(p.STTURL, p.STTFormat)
			if !ok {
				return fmt.Errorf("config: provider %s: stt_url must be http:// or https://", p.ID)
			}
			p.STTURL = sttURL
		}
		if p.STTModel != "" && !validTTSModel(p.STTModel) {
			return fmt.Errorf("config: provider %s: stt_model %q", p.ID, p.STTModel)
		}
	default:
		if !strings.HasPrefix(p.URL, "wss://") && !strings.HasPrefix(p.URL, "ws://") {
			return fmt.Errorf("config: provider %s: url must be ws:// or wss://", p.ID)
		}
	}
	if p.SSH != "" {
		if err := validateSSHTarget(p.SSH); err != nil {
			return fmt.Errorf("config: provider %s: %w", p.ID, err)
		}
	}
	if p.TTSFormat != "" {
		p.TTSFormat, _ = normalizeSpeechFormat(p.TTSFormat)
	}
	if p.TTSURL != "" {
		if _, _, ok := deriveTTSURLs(p.TTSURL, p.TTSFormat); !ok {
			return fmt.Errorf("config: provider %s: tts_url must be http:// or https://", p.ID)
		}
	}
	if p.TTSModel != "" && !validTTSModel(p.TTSModel) {
		return fmt.Errorf("config: provider %s: tts_model %q", p.ID, p.TTSModel)
	}
	if p.TTSDefaultVoice != "" && !voicePattern.MatchString(p.TTSDefaultVoice) {
		return fmt.Errorf("config: provider %s: tts_default_voice %q", p.ID, p.TTSDefaultVoice)
	}
	if p.TTSSampleRate != 0 && (p.TTSSampleRate < TTSSampleRateMin || p.TTSSampleRate > TTSSampleRateMax) {
		return fmt.Errorf("config: provider %s: tts_sample_rate %d", p.ID, p.TTSSampleRate)
	}
	if p.InputRate != 0 && p.InputRate != 16000 && p.InputRate != 24000 {
		return fmt.Errorf("config: provider %s: input_rate is 16000 or 24000", p.ID)
	}
	for _, m := range append(slices.Clone(p.Models), p.DefaultModel) {
		if m != "" && !modelPattern.MatchString(m) {
			return fmt.Errorf("config: provider %s: model %q", p.ID, m)
		}
	}
	return nil
}

func (p *Provider) name() string {
	if p.Name != "" {
		return p.Name
	}
	return p.ID
}

// toolsMode is whether the provider's sessions declare Persona's function tools, and whether that is auto (Tools
// unset): only then does a session the service refuses them on start again without them (connect).
func (p *Provider) toolsMode() (declare, auto bool) {
	switch {
	case p.Dialect != DialectLive && p.Dialect != DialectRealtime && p.Dialect != DialectVolc && p.Dialect != DialectPipeline:
		return false, false
	case p.Tools == nil:
		return true, true
	}
	return *p.Tools, false
}

func (p *Provider) inputRate() int {
	switch {
	case p.InputRate != 0:
		return p.InputRate
	case p.Dialect == DialectCodex || p.Dialect == DialectRealtime:
		return 24000
	default:
		return 16000
	}
}

// defaultModel is the provider's own default: configured, else the first configured, else the dialect's.
func (p *Provider) defaultModel() string {
	switch {
	case p.DefaultModel != "":
		return p.DefaultModel
	case len(p.Models) > 0:
		return p.Models[0]
	case p.Dialect == DialectCodex:
		return "gpt-live-1-codex"
	case p.Dialect == DialectRealtime:
		return "gpt-realtime"
	case p.Dialect == DialectVolc:
		return volcModel
	case p.Dialect == DialectFake:
		return "fake"
	}
	return ""
}

// splitModel parses "<provider>/<model>".
func splitModel(id string) (provider, model string, ok bool) {
	provider, model, ok = strings.Cut(id, "/")
	return provider, model, ok && providerIDPattern.MatchString(provider) && modelPattern.MatchString(model)
}

func expandHome(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, rest)
	}
	return p
}
