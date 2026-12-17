Batch 1-8 Lark/Feishu messages for one owner review; sends nothing. Run each approved command once as given. Rules: persona-work references/conversations.md.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["items"],
  "additionalProperties": false,
  "properties": {
    "items": {
      "type": "array",
      "minItems": 1,
      "maxItems": 8,
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["connector", "command", "account", "path", "text"],
        "properties": {
          "connector": {"type": "string", "enum": ["lark"]},
          "command": {"type": "string"},
          "account": {"type": "string"},
          "path": {"type": "string"},
          "query": {"type": "string"},
          "text": {"type": "string"}
        }
      }
    }
  }
}
```
