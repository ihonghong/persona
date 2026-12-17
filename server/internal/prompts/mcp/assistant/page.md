Draft via view, from_view (own card, shown version) or watch. Owner keeps. Bind schedule_routine.page_id now. Update replaces view/watch (kept: get first, keep item keys). Kept display fixed. Alert edits disable alerts. Patch kept pages only. Get on conflict. Reuse key for retries. Ask before resuming paused/restored. Remove needs reason.{{template "shared/mcp_language" .}}

```json
{
  "type": "object", "required": ["action"], "additionalProperties": false,
  "properties": {
    "action": {"type": "string", "enum": ["create", "update", "patch", "get", "list", "remove"]},
    "id": {"type": "string"},
    "title": {"type": "string", "maxLength": 40, "description": "sidebar name"},
    "icon": {"type": "string"},
    "why": {"type": "string", "maxLength": 200},
    "view": {"type": "object", "description": "reply/open/push.page/pop. No html/image."},
    "from_view": {
      "type": "object",
      "required": ["id", "version"], "additionalProperties": false,
      "properties": {"id": {"type": "string", "description": "view_show ID"}, "version": {"type": "integer", "minimum": 1}}
    },
    "watch": {"type": ["object", "null"], "description": "{question,display(number|status|table|trend),unit?,columns?,alert?:{when,value}}; null clears draft"},
    "reading": {"type": "object", "description": "{value}|{status,text?}|{rows}"},
    "items": {"type": "array", "items": {"type": "object"}, "description": "<=50 items, same key+type"},
    "alert_text": {"type": "string", "maxLength": 120},
    "version": {"type": "integer"},
    "expected_version": {"type":"integer","minimum":1,"maximum":9007199254740990},
    "idempotency_key": {"type":"string","minLength":1,"maxLength":128,"pattern":"\\S"},
    "note": {"type": "string", "maxLength": 120, "description": "history"},
    "reason": {"type": "string", "maxLength": 200}
  }
}
```
