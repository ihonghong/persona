package schedule

import (
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
)

var (
	// ownerWatchCreateRe matches explicit watch/alert creation phrasing in Chinese,
	// English, and Japanese. Matched only against hub-vouched text from the owner's
	// current turn via schedule_consent.go's VerifiedOwnerTurnTexts.
	ownerWatchCreateRe = lazyre.New(`(?i)` + strings.Join([]string{
		// Chinese watch / alert / tell-me phrasing
		`盯(?:一下|下|着|住|事|紧)?`, // i18n-ignore: matches owner's Chinese watch request
		`关注(?:一下|下|着)?`,      // i18n-ignore: matches owner's Chinese watch request
		`(?:建|加|设|开)(?:一个|个|条)?(?:盯事|监控|监听|订阅提醒|提醒规则)`, // i18n-ignore: matches owner's Chinese watch request
		`(?:有|收到|来了|发来|发了|提到|提及|出现|更新|发布|@我|艾特我).{0,24}(?:告诉我|通知我|提醒我|叫我|推给我|发给我|发我|私我|说一声|喊我|报一声|汇报|汇总|总结|帮我看|帮我读|帮我处理)`, // i18n-ignore: matches owner's Chinese watch request
		`(?:告诉我|通知我|提醒我|推给我|发给我|叫我).{0,16}(?:有|收到|来了|提到|更新|发布|新邮件|新消息|新动态|邮件|消息|群|仓库|订阅)`,                                 // i18n-ignore: matches owner's Chinese watch request
		// English watch / alert / notify-on-event phrasing
		`\b(?:watch|watching|monitor|monitoring|keep\s+an?\s+eye\s+on|alert\s+me|notify\s+me|ping\s+me|tell\s+me|let\s+me\s+know|message\s+me)\b`,
		`\b(?:whenever|when|if|next\s+time)\b.{0,40}\b(?:email|emails|mail|mails|message|messages|mentions?|says?|posts?|publishes?|updates?|opens?|merges?|comments?|replies?|arrives?|comes?\s+in)\b`,
		// Japanese watch / alert phrasing
		`監視|見張|ウォッチ|通知して|教えて|知らせて|連絡して|リマインドして`,                                    // i18n-ignore: matches owner's Japanese watch request
		`(?:メール|メッセージ|投稿|更新|メンション|届いたら|来たら|出たら).{0,20}(?:教えて|通知|知らせ|連絡|まとめ|要約|確認)`, // i18n-ignore: matches owner's Japanese watch request
	}, `|`))

	ownerWatchTargetRe = lazyre.New(`(?i)盯事|盯|监控|监听|提醒规则|watch|alert|ウォッチ|監視`) // i18n-ignore: matches owner's watch target phrasing
)

// OwnerTextRequestsWatchCreate reports whether vouched owner turn text explicitly requests creating a watch rule.
func OwnerTextRequestsWatchCreate(text string) bool {
	return ownerWatchCreateRe.MatchString(text)
}

// OwnerTextRequestsWatchResume reports whether vouched owner turn text explicitly requests resuming a watch rule.
func OwnerTextRequestsWatchResume(text, watchID, watchTitle string) bool {
	if !OwnerRecurringEditActionRe.MatchString(text) {
		return false
	}
	if ownerWatchTargetRe.MatchString(text) || ownerWatchCreateRe.MatchString(text) {
		return true
	}
	lowerText := strings.ToLower(text)
	if id := strings.TrimSpace(watchID); id != "" && strings.Contains(lowerText, strings.ToLower(id)) {
		return true
	}
	if title := strings.TrimSpace(watchTitle); title != "" {
		minRunes := 3
		if len(title) > utf8.RuneCountInString(title) {
			minRunes = 2
		}
		if utf8.RuneCountInString(title) >= minRunes && strings.Contains(lowerText, strings.ToLower(title)) {
			return true
		}
	}
	return false
}

// ExternalWatchApprovalSummary formats the approval card and audit summary for creating or resuming a watch rule.
func ExternalWatchApprovalSummary(l i18n.Lang, resume bool, source string, spec w.ExternalWatchInput) string {
	const prefix = "assistant-external_watches."
	key := prefix + "create_watch"
	if resume {
		key = prefix + "resume_watch"
	}
	parts := []string{i18n.T(l, key, i18n.Args{"title": spec.Title, "source": source})}
	if len(spec.PreFilter.Kinds) > 0 {
		parts = append(parts, i18n.T(l, prefix+"filter_kinds", i18n.Args{"value": strings.Join(spec.PreFilter.Kinds, ", ")}))
	}
	if len(spec.PreFilter.Senders) > 0 {
		parts = append(parts, i18n.T(l, prefix+"filter_senders", i18n.Args{"value": strings.Join(spec.PreFilter.Senders, ", ")}))
	}
	if len(spec.PreFilter.Keywords) > 0 {
		parts = append(parts, i18n.T(l, prefix+"filter_keywords", i18n.Args{"value": strings.Join(spec.PreFilter.Keywords, ", ")}))
	}
	if len(spec.PreFilter.Mentions) > 0 {
		mentions := make([]string, 0, len(spec.PreFilter.Mentions))
		for _, term := range spec.PreFilter.Mentions {
			if label, ok := inboxview.WatchMentionDirectMessagesLabel(l, term); ok {
				term = label
			}
			mentions = append(mentions, term)
		}
		parts = append(parts, i18n.T(l, prefix+"filter_mentions", i18n.Args{"value": strings.Join(mentions, ", ")}))
	}
	if spec.OnMatch == w.ExternalWatchActionWake {
		parts = append(parts, i18n.T(l, prefix+"on_match_wake"))
	} else {
		parts = append(parts, i18n.T(l, prefix+"on_match_notify"))
	}
	if spec.AckText != "" {
		parts = append(parts,
			i18n.T(l, prefix+"ack_reply", i18n.Args{"text": i18n.Verbatim(spec.AckText)}),
			i18n.T(l, prefix+"ack_limits"))
	}
	if spec.OneShot {
		parts = append(parts, i18n.T(l, prefix+"one_shot"))
	} else {
		parts = append(parts, i18n.T(l, prefix+"standing"))
	}
	return strings.Join(parts, "\n")
}
