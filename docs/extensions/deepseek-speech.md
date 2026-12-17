# DeepSeek speech (built-in extension `personad deepseek-speech`)

For owners with a DeepSeek API key: one key covers hub meeting transcription, dictation and reading meeting answers aloud, and the same key adds a **DeepSeek** pipeline model (chat plus DeepSeek speech) to the voice call model list next to Volcengine. The extension starts off by default; until enabled and configured, existing speech behavior does not change.

Who it serves: everyday owners who already use DeepSeek and want one key for transcription, read-aloud and calls without configuring a cascade of services. The form stays short (API Key, read-aloud voice, call chat model); the chat address, separate chat key, request headers, extra request parameters and the pause/window tuning live under **Advanced**.

Code: `server/extensions/deepseek-speech` owns the manifest, trilingual translations, HTTP/WebSocket handlers, VAD chunking and unit tests. `server/cmd/deepseek-speech` packages the same program independently. `server/internal/modules/all/deepseek_speech.go` registers it as a built-in standard extension (`builtinext.RegisterStandard`), gated by `!persona_without_deepseek_speech && !persona_core_only`. `server/internal/extmgr/voice_extension.go` hands its settings and key to the built-in voice extension, and `server/internal/modules/voice/deepseek_wire.go` builds the call upstream.

## Setting it up

1. Create an API Key at `https://platform.deepseek.com/api_keys`.
2. In Persona: open **Settings › Integrations**, find **DeepSeek Speech**, and enable it.
3. Paste the **API Key** and save. Persona tests the connection once with `settings.check` before saving.
4. In **Settings › Assistant › Meeting Transcription** (or dictation settings), choose **DeepSeek Speech** as the transcription service.
5. For calls, pick a **DeepSeek** model in the voice model list; the built-in voice extension receives the upstream automatically while this extension is on with a key.

## The extension

A fresh host registers the built-in extension switched off (`EnabledByDefault: false`). It declares the fixed network host `api.deepseek.com` and no `hub` permission.

| Contribution | Id | What |
| --- | --- | --- |
| `transcription` | `deepseek` | Hub meeting transcription (live and replay), dictation and extension transcription |
| `speech` | `deepseek` | Reading meeting answers aloud |
| `ui` (`extension_page`) | `status` | **Connection and Test**: last outcome for recognition and synthesis plus **Test Connection** |

The built-in program is `personad deepseek-speech` (and `persona-manager deepseek-speech`), speaking extension protocol 1 via `sdk/go/ext` and serving HTTP on its Unix socket. The standalone binary (`server/cmd/deepseek-speech`) runs the same program.

### Configuration fields

| Field | Kind | Notes |
| --- | --- | --- |
| `voice` | choice | Read-aloud voice: `stella` (default, female) or `tide` (male) |
| `chat_model` | string | Call chat model, default `deepseek-flash` |
| `advanced.chat_url` | URI | Call chat server base URL, default `https://api.deepseek.com` |
| `advanced.chat_headers` | JSON string | Optional JSON object of extra HTTP headers for the call's chat requests, e.g. `{"x-opencode-session":"voice-call"}` |
| `advanced.chat_extra` | JSON string | Optional JSON object merged into the call's chat request body, default `{"thinking":{"type":"disabled"}}` (turns thinking off); empty means none |
| `advanced.vad_silence_ms` | integer | Pause duration (`200`–`3000` ms, default `700`) used to split live utterances |
| `advanced.live_window_s` | integer | Maximum live utterance length (`3`–`110` s, default `15`) before forced split |
| secret `key` | secret | DeepSeek API Key (`hint: "last4"`). Required for transcription, read-aloud and the call upstream |
| secret `chat_key` | secret | Optional separate key for the call's chat model; empty reuses `key` |

For OpenCode Go, set the chat server URL to `https://opencode.ai/zen/go`, the model to `deepseek-v4.1-flash`, a request header `x-opencode-session` (as JSON, e.g. `{"x-opencode-session":"voice-call"}`) and extra parameters `{"reasoning_effort":"none"}`.

## Connection test

- **Saving settings** runs `settings.check` through the hub's temporary check proxy (`ext.SettingsCheckClient`). It sends one tiny speech synthesis (a one-character Chinese text, two billing characters) as the cheaper of a short synthesis and half a second of silence sent to transcription. Only success, failure and a localized reason are reported; the key never appears in an error.
- **Test Connection** on the `status` page probes saved settings at most once every 10 seconds and persists outcomes in `status.json` inside the extension's data directory.
- HTTP errors (`401`, `403`, `404`, `429`, `5xx`) map to localized messages in `en`, `zh-Hans` and `ja`.

## Recognition

The `transcription` contribution `deepseek` serves protocol 1 (`sdk/go/wire/transcription.go`):

- `GET /transcription/deepseek/info` reports `features: ["live", "replay"]`, with `setup: "key"` until an API Key is saved.
- `GET /transcription/deepseek/ws` accepts 16 kHz mono PCM16LE binary frames and JSON control frames (`start`, `seek`, `flush`, `reference`, `end`):
  - **Live mode**: 20 ms energy VAD with a 6-second sliding noise floor trims leading silence (retaining a 200 ms pre-roll), splits utterances on pauses (`advanced.vad_silence_ms`) or at `advanced.live_window_s` (at most 110 seconds, inside DeepSeek's 120-second request limit), encodes each chunk as 16 kHz mono WAV and posts `multipart/form-data` with the field `file` (`audio.wav`) to `https://api.deepseek.com/v1/tools/asr` with `Authorization: Bearer <key>`.
  - DeepSeek's ASR is not streaming, detects the language automatically and answers `{request_id, text, duration_ms}`; each answer becomes one sentence over its chunk's recording window, so sentence times are estimated from the chunk and the extension does not declare `exact_times`.
  - `flush` transcribes any buffered speech and emits `flushed` only after all preceding sentences have been sent; `seek` flushes pre-hole audio and shifts recording positions; `end` drains queued chunks, reports `usage`, and sends `done`.
  - **Replay mode**: groups audio into pause-aligned windows (up to 30 seconds), emits `sentence` and `window` frames, preserves reference text (`kept: true`) when a window yields no text over an existing transcript of record, and retries transient `429`/`5xx`/network failures.

## Synthesis

The `speech` contribution `deepseek` serves protocol 1:

- `GET /speech/deepseek/info` reports `{"protocol": 1, "rate": 24000}`, with `setup: "key"` until an API Key is saved.
- `POST /speech/deepseek/speak` posts JSON `{"text", "voice_id", "format": "pcm"}` to `https://api.deepseek.com/v1/tools/tts` and streams 24 kHz mono PCM16LE with `Content-Type: audio/pcm` and `X-Persona-Audio-Rate: 24000`. `voice_id` is `stella` or `tide` (a request naming one of them picks it; otherwise the setting is used).
- **Billing**: DeepSeek counts each Han character as **2 characters** and every other character as 1; one request takes at most 10,000 billing characters. A speak request is capped at 4096 characters, so it always fits in one request.

## Voice calls upstream

While the extension is on with an API Key, the manager hands its settings and sealed keys to the built-in voice extension as `PERSONA_VOICE_DEEPSEEK_CONFIG` (like the Volcengine upstream). The voice module builds a provider:

- `ID: "deepseek"`, `Name: "DeepSeek"`, `Dialect: "pipeline"`;
- chat URL, key (`chat_key` or the main key), model and `chat_headers` / `chat_extra` from the settings;
- STT `https://api.deepseek.com/v1/tools/asr` with `stt_format: "deepseek"` and TTS `https://api.deepseek.com/v1/tools/tts` with `tts_format: "deepseek"` and the voice, both using the main key.

The provider appears in the call model list alongside Volcengine and other providers. It is a **cascade** (STT → chat model → TTS), unlike Volcengine's end-to-end realtime dialogue: a real-key check measured about 1.8–3 s from the end of speech to audio for DeepSeek's cascade, versus about 0.5 s end to end for Volcengine. Disabling the extension or clearing the key removes the upstream and restarts the voice extension. Curated chat settings (headers and extra body fields) are described in [voice.md](../assistant/voice.md) "5.14 Pipeline dialect".

## Privacy

- Audio and text are sent only to `api.deepseek.com` (or the chat URL configured by the owner), and only after the owner enables the extension and selects it.
- API keys are stored sealed by the hub and never written to logs, status files or error replies.

## Tests

- `server/extensions/deepseek-speech`: unit and WebSocket tests against local `httptest` mock endpoints covering form defaults and clamping, WAV encoding, ASR multipart and response parsing, error classification without leaking the key, TTS request shape and PCM streaming, billing-character limits, VAD splitting, max utterance window, `flush`, `seek`, `end`, replay windows and retries, `settings.check`, and the `status` page.
- `server/internal/extmgr`: manifest and trilingual locale checks, module switch gating, default-off registration, the no-key setup state, and `PERSONA_VOICE_DEEPSEEK_CONFIG` handing the extension's settings and key to the voice extension.
- `server/internal/modules/voice`: the provider built from `PERSONA_VOICE_DEEPSEEK_CONFIG` has the expected fields and appears in the model list next to Volcengine.
- `server/internal/modules/all`: `TestDeepSeekSpeechStandardRegistration` and `TestEverySeamFollowsTheSwitch` verify build-tag registration and runtime module switch gating.
