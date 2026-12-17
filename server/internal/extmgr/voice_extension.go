package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/moduleswitch"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// The built-in voice extension, `personad voice` (docs/extensions/extensions.md "Built-in voice extension", docs/assistant/voice.md
// "Configurable GPT-Live upstream"): a built-in extension with a settings form and a secret key, so its realtime
// service can be set from the apps. hub.json's first entry of it is taken over under its own id (its upstreams stay,
// and come first); without one the extension is there, switched off, as "voice".
//
// The extension comes with its module (internal/modules/voice), which provides what the host needs of it through
// internal/builtinext; in a build without the module (persona_without_voice) there is no such extension, and a
// hub.json entry running `personad voice` stays an extension of hub.json's like any other.

// voiceExtensionID is its id when hub.json has no entry of it.
const voiceExtensionID = "voice"

// deepSeekSpeechID is the built-in DeepSeek Speech extension whose settings and key give the voice extension its
// DeepSeek pipeline upstream.
const deepSeekSpeechID = "deepseek-speech"

// voiceSecretKey is the secret holding the settings' upstream's key, sent to it as Authorization: Bearer.
const voiceSecretKey = "key"

// voiceSTTSecretKey is the optional secret holding the pipeline STT endpoint's key, sent only to stt_url as Authorization: Bearer.
const voiceSTTSecretKey = "stt_key"

// voiceTTSSecretKey is the optional secret holding the streaming TTS endpoint's key, sent only to tts_url as Authorization: Bearer.
// Neither key goes with its address: changing or clearing url, stt_url or tts_url keeps it until the owner clears it (#28946);
// with no address the key is unused.
const voiceTTSSecretKey = "tts_key"

// The avatar stage's secrets (#29340, docs/assistant/voice.md "Avatar"): the avatar service's optional key, sent only
// to avatar_url, and the LiveKit server's API key and secret, which only sign tokens on the hub's machine and are never
// sent anywhere.
const (
	voiceAvatarSecretKey       = "avatar_key"
	voiceAvatarRoomKeySecret   = "avatar_room_api_key"
	voiceAvatarRoomSecretValue = "avatar_room_api_secret"
)

// voiceAvatarSecrets are the avatar's secrets, in the order the settings page lists them.
var voiceAvatarSecrets = []string{voiceAvatarSecretKey, voiceAvatarRoomKeySecret, voiceAvatarRoomSecretValue}

// voiceBasePropertiesSchema are the settings form's upstream and archive fields (kept in order before the TTS
// fields) as the canonical English schema; voiceTranslations supplies zh-Hans/ja text. One upstream (models
// custom/<model>) and how the model talks. ssh, key_file, key_command, an explicit tools and more upstreams are
// hub.json's only: key_command runs a command on the hub's machine. The form's upstream declares the function tools
// on its own (the extension's Provider.Tools unset, #1420).
func voiceBasePropertiesSchema() string {
	ct := func(key string) string { return i18n.T(i18n.En, "hub-voice_extension.cfg_"+key) }
	q := jsonString
	return `"url": {"type": "string", "title": ` + q(ct("url_title")) + `, "description": ` + q(ct("url_description")) + `, "pattern": "^(?:wss?|https?)://[^/?#\\s]+"},` +
		`"name": {"type": "string", "title": ` + q(ct("name_title")) + `, "description": ` + q(ct("name_description")) + `, "default": "GPT-Live"},` +
		`"dialect": {"type": "string", "title": ` + q(ct("dialect_title")) + `, "oneOf": [{"const": "live", "title": ` + q(ct("dialect_choice_live")) + `}, {"const": "codex", "title": ` + q(ct("dialect_choice_codex")) + `}, {"const": "realtime", "title": ` + q(ct("dialect_choice_realtime")) + `}, {"const": "pipeline", "title": ` + q(ct("dialect_choice_pipeline")) + `}], "default": "live"},` +
		`"models": {"type": "array", "title": ` + q(ct("models_title")) + `, "description": ` + q(ct("models_description")) + `, "items": {"type": "string", "pattern": "^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$"}, "uniqueItems": true},` +
		`"default_model": {"type": "string", "title": ` + q(ct("default_model_title")) + `, "pattern": "^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$"},` +
		`"input_rate": {"type": "integer", "title": ` + q(ct("input_rate_title")) + `, "description": ` + q(ct("input_rate_description")) + `, "enum": [16000, 24000]},` +
		`"owner": {"type": "string", "title": ` + q(ct("owner_title")) + `},` +
		`"notes": {"type": "string", "title": ` + q(ct("notes_title")) + `},` +
		`"archive_machine": {"type": "string", "format": "machine", "title": ` + q(ct("archive_machine_title")) + `, "description": ` + q(ct("archive_machine_description")) + `},` +
		`"archive_dir": {"type": "string", "title": ` + q(ct("archive_dir_title")) + `, "description": ` + q(ct("archive_dir_description")) + `, "pattern": "^(~/|/)"}`
}

// voiceConfigSchema builds the built-in voice extension's settings form schema, appending the localized STT and TTS
// endpoint properties in fixed order (#17843, #32085).
func voiceConfigSchema() json.RawMessage {
	t := func(key string) string { return i18n.T(i18n.En, "hub-voice_extension.manifest_"+key) }
	type field = map[string]any
	sttURL, _ := json.Marshal(field{
		"type":        "string",
		"title":       t("stt_url_title"),
		"description": t("stt_url_description"),
		"pattern":     `^https?://[^/?#@\s]+(/[^?#\s]*)?$`,
	})
	sttModel, _ := json.Marshal(field{
		"type":        "string",
		"title":       t("stt_model_title"),
		"description": t("stt_model_description"),
		"maxLength":   128,
		"pattern":     `^\S+$`,
	})
	// No default: an empty field keeps the format hub.json sets (openai when neither sets one), so a schema
	// default would override a hub.json deepseek with openai (#34189 review).
	sttFormat, _ := json.Marshal(field{
		"type":        "string",
		"title":       t("stt_format_title"),
		"description": t("stt_format_description"),
		"enum":        []string{"openai", "deepseek"},
		"section":     "advanced",
	})
	ttsURL, _ := json.Marshal(field{
		"type":        "string",
		"title":       t("tts_url_title"),
		"description": t("tts_url_description"),
		"pattern":     `^https?://[^/?#@\s]+(/[^?#\s]*)?$`,
	})
	ttsModel, _ := json.Marshal(field{
		"type":        "string",
		"title":       t("tts_model_title"),
		"description": t("tts_model_description"),
		"maxLength":   128,
		"pattern":     `^\S+$`,
	})
	// No default, as stt_format.
	ttsFormat, _ := json.Marshal(field{
		"type":        "string",
		"title":       t("tts_format_title"),
		"description": t("tts_format_description"),
		"enum":        []string{"openai", "deepseek"},
		"section":     "advanced",
	})
	ttsDefaultVoice, _ := json.Marshal(field{
		"type":        "string",
		"title":       t("tts_default_voice_title"),
		"description": t("tts_default_voice_description"),
		"pattern":     `^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`,
	})
	ttsSampleRate, _ := json.Marshal(field{
		"type":        "integer",
		"title":       t("tts_sample_rate_title"),
		"description": t("tts_sample_rate_description"),
		"minimum":     8000,
		"maximum":     48000,
	})
	ttsSendLanguage, _ := json.Marshal(field{
		"type":        "boolean",
		"title":       t("tts_send_language_title"),
		"description": t("tts_send_language_description"),
		"default":     true,
	})
	return json.RawMessage(`{"type":"object","properties":{` + voiceBasePropertiesSchema() +
		`,"stt_url":` + string(sttURL) +
		`,"stt_model":` + string(sttModel) +
		`,"stt_format":` + string(sttFormat) +
		`,"tts_url":` + string(ttsURL) +
		`,"tts_model":` + string(ttsModel) +
		`,"tts_format":` + string(ttsFormat) +
		`,"tts_default_voice":` + string(ttsDefaultVoice) +
		`,"tts_sample_rate":` + string(ttsSampleRate) +
		`,"tts_send_language":` + string(ttsSendLanguage) +
		voiceAvatarPropertiesSchema() + `}}`)
}

// voiceAvatarPropertiesSchema are the avatar stage's form fields (#29340), after the TTS fields, as the canonical
// English schema (voiceTranslations has zh-Hans and ja). Each is optional: without avatar_url a call has no avatar.
func voiceAvatarPropertiesSchema() string {
	t := func(key string) string { return i18n.T(i18n.En, "hub-voice_extension.manifest_avatar_"+key) }
	type field = map[string]any
	out := ""
	for _, f := range []struct {
		name string
		spec field
	}{
		{"avatar_url", field{"type": "string", "title": t("url_title"), "description": t("url_description"),
			"pattern": `^https?://[^/?#@\s]+(/[^?#\s]*)?$`}},
		{"avatar_dialect", field{"type": "string", "title": t("dialect_title"), "description": t("dialect_description"),
			"oneOf": []field{{"const": "generic", "title": t("dialect_choice_generic")}}, "default": "generic"}},
		{"avatar_id", field{"type": "string", "title": t("id_title"), "description": t("id_description"),
			"pattern": `^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`}},
		{"avatar_room_url", field{"type": "string", "title": t("room_url_title"), "description": t("room_url_description"),
			"pattern": `^wss?://[^/?#@\s]+(/[^?#\s]*)?$`}},
		{"avatar_video", field{"type": "string", "title": t("video_title"), "description": t("video_description"),
			"pattern": `^[0-9]{3,4}(x[0-9]{3,4})?@[0-9]{1,2}$`}},
		// Hybrid listening (#33626): off by default, as it bills one more session by wall-clock time; only the models
		// listed as verified silent open it.
		{"avatar_listen", field{"type": "boolean", "title": t("listen_title"), "description": t("listen_description"), "default": false}},
		{"avatar_listen_models", field{"type": "array", "title": t("listen_models_title"), "description": t("listen_models_description"),
			"items": field{"type": "string", "pattern": `^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,159}$`}, "uniqueItems": true, "maxItems": 16}},
	} {
		b, _ := json.Marshal(f.spec)
		out += `,"` + f.name + `":` + string(b)
	}
	return out
}

// voiceTranslations translates the manifest's name and description and the localized manifest fields (TTS settings
// and tts_key) into zh-Hans and ja; English lives in voiceManifest itself. When the hub.json entry names the
// extension itself (an owner-chosen name), the caller clears the translated Name so that name wins in every
// language instead of being replaced by the localized default.
func voiceTranslations() extension.Translations {
	out := extension.Translations{}
	for _, l := range []i18n.Lang{i18n.ZhHans, i18n.Ja} {
		t := func(key string) string { return i18n.T(l, "hub-voice_extension.manifest_"+key) }
		ct := func(key string) string { return i18n.T(l, "hub-voice_extension.cfg_"+key) }
		out[l] = &extension.Translation{
			Name:        t("name"),
			Description: t("description"),
			Configuration: map[string]*extension.FieldText{
				"url":                  {Title: ct("url_title"), Description: ct("url_description")},
				"name":                 {Title: ct("name_title"), Description: ct("name_description")},
				"dialect":              {Title: ct("dialect_title"), Choices: map[string]string{"live": ct("dialect_choice_live"), "codex": ct("dialect_choice_codex"), "realtime": ct("dialect_choice_realtime"), "pipeline": ct("dialect_choice_pipeline")}},
				"models":               {Title: ct("models_title"), Description: ct("models_description")},
				"default_model":        {Title: ct("default_model_title")},
				"input_rate":           {Title: ct("input_rate_title"), Description: ct("input_rate_description")},
				"owner":                {Title: ct("owner_title")},
				"notes":                {Title: ct("notes_title")},
				"archive_machine":      {Title: ct("archive_machine_title"), Description: ct("archive_machine_description")},
				"archive_dir":          {Title: ct("archive_dir_title"), Description: ct("archive_dir_description")},
				"stt_url":              {Title: t("stt_url_title"), Description: t("stt_url_description")},
				"stt_model":            {Title: t("stt_model_title"), Description: t("stt_model_description")},
				"stt_format":           {Title: t("stt_format_title"), Description: t("stt_format_description")},
				"tts_url":              {Title: t("tts_url_title"), Description: t("tts_url_description")},
				"tts_model":            {Title: t("tts_model_title"), Description: t("tts_model_description")},
				"tts_format":           {Title: t("tts_format_title"), Description: t("tts_format_description")},
				"tts_default_voice":    {Title: t("tts_default_voice_title"), Description: t("tts_default_voice_description")},
				"tts_sample_rate":      {Title: t("tts_sample_rate_title"), Description: t("tts_sample_rate_description")},
				"tts_send_language":    {Title: t("tts_send_language_title"), Description: t("tts_send_language_description")},
				"avatar_url":           {Title: t("avatar_url_title"), Description: t("avatar_url_description")},
				"avatar_dialect":       {Title: t("avatar_dialect_title"), Description: t("avatar_dialect_description"), Choices: map[string]string{"generic": t("avatar_dialect_choice_generic")}},
				"avatar_id":            {Title: t("avatar_id_title"), Description: t("avatar_id_description")},
				"avatar_room_url":      {Title: t("avatar_room_url_title"), Description: t("avatar_room_url_description")},
				"avatar_video":         {Title: t("avatar_video_title"), Description: t("avatar_video_description")},
				"avatar_listen":        {Title: t("avatar_listen_title"), Description: t("avatar_listen_description")},
				"avatar_listen_models": {Title: t("avatar_listen_models_title"), Description: t("avatar_listen_models_description")},
			},
			Secrets: map[string]*extension.SecretText{
				voiceSecretKey:             {Title: "API Key", Description: ct("key_description")},
				voiceSTTSecretKey:          {Title: t("stt_key_title"), Description: t("stt_key_description")},
				voiceTTSSecretKey:          {Title: t("tts_key_title"), Description: t("tts_key_description")},
				voiceAvatarSecretKey:       {Title: t("avatar_key_title"), Description: t("avatar_key_description")},
				voiceAvatarRoomKeySecret:   {Title: t("avatar_room_api_key_title"), Description: t("avatar_room_api_key_description")},
				voiceAvatarRoomSecretValue: {Title: t("avatar_room_api_secret_title"), Description: t("avatar_room_api_secret_description")},
			},
		}
	}
	return out
}

// voiceManifest is the built-in voice extension under id. name is the hub.json entry's owner-chosen name when the
// entry has one; otherwise the manifest carries the English canonical default and voiceTranslations localizes it
// (zh-Hans keeps the original Chinese default). The voice contribution item keeps the same name the voice surfaces
// have always used (the Chinese default when no owner name is given).
func voiceManifest(h *Manager, voice builtinext.Voice, id, name string) *extension.Manifest {
	itemName := name
	if itemName == "" {
		itemName = "实时语音" // i18n-ignore: the voice contribution's own display name in the voice surfaces; the Integrations list name is localized via L10n
	}
	items, _ := json.Marshal([]extension.VoiceItem{{ID: id, Name: itemName}})
	// Meeting transcription on the hub (docs/assistant/meeting-minutes.md "The built-in adapter"), with the same
	// upstream and key: the manager dials it, never the apps.
	transcription, _ := json.Marshal([]extension.TranscriptionItem{{ID: voice.TranscriptionContribution, Name: "GPT-Live"}})
	t := func(key string) string { return i18n.T(i18n.En, "hub-voice_extension.manifest_"+key) }
	manifestName := name
	if manifestName == "" {
		manifestName = i18n.T(i18n.En, "hub-voice_extension.manifest_name")
	}
	return &extension.Manifest{ManifestVersion: extension.ManifestVersion, ID: id, Name: manifestName, Version: h.version,
		Description:      i18n.T(i18n.En, "hub-voice_extension.manifest_description"),
		Engines:          extension.Engines{ExtensionProtocol: extension.Protocol},
		Runtime:          &extension.Runtime{Command: extension.Command{Path: "personad"}, Args: []string{"voice"}, RPC: "none", HTTP: true},
		ActivationEvents: []string{extension.OnStartup}, Permissions: extension.Permissions{HubAPI: true},
		Contributes:   map[string]json.RawMessage{"voice": items, transcriptionPoint: transcription},
		Configuration: voiceConfigSchema(),
		Secrets: append([]extension.SecretSpec{
			{Name: voiceSecretKey, Title: "API Key", Description: i18n.T(i18n.En, "hub-voice_extension.cfg_key_description")},
			{Name: voiceSTTSecretKey, Title: t("stt_key_title"), Description: t("stt_key_description")},
			{Name: voiceTTSSecretKey, Title: t("tts_key_title"), Description: t("tts_key_description")},
		}, voiceAvatarSecretSpecs(t)...)}
}

// voiceAvatarSecretSpecs are the avatar's secrets as the manifest declares them (t: the English text of a key).
func voiceAvatarSecretSpecs(t func(string) string) []extension.SecretSpec {
	out := make([]extension.SecretSpec, 0, len(voiceAvatarSecrets))
	for _, name := range voiceAvatarSecrets {
		out = append(out, extension.SecretSpec{Name: name, Title: t(name + "_title"), Description: t(name + "_description")})
	}
	return out
}

// takesOverVoice says whether a hub.json entry runs `personad voice`: its first such entry becomes the built-in
// extension. Any other program (a node script) stays a hub.json extension.
func takesOverVoice(s moduleswitch.Set, c ExtensionConfig) bool {
	if _, ok := builtinext.VoiceExtension(s); !ok { // the module is not in this build
		return false
	}
	return (c.Kind == "" || c.Kind == "voice") && extension.IsBuiltinCommand(c.Command) && len(c.Args) > 0 && c.Args[0] == "voice"
}

// addVoiceExtension registers the built-in voice extension in reg (attachExtensions, before Load): under the id of the
// hub.json entry it takes over, on unless that entry says disabled (then always off); without one as "voice", off
// until the user turns it on, unless hub.json has a voice extension of its own (another program) or a package was
// installed under that id before (it keeps the id). The form's built-in hands its id over only to the official package
// the owner upgrades it to (builtinMarketUpgrade, #16264), and comes back on a rollback; any other package of the id
// is refused as any of the same id (Preview), so no other program is handed the key set here. hub.json's takeover
// never hands over: its id and upstreams are hub.json's.
func (h *Manager) addVoiceExtension(ctx context.Context, reg *extension.Registry, store extension.Store) {
	voice, ok := builtinext.VoiceExtension(h.modules())
	if !ok { // the module is not in this build
		return
	}
	ps := h.extensions
	c := ps.voice
	if c == nil {
		for _, p := range reg.List() {
			if p.Manifest.Kind() == "voice" || p.Record.ID == voiceExtensionID {
				return
			}
		}
		if store != nil {
			rows, err := store.Extensions(ctx)
			if err != nil { // fail closed: whether a package has the id is unknown
				h.logf("plugin %s: not registered: %v", voiceExtensionID, err)
				return
			}
			if slices.ContainsFunc(rows, func(r extension.Record) bool {
				return r.ID == voiceExtensionID && r.Source == extension.SourceInstalled && !r.BuiltinPredecessor
			}) {
				return // the package installed under this id before keeps it (Load)
			}
		}
		if err := reg.AddBuiltinTranslated(voiceManifest(h, voice, voiceExtensionID, ""), "", false, voiceTranslations()); err != nil {
			h.logf("plugin %s: %v", voiceExtensionID, err)
			return
		}
		// Its verified official package may take the same row (and give it back on a rollback), as for volc.
		reg.AllowBuiltinHandoff(voiceExtensionID)
		ps.voiceID = voiceExtensionID
		return
	}
	// On without a row (an upgraded hub's entry runs as it did); disabled holds it off without writing that to its row.
	ts := voiceTranslations()
	if strings.TrimSpace(c.Name) != "" {
		// The owner named this hub.json entry themselves: keep that name in every language instead of the localized default.
		for _, l := range []i18n.Lang{i18n.ZhHans, i18n.Ja} {
			if tr := ts[l]; tr != nil {
				tr.Name = ""
			}
		}
	}
	if err := reg.AddBuiltinTranslated(voiceManifest(h, voice, c.ID, c.Name), "", true, ts); err != nil {
		h.logf("plugin %s: %v", c.ID, err)
		ps.mu.Lock()
		delete(ps.byID, c.ID) // its placeholder from newExtensions: nothing will start it
		ps.mu.Unlock()
		return
	}
	if c.Disabled { // manager.json has the last word on its switch
		reg.KeepOff(c.ID, i18n.Err("hub-voice_extension.disabled_in_hub_json"))
	}
	ps.voiceID = c.ID
}

// isVoice says whether p is the built-in voice extension.
func (ps *extensions) isVoice(p *extension.Extension) bool {
	return p != nil && ps.voiceID != "" && p.Record.ID == ps.voiceID && p.Record.Source == extension.SourceBuiltin
}

// voiceModule is the module the official voice package supplies (modapi.ExtensionModules).
func voiceModule() (modapi.ExtensionModule, bool) {
	for _, m := range modapi.ExtensionModules() {
		if m.ID == voiceExtensionID {
			return m, true
		}
	}
	return modapi.ExtensionModule{}, false
}

// isVoiceProvider says whether p provides the voice extension the host keeps its guarantees for: the built-in, or the
// official package of its id (approvedModuleProvider), which the owner may have upgraded the built-in to or installed
// fresh in a build without it. A local upload or a private market's package of the id never is. It may take the
// markets' lock.
func (ps *extensions) isVoiceProvider(p *extension.Extension) bool {
	if p == nil {
		return false
	}
	if ps.isVoice(p) {
		return true
	}
	m, ok := voiceModule()
	return ok && ps.h != nil && p.Record.ID == voiceExtensionID && approvedModuleProvider(m, p.Record, ps.h.marketSpec)
}

// voiceOfficialPackage says whether p is the official voice package that took the built-in's place
// (Record.VerifiedBuiltinPredecessor): it alone inherits the built-in's default meeting transcription (""), so
// installing the package fresh never sends it meeting audio.
func (ps *extensions) voiceOfficialPackage(p *extension.Extension) bool {
	return p != nil && p.Record.ID == voiceExtensionID && p.Record.VerifiedBuiltinPredecessor() && ps.isVoiceProvider(p)
}

// voiceDefaultTranscriber is the extension "" (the default meeting transcription) names: the built-in voice
// extension, or the official package that took its place. Without one, nothing.
func (ps *extensions) voiceDefaultTranscriber(p *extension.Extension) bool {
	return ps.isVoice(p) || ps.voiceOfficialPackage(p)
}

// voiceArchiveSet says whether p's saved settings name a computer to archive calls on (archive_machine): the official
// package's first version writes no archive, so such a hub keeps the built-in (builtinMarketUpgrade).
func voiceArchiveSet(config json.RawMessage) bool {
	var f struct {
		ArchiveMachine string `json:"archive_machine"`
	}
	_ = json.Unmarshal(config, &f)
	return strings.TrimSpace(f.ArchiveMachine) != ""
}

const gatewaySecretKey = "gateway_key"

// voiceSpec gives the built-in voice extension what the hub.json entry it took over had (docs/assistant/voice.md "How the
// extension gets its configuration"): its config as PERSONA_VOICE_HUB_CONFIG (upstreams, default, owner, notes), its
// env and its directory, plus PERSONA_VOICE_GATEWAY_CONFIG when a quota gateway extension is configured with an API key.
// The form's settings and key come as any extension's (PERSONA_EXTENSION_CONFIG, PERSONA_EXTENSION_SECRETS).
func (ps *extensions) voiceSpec(p *extension.Extension, s *host.Spec, standIn bool) {
	if !ps.isVoice(p) && !standIn { // the built-in, or the built-in standing in for an outdated package (voice_standin.go)
		return
	}
	if c := ps.voice; c != nil {
		if c.Dir != "" {
			s.Dir = expandHome(c.Dir)
		}
		for k, v := range c.Env {
			s.Env = append(s.Env, k+"="+v)
		}
		if len(c.Config) > 0 {
			s.Env = append(s.Env, "PERSONA_VOICE_HUB_CONFIG="+string(c.Config))
		}
	}
	raw := ps.voiceGatewaySpec(context.Background())
	volc := ps.voiceVolcSpec(context.Background(), true)
	deepseek := ps.voiceDeepSeekSpec(context.Background(), true)
	ps.mu.Lock()
	ps.voiceGatewaySent, ps.voiceVolcSent, ps.voiceDeepSeekSent = string(raw), string(volc), string(deepseek)
	ps.mu.Unlock()
	if len(raw) > 0 {
		s.Env = append(s.Env, "PERSONA_VOICE_GATEWAY_CONFIG="+string(raw))
	}
	if len(volc) > 0 {
		s.Env = append(s.Env, "PERSONA_VOICE_VOLC_CONFIG="+string(volc))
	}
	if len(deepseek) > 0 {
		s.Env = append(s.Env, "PERSONA_VOICE_DEEPSEEK_CONFIG="+string(deepseek))
	}
}

// volcOldConsole says the Volcengine Speech extension holds the old console's App ID and Access Token (its advanced.app_id):
// that token is not a key the realtime dialogue takes as X-Api-Key, so calls get no upstream from it.
func volcOldConsole(config json.RawMessage) bool {
	var c struct {
		Advanced struct {
			AppID string `json:"app_id"`
		} `json:"advanced"`
	}
	_ = json.Unmarshal(config, &c)
	return strings.TrimSpace(c.Advanced.AppID) != ""
}

// voiceVolcSpec is the upstream the built-in Volcengine Speech extension's key gives the voice extension (#1229,
// docs/extensions/volcengine-speech.md "Relation to #1229"): one key for meetings and calls, while that extension is
// on with its key. withKey false only says whether there is one (the key as "set"), without unsealing it.
func (ps *extensions) voiceVolcSpec(ctx context.Context, withKey bool) json.RawMessage {
	voice, ok := builtinext.VoiceExtension(ps.modules())
	if ps == nil || ps.reg == nil || !ok || voice.VolcProvider == nil {
		return nil
	}
	provider, epoch := ps.reg.SnapshotExactWithSettingsEpoch(volcSpeechID)
	if !trustedVolcSpeech(provider) || !provider.SpeechAllowed() || volcOldConsole(ps.reg.Config(provider)) {
		return nil
	}
	name := provider.SpeechProvider().Credential
	if !ps.reg.SecretsSet(ctx, provider)[name] {
		return nil
	}
	key := "set"
	if withKey {
		secrets, err := ps.programSecrets(ctx, provider.Record.ID)
		if err != nil || ps.reg.SettingsMoved(provider.Record.ID, epoch) {
			return nil
		}
		key = secrets[name]
	}
	b, _ := voice.VolcProvider(provider.Full.Name, key)
	return b
}

// deepSeekSpeechForm is the DeepSeek Speech extension's settings form (its manifest's configuration).
type deepSeekSpeechForm struct {
	Voice     string `json:"voice"`
	ChatModel string `json:"chat_model"`
	Advanced  struct {
		ChatURL     string          `json:"chat_url"`
		ChatHeaders json.RawMessage `json:"chat_headers"`
		ChatExtra   json.RawMessage `json:"chat_extra"`
	} `json:"advanced"`
}

// trustedDeepSeekSpeech says whether provider is the built-in DeepSeek Speech extension (or its verified official
// predecessor) with its speech and transcription contributions, so its settings and sealed keys may become the voice
// extension's DeepSeek upstream.
func trustedDeepSeekSpeech(provider *extension.Extension) bool {
	return provider != nil && provider.Record.ID == deepSeekSpeechID && provider.Problem == "" && provider.PendingBuiltin == nil &&
		provider.Full != nil && slices.Contains(provider.Full.Items("transcription"), "deepseek") &&
		slices.Contains(provider.Full.Items("speech"), "deepseek") &&
		(provider.Record.Source == extension.SourceBuiltin && provider.Record.UsesPublicRuntime() || provider.Record.TrustedBuiltin())
}

// voiceDeepSeekSpec is the upstream the built-in DeepSeek Speech extension's settings and key give the voice extension
// (docs/extensions/deepseek-speech.md): a pipeline provider whose chat settings come from the form and whose STT and
// TTS use the same key. withKey false only says whether there is one (keys as "set"), without unsealing them.
func (ps *extensions) voiceDeepSeekSpec(ctx context.Context, withKey bool) json.RawMessage {
	if ps == nil || ps.reg == nil {
		return nil
	}
	provider, epoch := ps.reg.SnapshotExactWithSettingsEpoch(deepSeekSpeechID)
	if !trustedDeepSeekSpeech(provider) || !provider.Record.Enabled {
		return nil
	}
	secretsSet := ps.reg.SecretsSet(ctx, provider)
	if !secretsSet["key"] {
		return nil
	}
	key, chatKey := "set", ""
	if withKey {
		secrets, err := ps.programSecrets(ctx, provider.Record.ID)
		if err != nil || ps.reg.SettingsMoved(provider.Record.ID, epoch) {
			return nil
		}
		key, chatKey = strings.TrimSpace(secrets["key"]), strings.TrimSpace(secrets["chat_key"])
		if key == "" {
			return nil
		}
	} else if secretsSet["chat_key"] {
		chatKey = "set"
	}
	var form deepSeekSpeechForm
	_ = json.Unmarshal(ps.reg.Config(provider), &form)
	payload := struct {
		Key         string          `json:"key"`
		ChatKey     string          `json:"chat_key,omitempty"`
		Voice       string          `json:"voice,omitempty"`
		ChatURL     string          `json:"chat_url,omitempty"`
		ChatModel   string          `json:"chat_model,omitempty"`
		ChatHeaders json.RawMessage `json:"chat_headers,omitempty"`
		ChatExtra   json.RawMessage `json:"chat_extra,omitempty"`
	}{
		Key:         key,
		ChatKey:     chatKey,
		Voice:       form.Voice,
		ChatURL:     form.Advanced.ChatURL,
		ChatModel:   form.ChatModel,
		ChatHeaders: form.Advanced.ChatHeaders,
		ChatExtra:   form.Advanced.ChatExtra,
	}
	b, _ := json.Marshal(payload)
	return b
}

// voiceGatewaySpec returns the serialized provider (the extension's Provider) derived from an enabled quota gateway extension's settings
// and secret when it has a valid gateway_url and an API key.
func (ps *extensions) voiceGatewaySpec(ctx context.Context) json.RawMessage {
	voice, ok := builtinext.VoiceExtension(ps.modules())
	if ps == nil || ps.reg == nil || !ok {
		return nil
	}
	for _, p := range ps.reg.List() {
		if !p.Record.Enabled || p.Manifest.Kind() != "quota" {
			continue
		}
		secrets, err := ps.programSecrets(ctx, p.Record.ID)
		if err != nil {
			continue
		}
		name := p.Manifest.Name
		if p.Full != nil && p.Full.Name != "" {
			name = p.Full.Name
		}
		if b, ok := voice.GatewayProvider(ps.reg.Config(p), name, secrets[gatewaySecretKey]); ok {
			return b
		}
	}
	return nil
}

// voiceGatewayState returns a placeholder provider derived from an enabled quota gateway extension's settings
// without unsealing the secret (only checking whether gateway_key is set).
func (ps *extensions) voiceGatewayState(ctx context.Context) json.RawMessage {
	voice, ok := builtinext.VoiceExtension(ps.modules())
	if ps == nil || ps.reg == nil || !ok {
		return nil
	}
	for _, p := range ps.reg.List() {
		if !p.Record.Enabled || p.Manifest.Kind() != "quota" || !ps.reg.SecretsSet(ctx, p)[gatewaySecretKey] {
			continue
		}
		name := p.Manifest.Name
		if p.Full != nil && p.Full.Name != "" {
			name = p.Full.Name
		}
		if b, ok := voice.GatewayProvider(ps.reg.Config(p), name, "set"); ok {
			return b
		}
	}
	return nil
}

// voiceHubJSON is the config of the hub.json entry the built-in voice extension took over (nil without one).
func (ps *extensions) voiceHubJSON() json.RawMessage {
	if ps.voice == nil {
		return nil
	}
	return ps.voice.Config
}

// voiceState is what the built-in voice extension lacks before a conversation can start (its Config.Setup) and the
// settings it does not take, merged as the extension merges them. It runs either way; the apps offer voice only once
// it has an upstream. Only whether the key is set is read: its value stays sealed.
func (ps *extensions) voiceState(ctx context.Context, p *extension.Extension) (setup string, warnings []string) {
	secretsSet := ps.reg.SecretsSet(ctx, p)
	key, sttKey, ttsKey := "", "", ""
	if secretsSet[voiceSecretKey] {
		key = "set"
	}
	if secretsSet[voiceSTTSecretKey] {
		sttKey = "set"
	}
	if secretsSet[voiceTTSSecretKey] {
		ttsKey = "set"
	}
	avatar := map[string]string{}
	for _, name := range voiceAvatarSecrets {
		if secretsSet[name] {
			avatar[name] = "set"
		}
	}
	voice, ok := builtinext.VoiceExtension(ps.modules())
	if !ok {
		return "", nil
	}
	setup, warnings, err := voice.State(builtinext.VoiceSources{Form: ps.reg.Config(p), Key: key, STTKey: sttKey, TTSKey: ttsKey,
		AvatarKey: avatar[voiceAvatarSecretKey], AvatarRoomAPIKey: avatar[voiceAvatarRoomKeySecret],
		AvatarRoomAPISecret: avatar[voiceAvatarRoomSecretValue],
		HubJSON:             ps.voiceHubJSON(), Gateway: ps.voiceGatewayState(ctx), Volc: ps.voiceVolcSpec(ctx, false),
		DeepSeek: ps.voiceDeepSeekSpec(ctx, false)})
	if err != nil {
		return "", nil // the extension does not start and says why itself
	}
	return setup, warnings
}

// voiceView adds to the built-in voice extension's view: needs_setup while it has no upstream (it runs, but no
// conversation starts; the hint the hub's like hubJSONWaitsForTriageModel's), and the settings it does not take.
func (ps *extensions) voiceView(ctx context.Context, p *extension.Extension, v *ExtensionView) {
	if !p.Record.Enabled || !ps.isVoice(p) {
		return
	}
	setup, warnings := ps.voiceState(ctx, p)
	l := ps.h.contextLang(ctx)
	if setup != "" && v.Status != host.StateError && v.Status != extensionIncompatible {
		v.Status, v.NeedsSetup = extensionNeedsSetup, append(v.NeedsSetup, i18n.T(l, "hub-voice_extension.setup_"+setup))
	}
	if len(warnings) > 0 {
		v.Warnings = slices.Clone(v.Warnings)
		for _, w := range warnings {
			v.Warnings = append(v.Warnings, i18n.T(l, "hub-voice_extension.warn_"+w))
		}
	}
}

// ErrNoVoice reports that no enabled voice extension is running for in-process full-duplex meeting voice.
var ErrNoVoice = errors.New("no voice extension is running")

// VoiceDial opens a WebSocket stream to the active voice extension's /ws endpoint over its own HTTP socket
// (for internal manager features such as full-duplex online meeting voice). Calling done releases the
// extension's open HTTP request lease once the stream ends.
func (h *Manager) VoiceDial(ctx context.Context) (conn *websocket.Conn, done func(), err error) {
	hp, end, err := h.voiceRunning(ctx)
	if err != nil {
		return nil, nil, err
	}
	conn, res, err := websocket.Dial(ctx, "ws://plugin/ws", &websocket.DialOptions{
		HTTPClient: hp.client,
		HTTPHeader: h.voiceHeader(),
	})
	if err != nil {
		end()
		if res != nil {
			return nil, nil, fmt.Errorf("voice %s: refused with %s", hp.id, res.Status)
		}
		return nil, nil, fmt.Errorf("voice %s: %w", hp.id, err)
	}
	conn.SetReadLimit(16 << 20)
	var once sync.Once
	return conn, func() { once.Do(end) }, nil
}

// voiceRunning is the active voice extension's running program for a manager feature to reach over its own HTTP
// socket, with its open HTTP request lease (end releases it); ErrNoVoice when none runs.
func (h *Manager) voiceRunning(ctx context.Context) (hp *hubExtension, end func(), err error) {
	ps := h.extensions
	if ps == nil {
		return nil, nil, ErrNoVoice
	}
	var chosen *extension.Extension
	for _, p := range ps.reg.List() {
		if p == nil || p.Manifest == nil || p.Manifest.Kind() != "voice" || !p.Record.Enabled || p.Problem != "" {
			continue
		}
		if chosen == nil || (ps.voiceID != "" && p.Record.ID == ps.voiceID) {
			chosen = p
		}
	}
	if chosen == nil {
		return nil, nil, ErrNoVoice
	}
	hp = ps.get(chosen.Record.ID)
	if hp == nil || hp.client == nil {
		return nil, nil, fmt.Errorf("voice %s: %w", chosen.Record.ID, ErrNoVoice)
	}
	end = func() {}
	if hp.proc != nil {
		end, err = hp.proc.BeginHTTP(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("voice %s: %w (%v)", hp.id, ErrNoVoice, err)
		}
		if !hp.proc.Ready() {
			end()
			return nil, nil, fmt.Errorf("voice %s: %w", hp.id, ErrNoVoice)
		}
	}
	return hp, end, nil
}

// voiceHeader is what a manager feature's request to the voice extension says of its caller: a full device, in the
// owner's language.
func (h *Manager) voiceHeader() http.Header {
	header := http.Header{}
	header.Set(extwire.HeaderRole, "full")
	if lang := string(h.userLang()); lang != "" {
		header.Set(extwire.HeaderLang, lang)
	}
	return header
}

// VoiceFeatures reads the active voice extension's GET /info features without starting a call (no upstream session):
// the meeting bot asks it before dialing whether the extension has continuous meeting calls (#28665).
func (h *Manager) VoiceFeatures(ctx context.Context) ([]string, error) {
	hp, end, err := h.voiceRunning(ctx)
	if err != nil {
		return nil, err
	}
	defer end()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://plugin/info", nil)
	if err != nil {
		return nil, err
	}
	req.Header = h.voiceHeader()
	res, err := hp.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("voice %s: /info: %w", hp.id, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("voice %s: /info: %s", hp.id, res.Status)
	}
	var info struct {
		Features []string `json:"features"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&info); err != nil {
		return nil, fmt.Errorf("voice %s: /info: %w", hp.id, err)
	}
	return info.Features, nil
}
