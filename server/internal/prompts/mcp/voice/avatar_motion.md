{{- /* The one tool of a hybrid-listening call's listen-only session (modules/voice/avatar_listen.go, #33626): it is
that session's only output, and its calls are never answered. The channels and actions are the avatar controls'
listen.v1 vocabulary (docs/assistant/voice.md 5.13 "Listening"). */ -}}
Show ONE silent nonverbal listening reaction on the call avatar (facial expression, head motion, gaze, blink or a subtle gesture). This is your only output channel. Never speak or write text before or after calling it.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "channel": {
      "type": "string",
      "enum": ["face", "head", "gaze", "blink", "gesture"]
    },
    "action": {
      "type": "string",
      "enum": [
        "neutral", "soft_smile", "smile", "surprised", "eyes_wide", "thinking", "concerned", "shy",
        "nod", "double_nod", "shake_soft", "tilt_left", "tilt_right", "lean_in", "pull_back", "look_down",
        "center", "avert_up_right", "avert_up_left", "avert_down", "avert_side", "glance_away",
        "blink", "slow_blink",
        "hand_chin", "wave_soft", "hands_clasp", "shrug_soft"
      ]
    },
    "intensity": {
      "type": "number",
      "description": "Strength, 0.1 to 1.0"
    },
    "duration_ms": {
      "type": "integer",
      "description": "Duration in ms, 300 to 5000"
    }
  },
  "required": ["channel", "action", "intensity", "duration_ms"]
}
```
