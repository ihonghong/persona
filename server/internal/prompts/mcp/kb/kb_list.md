Browse by importance, relevance and recency. Topics by size, recordings newest first. Local times. Use kb_get or include_provenance for project sources and freshness. Retention recording_text_days/minutes_days (forever by default).{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["kind"],
  "properties": {
    "kind": {
      "type": "string",
      "enum": ["projects", "chats", "people", "docs", "meetings", "events", "recordings", "topics"]
    },
    "tag": {
      "type": "string"
    },
    "include_provenance": {
      "type": "boolean",
      "default": false
    },
    "include_untitled": {
      "type": "boolean",
      "description": "Include untitled items. Default false."
    },
    "body_state": {
      "type": "array",
      "items": {
        "type": "string",
        "pattern": "^(complete|pending_sync|truncated|denied_permission|restricted_l4|unsupported_type|no_minutes|not_found|too_large)?$"
      },
      "description": "Docs, meetings or events. Empty string matches unspecified."
    },
    "limit": {
      "type": "integer",
      "description": "default 30"
    }
  }
}
```
