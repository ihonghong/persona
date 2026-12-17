package node

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// larkPreviewMaxBodyRunes caps the previewed body when no custom cap is configured. A longer body is cut and
	// flagged Truncated, never passed off as complete.
	larkPreviewMaxBodyRunes    = 8000
	larkPreviewMinBodyRunes    = 200
	larkPreviewMaxBodyCapRunes = 16000
	// larkPreviewMaxMentions bounds the mention chips of one preview.
	larkPreviewMaxMentions = 20
	// larkPreviewMaxMentionRunes bounds one mention label.
	larkPreviewMaxMentionRunes = 80
)

var (
	// larkAtTagRe matches `<at user_id="ou_x">Name</at>` and returns the display name.
	larkAtTagRe = lazyre.New(`<at\b[^>]*>([^<]*)</at>`)
	// larkAtNameRe matches a plain `@name` that starts the text or follows whitespace, so addresses such as
	// `a@b.example` are not read as mentions.
	larkAtNameRe = lazyre.New(`(?:^|\s)@([\p{L}\p{N}_.\-]{1,64})`)
)

// larkPreviewVerdictEligible reports whether v is exactly one gated call and nothing else, so the whole command is
// that one message and no other command can ride along unseen. It only gates a display; it decides nothing.
func larkPreviewVerdictEligible(v larkVerdict) bool {
	return len(v.Calls) == 1 && v.Deny == "" && !v.Other && !v.Unsure && !v.Unparsed && !v.Unknown && !v.Dynamic &&
		len(v.Unread) == 0 && !v.NonCallMentionsGateOrCLI && !v.ExecutableEnv
}

func larkPreviewEnabled(cfg proto.AssistantLark) bool {
	return cfg.ApprovalInlinePreview.Shown()
}

func larkPreviewMaxRunes(cfg proto.AssistantLark) int {
	if cfg.ApprovalInlinePreviewMaxChars <= 0 {
		return larkPreviewMaxBodyRunes
	}
	if cfg.ApprovalInlinePreviewMaxChars < larkPreviewMinBodyRunes {
		return larkPreviewMinBodyRunes
	}
	if cfg.ApprovalInlinePreviewMaxChars > larkPreviewMaxBodyCapRunes {
		return larkPreviewMaxBodyCapRunes
	}
	return cfg.ApprovalInlinePreviewMaxChars
}

// larkMessagePreviewForCalls previews the single call, or nil when inline preview is disabled, there is not
// exactly one call, or it cannot be parsed unambiguously. contexts are the call-aligned metadata lookups of
// larkCardContexts.
func larkMessagePreviewForCalls(cfg proto.AssistantLark, calls []larkCall, contexts []larkCardContext) *proto.ApprovalMessagePreview {
	if !larkPreviewEnabled(cfg) || len(calls) != 1 {
		return nil
	}
	var meta larkCardContext
	if len(contexts) == 1 {
		meta = contexts[0]
	}
	return larkMessagePreviewWithLimit(calls[0], meta, larkPreviewMaxRunes(cfg))
}

// larkMessagePreviewForVerdict previews a whole-command card (a command_gate rule or an unclassified wrapper) only
// when inline preview is enabled and the command is one clean send/reply call. The metadata lookup is the same
// bounded, read-only one the summary uses.
func (n *Node) larkMessagePreviewForVerdict(ctx context.Context, cfg proto.AssistantLark, v larkVerdict) *proto.ApprovalMessagePreview {
	if !larkPreviewEnabled(cfg) || !larkPreviewVerdictEligible(v) || !larkPreviewCallStatic(v.Calls[0]) {
		return nil
	}
	return larkMessagePreviewForCalls(cfg, v.Calls, n.larkCardContexts(ctx, cfg, v.Calls))
}

// larkPreviewCallStatic rejects calls whose text could differ between the card and the send.
func larkPreviewCallStatic(c larkCall) bool {
	return !c.FileBody && !c.OpaqueBody && !c.QueryUnknown && !c.DataInQuery && !c.Unverified && !c.RelFile
}

// larkMessagePreview extracts what one message call would send using the default body rune cap.
func larkMessagePreview(c larkCall, meta larkCardContext) *proto.ApprovalMessagePreview {
	return larkMessagePreviewWithLimit(c, meta, larkPreviewMaxBodyRunes)
}

// larkMessagePreviewWithLimit extracts what one message call would send. It returns nil for anything that is not a
// plain send/reply it can read unambiguously, in which case the card keeps its ordinary detail view.
func larkMessagePreviewWithLimit(c larkCall, meta larkCardContext, maxBodyRunes int) *proto.ApprovalMessagePreview {
	if !larkPreviewCallStatic(c) {
		return nil
	}
	var (
		body, id string
		kind     proto.ApprovalMessageTargetKind
		mentions []string
		topic    bool
	)
	if c.CLI {
		var ok bool
		if body, id, ok = larkCLIMessageParts(c); !ok {
			return nil
		}
	} else {
		parsed, ok := parseCleanLarkMessage(c)
		if !ok {
			return nil
		}
		_, chatID, _, ok := larkEffectiveTarget(c, parsed)
		if !ok {
			return nil
		}
		body, id, mentions, topic = parsed.Text, chatID, parsed.Mentions, parsed.InTopic
	}
	if strings.TrimSpace(body) == "" {
		return nil
	}
	topic = topic || meta.InTopic
	switch {
	case topic:
		kind = proto.ApprovalMessageTargetTopic
	case strings.HasPrefix(id, "oc_"):
		kind = proto.ApprovalMessageTargetGroup
	case strings.HasPrefix(id, "ou_"):
		kind = proto.ApprovalMessageTargetDM
	}
	p := &proto.ApprovalMessagePreview{
		TargetName: larkExcerpt(meta.Chat, 120),
		TargetID:   proto.ApprovalMessageTargetID(larkExcerpt(id, 128)),
		TargetKind: kind,
		Mentions:   larkPreviewMentions(mentions, body),
	}
	p.Body, p.Truncated = larkPreviewBody(body, maxBodyRunes)
	return p
}

// larkPreviewBody keeps the body's newlines and cuts only past maxRunes, reporting the cut.
func larkPreviewBody(body string, maxRunes int) (string, bool) {
	if maxRunes <= 0 {
		maxRunes = larkPreviewMaxBodyRunes
	}
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = strings.ReplaceAll(body, "\r", "\n")
	body = strings.TrimSpace(body)
	if r := []rune(body); len(r) > maxRunes {
		return string(r[:maxRunes]), true
	}
	return body, false
}

// larkPreviewMentions merges the explicit mention list with `<at>` tags and plain `@name` words in the text,
// without duplicates, bounded in count and length.
func larkPreviewMentions(explicit []string, body string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(label string) {
		label = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(label), "@"))
		if label == "" || len(out) >= larkPreviewMaxMentions {
			return
		}
		label = larkExcerpt(label, larkPreviewMaxMentionRunes)
		if !seen[label] {
			seen[label] = true
			out = append(out, label)
		}
	}
	for _, m := range explicit {
		add(m)
	}
	for _, m := range larkAtTagRe.FindAllStringSubmatch(body, larkPreviewMaxMentions) {
		add(m[1])
	}
	for _, m := range larkAtNameRe.FindAllStringSubmatch(body, larkPreviewMaxMentions) {
		add(m[1])
	}
	return out
}

// larkPreviewContentText reads the text of a `--content` JSON payload. Unlike larkNestedText it never falls back
// to the raw string: content that is not a JSON object with a non-empty text field gets no preview.
func larkPreviewContentText(content string) (string, bool) {
	var v struct {
		Text string `json:"text"`
	}
	if json.Unmarshal([]byte(content), &v) != nil {
		return "", false
	}
	text := strings.TrimSpace(v.Text)
	return text, text != ""
}

// larkCLIMessageParts reads the text and target of a static `lark-cli im +messages-send|+messages-reply` call.
// ok is false for any other command, a dynamic ($) argument, or a body it cannot read as plain text.
func larkCLIMessageParts(c larkCall) (body, target string, ok bool) {
	var send bool
	switch c.Path {
	case "/im/+messages-send":
		send = true
	case "/im/+messages-reply":
	default:
		return "", "", false
	}
	for _, a := range c.Args {
		if strings.Contains(a, "$") {
			return "", "", false
		}
	}
	for _, name := range []string{"--text", "--markdown"} {
		if v := flagValue(c.Args, name); v != "" {
			if body != "" {
				return "", "", false // two bodies: ambiguous
			}
			body = v
		}
	}
	if content := flagValue(c.Args, "--content"); content != "" {
		if body != "" {
			return "", "", false
		}
		var ok bool
		if body, ok = larkPreviewContentText(content); !ok {
			return "", "", false
		}
	}
	if hasUnsafeDisplay(body, true) {
		return "", "", false
	}
	if send {
		target = flagValue(c.Args, "--chat-id")
		if user := flagValue(c.Args, "--user-id"); user != "" {
			if target != "" {
				return "", "", false
			}
			target = user
		}
		if target == "" {
			return "", "", false
		}
	} else if flagValue(c.Args, "--message-id") == "" {
		return "", "", false
	}
	return body, target, body != ""
}
