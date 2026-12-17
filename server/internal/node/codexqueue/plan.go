package codexqueue

import (
	"encoding/json"
	"strings"
)

type entryInput struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// Entry is one entry of a Codex app-server thread's persistent queue (`thread/queue/list`).
type Entry struct {
	id                  string
	clientUserMessageID string
	clientID            string
	input               []entryInput
}

// NewTextEntry builds a text-only queue entry.
func NewTextEntry(id, text string) Entry {
	return Entry{
		id:    id,
		input: []entryInput{{Type: "text", Text: text}},
	}
}

// UnmarshalJSON decodes a `thread/queue/list` JSON item into Entry.
func (e *Entry) UnmarshalJSON(data []byte) error {
	var raw struct {
		ID                  string       `json:"id"`
		ClientUserMessageID string       `json:"clientUserMessageId"`
		ClientID            string       `json:"client_id"`
		Input               []entryInput `json:"input"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	e.id = raw.ID
	e.clientUserMessageID = raw.ClientUserMessageID
	e.clientID = raw.ClientID
	e.input = raw.Input
	return nil
}

// ID returns the persistent queuedSubmissionId.
func (e Entry) ID() string {
	return e.id
}

// HasID reports whether the entry carries a persistent queuedSubmissionId.
func (e Entry) HasID() bool {
	return e.id != ""
}

// ClientMsgID returns the trimmed Persona client message id carried by the entry, if any.
func (e Entry) ClientMsgID() string {
	return FirstTrimmedNonEmpty(e.clientUserMessageID, e.clientID)
}

// Text concatenates the entry's text input items separated by newlines.
func (e Entry) Text() string {
	out := ""
	for _, in := range e.input {
		if in.Type == "text" && in.Text != "" {
			if out != "" {
				out += "\n"
			}
			out += in.Text
		}
	}
	return out
}

// TextOnly reports whether the entry contains at least one input and only text items.
func (e Entry) TextOnly() bool {
	if len(e.input) == 0 {
		return false
	}
	for _, in := range e.input {
		if in.Type != "text" {
			return false
		}
	}
	return true
}

// ExtractSnapshot returns non-empty display texts and Persona client message ids from queue entries.
func ExtractSnapshot(entries []Entry) (texts, clientIDs []string) {
	texts = make([]string, 0, len(entries))
	clientIDs = make([]string, 0, len(entries))
	for _, e := range entries {
		if tx := e.Text(); tx != "" {
			texts = append(texts, tx)
		}
		if cid := e.ClientMsgID(); cid != "" {
			clientIDs = append(clientIDs, cid)
		}
	}
	return texts, clientIDs
}

// ContainsClientID reports whether ids contains target case-insensitively.
func ContainsClientID(ids []string, target string) bool {
	if target == "" {
		return false
	}
	for _, cid := range ids {
		if cid != "" && strings.EqualFold(cid, target) {
			return true
		}
	}
	return false
}
