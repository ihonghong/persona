Spawn an Agent for one bounded part of your assignment in your directory, with the same to-do and supervisor. Define the subtask's scope, what it must not do, and the evidence it must return; never copy the parent assignment verbatim or hand over the whole task. There is one supervised handoff layer: a session already linked as source spawned cannot call task_spawn and must do its own work here. It inherits launch defaults{{if not .InheritSpawnDefaults}} unless you choose a role or override model, effort, or speed{{end}}. Permissions are capped by yours; unknown permissions stay read-only. The receipt identifies the child{{if not .InheritSpawnDefaults}} and its launch{{end}}. Ask your supervisor before retrying an uncertain start.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "read_scopes": {{template "shared/read_scopes_schema" .}},
    "title": {
      "type": "string",
      "description": "Short title for this part of the existing task"
    },
    "prompt": {
      "type": "string",
      "description": "Bounded subtask within the current task: state its scope, what not to do, and the evidence to return; do not copy the parent assignment"
    }{{if not .InheritSpawnDefaults}},
    "tier": { "type": "string", "description": "Collaboration role handle, such as fast or review" },
    "model": { "type": "string", "description": "Explicit model override" },
    "effort": { "type": "string", "description": "Explicit reasoning effort override" },
    "speed": { "type": "string", "description": "Explicit execution speed override" }{{end}}
  },
  "required": ["title", "prompt"],
  "additionalProperties": false
}
```
