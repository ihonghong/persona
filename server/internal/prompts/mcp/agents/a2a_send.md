Send a text request to another Persona session, start a new cross-machine or cross-harness subagent, or supply input on an existing A2A task. Use a new message_id for each message and reuse it on retries. Set machine_id and session_id to message an existing independent peer session; sending to an idle-released assistant conversation wakes it once no user turn is running, subject to wake coalescing, rate limits, and hop limits, whereas other offline sessions are not woken and fail after 10 minutes. Optional priority ("normal", "urgent", or "p0"), owner_authorized (main conversation or owner device only), and interrupt (requires urgent/p0 or owner_authorized) request queue jump or turn preemption when enabled by hub configuration (off by default, preserving standard FIFO delivery). Set machine_id and cwd (with optional runtime, channel, launcher, model, effort, speed, capability or permission_mode, defaulting to readonly/plan and capped at your own level) to launch a new subagent on the same or another enrolled computer; launched sessions are folded under your session rather than listed separately. tier is a preset shortcut that fills default runtime/channel/launcher, model, effort and speed (not permission mode); explicit fields override it; a2a_sessions with presets true lists each computer's runnable runtimes, channels, models and preset shortcuts, excluding channels whose sign-in or health checks failed. When you do not name a channel, Persona picks the next healthy combination on that computer and the receipt's launch note states the combination actually used (a switch notice names the skipped unhealthy one). If you explicitly name a channel or runtime+channel combination that is signed out or failing, the call is refused before anything starts and the error lists that computer's current healthy alternatives; pick one from the list and resend. At most dispatch_limit (default 3) of your dispatched subagents may work at once; when the cap is reached the error tells you to read the tasks with a2a_get or list the agents with agents_list and wait for one to stop. For a reply set task_id. With wake enabled (the default), questions and results return to your session after your current turn ends. You can stop your turn while waiting.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": [
    "message_id",
    "text"
  ],
  "properties": {
    "read_scopes": {{template "shared/read_scopes_schema" .}},
    "machine_id": {
      "type": "string"
    },
    "session_id": {
      "type": "string"
    },
    "task_id": {
      "type": "string"
    },
    "context_id": {
      "type": "string"
    },
    "message_id": {
      "type": "string"
    },
    "text": {
      "type": "string",
      "maxLength": 12000
    },
    "wake": {
      "type": "boolean"
    },
    "priority": {
      "type": "string",
      "enum": ["normal", "urgent", "p0"]
    },
    "owner_authorized": {
      "type": "boolean"
    },
    "interrupt": {
      "type": "boolean"
    },
    "cwd": {
      "type": "string"
    },
    "runtime": {
      "type": "string"
    },
    "channel": {
      "type": "string"
    },
    "launcher": {
      "type": "string"
    },
    "model": {
      "type": "string"
    },
    "effort": {
      "type": "string"
    },
    "speed": {
      "type": "string",
      "enum": ["standard", "fast", "ultrafast"]
    },
    "capability": {
      "type": "string",
      "enum": ["readonly", "plan", "workspace", "full"]
    },
    "tier": {
      "type": "string"
    },
    "permission_mode": {
      "type": "string"
    }
  }
}
```
