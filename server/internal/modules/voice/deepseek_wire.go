package voice

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// The DeepSeek call upstream (docs/extensions/deepseek-speech.md): the built-in
// DeepSeek Speech extension's settings and key give the voice extension a
// pipeline provider that chats with an OpenAI-compatible endpoint (DeepSeek by
// default) and uses DeepSeek's ASR and streaming TTS with the same key. The
// manager hands it over as PERSONA_VOICE_DEEPSEEK_CONFIG.

const (
	DeepSeekProviderID   = "deepseek"
	deepSeekProviderName = "DeepSeek"
	deepSeekSTTURL       = "https://api.deepseek.com/v1/tools/asr"
	deepSeekTTSURL       = "https://api.deepseek.com/v1/tools/tts"
	deepSeekChatURL      = "https://api.deepseek.com"
	deepSeekChatModel    = "deepseek-flash"
	// defaultDeepSeekChatExtra turns thinking off for the chat step.
	defaultDeepSeekChatExtra = `{"thinking":{"type":"disabled"}}`
)

// deepSeekConfig is PERSONA_VOICE_DEEPSEEK_CONFIG: the DeepSeek Speech
// extension's form plus its sealed keys. chat_headers and chat_extra are either
// a JSON object or a JSON string holding one (the form stores them as strings).
type deepSeekConfig struct {
	Key         string          `json:"key"`
	ChatKey     string          `json:"chat_key,omitempty"`
	Voice       string          `json:"voice,omitempty"`
	ChatURL     string          `json:"chat_url,omitempty"`
	ChatModel   string          `json:"chat_model,omitempty"`
	ChatHeaders json.RawMessage `json:"chat_headers,omitempty"`
	ChatExtra   json.RawMessage `json:"chat_extra,omitempty"`
}

// jsonObjectField returns raw as a JSON object, unwrapping a JSON string that
// holds one. Empty, null and a blank string are none; anything else is not an
// object.
func jsonObjectField(raw json.RawMessage) (json.RawMessage, error) {
	trim := bytes.TrimSpace(raw)
	if len(trim) == 0 || string(trim) == "null" {
		return nil, nil
	}
	if trim[0] == '"' {
		var s string
		if err := json.Unmarshal(trim, &s); err != nil {
			return nil, err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return nil, nil
		}
		trim = []byte(s)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trim, &obj); err != nil || obj == nil {
		return nil, errors.New("not a JSON object")
	}
	return append(json.RawMessage(nil), trim...), nil
}

func deepSeekChatHeaders(raw json.RawMessage) (map[string]string, bool) {
	obj, err := jsonObjectField(raw)
	if err != nil || len(obj) == 0 {
		return nil, false
	}
	var entries map[string]json.RawMessage
	if err := json.Unmarshal(obj, &entries); err != nil || entries == nil {
		return nil, true
	}
	return lenientChatHeaders(entries)
}

// DeepSeekProviderFromConfig builds the DeepSeek pipeline provider from
// PERSONA_VOICE_DEEPSEEK_CONFIG. The main key goes to STT and TTS; the chat key
// (or the main key when empty) goes to the chat endpoint.
func DeepSeekProviderFromConfig(raw json.RawMessage) (Provider, error) {
	var c deepSeekConfig
	if err := json.Unmarshal(raw, &c); err != nil {
		return Provider{}, fmt.Errorf("config: %w", err)
	}
	key := strings.TrimSpace(c.Key)
	if key == "" {
		return Provider{}, errors.New("config: no key")
	}
	chatKey := strings.TrimSpace(c.ChatKey)
	if chatKey == "" {
		chatKey = key
	}
	chatURL := strings.TrimSpace(c.ChatURL)
	if chatURL == "" {
		chatURL = deepSeekChatURL
	}
	chatModel := strings.TrimSpace(c.ChatModel)
	if chatModel == "" {
		chatModel = deepSeekChatModel
	}
	selectedVoice := strings.TrimSpace(c.Voice)
	if selectedVoice != deepSeekDefaultVoice && selectedVoice != deepSeekTideVoice {
		selectedVoice = deepSeekDefaultVoice
	}
	var extra json.RawMessage
	if trimmed := bytes.TrimSpace(c.ChatExtra); len(trimmed) == 0 || string(trimmed) == "null" {
		extra = json.RawMessage(defaultDeepSeekChatExtra)
	} else if obj, err := jsonObjectField(trimmed); err == nil && len(obj) > 0 {
		extra = obj
	}

	headers, headersDropped := deepSeekChatHeaders(c.ChatHeaders)
	p := Provider{
		ID:                 DeepSeekProviderID,
		Name:               deepSeekProviderName,
		URL:                chatURL,
		Dialect:            DialectPipeline,
		Key:                chatKey,
		Models:             []string{chatModel},
		DefaultModel:       chatModel,
		STTURL:             deepSeekSTTURL,
		STTFormat:          SpeechFormatDeepSeek,
		STTKey:             key,
		TTSURL:             deepSeekTTSURL,
		TTSFormat:          SpeechFormatDeepSeek,
		TTSDefaultVoice:    selectedVoice,
		ttsCredential:      key,
		ChatHeaders:        headers,
		ChatExtra:          extra,
		chatHeadersDropped: headersDropped,
	}
	var cfg Config
	cfg.validateProviderChat(&p)
	if err := p.validate(); err != nil {
		return Provider{}, err
	}
	return p, nil
}
