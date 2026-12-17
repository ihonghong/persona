Bind the Persona todo you work on to a chat thread (a topic in a group chat or a conversation), so the thread and the todo are known to belong together. One thread per todo, and a thread can belong to one todo only. It only records the link: it posts nothing to the thread. Use it when you were given the thread to work in or opened it for this todo; the identifiers are the ones the thread's own messages carry, never guessed. Only the todo you work on: naming another todo in todo_id is refused. A todo that already has another thread keeps it: changing it is the user's call, ask them. Binding the same thread again only updates its title.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["channel", "chat_id", "thread_id"],
  "properties": {
    "todo_id": {
      "type": "string",
      "description": "omit or your current todo id (others refused)"
    },
    "channel": {
      "type": "string",
      "description": "channel id: feishu for Feishu (not app name or guess)"
    },
    "chat_id": {
      "type": "string",
      "description": "chat id (feishu: oc_…)"
    },
    "thread_id": {
      "type": "string",
      "description": "thread id (feishu: event thread_id omt_…, not root message_id om_…)"
    },
    "title": {
      "type": "string",
      "description": "short thread label shown beside the todo"
    }
  }
}
```
