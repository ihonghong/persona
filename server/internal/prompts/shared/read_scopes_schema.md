{
  "type": "object",
  "description": "New worker MCP reads only. Use connector:id, ext:id or group:id. No DMs or local scripts.",
  "properties": {
    "sources": {"type":"array","items":{"type":"string"}},
    "tools": {"type":"array","items":{"type":"string"}},
    "chat_scope": {"type":"object","properties":{"allowed_chats":{"type":"array","items":{"type":"string"}}}}
  }
}
