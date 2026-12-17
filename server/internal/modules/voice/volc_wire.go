package voice

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
)

// Volcengine's realtime dialogue, Seeduplex (Doubao realtime speech model 3.0, #1229; docs/assistant/voice.md
// "Volcengine upstream"): JSON events on a WebSocket, close to OpenAI Realtime's, on the new console's one key (the key
// the owner saved in Volcengine Speech, docs/extensions/volcengine-speech.md). What is documented and what is assumed is
// in docs/lessons/voice.md "Volcengine"; a real-key check is written down there for after a deploy.

// The service's documented endpoint and its one model.
const (
	VolcProviderID   = "volc"
	volcURL          = "wss://openspeech.bytedance.com/api/v3/duplex/realtime/dialogue"
	volcModel        = "1.2.6.1"
	volcDefaultVoice = "zh_female_vv_jupiter_bigtts"
)

// volcVoices are voices of the realtime model, Vivi first (it also speaks English and Japanese).
var volcVoices = []VoiceChoice{
	{ID: volcDefaultVoice, Name: "Vivi"},
	{ID: "zh_female_xiaohe_jupiter_bigtts", Name: "Xiaohe"},
	{ID: "zh_male_yunzhou_jupiter_bigtts", Name: "Yunzhou"},
	{ID: "zh_male_xiaotian_jupiter_bigtts", Name: "Xiaotian"},
}

// VolcProvider is the upstream the built-in Volcengine Speech extension's key gives the voice extension (the manager
// hands it over as PERSONA_VOICE_VOLC_CONFIG, as it does a quota gateway's): false without a key.
// ExternalTTS is false because Seeduplex speaks with its own voice end to end: a globally configured streaming TTS
// endpoint (tts_url) must not turn Volcengine calls text-only or replace its audio. This is the one provider whose
// default differs from a global tts_url (docs/assistant/voice.md "Volcengine upstream").
func VolcProvider(name, key string) (Provider, bool) {
	key = strings.TrimSpace(key)
	if key == "" {
		return Provider{}, false
	}
	if name = strings.TrimSpace(name); name == "" {
		name = "Volcengine"
	}
	externalTTS := false
	return Provider{ID: VolcProviderID, Name: name, URL: volcURL, Dialect: DialectVolc, Key: key,
		Models: []string{volcModel}, DefaultModel: volcModel, InputRate: 16000, ExternalTTS: &externalTTS}, true
}

// volcWire speaks Seeduplex. The key goes as X-Api-Key, never as a Bearer (dialUpstream). The service answers by
// itself once the user's turn ends (its own turn detection): there is no response.create, so what the model should
// speak about now ends the turn with input_audio_buffer.commit. A call's reader calls decode alone, so it tracks the
// current reply: cur is its id and open says response.output_audio.done has not come yet. doneOwed counts turns whose
// output_audio.done came but whose response.done has not yet (#33749 review).
type volcWire struct {
	cur      string
	open     bool
	doneOwed int
}

func (*volcWire) url(base, _ string) (string, error) { return base, nil }
func (*volcWire) header() http.Header                { return http.Header{} }

// start is session.create: PCM16 in at 16 kHz (the only rate it takes), PCM16 out at 24 kHz (pcm_s16le: its pcm is
// 32-bit), a voice of its own (another provider's voice name means nothing to it), the tools as flat function schemas,
// and the instructions with their backslashes escaped (volcInstructions). A reconnect reuses the wire, so the state of
// the old session is dropped.
func (w *volcWire) start(s session) any {
	w.cur, w.open, w.doneOwed = "", false, 0
	voice := s.Voice
	if !strings.HasSuffix(voice, "_bigtts") {
		voice = volcDefaultVoice
	}
	sess := map[string]any{
		"model": firstNonEmpty(s.Model, volcModel),
		"audio": map[string]any{
			"input":  map[string]any{"format": map[string]any{"type": "pcm", "rate": 16000}},
			"output": map[string]any{"format": map[string]any{"type": "pcm_s16le", "rate": 24000}, "voice": voice},
		},
	}
	if s.Instructions != "" {
		sess["instructions"] = volcInstructions(s.Instructions)
	}
	if len(s.Tools) > 0 {
		sess["tools"] = s.Tools
	}
	return map[string]any{"type": "session.create", "session": sess}
}

// volcInstructions doubles each backslash in the instructions. Seeduplex puts session.create's instructions into a
// YAML double-quoted string and decodes its escapes: a single backslash, as in a Windows path (C:\Users\...), is read
// as a hex escape and fails the session with 55000000 "yaml: line 44: did not find expected hexdecimal number".
// Doubled, it decodes back to the text as written for the model. Tools' descriptions and typed lines are not parsed
// that way, so they are sent as they are.
func volcInstructions(s string) string {
	return strings.ReplaceAll(s, `\`, `\\`)
}

func (*volcWire) audio(pcm []byte) any {
	return map[string]any{"type": "input_audio_buffer.append", "audio": base64.StdEncoding.EncodeToString(pcm)}
}

func (*volcWire) text(s string) any {
	return map[string]any{"type": "conversation.item.create", "items": []any{
		map[string]any{"type": "message", "role": "user", "content": inputContent(clipRunes(s, commentaryRunes))},
	}}
}

func (w *volcWire) say(s, _ string) []any {
	return []any{w.text(s), map[string]any{"type": "input_audio_buffer.commit"}}
}

// reply answers a function call by its call_id (the delegation is the call's id): a tool item, which the model speaks
// about.
func (w *volcWire) reply(delegation, s string, final bool, _ string) []any {
	if delegation == "" {
		if final {
			return w.say(s, "")
		}
		return []any{w.text(s)}
	}
	return []any{map[string]any{"type": "conversation.item.create", "items": []any{
		map[string]any{"call_id": delegation, "role": "tool", "content": inputContent(clipRunes(s, commentaryRunes))},
	}}}
}

func (*volcWire) acks() bool         { return false }
func (*volcWire) close() any         { return map[string]any{"type": "session.close"} }
func (*volcWire) outputRate(int) int { return 24000 }

func (w *volcWire) decode(raw []byte) []event {
	var f struct {
		Type       string          `json:"type"`
		Delta      string          `json:"delta"`
		Transcript string          `json:"transcript"`
		Text       string          `json:"text"`
		ResponseID string          `json:"response_id"`
		CallID     string          `json:"call_id"`
		Name       string          `json:"name"`
		Arguments  string          `json:"arguments"`
		Message    string          `json:"message"`
		Code       json.RawMessage `json:"code"`
		StatusCode json.RawMessage `json:"status_code"`
		Response   struct {
			ID string `json:"id"`
		} `json:"response"`
		Items []struct {
			Type      string `json:"type"`
			CallID    string `json:"call_id"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"items"`
		Error struct {
			Message string          `json:"message"`
			Code    json.RawMessage `json:"code"`
			Param   string          `json:"param"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &f) != nil {
		return nil
	}
	response := firstNonEmpty(f.ResponseID, f.Response.ID)
	switch f.Type {
	case "session.created", "session.updated":
		name := ""
		if f.Type == "session.created" {
			name = "created"
		}
		return []event{{kind: evStarted, rate: 24000, name: name}}
	case "response.output_audio.delta":
		pcm, err := base64.StdEncoding.DecodeString(f.Delta)
		if err != nil || len(pcm) == 0 {
			return nil
		}
		return []event{{kind: evAudio, audio: pcm}}
	case "response.output_audio.started":
		w.cur, w.open = response, true
		return []event{{kind: evReply, id: response}}
	case "conversation.item.input_audio_transcription.delta":
		// Real key, 2026-12-16: each delta is the whole caption so far, not an increment.
		return []event{{kind: evUser, text: f.Delta, replace: true}}
	case "conversation.item.input_audio_transcription.completed":
		text := firstNonEmpty(f.Transcript, f.Text)
		return []event{{kind: evUser, text: text, replace: text != "", final: true}}
	// What the model says, as it says it: the captions of its reply.
	case "response.output_text.delta":
		return []event{{kind: evAssistant, text: f.Delta, name: "transcript"}}
	// Real key, 2026-12-16: a turn ends with response.output_audio.done, not response.done.
	case "response.output_audio.done":
		id := firstNonEmpty(response, w.cur)
		w.open = false
		w.doneOwed++
		return []event{{kind: evTurnEnd, id: id}}
	// Real key, 2026-12-16: response.done has no response id, and comes about 1.5 s after output_audio.done; without
	// output_audio.done the user interrupted the reply. Each turn sends exactly one response.done, in order, so a late
	// one is matched to the turn whose output_audio.done came before it (doneOwed), not to the reply under way.
	case "response.done":
		if w.doneOwed > 0 {
			w.doneOwed--
			return nil
		}
		if !w.open {
			return nil
		}
		id := firstNonEmpty(response, w.cur)
		w.open = false
		return []event{{kind: evInterrupted, id: id}, {kind: evTurnEnd, id: id}}
	// The user spoke over the model (full duplex): the service stops its reply, and what is not played is dropped.
	case "response.canceled", "response.cancelled":
		return []event{{kind: evInterrupted, id: response}}
	// A function call: the items of one, or the call itself.
	case "response.function_call_arguments.done":
		var out []event
		if f.CallID != "" && f.Name != "" {
			out = append(out, event{kind: evDelegation, id: f.CallID}, event{kind: evToolCall, id: f.CallID, callID: f.CallID, name: f.Name, args: f.Arguments})
		}
		for _, it := range f.Items {
			if it.CallID == "" || it.Name == "" || it.Type != "" && it.Type != "function_call" {
				continue
			}
			out = append(out, event{kind: evDelegation, id: it.CallID}, event{kind: evToolCall, id: it.CallID, callID: it.CallID, name: it.Name, args: it.Arguments})
		}
		return out
	case "error":
		return []event{{kind: evError, text: firstNonEmpty(f.Error.Message, f.Message), param: f.Error.Param,
			code: firstNonEmpty(volcScalar(f.Error.Code), volcScalar(f.Code), volcScalar(f.StatusCode))}}
	}
	return nil
}

// volcScalar is a code the service sends as a number or a string.
func volcScalar(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return strings.TrimSpace(string(raw))
}
