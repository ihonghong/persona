package larkcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/connectorwire"
	adapter "github.com/nwverse/persona/server/internal/modules/lark/larkcli"
)

var errReplyVisibilityDenied = errors.New("lark-cli: this chat is excluded from AI and knowledge-base reads")

func parseExcludedChatIDs(raw json.RawMessage) (map[string]struct{}, error) {
	var values []string
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &values); err != nil {
			return nil, fmt.Errorf("options.inbox_exclude_chats: must be an array of chat ids")
		}
	}
	ids := make(map[string]struct{}, len(values))
	for _, id := range values {
		id = strings.TrimSpace(id)
		if id == "" {
			return nil, fmt.Errorf("options.inbox_exclude_chats contains an empty chat id")
		}
		if len(id) > 256 {
			return nil, fmt.Errorf("options.inbox_exclude_chats chat id is too long")
		}
		if _, exists := ids[id]; exists {
			return nil, fmt.Errorf("options.inbox_exclude_chats contains a duplicate chat id")
		}
		ids[id] = struct{}{}
	}
	return ids, nil
}

func directChatType(chatType, chatMode string) (direct, known bool) {
	values := []string{strings.ToLower(strings.TrimSpace(chatType)), strings.ToLower(strings.TrimSpace(chatMode))}
	for _, kind := range values {
		if kind == "p2p" || kind == "direct" {
			return true, true
		}
	}
	for _, kind := range values {
		switch kind {
		case "group", "topic":
			return false, true
		}
	}
	return false, false
}

type replyVisibilityPolicy struct {
	invalid  bool
	excluded map[string]struct{}
	direct   bool
	enabled  bool
}

// replyVisibilityPolicyLocked takes one immutable union of connector-local and manager-owned controls. A result page
// uses this single snapshot for every row, so a concurrent options update cannot mix two authorization decisions.
func (c *Connector) replyVisibilityPolicyLocked() replyVisibilityPolicy {
	p := replyVisibilityPolicy{
		invalid: c.managedInboxVisibilityInvalid,
		direct:  c.inboxExcludeDirectChats || c.managedInboxExcludeDirectChats,
	}
	p.enabled = p.invalid || p.direct || len(c.inboxExcludeChats) > 0 || len(c.managedInboxExcludeChats) > 0
	if p.enabled {
		p.excluded = make(map[string]struct{}, len(c.inboxExcludeChats)+len(c.managedInboxExcludeChats))
		for id := range c.inboxExcludeChats {
			p.excluded[id] = struct{}{}
		}
		for id := range c.managedInboxExcludeChats {
			p.excluded[id] = struct{}{}
		}
	}
	return p
}

func (c *Connector) replyVisibilityPolicy() replyVisibilityPolicy {
	c.inboxMu.Lock()
	defer c.inboxMu.Unlock()
	return c.replyVisibilityPolicyLocked()
}

func (c *Connector) replyVisibilityPolicyFor(ctx context.Context) replyVisibilityPolicy {
	p := c.replyVisibilityPolicy()
	if connectorwire.GroupRead(ctx) {
		p.enabled, p.direct = true, true
	}
	return p
}

func replyDirectChatType(chatType, chatMode string, isGroup adapter.ChatGroupFlag) (direct, known, consistent bool) {
	direct, known = directChatType(chatType, chatMode)
	switch isGroup {
	case adapter.ChatGroupUnspecified:
		return direct, known, true
	case adapter.ChatGroupTrue:
		if known && direct {
			return false, false, false
		}
		return false, true, true
	case adapter.ChatGroupFalse:
		if known && !direct {
			return false, false, false
		}
		return true, true, true
	default:
		return false, false, false
	}
}

func (p replyVisibilityPolicy) chatExcluded(chatID, chatType, chatMode string, isGroup adapter.ChatGroupFlag) bool {
	if !p.enabled {
		return false
	}
	chatID = strings.TrimSpace(chatID)
	if p.invalid || chatID == "" {
		return true
	}
	if _, listed := p.excluded[chatID]; listed {
		return true
	}
	direct, known, consistent := replyDirectChatType(chatType, chatMode, isGroup)
	if !consistent {
		return true
	}
	return p.direct && (!known || direct)
}

func (c *Connector) replyChatExcludedLocked(chatID, chatType, chatMode string) bool {
	return c.replyVisibilityPolicyLocked().chatExcluded(chatID, chatType, chatMode, adapter.ChatGroupUnspecified)
}

func (c *Connector) replyChatExcluded(chatID, chatType, chatMode string, isGroup ...adapter.ChatGroupFlag) bool {
	if len(isGroup) > 1 {
		return true
	}
	group := adapter.ChatGroupUnspecified
	if len(isGroup) == 1 {
		group = isGroup[0]
	}
	return c.replyVisibilityPolicy().chatExcluded(chatID, chatType, chatMode, group)
}

func (c *Connector) replyMessageExcluded(message adapter.Message) bool {
	return c.replyVisibilityPolicy().chatExcluded(message.ChatID, message.ChatType, message.ChatMode, message.IsGroup)
}

func (c *Connector) replyThingExcluded(thing connectorwire.InboxThing) bool {
	c.inboxMu.Lock()
	defer c.inboxMu.Unlock()
	return c.replyThingExcludedLocked(thing)
}

func (c *Connector) replyThingExcludedLocked(thing connectorwire.InboxThing) bool {
	chatID := ""
	for _, tag := range thing.Tags {
		if tag.Key == connectorwire.TagChat {
			chatID = tag.Value
			break
		}
	}
	kind := ""
	switch thing.Kind {
	case "dm", "bot":
		kind = "p2p"
	case "group", "mention", connectorwire.OwnerPromiseKind:
		kind = "group"
	}
	return c.replyVisibilityPolicyLocked().chatExcluded(chatID, kind, "", adapter.ChatGroupUnspecified)
}

// SetManagedInboxVisibility applies manager.json's central boundary without persisting it in connector options.
// Invalid input fails the whole source closed: a malformed privacy boundary must not silently select legacy reads.
func (c *Connector) SetManagedInboxVisibility(chats []string, direct bool) error {
	raw, _ := json.Marshal(chats)
	excluded, err := parseExcludedChatIDs(raw)
	c.inboxMu.Lock()
	c.managedInboxVisibilityInvalid = err != nil
	c.managedInboxExcludeChats = excluded
	c.managedInboxExcludeDirectChats = direct
	c.inboxMu.Unlock()
	return err
}

func (c *Connector) replyVisibilityEnabled() bool {
	return c.replyVisibilityPolicy().enabled
}

func filterReplyChatsWithPolicy(page adapter.ChatList, policy replyVisibilityPolicy) adapter.ChatList {
	if !policy.enabled {
		return page
	}
	visible := make([]adapter.Chat, 0, len(page.Chats))
	for _, chat := range page.Chats {
		if !policy.chatExcluded(chat.ChatID, chat.ChatType, chat.ChatMode, chat.IsGroup) {
			visible = append(visible, chat)
		}
	}
	page.Chats = visible
	page.Total = len(visible)
	return page
}

func (c *Connector) filterReplyChats(ctx context.Context, page adapter.ChatList) adapter.ChatList {
	return filterReplyChatsWithPolicy(page, c.replyVisibilityPolicyFor(ctx))
}

func filterReplyMessagesWithPolicy(page adapter.MessagePage, policy replyVisibilityPolicy) adapter.MessagePage {
	if !policy.enabled {
		return page
	}
	visible := make([]adapter.Message, 0, len(page.Messages))
	for _, message := range page.Messages {
		if !policy.chatExcluded(message.ChatID, message.ChatType, message.ChatMode, message.IsGroup) {
			visible = append(visible, message)
		}
	}
	page.Messages = visible
	page.Total = len(visible)
	return page
}

func (c *Connector) filterReplyMessages(page adapter.MessagePage) adapter.MessagePage {
	return filterReplyMessagesWithPolicy(page, c.replyVisibilityPolicy())
}

// filterReplySearch is the connector-side result boundary. The manager repeats it before model delivery. Disabled
// controls preserve the provider's bytes; enabled controls accept only the normalized message/chat envelopes and drop
// every row whose chat cannot be verified. Malformed results fail the whole call rather than leaking an unfiltered row.
func (c *Connector) filterReplySearch(ctx context.Context, kind string, raw json.RawMessage) (string, error) {
	policy := c.replyVisibilityPolicyFor(ctx)
	if !policy.enabled {
		return string(raw), nil
	}
	switch kind {
	case "", "messages":
		var page adapter.MessagePage
		if err := json.Unmarshal(raw, &page); err != nil {
			return "", errors.New("lark-cli: cannot enforce chat visibility on malformed message search results")
		}
		return marshal(filterReplyMessagesWithPolicy(page, policy), nil)
	case "chats":
		var page adapter.ChatList
		if err := json.Unmarshal(raw, &page); err != nil {
			return "", errors.New("lark-cli: cannot enforce chat visibility on malformed chat search results")
		}
		return marshal(filterReplyChatsWithPolicy(page, policy), nil)
	default:
		return string(raw), nil
	}
}

// checkReplyChat vetoes a model/KB target before any message-body read. Explicit exclusions need no subprocess. The
// all-direct-chats switch uses one single-chat metadata read; an absent or unknown type fails closed. Thread-only reads
// have no verifiable chat and are refused whenever either control is enabled.
func (c *Connector) checkReplyChat(ctx context.Context, chatID string) error {
	chatID = strings.TrimSpace(chatID)
	c.inboxMu.Lock()
	_, listed := c.inboxExcludeChats[chatID]
	_, managedListed := c.managedInboxExcludeChats[chatID]
	listed = listed || managedListed
	allDirect := c.inboxExcludeDirectChats || c.managedInboxExcludeDirectChats || connectorwire.GroupRead(ctx)
	invalid := c.managedInboxVisibilityInvalid
	enabled := invalid || allDirect || len(c.inboxExcludeChats) > 0 || len(c.managedInboxExcludeChats) > 0
	c.inboxMu.Unlock()
	if !enabled {
		return nil
	}
	if invalid || chatID == "" || listed {
		return errReplyVisibilityDenied
	}
	if !allDirect {
		return nil
	}
	chat, err := c.runner.GetChat(ctx, chatID)
	if err != nil {
		return errReplyVisibilityDenied
	}
	direct, known, consistent := replyDirectChatType(chat.ChatType, chat.ChatMode, chat.IsGroup)
	if consistent && known && !direct {
		return nil
	}
	return errReplyVisibilityDenied
}
