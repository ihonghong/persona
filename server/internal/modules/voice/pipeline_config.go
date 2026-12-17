package voice

import (
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// DefaultSTTModel is sent as "model" to the STT endpoint when stt_model is empty.
const DefaultSTTModel = "whisper-1"

// Speech API formats of the pipeline's STT and streaming TTS endpoints (stt_format, tts_format): "openai" (the
// default, also when empty) is the OpenAI-compatible contract; "deepseek" is DeepSeek's fixed /v1/tools/asr and
// /v1/tools/tts contract (no /audio paths appended, no voices list, voice_id, fixed 24 kHz PCM).
const (
	SpeechFormatOpenAI   = "openai"
	SpeechFormatDeepSeek = "deepseek"
)

// normalizeSpeechFormat maps empty or "openai" to SpeechFormatOpenAI and "deepseek" to SpeechFormatDeepSeek.
// ok is false for any other value: the caller warns and treats the format as OpenAI.
func normalizeSpeechFormat(raw string) (format string, ok bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", SpeechFormatOpenAI:
		return SpeechFormatOpenAI, true
	case SpeechFormatDeepSeek:
		return SpeechFormatDeepSeek, true
	}
	return SpeechFormatOpenAI, false
}

const (
	pipelineChatSuffix   = "/chat/completions"
	pipelineModelsSuffix = "/models"
	pipelineSTTSuffix    = "/audio/transcriptions"
	pipelineV1Suffix     = "/v1"
)

// STTEndpoint is the resolved OpenAI-compatible speech-to-text endpoint for DialectPipeline (#32085).
// The zero value means STT is not configured (Configured returns false).
type STTEndpoint struct {
	url    string
	model  string
	key    string
	format string
}

// Configured reports whether a valid STT endpoint is configured.
func (e STTEndpoint) Configured() bool { return e.url != "" }

// URL is the POST transcription endpoint URL (…/v1/audio/transcriptions, or the DeepSeek URL as configured).
func (e STTEndpoint) URL() string { return e.url }

// Model is the model sent in transcription requests ("whisper-1" when stt_model is empty).
func (e STTEndpoint) Model() string { return e.model }

// Key is the optional Bearer token sent to the STT endpoint (empty when unset).
func (e STTEndpoint) Key() string { return e.key }

// Format is the speech API format ("openai" or "deepseek").
func (e STTEndpoint) Format() string { return e.format }

// HasSTT reports whether a valid STT endpoint is configured.
func (c *Config) HasSTT() bool { return c != nil && c.STT().Configured() }

// STT returns the resolved STT endpoint, or the zero STTEndpoint when STT is not configured.
func (c *Config) STT() STTEndpoint {
	if c == nil {
		return STTEndpoint{}
	}
	if c.stt.Configured() {
		return c.stt
	}
	if strings.TrimSpace(c.STTURL) == "" {
		return STTEndpoint{}
	}
	ep, _ := resolveSTT(c.STTURL, c.STTModel, c.STTKey, c.STTFormat)
	return ep
}

// parseHTTPURL validates raw as a strict http:// or https:// URL without userinfo, query, or fragment.
func parseHTTPURL(raw string) (*url.URL, string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, " \t\r\n") {
		return nil, "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" || u.Opaque != "" || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return nil, "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, "", false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return nil, "", false
		}
	}
	return u, scheme, true
}

// DerivePipelineChatURL normalizes a DialectPipeline chat LLM address (an http/https base URL such as
// http://127.0.0.1:11434 or http://127.0.0.1:11434/v1, or a full .../chat/completions URL) into its
// chat completions URL and sibling models URL.
func DerivePipelineChatURL(raw string) (chatURL, modelsURL string, ok bool) {
	u, scheme, ok := parseHTTPURL(raw)
	if !ok {
		return "", "", false
	}
	cleanPath := strings.TrimRight(u.Path, "/")
	var chatPath, modelsPath string
	switch {
	case strings.HasSuffix(cleanPath, pipelineChatSuffix):
		chatPath = cleanPath
		modelsPath = strings.TrimSuffix(cleanPath, pipelineChatSuffix) + pipelineModelsSuffix
	case strings.HasSuffix(cleanPath, pipelineV1Suffix):
		chatPath = cleanPath + pipelineChatSuffix
		modelsPath = cleanPath + pipelineModelsSuffix
	default:
		chatPath = cleanPath + pipelineV1Suffix + pipelineChatSuffix
		modelsPath = cleanPath + pipelineV1Suffix + pipelineModelsSuffix
	}
	origin := scheme + "://" + u.Host
	return origin + chatPath, origin + modelsPath, true
}

// DeriveSTTURL normalizes a configured stt_url (an http/https base URL such as http://127.0.0.1:8000 or
// http://127.0.0.1:8000/v1, or a full .../audio/transcriptions URL) into the POST transcriptions endpoint URL.
func DeriveSTTURL(raw string) (string, bool) {
	u, scheme, ok := parseHTTPURL(raw)
	if !ok {
		return "", false
	}
	cleanPath := strings.TrimRight(u.Path, "/")
	var sttPath string
	switch {
	case strings.HasSuffix(cleanPath, pipelineSTTSuffix):
		sttPath = cleanPath
	case strings.HasSuffix(cleanPath, pipelineV1Suffix):
		sttPath = cleanPath + pipelineSTTSuffix
	default:
		sttPath = cleanPath + pipelineV1Suffix + pipelineSTTSuffix
	}
	return scheme + "://" + u.Host + sttPath, true
}

// deriveSTTURL resolves raw for format: OpenAI-compatible URLs go through DeriveSTTURL, while DeepSeek's URL is
// used as is (just an http/https check: its endpoint is /v1/tools/asr, not /v1/audio/transcriptions).
func deriveSTTURL(raw, rawFormat string) (string, bool) {
	format, _ := normalizeSpeechFormat(rawFormat)
	if format == SpeechFormatDeepSeek {
		raw = strings.TrimSpace(raw)
		if _, _, ok := parseHTTPURL(raw); !ok {
			return "", false
		}
		return raw, true
	}
	return DeriveSTTURL(raw)
}

func resolveSTT(rawURL, rawModel, key, rawFormat string) (STTEndpoint, []string) {
	rawURL = strings.TrimSpace(rawURL)
	rawModel = strings.TrimSpace(rawModel)
	key = strings.TrimSpace(key)

	var warnings []string
	format, formatOK := normalizeSpeechFormat(rawFormat)
	if !formatOK {
		warnings = append(warnings, WarnSTTFormat)
	}
	if rawModel != "" && !validTTSModel(rawModel) {
		warnings = append(warnings, WarnSTTModel)
		rawModel = ""
	}
	if rawURL == "" {
		return STTEndpoint{}, warnings
	}
	sttURL, ok := deriveSTTURL(rawURL, format)
	if !ok {
		warnings = append(warnings, WarnSTTURL)
		return STTEndpoint{}, warnings
	}
	model := rawModel
	if model == "" {
		model = DefaultSTTModel
	}
	return STTEndpoint{
		url:    sttURL,
		model:  model,
		key:    key,
		format: format,
	}, warnings
}

// validateSTT normalizes and validates the STT fields on c. Bad values record warnings and are cleared; a bad
// stt_url disables pipeline STT with WarnSTTURL and never stops the extension.
func (c *Config) validateSTT() {
	c.STTURL = strings.TrimSpace(c.STTURL)
	c.STTModel = strings.TrimSpace(c.STTModel)
	c.STTKey = strings.TrimSpace(c.STTKey)

	format, formatOK := normalizeSpeechFormat(c.STTFormat)
	if !formatOK {
		c.Warnings = append(c.Warnings, WarnSTTFormat)
	}
	c.STTFormat = format

	ep, warnings := resolveSTT(c.STTURL, c.STTModel, c.STTKey, c.STTFormat)
	c.Warnings = append(c.Warnings, warnings...)
	if slices.Contains(warnings, WarnSTTModel) {
		c.STTModel = ""
	}
	if !ep.Configured() {
		c.STTURL = ""
		c.STTKey = ""
		c.stt = STTEndpoint{}
		return
	}
	c.stt = ep
}

var cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

// isLocalHost reports whether host names a loopback, RFC1918/ULA private, link-local, CGNAT, or local-network host.
func isLocalHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.Trim(strings.TrimSpace(host), "[]"), "."))
	if h == "" {
		return false
	}
	if isLoopbackHost(h) {
		return true
	}
	if strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local") ||
		strings.HasSuffix(h, ".lan") || strings.HasSuffix(h, ".internal") ||
		strings.HasSuffix(h, ".home.arpa") || !strings.ContainsRune(h, '.') {
		return true
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		addr = addr.Unmap()
		return addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || cgnatPrefix.Contains(addr)
	}
	return false
}

// allowsKeylessForm reports whether the settings form upstream may activate without an API key:
// DialectPipeline always allows keyless endpoints (local Ollama/vLLM/OpenAI-compatible servers),
// and plaintext ws:// or http:// endpoints on loopback or private/local addresses also allow keyless access.
func allowsKeylessForm(dialect, rawURL string) bool {
	if dialect == DialectPipeline {
		return true
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Hostname() == "" {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "ws", "http":
		return isLocalHost(u.Hostname())
	}
	return false
}
