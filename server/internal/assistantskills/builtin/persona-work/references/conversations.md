# Persona conversations

Identify the chat and its current tags with `conversations_list` in the current space. Resolve ambiguous matches before editing. `conversation_tags_set(id, tags)` replaces the full set. Preserve unaffected tags and use `tags: []` only when asked to clear them all.

Use `conversation_rename` for ordinary chats. Main has no title and handles direction renaming. Archive only on request. Find the matching archived chat before restoring it with `conversation_unarchive`.

Use `conversation_new` to start a separate conversation and `conversation_send` to deliver a requested message. A queued receipt means the message is scheduled for delivery.

## `propose_external_actions` (batch owner review for Lark messages)

Use this for 1–8 distinct, ready-to-send personal Lark or Feishu text messages that go through a proxy-authenticated Agent API command, instead of asking for send permission in prose. The tool only builds the owner review card; it sends nothing.

Each item needs the exact `command` name, `account` number (`"1"` for the primary account), `path` without `/agent/v1` and without a query, optional raw `query` (only `ol_account` matching the account), and the full `text`. Supported POST paths:

- `/conversations/{chat}/messages`
- `/conversations/{chat}/messages/{message}/replies`
- `/messages/{message}/replies`

Only after explicit owner approval, run each command separately, once, in this conversation, with precisely that account, path, query and JSON body `{"text":"..."}`. Never add fields, infer consent from an ordinary answer, or retry a send whose outcome is uncertain. If the tool is unavailable, use the usual gated command for separate confirmation. Do not use it for lark-cli, bot sends, email or document edits.
