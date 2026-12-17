package larkcli

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	adapter "github.com/nwverse/persona/server/internal/modules/lark/larkcli"
)

const urgentCallSettingsKey = "assistant.urgent_call"

// Structured oncall card extraction (M1):
//   - Only bot senders (never human users);
//   - Only explicit card-level owner assignment or direct @owner on this card (never topic-inherited mention,
//     never @all, and never a card assigned to a peer that merely cc's the owner);
//   - Rejects resolved/recovered notices;
//   - Header severity tag (P0..P3) takes precedence over body; body matches only standalone labeled severity fields;
//   - Active Oncall signal is emitted ONLY when the sender (and optional chat filter) is in the owner's explicit
//     trusted oncall whitelist; unobserved/untrusted valid bot P0/P1 cards emit OncallCandidate for Settings pre-fill.
var (
	// Explicit bracketed severity tag in an interactive card header title: [P0]..[P3], 【P0】..【P3】, [SEV0]..[SEV3].
	oncallHeaderSeverityRe = lazyre.New(`(?i)(?:^|\s)(?:\[|【)\s*(P[0-3]|SEV[- ]?[0-3])\s*(?:\]|】)`) // i18n-ignore
	// Standalone labeled severity field in card body (anchored to end-of-line so prose like "Level: P0 when >99%" never matches).
	oncallSeverityFieldRe = lazyre.New(`(?i)^(?:severity|priority|alert[- ]?level|incident[- ]?level|告警级别|故障等级|事件等级|严重程度|优先级)\s*[:：]\s*(?:【|\[)?\s*(P[0-3]|SEV[- ]?[0-3]|S[0-3])\s*(?:\]|】)?\s*$`) // i18n-ignore
	// Ticket or incident reference field inside an interactive card.
	oncallTicketFieldRe = lazyre.New(`(?i)^(?:ticket|incident|case|oncall(?:\s+id)?|工单(?:号|编号)?|事件编号)\s*[:：]\s*([A-Za-z0-9#_-]{2,48})\b`) // i18n-ignore
	// Recovery/resolved indicators in header titles (ignoring negated phrases like "not resolved" / "unresolved").
	oncallHeaderResolvedRe    = lazyre.New(`(?i)(?:\b(?:resolved|recovered|restored|auto[- ]?resolved)\b|已恢复|已解决|恢复通知)`) // i18n-ignore
	oncallHeaderNotResolvedRe = lazyre.New(`(?i)\b(?:not\s+resolved|not\s+recovered|un[- ]?resolved)\b`)                 // i18n-ignore
	// Recovery/resolved status field or standalone banner in card body (does not match prose like "Runbook: if not resolved in 10 min, escalate").
	oncallBodyResolvedRe = lazyre.New(`(?i)(?:^\s*(?:status|state|alert[- ]?status|状态|当前状态)\s*[:：]\s*(?:resolved|recovered|closed|restored|auto[- ]?resolved|已恢复|已解决)\b|^\s*(?:【|\[)?\s*(?:resolved|recovered|restored|auto[- ]?resolved|已恢复|已解决|恢复通知)\s*(?:\]|】)?\s*$)`) // i18n-ignore
)

// SetOncallTrustedSources configures the explicit trusted oncall bot senders (app_id / bot open_id)
// and optional chat IDs on this connector. When senders is empty, no card emits an active Oncall signal.
func (c *Connector) SetOncallTrustedSources(senders, chats []string) {
	c.inboxMu.Lock()
	defer c.inboxMu.Unlock()
	c.oncallTrustedSenders = toStringSet(senders)
	c.oncallTrustedChats = toStringSet(chats)
}

func toStringSet(items []string) map[string]struct{} {
	if len(items) == 0 {
		return nil
	}
	out := make(map[string]struct{}, len(items))
	for _, s := range items {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			out[trimmed] = struct{}{}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// loadOncallTrustedSources returns the trusted oncall bot senders and optional chat filter, reading
// assistant.urgent_call from the shared Postgres settings store when configured.
func (c *Connector) loadOncallTrustedSources(ctx context.Context) (senders, chats map[string]struct{}) {
	c.inboxMu.Lock()
	senders, chats = c.oncallTrustedSenders, c.oncallTrustedChats
	store := c.inboxStore
	c.inboxMu.Unlock()
	if len(senders) > 0 || store == nil {
		return senders, chats
	}
	var stored struct {
		Triggers map[string]struct {
			TrustedSenders []string `json:"trusted_senders"`
			TrustedChats   []string `json:"trusted_chats"`
		} `json:"triggers"`
	}
	if ok, err := store.Setting(ctx, urgentCallSettingsKey, &stored); err == nil && ok {
		if trig, exists := stored.Triggers["oncall"]; exists {
			return toStringSet(trig.TrustedSenders), toStringSet(trig.TrustedChats)
		}
	}
	return nil, nil
}

func isBotOncallSender(sender adapter.Sender) (string, bool) {
	if strings.EqualFold(strings.TrimSpace(sender.SenderType), "user") || strings.HasPrefix(strings.TrimSpace(sender.ID), "ou_") {
		return "", false
	}
	appID := strings.TrimSpace(sender.AppID)
	openBotID := strings.TrimSpace(sender.OpenBotID)
	id := strings.TrimSpace(sender.ID)
	if senderIsBot(sender) || appID != "" || openBotID != "" || strings.HasPrefix(id, "cli_") {
		return firstNonEmpty(appID, openBotID, id), true
	}
	return "", false
}

func isTrustedOncallSource(sender adapter.Sender, chatID string, trustedSenders, trustedChats map[string]struct{}) bool {
	if len(trustedSenders) == 0 {
		return false
	}
	matchedSender := false
	for _, id := range []string{strings.TrimSpace(sender.AppID), strings.TrimSpace(sender.OpenBotID), strings.TrimSpace(sender.ID)} {
		if id != "" {
			if _, ok := trustedSenders[id]; ok {
				matchedSender = true
				break
			}
		}
	}
	if !matchedSender {
		return false
	}
	if len(trustedChats) == 0 {
		return true
	}
	_, ok := trustedChats[strings.TrimSpace(chatID)]
	return ok
}

// cardOncallExtract inspects a single Feishu interactive card and returns:
//   - signal: non-nil ONLY when the card is from a trusted bot source, P0/P1, not resolved, and addresses the owner on this card;
//   - candidate: non-nil for any structurally valid bot P0/P1 card addressing the owner (for Settings source pre-fill).
func (c *Connector) cardOncallExtract(
	ctx context.Context,
	message adapter.Message,
	auth adapter.AuthStatus,
	chatName string,
	assigned bool,
) (*connectorwire.OncallSignal, *connectorwire.OncallSourceCandidate) {
	sig, cand := parseCardOncallCandidate(message, auth, chatName, assigned)
	if sig == nil || cand == nil {
		return nil, nil
	}
	trustedSenders, trustedChats := c.loadOncallTrustedSources(ctx)
	if !isTrustedOncallSource(message.Sender, message.ChatID, trustedSenders, trustedChats) {
		return nil, cand
	}
	return sig, cand
}

func extractCardOncall(
	message adapter.Message,
	auth adapter.AuthStatus,
	chatName string,
	assigned bool,
	trustedSenders, trustedChats map[string]struct{},
) (*connectorwire.OncallSignal, *connectorwire.OncallSourceCandidate) {
	sig, cand := parseCardOncallCandidate(message, auth, chatName, assigned)
	if sig == nil || cand == nil {
		return nil, nil
	}
	if !isTrustedOncallSource(message.Sender, message.ChatID, trustedSenders, trustedChats) {
		return nil, cand
	}
	return sig, cand
}

func parseCardOncallCandidate(
	message adapter.Message,
	auth adapter.AuthStatus,
	chatName string,
	assigned bool,
) (*connectorwire.OncallSignal, *connectorwire.OncallSourceCandidate) {
	if message.MsgType != "interactive" || auth.OpenID == "" {
		return nil, nil
	}
	senderApp, okBot := isBotOncallSender(message.Sender)
	if !okBot || senderApp == "" {
		return nil, nil
	}
	var root any
	if json.Unmarshal(message.Content, &root) != nil {
		return nil, nil
	}
	if text, ok := root.(string); ok {
		if json.Unmarshal([]byte(text), &root) != nil {
			return nil, nil
		}
	}
	// If the card explicitly assigns a responsibility role (On-call/Assignee/负责人/值班人) to someone else,
	// a passing cc @owner must NOT trigger an oncall call.
	if !assigned && cardHasResponsibilityRole(root) {
		return nil, nil
	}
	// Addressing must appear on THIS card itself (direct open_id mention or structured card @owner, never @all or topic-level mention).
	cardMentioned := cardDirectlyMentionsOwner(message, root, auth.OpenID)
	if !assigned && !cardMentioned {
		return nil, nil
	}
	sev, ticket := parseInteractiveCardOncall(root)
	if !sev.Known() {
		return nil, nil
	}
	candidate := &connectorwire.OncallSourceCandidate{
		SenderApp:  senderApp,
		SenderName: strings.TrimSpace(message.Sender.Name),
		Chat:       strings.TrimSpace(message.ChatID),
		ChatName:   strings.TrimSpace(chatName),
	}
	return &connectorwire.OncallSignal{
		Severity:   sev,
		SenderApp:  senderApp,
		SenderName: candidate.SenderName,
		Chat:       candidate.Chat,
		ChatName:   candidate.ChatName,
		TicketRef:  ticket,
		Assigned:   assigned,
		Mentioned:  cardMentioned,
		SentAt:     messageTime(message),
	}, candidate
}

// cardDirectlyMentionsOwner reports whether THIS message directly @-mentions ownerOpenID (never @all).
func cardDirectlyMentionsOwner(message adapter.Message, root any, ownerOpenID string) bool {
	if ownerOpenID == "" {
		return false
	}
	for _, m := range message.Mentions {
		if strings.TrimSpace(m.ID) == ownerOpenID && !strings.EqualFold(strings.TrimSpace(m.ID), "all") {
			return true
		}
	}
	var found bool
	var walk func(any)
	walk = func(v any) {
		if found {
			return
		}
		switch x := v.(type) {
		case map[string]any:
			if tag, _ := x["tag"].(string); tag == "at" {
				for _, key := range []string{"user_id", "open_id"} {
					if id, ok := x[key].(string); ok && id == ownerOpenID {
						found = true
						return
					}
				}
			}
			for _, child := range x {
				walk(child)
			}
		case []any:
			for _, child := range x {
				walk(child)
			}
		}
	}
	walk(root)
	return found
}

// cardHasResponsibilityRole reports whether the card contains an explicit responsibility role label (On-call/Assignee/负责人/值班人).
func cardHasResponsibilityRole(root any) bool {
	var found bool
	var walk func(any)
	walk = func(v any) {
		if found {
			return
		}
		switch x := v.(type) {
		case map[string]any:
			if cardRoleElement(x, false) {
				found = true
				return
			}
			for _, child := range x {
				walk(child)
			}
		case []any:
			for _, child := range x {
				walk(child)
			}
		}
	}
	walk(root)
	return found
}

func normalizeCardSeverity(raw string) (connectorwire.OncallSeverity, bool) {
	u := strings.ToUpper(strings.TrimSpace(raw))
	u = strings.ReplaceAll(u, "-", "")
	u = strings.ReplaceAll(u, " ", "")
	switch u {
	case "P0", "SEV0", "S0":
		return connectorwire.OncallSeverityP0, true
	case "P1", "SEV1", "S1":
		return connectorwire.OncallSeverityP1, true
	case "P2", "SEV2", "S2", "P3", "SEV3", "S3":
		// Recognized lower severity: explicitly suppresses body fallback.
		return "", true
	default:
		return "", false
	}
}

func parseInteractiveCardOncall(root any) (connectorwire.OncallSeverity, string) {
	m, ok := root.(map[string]any)
	if !ok {
		return "", ""
	}
	var sev connectorwire.OncallSeverity
	headerHadSeverity := false
	resolved := false
	var ticket string

	// 1. Inspect interactive card header title first (header severity and recovery status take precedence).
	if header, ok := m["header"].(map[string]any); ok {
		if title := cardStringValue(header["title"]); title != "" {
			if oncallHeaderResolvedRe.MatchString(title) && !oncallHeaderNotResolvedRe.MatchString(title) {
				return "", ""
			}
			if match := oncallHeaderSeverityRe.FindStringSubmatch(title); len(match) == 2 {
				s, known := normalizeCardSeverity(match[1])
				if known {
					headerHadSeverity = true
					sev = s
				}
			}
		}
	}
	if headerHadSeverity && !sev.Known() {
		// Header explicitly declared P2/P3: never let body escalation-policy text upgrade it.
		return "", ""
	}

	// 2. Walk structured card elements in sorted key order so severity parsing never depends on Go map iteration order (R8).
	// When the header carries no severity and the body declares multiple conflicting severities (e.g. P2 field + P0 button),
	// fail safe by keeping the lowest severity (P2/P3 suppresses alerting; P0+P1 downgrades to P1) (L-5).
	bodyHadSeverity := false
	bodySuppressed := false
	var walk func(v any)
	walk = func(v any) {
		if resolved {
			return
		}
		switch x := v.(type) {
		case map[string]any:
			for _, key := range []string{"content", "text"} {
				if s, ok := x[key].(string); ok {
					scanStructuredCardLines(s, headerHadSeverity, &bodyHadSeverity, &bodySuppressed, &sev, &ticket, &resolved)
				}
			}
			keys := make([]string, 0, len(x))
			for k := range x {
				if k != "header" {
					keys = append(keys, k)
				}
			}
			sort.Strings(keys)
			for _, k := range keys {
				walk(x[k])
			}
		case []any:
			for _, item := range x {
				walk(item)
			}
		}
	}
	walk(m["elements"])
	if body, ok := m["body"]; ok {
		walk(body)
	}
	if resolved || bodySuppressed {
		return "", ""
	}
	return sev, ticket
}

func cardStringValue(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case map[string]any:
		for _, k := range []string{"content", "text"} {
			if s, ok := x[k].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func scanStructuredCardLines(text string, headerHadSeverity bool, bodyHadSeverity, bodySuppressed *bool, sev *connectorwire.OncallSeverity, ticket *string, resolved *bool) {
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(strings.ReplaceAll(raw, "**", ""))
		if line == "" {
			continue
		}
		if oncallBodyResolvedRe.MatchString(line) {
			*resolved = true
			return
		}
		if !headerHadSeverity && !*bodySuppressed {
			if match := oncallSeverityFieldRe.FindStringSubmatch(line); len(match) == 2 {
				if s, known := normalizeCardSeverity(match[1]); known {
					if !s.Known() {
						// Any explicit P2/P3 body severity field wins fail-safe over higher body labels (L-5).
						*bodyHadSeverity = true
						*bodySuppressed = true
						*sev = ""
					} else if !*bodyHadSeverity {
						*bodyHadSeverity = true
						*sev = s
					} else if *sev == connectorwire.OncallSeverityP0 && s == connectorwire.OncallSeverityP1 {
						*sev = connectorwire.OncallSeverityP1
					}
				}
			}
		}
		if *ticket == "" {
			if match := oncallTicketFieldRe.FindStringSubmatch(line); len(match) == 2 {
				*ticket = strings.TrimSpace(match[1])
			}
		}
	}
}
