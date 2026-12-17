Same-feature follow-ups use task_scope then agent_send on the original Agent, including user_check. distinct_from needs concrete separate scope or independent validation, not deployed/awaiting acceptance/new requirements.

Hand part of your own task to workers. Only delegated leaders have this tool. Each subtask requests a new coding Agent immediately, without a user start card. Set role=worker and omit todo_id (refused). Workers cannot delegate. Run at most 8 workers per task at once. Writable tasks use the default mode unless specified. Set readonly true for read-only work to constrain the first message. The caller's ceiling and runtime support limit permissions. Presets only select launcher, model, effort and speed. They never raise permissions. Codex read-only tasks keep the plan-mode sandbox. Leave machine and cwd out to start the worker where you run. What a worker reports, and when it stops, stalls or waits for review, reaches you as a message that starts with "Persona · supervision"; your own reports still go to whoever handed your task to you. You supervise each worker: give it done_when, and review it with task_review when its supervision message comes. Returns at once, with each worker's to-do; it does not confirm the agent started.{{if .CollaborationRoles}} Choose a worker role handle in `tier`, or omit it to use the default role. Persona tries its ordered fallbacks on the selected computer. Set `model`, `effort` or `speed` only for an explicit user request. For a review or verify stage that needs independent checks, set stages[].parallel_roles to 2-4 unique @roles; every seat checks the same commit read-only, and one merged rework returns to the writer.{{end}}{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": [
    "tasks"
  ],
  "additionalProperties": false,
  "properties": {
    "tasks": {
      "type": "array",
      "minItems": 1,
      "maxItems": 8,
      "items": {
        "type": "object",
        "required": [
          "title",
          "prompt",
          "role",
          "readonly"
        ],
        "additionalProperties": false,
        "properties": {
          "read_scopes": {{template "shared/read_scopes_schema" .}},
          "title": {
            "type": "string",
            "description": "the worker's task in a short line"
          },
          "prompt": {
            "type": "string",
            "description": "the worker's first message: everything it needs to do the work without asking you"
          },
          "agent_notes": {{template "shared/agent_notes_schema" .}},
          "role": {
            "type": "string",
            "enum": ["worker"],
            "description": "required: worker; a worker cannot hand work on"
          },
          "role_pipeline": {
            "type": "object",
            "properties": {
              "enabled": {"type": "boolean"},
              "stages": {
                "type": "array",
                "items": {
                  "type": "object",
                  "properties": {
                    "role": {"type": "string"},
                    "prompt": {"type": "string"}
                  }
                }
              }
            }
          },
          "machine": {
            "type": "string",
            "description": "machine id; empty: the computer you run on"
          },
          "machine_policy": {
            "type": "string",
            "enum": ["fixed", "flexible"],
            "description": "fixed (default): keep this machine; flexible: a failed launcher health check may move it to another computer"
          },
          "cwd": {
            "type": "string",
            "description": "the project directory: absolute path or ~/…; empty: your own directory when the worker runs on your computer"
          },
{{if not .CollaborationRoles}}          "runtime": {
            "type": "string",
            "description": "runtime (claude, codex, agy, etc.)"
          },
{{end}}{{if not .CollaborationRoles}}          "channel": {
            "type": "string",
            "description": "channel on that computer"
          },
{{end}}          "capability": {
            "type": "string",
            "enum": ["readonly", "plan", "workspace", "full"],
            "description": "capability ceiling"
          },
{{if not .CollaborationRoles}}          "launcher": {
            "type": "string",
            "description": "legacy launcher alias; empty: default"
          },
{{end}}          "host": {
            "type": "string",
            "description": "agy (companion) or enabled engine"
          },
          "model": {
            "type": "string",
            "description": "model id; empty: default"
          },
          "tier": {
            "type": "string",
            "description": "{{if .CollaborationRoles}}{{if eq .Lang "ja"}}派遣する協力ロールのハンドル。省略すると既定のロールを使う。{{else if eq .Lang "en"}}Worker collaboration role handle. Omit to use the default role.{{else}}派发角色的句柄，省略时使用默认角色。{{end}}{{else}}optional collaboration role handle; use the snapshot and honor explicit launcher/model/effort/speed{{end}}"
          },
          "speed": {
            "type": "string",
            "enum": ["standard", "fast", "ultrafast"],
            "description": "speed: standard default; Codex fast/ultrafast, Claude fast"
          },
          "effort": {
            "type": "string",
            "description": "explicit effort; omit for default"
          },
          "permission": {
            "type": "string",
            "enum": [
              "bypassPermissions",
              "plan"
            ],
            "description": "legacy mode; empty: default"
          },
          "multi_issue_report": {"type":"boolean","description":"Only for a report investigating several issues; requires a findings list before park or close."},
          "readonly": {
            "type": "boolean",
            "description": "true when the worker only reads (no project file edits); false when it writes files"
          },
          "done_when": {
            "type": "array",
            "maxItems": 6,
            "items": {
              "type": "string"
            },
            "description": "what done means: results the worker must show, one each; the worker is told them"
          },
          "goal": {
            "type": "string",
            "description": "a read-only worker's goal: what you get from it, in one sentence (a writable worker needs done_when instead); estimates are automatic for both"
          },
          "distinct_from": {
            "type": "array",
            "items": {
              "type": "object",
              "required": ["todo_id", "reason"],
              "additionalProperties": false,
              "properties": {
                "todo_id": {"type": "string"},
                "reason": {"type": "string", "minLength": 1}
              }
            },
            "description": "required for each open todo whose saved repository issue/PR link this worker references: its todo_id and why this is separate work, kept in the brief"
          },
          "expect_minutes": {
            "type": "integer",
            "minimum": 0,
            "description": "optional minutes override; omit/0 for comparable history or the 60-minute system_default. Review at 1×; stuck at 1.5× (min 20m); overdue at 3× (min 24h)"
          },
          "why": {
            "type": "string",
            "description": "optional: one line on why this machine and directory"
          }
        }
      }
    }
  }
}
```
