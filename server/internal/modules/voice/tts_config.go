package voice

import (
	"context"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Streaming TTS defaults, bounds and warnings (docs/assistant/voice.md "Streaming TTS", #17843).
const (
	// DefaultTTSModel is sent as "model" when tts_model is empty.
	DefaultTTSModel = "default"
	// TTSSampleRateMin and TTSSampleRateMax are the accepted bounds for tts_sample_rate (Hz).
	TTSSampleRateMin = 8000
	TTSSampleRateMax = 48000

	WarnTTSURL          = "tts_url"           // tts_url is not a valid http(s) URL: TTS is disabled
	WarnTTSModel        = "tts_model"         // tts_model is malformed: "default" is used instead
	WarnTTSFormat       = "tts_format"        // tts_format is not openai or deepseek: openai is used instead
	WarnTTSDefaultVoice = "tts_default_voice" // tts_default_voice is not a valid voice id: ignored
	WarnTTSSampleRate   = "tts_sample_rate"   // tts_sample_rate is outside 8000–48000: ignored
)

// DeepSeek's fixed TTS voices (its API has no voice-listing endpoint); stella is the default.
const (
	deepSeekDefaultVoice = "stella"
	deepSeekTideVoice    = "tide"
)

const ttsSpeechSuffix = "/v1/audio/speech"
const ttsVoicesSuffix = "/v1/audio/voices"

// TTSEndpoint is the resolved streaming TTS endpoint from Config (docs/assistant/voice.md "Streaming TTS").
// The zero value means TTS is not configured (Configured returns false).
type TTSEndpoint struct {
	speechURL    string
	voicesURL    string
	model        string
	format       string
	defaultVoice string
	sampleRate   int
	noLanguage   bool
	key          string
}

// Configured reports whether a streaming TTS endpoint is configured.
func (e TTSEndpoint) Configured() bool { return e.speechURL != "" }

// SpeechURL is the POST .../v1/audio/speech endpoint URL.
func (e TTSEndpoint) SpeechURL() string { return e.speechURL }

// VoicesURL is the GET .../v1/audio/voices endpoint URL.
func (e TTSEndpoint) VoicesURL() string { return e.voicesURL }

// Model is the model sent in speech requests ("default" when tts_model is empty).
func (e TTSEndpoint) Model() string { return e.model }

// Format is the speech API format ("openai" or "deepseek").
func (e TTSEndpoint) Format() string { return e.format }

// DefaultVoice is the configured fallback voice id (empty when unset).
func (e TTSEndpoint) DefaultVoice() string { return e.defaultVoice }

// SampleRate is the configured fallback PCM sample rate in Hz (8000–48000, or 0 when unset).
func (e TTSEndpoint) SampleRate() int { return e.sampleRate }

// SendLanguage reports whether speech requests should carry the optional reply language hint (default true).
func (e TTSEndpoint) SendLanguage() bool { return !e.noLanguage }

// Key is the optional Bearer token sent to the TTS endpoint (empty when unset).
func (e TTSEndpoint) Key() string { return e.key }

// HasTTS reports whether a valid streaming TTS endpoint is configured.
func (c *Config) HasTTS() bool { return c != nil && c.TTS().Configured() }

// TTSFor returns the streaming TTS endpoint a call on provider p uses: p's own TTS settings when it declares a
// tts_url, authenticated with p's own credential (Key, KeyFile or KeyCommand, as its upstream uses; or the internal
// ttsCredential when code set one for this provider); none when the provider's external_tts is false (the upstream
// speaks with its own audio, as Volcengine does); otherwise the global Config TTS endpoint (TTS). The zero
// TTSEndpoint means the call keeps the upstream's audio.
func (c *Config) TTSFor(ctx context.Context, p *Provider) (TTSEndpoint, error) {
	if p != nil {
		if strings.TrimSpace(p.TTSURL) != "" {
			key := p.ttsCredential
			if key == "" {
				var err error
				key, err = p.credential(ctx)
				if err != nil {
					return TTSEndpoint{}, err
				}
			}
			ep, _ := resolveTTS(p.TTSURL, p.TTSModel, p.TTSDefaultVoice, p.TTSSampleRate, nil, key, p.TTSFormat)
			return ep, nil
		}
		if p.ExternalTTS != nil && !*p.ExternalTTS {
			return TTSEndpoint{}, nil
		}
	}
	return c.TTS(), nil
}

// TTS returns the resolved streaming TTS endpoint, or the zero TTSEndpoint when TTS is not configured.
func (c *Config) TTS() TTSEndpoint {
	if c == nil {
		return TTSEndpoint{}
	}
	if c.tts.Configured() {
		return c.tts
	}
	if strings.TrimSpace(c.TTSURL) == "" {
		return TTSEndpoint{}
	}
	ep, _ := resolveTTS(c.TTSURL, c.TTSModel, c.TTSDefaultVoice, c.TTSSampleRate, c.TTSSendLanguage, c.TTSKey, c.TTSFormat)
	return ep
}

// DeriveTTSURLs resolves a configured tts_url (an http/https base URL or a full .../v1/audio/speech URL)
// into the speech and sibling voices URLs. Returns ok=false for empty or malformed URLs.
func DeriveTTSURLs(raw string) (speechURL, voicesURL string, ok bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, " \t\r\n") {
		return "", "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", "", false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", "", false
		}
	}
	cleanPath := strings.TrimRight(u.Path, "/")
	var speechPath, voicesPath string
	if strings.HasSuffix(cleanPath, ttsSpeechSuffix) {
		speechPath = cleanPath
		voicesPath = strings.TrimSuffix(cleanPath, ttsSpeechSuffix) + ttsVoicesSuffix
	} else {
		speechPath = cleanPath + ttsSpeechSuffix
		voicesPath = cleanPath + ttsVoicesSuffix
	}
	origin := scheme + "://" + u.Host
	return origin + speechPath, origin + voicesPath, true
}

// validTTSModel reports whether s is an acceptable non-empty TTS model identifier (no whitespace or control chars, <= 128 runes).
func validTTSModel(s string) bool {
	if s == "" || utf8.RuneCountInString(s) > 128 {
		return false
	}
	for _, r := range s {
		if unicode.IsSpace(r) || r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// deriveTTSURLs resolves raw for format: OpenAI-compatible URLs go through DeriveTTSURLs, while DeepSeek's URL is
// used as is with no sibling voices URL (its API has no voice-listing endpoint).
func deriveTTSURLs(raw, rawFormat string) (speechURL, voicesURL string, ok bool) {
	format, _ := normalizeSpeechFormat(rawFormat)
	if format == SpeechFormatDeepSeek {
		raw = strings.TrimSpace(raw)
		if _, _, ok := parseHTTPURL(raw); !ok {
			return "", "", false
		}
		return raw, "", true
	}
	return DeriveTTSURLs(raw)
}

func resolveTTS(rawURL, rawModel, rawDefaultVoice string, sampleRate int, sendLanguage *bool, key, rawFormat string) (TTSEndpoint, []string) {
	rawURL = strings.TrimSpace(rawURL)
	rawModel = strings.TrimSpace(rawModel)
	rawDefaultVoice = strings.TrimSpace(rawDefaultVoice)
	key = strings.TrimSpace(key)

	var warnings []string
	format, formatOK := normalizeSpeechFormat(rawFormat)
	if !formatOK {
		warnings = append(warnings, WarnTTSFormat)
	}
	if rawModel != "" && !validTTSModel(rawModel) {
		warnings = append(warnings, WarnTTSModel)
		rawModel = ""
	}
	if rawDefaultVoice != "" && !voicePattern.MatchString(rawDefaultVoice) {
		warnings = append(warnings, WarnTTSDefaultVoice)
		rawDefaultVoice = ""
	}
	if sampleRate != 0 && (sampleRate < TTSSampleRateMin || sampleRate > TTSSampleRateMax) {
		warnings = append(warnings, WarnTTSSampleRate)
		sampleRate = 0
	}
	if rawURL == "" {
		return TTSEndpoint{}, warnings
	}
	speechURL, voicesURL, ok := deriveTTSURLs(rawURL, format)
	if !ok {
		warnings = append(warnings, WarnTTSURL)
		return TTSEndpoint{}, warnings
	}
	if format == SpeechFormatDeepSeek {
		if rawDefaultVoice != deepSeekDefaultVoice && rawDefaultVoice != deepSeekTideVoice {
			rawDefaultVoice = deepSeekDefaultVoice
		}
		sampleRate = ttsDefaultRate
	}
	model := rawModel
	if model == "" {
		model = DefaultTTSModel
	}
	noLanguage := sendLanguage != nil && !*sendLanguage
	return TTSEndpoint{
		speechURL:    speechURL,
		voicesURL:    voicesURL,
		model:        model,
		format:       format,
		defaultVoice: rawDefaultVoice,
		sampleRate:   sampleRate,
		noLanguage:   noLanguage,
		key:          key,
	}, warnings
}

// validateTTS normalizes and validates the TTS fields on c. Bad values record warnings and are cleared; a bad tts_url
// disables TTS with WarnTTSURL and never stops the extension.
func (c *Config) validateTTS() {
	c.TTSURL = strings.TrimSpace(c.TTSURL)
	c.TTSModel = strings.TrimSpace(c.TTSModel)
	c.TTSDefaultVoice = strings.TrimSpace(c.TTSDefaultVoice)
	c.TTSKey = strings.TrimSpace(c.TTSKey)

	format, formatOK := normalizeSpeechFormat(c.TTSFormat)
	if !formatOK {
		c.Warnings = append(c.Warnings, WarnTTSFormat)
	}
	c.TTSFormat = format

	ep, warnings := resolveTTS(c.TTSURL, c.TTSModel, c.TTSDefaultVoice, c.TTSSampleRate, c.TTSSendLanguage, c.TTSKey, c.TTSFormat)
	c.Warnings = append(c.Warnings, warnings...)
	if slices.Contains(warnings, WarnTTSModel) {
		c.TTSModel = ""
	}
	if slices.Contains(warnings, WarnTTSDefaultVoice) {
		c.TTSDefaultVoice = ""
	}
	if slices.Contains(warnings, WarnTTSSampleRate) {
		c.TTSSampleRate = 0
	}
	if !ep.Configured() {
		c.TTSURL = ""
		c.TTSKey = ""
		c.tts = TTSEndpoint{}
		return
	}
	c.tts = ep
}
