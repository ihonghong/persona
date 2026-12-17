package outboundcompose

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/visiblewrite"
)

// GroupReviewMinRecipients is the minimum group size that triggers the Group Review Contract.
// Unknown recipient counts (0) and small groups (< 5) stay quiet with zero live RPCs.
const GroupReviewMinRecipients = 5

// GroupReviewReport is an immutable deterministic evaluation of whether the Group Review Contract
// applies to an outbound message and whether its final text states what decision or judgment
// recipients need to make alongside background, completed scope, and expected reply time.
type GroupReviewReport struct {
	required           bool
	effectivePurpose   visiblewrite.IntentPurpose
	recipientCount     int
	hasDecisionAsk     bool
	missingDecisionAsk bool
	hasBackground      bool
	hasScope           bool
	hasReplyTime       bool
}

// NewGroupReviewReport constructs an immutable GroupReviewReport.
func NewGroupReviewReport(
	required bool,
	effectivePurpose visiblewrite.IntentPurpose,
	recipientCount int,
	hasDecisionAsk bool,
	hasBackground bool,
	hasScope bool,
	hasReplyTime bool,
) GroupReviewReport {
	if recipientCount < 0 {
		recipientCount = 0
	}
	return GroupReviewReport{
		required:           required,
		effectivePurpose:   effectivePurpose,
		recipientCount:     recipientCount,
		hasDecisionAsk:     hasDecisionAsk,
		missingDecisionAsk: required && !hasDecisionAsk,
		hasBackground:      hasBackground,
		hasScope:           hasScope,
		hasReplyTime:       hasReplyTime,
	}
}

func (r GroupReviewReport) Required() bool                               { return r.required }
func (r GroupReviewReport) EffectivePurpose() visiblewrite.IntentPurpose { return r.effectivePurpose }
func (r GroupReviewReport) RecipientCount() int                          { return r.recipientCount }
func (r GroupReviewReport) HasDecisionAsk() bool                         { return r.hasDecisionAsk }
func (r GroupReviewReport) MissingDecisionAsk() bool                     { return r.missingDecisionAsk }
func (r GroupReviewReport) HasBackground() bool                          { return r.hasBackground }
func (r GroupReviewReport) HasScope() bool                               { return r.hasScope }
func (r GroupReviewReport) HasReplyTime() bool                           { return r.hasReplyTime }

// ResolveEffectivePurpose resolves the effective communication purpose for Group Review Contract
// gating. An explicit valid env.Intent() is always respected verbatim and NEVER upgraded (e.g.,
// PurposeReview is never upgraded to PurposeSignoff). When Intent is absent, review or signoff
// asks are detected deterministically from env.Draft() + env.Ask(), excluding pure past-tense
// status reports that carry no active request or question.
func ResolveEffectivePurpose(env visiblewrite.Envelope) visiblewrite.IntentPurpose {
	if intent, ok := env.Intent(); ok && intent.Purpose().Valid() {
		return intent.Purpose()
	}
	ask := stripHTTPURLsForReview(normalizeLF(env.Ask()))
	draft := stripHTTPURLsForReview(normalizeLF(env.Draft()))
	combined := strings.TrimSpace(ask + "\n" + draft)
	if combined == "" {
		return visiblewrite.IntentPurpose{}
	}
	if isPastTenseReviewStatusOnly(combined) {
		return visiblewrite.IntentPurpose{}
	}
	if hasActiveSignoffSignal(combined) {
		return visiblewrite.PurposeSignoff
	}
	if hasActiveReviewSignal(combined) {
		return visiblewrite.PurposeReview
	}
	return visiblewrite.IntentPurpose{}
}

// GroupReviewRequired reports whether the Group Review Contract applies: ONLY when pack is a group
// with >= 5 known recipients and the effective purpose is review or signoff. Fails quiet when
// recipient count is 0 (unknown) or < 5 with zero live RPCs.
func GroupReviewRequired(env visiblewrite.Envelope, pack ContextPack) bool {
	if !pack.IsGroup() || pack.RecipientCount() < GroupReviewMinRecipients {
		return false
	}
	p := ResolveEffectivePurpose(env)
	return p == visiblewrite.PurposeReview || p == visiblewrite.PurposeSignoff
}

// EvaluateGroupReview performs a deterministic, non-blocking post-check on finalText (composed or
// baseline fallback) to verify whether recipients are told what decision or judgment is needed,
// plus presence of why-now background, completed scope, and expected reply time.
func EvaluateGroupReview(finalText string, env visiblewrite.Envelope, pack ContextPack) GroupReviewReport {
	purpose := ResolveEffectivePurpose(env)
	required := pack.IsGroup() &&
		pack.RecipientCount() >= GroupReviewMinRecipients &&
		(purpose == visiblewrite.PurposeReview || purpose == visiblewrite.PurposeSignoff)
	cleaned := stripHTTPURLsForReview(normalizeLF(finalText))
	return NewGroupReviewReport(
		required,
		purpose,
		pack.RecipientCount(),
		textHasDecisionAsk(cleaned),
		textHasBackground(cleaned),
		textHasScope(cleaned),
		textHasReplyTime(cleaned),
	)
}

func isPastTenseReviewStatusOnly(text string) bool {
	if hasActiveRequestCue(text) {
		return false
	}
	low := strings.ToLower(text)
	for _, marker := range []string{
		"已评审", "已审批", "已通过", "已签字", "已拍板", "已定稿",
		"已完成评审", "已完成审批", "通过了审批", "通过了评审",
		"评审通过", "评审已通过", "评审完成", "评审完", "评审完毕", "评审过了", "评审已结束", "评审结束",
		"审批通过", "审批已通过", "审批完成", "审批完", "审批完毕", "签字完成", "拍板完成",
	} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	for _, phrase := range []string{
		"already reviewed", "was reviewed", "has been reviewed", "been reviewed",
		"finished the review", "completed the review", "after the review",
		"review finished", "review completed", "review is done", "review was completed", "review has finished",
		"already approved", "was approved", "has been approved", "been approved",
		"signed off", "signed-off", "got approval", "received approval", "had approval",
	} {
		if strings.Contains(low, phrase) {
			return true
		}
	}
	if hasASCIIWord(low, "reviewed") || hasASCIIWord(low, "approved") {
		return true
	}
	return false
}

func stripNonAskStatusPhrases(text string) string {
	out := text
	for _, p := range []string{
		"请知悉", "请悉知", "请查收", "请放心",
		"不需要再", "不需要", "无需再", "无需", "不必再", "不必", "不用再",
	} {
		out = strings.ReplaceAll(out, p, " ")
	}
	return out
}

func stripNonAskEnglishPhrases(low string) string {
	out := low
	for _, p := range []string{
		"please note", "for your information", "fyi",
		"don't need to review", "do not need to review", "no need to review",
		"don't need to approve", "do not need to approve", "no need to approve",
		"don't need approval", "do not need approval", "no need for approval",
		"don't need to sign off", "do not need to sign off", "no need to sign off",
		"don't need", "do not need", "no need",
	} {
		out = strings.ReplaceAll(out, p, " ")
	}
	return out
}

func hasActiveRequestCue(text string) bool {
	if strings.ContainsAny(text, "?？") {
		return true
	}
	cleaned := stripNonAskStatusPhrases(text)
	for _, cue := range []string{
		"请", "麻烦", "帮忙", "需要", "希望", "建议",
		"看下", "看一下", "确认下", "确认一下", "能否", "是否", "要不要", "待确认", "待决策", "待评审", "待审批",
	} {
		if strings.Contains(cleaned, cue) {
			return true
		}
	}
	low := stripNonAskEnglishPhrases(strings.ToLower(cleaned))
	for _, phrase := range []string{
		"could you", "can you", "would you", "for review", "for sign-off", "for signoff",
		"for sign off", "for approval", "to review", "to approve", "need your", "needs your",
	} {
		if strings.Contains(low, phrase) {
			return true
		}
	}
	for _, w := range []string{"please", "pls", "kindly", "need"} {
		if hasASCIIWord(low, w) {
			return true
		}
	}
	return false
}

func hasActiveSignoffSignal(text string) bool {
	for _, cue := range []string{"审批", "签字", "拍板", "定稿"} {
		if containsNonPastCJKSignal(text, cue) {
			return true
		}
	}
	low := stripNonAskEnglishPhrases(strings.ToLower(text))
	for _, past := range []string{
		"already signed off", "was signed off", "has been signed off",
		"already approved", "was approved", "has been approved",
		"got approval", "received approval", "had approval", "passed approval",
	} {
		low = strings.ReplaceAll(low, past, " ")
	}
	if hasASCIIPhraseWordBounded(low, "sign-off") ||
		hasASCIIPhraseWordBounded(low, "sign off") ||
		hasASCIIWord(low, "signoff") ||
		hasASCIIWord(low, "approve") ||
		hasASCIIWord(low, "approval") {
		return true
	}
	return false
}

func hasActiveReviewSignal(text string) bool {
	for _, cue := range []string{
		"评审", "走查", "看下方案", "看一下方案", "确认方案", "看下文档", "看一下文档",
		"帮忙看下方案", "帮忙看下文档", "看下这个方案", "看一下这个方案", "看下这份方案",
	} {
		if containsNonPastCJKSignal(text, cue) {
			return true
		}
	}
	low := stripNonAskEnglishPhrases(strings.ToLower(text))
	for _, past := range []string{
		"finished the review", "completed the review", "after the review",
		"finished review", "completed review",
		"review finished", "review completed", "review is done", "review was completed", "review has finished",
	} {
		low = strings.ReplaceAll(low, past, " ")
	}
	compact := strings.ReplaceAll(low, " ", "")
	for _, cue := range []string{
		"帮忙review", "请review", "协助review", "看下pr", "看一下pr", "看下mr", "看一下mr",
	} {
		if strings.Contains(compact, cue) {
			return true
		}
	}
	return hasASCIIWord(low, "review")
}

// containsNonPastCJKSignal reports whether text contains cue at least once without an immediate
// past-tense or negation framing ("已", "已经", "已完成", "通过了", "不需要", "无需", "不必",
// "不用再" prefix or "通过", "完成", "完", "完毕", "过了", "结束" suffix). A distant generic word
// never overrides an immediately adjacent past-tense or negated compound.
func containsNonPastCJKSignal(text, cue string) bool {
	for offset := 0; offset < len(text); {
		idx := strings.Index(text[offset:], cue)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(cue)
		prefix := text[:start]
		suffix := text[end:]
		pastPrefix := strings.HasSuffix(prefix, "已") || strings.HasSuffix(prefix, "已经") ||
			strings.HasSuffix(prefix, "已完成") || strings.HasSuffix(prefix, "通过了") ||
			strings.HasSuffix(prefix, "已通过")
		negPrefix := strings.HasSuffix(prefix, "不需要") || strings.HasSuffix(prefix, "不需要再") ||
			strings.HasSuffix(prefix, "无需") || strings.HasSuffix(prefix, "无需再") ||
			strings.HasSuffix(prefix, "不必") || strings.HasSuffix(prefix, "不必再") ||
			strings.HasSuffix(prefix, "不用") || strings.HasSuffix(prefix, "不用再")
		pastSuffix := strings.HasPrefix(suffix, "通过") || strings.HasPrefix(suffix, "已通过") ||
			strings.HasPrefix(suffix, "完成") || strings.HasPrefix(suffix, "完毕") ||
			strings.HasPrefix(suffix, "完") || strings.HasPrefix(suffix, "过了") ||
			strings.HasPrefix(suffix, "结束") || strings.HasPrefix(suffix, "已结束")
		if !pastPrefix && !negPrefix && !pastSuffix {
			return true
		}
		offset = end
	}
	return false
}

func textHasDecisionAsk(cleaned string) bool {
	if strings.TrimSpace(cleaned) == "" {
		return false
	}
	if strings.ContainsAny(cleaned, "?？") {
		return true
	}
	// Strip vague feedback catch-alls and past-tense self-decisions before checking decision cues.
	filtered := cleaned
	for _, vague := range []string{
		"问题或者建议", "意见或者建议", "建议或者意见", "想法或者建议", "建议或者问题",
		"确认下方案", "确认一下方案", "请确认方案", "请确认下方案", "请确认一下方案",
		"我们决定", "已决定", "已经决定", "最终决定",
	} {
		filtered = strings.ReplaceAll(filtered, vague, " ")
	}
	// Option markers (CJK and English).
	for _, opt := range []string{"还是", "或者", "方案A", "方案B", "方案 A", "方案 B", "方案a", "方案b", "二选一"} {
		if strings.Contains(filtered, opt) {
			return true
		}
	}
	if strings.Contains(filtered, "A/B") || strings.Contains(filtered, "a/b") {
		return true
	}
	low := strings.ToLower(filtered)
	for _, vagueEN := range []string{
		"comments or questions", "questions or comments", "thoughts or feedback",
		"feedback or comments", "questions or concerns", "concerns or questions",
		"we decided", "already decided", "has decided", "have decided",
	} {
		low = strings.ReplaceAll(low, vagueEN, " ")
	}
	for _, w := range []string{"or", "whether", "option", "options"} {
		if hasASCIIWord(low, w) {
			return true
		}
	}
	// Concrete decision verbs (CJK and English).
	for _, verb := range []string{
		"确认是否", "是否可行", "是否同意", "是否需要", "是否保留", "是否采用", "是否按", "是否设",
		"判断", "拍板", "选哪个", "定一下", "能否", "要不要",
	} {
		if strings.Contains(filtered, verb) {
			return true
		}
	}
	if hasSpecificCJKConfirmTarget(filtered) {
		return true
	}
	for _, phrase := range []string{"confirm whether", "confirm if", "choose between", "sign off on"} {
		if strings.Contains(low, phrase) {
			return true
		}
	}
	if hasSpecificEnglishConfirmTarget(low) || hasASCIIWord(low, "decide") {
		return true
	}
	// Numbered questions / concrete decision items (e.g. "1) ..." or "1. ...").
	return hasNumberedQuestion(filtered)
}

func hasSpecificCJKConfirmTarget(text string) bool {
	for _, prefix := range []string{"请确认", "需确认", "确认下", "确认一下"} {
		for off := 0; off < len(text); {
			idx := strings.Index(text[off:], prefix)
			if idx < 0 {
				break
			}
			rest := strings.TrimSpace(text[off+idx+len(prefix):])
			if rest != "" {
				// Extract up to first clause delimiter.
				clause := rest
				if cut := strings.IndexAny(clause, "，,。！？!?\n；;"); cut >= 0 {
					clause = strings.TrimSpace(clause[:cut])
				}
				clause = strings.TrimPrefix(clause, "下")
				clause = strings.TrimPrefix(clause, "一下")
				clause = strings.TrimSpace(clause)
				if utf8.RuneCountInString(clause) >= 2 &&
					clause != "方案" && clause != "文档" && clause != "即可" && clause != "谢谢" && clause != "收到" {
					return true
				}
			}
			off += idx + len(prefix)
		}
	}
	return false
}

func hasSpecificEnglishConfirmTarget(low string) bool {
	for off := 0; off < len(low); {
		idx := strings.Index(low[off:], "confirm ")
		if idx < 0 {
			return false
		}
		pos := off + idx
		if pos > 0 && isASCIIIdentChar(low[pos-1]) {
			off = pos + len("confirm ")
			continue
		}
		rest := strings.TrimSpace(low[pos+len("confirm "):])
		if cut := strings.IndexAny(rest, ".,;!?\n"); cut >= 0 {
			rest = strings.TrimSpace(rest[:cut])
		}
		if rest != "" && rest != "receipt" && rest != "the doc" && rest != "this doc" && rest != "the plan" {
			return true
		}
		off = pos + len("confirm ")
	}
	return false
}

func hasNumberedQuestion(text string) bool {
	lines := strings.Split(text, "\n")
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if body, ok := stripNumberedItemPrefix(trimmed); ok {
			if clauseLooksLikeQuestionOrDecision(body) {
				return true
			}
		}
		// Inline numbered item after colon/space, e.g. "待确认：1) 回填窗口按24h分片；2) 重试上限设为3次"
		for _, marker := range []string{"1)", "1）", "1.", "1、"} {
			idx := strings.Index(trimmed, marker)
			if idx < 0 {
				continue
			}
			if idx > 0 {
				prev, _ := utf8.DecodeLastRuneInString(trimmed[:idx])
				if unicode.IsDigit(prev) || unicode.IsLetter(prev) {
					continue
				}
			}
			after := trimmed[idx+len(marker):]
			if marker == "1." && len(after) > 0 && after[0] >= '0' && after[0] <= '9' {
				// Avoid matching decimals or version numbers such as "1.5" or "1.0".
				continue
			}
			if clauseLooksLikeQuestionOrDecision(after) {
				return true
			}
		}
	}
	return false
}

func stripNumberedItemPrefix(trimmed string) (string, bool) {
	if len(trimmed) < 3 || trimmed[0] < '1' || trimmed[0] > '9' {
		return "", false
	}
	i := 0
	for i < len(trimmed) && trimmed[i] >= '0' && trimmed[i] <= '9' {
		i++
	}
	if i >= len(trimmed) {
		return "", false
	}
	rest := trimmed[i:]
	switch {
	case strings.HasPrefix(rest, ")"):
		return strings.TrimSpace(rest[1:]), true
	case strings.HasPrefix(rest, "）"):
		return strings.TrimSpace(rest[len("）"):]), true
	case strings.HasPrefix(rest, "、"):
		return strings.TrimSpace(rest[len("、"):]), true
	case strings.HasPrefix(rest, "."):
		after := rest[1:]
		if len(after) > 0 && after[0] >= '0' && after[0] <= '9' {
			return "", false
		}
		return strings.TrimSpace(after), true
	default:
		return "", false
	}
}

func clauseLooksLikeQuestionOrDecision(body string) bool {
	body = strings.TrimSpace(body)
	if body == "" {
		return false
	}
	for _, cue := range []string{
		"是否", "能否", "要不要", "确认", "方案", "建议", "怎么", "如何", "哪个", "何时", "多少", "合理", "可行", "接受", "对齐",
	} {
		if strings.Contains(body, cue) {
			return true
		}
	}
	low := strings.ToLower(body)
	for _, w := range []string{"should", "which", "what", "when", "how", "confirm", "approve", "choose", "keep", "use"} {
		if hasASCIIWord(low, w) {
			return true
		}
	}
	return false
}

func textHasBackground(cleaned string) bool {
	for _, cue := range []string{"背景", "原因", "由于", "因为", "为了", "起因", "前启动", "上线前", "发布前", "合入前", "回填前"} {
		if strings.Contains(cleaned, cue) {
			return true
		}
	}
	low := strings.ToLower(cleaned)
	for _, phrase := range []string{"due to", "ahead of", "before starting", "before rollout", "before release", "in order to"} {
		if strings.Contains(low, phrase) {
			return true
		}
	}
	for _, w := range []string{"background", "context", "because", "since", "why"} {
		if hasASCIIWord(low, w) {
			return true
		}
	}
	return false
}

func textHasScope(cleaned string) bool {
	for _, cue := range []string{"已完成", "完成了", "范围", "覆盖", "本次仅", "仅确认", "已实现", "已落地", "已补齐", "已整理", "已写好", "包含", "涉及"} {
		if strings.Contains(cleaned, cue) {
			return true
		}
	}
	low := strings.ToLower(cleaned)
	for _, w := range []string{"completed", "finished", "covered", "scope", "includes", "implemented", "drafted", "ready"} {
		if hasASCIIWord(low, w) {
			return true
		}
	}
	return false
}

func textHasReplyTime(cleaned string) bool {
	for _, cue := range []string{
		"前回复", "前确认", "前反馈", "前给", "截止", "点前", "下班前", "中午前", "今晚前", "明天前", "今天前",
		"今天", "明天", "后天", "本周", "下周", "周一", "周二", "周三", "周四", "周五", "周六", "周日",
	} {
		if strings.Contains(cleaned, cue) {
			return true
		}
	}
	low := strings.ToLower(cleaned)
	for _, phrase := range []string{"by eod", "by cob", "by today", "by tomorrow", "before eod", "before cob"} {
		if strings.Contains(low, phrase) {
			return true
		}
	}
	for _, w := range []string{"eod", "cob", "deadline", "today", "tomorrow", "monday", "tuesday", "wednesday", "thursday", "friday"} {
		if hasASCIIWord(low, w) {
			return true
		}
	}
	// Clock time such as 18:00 or 9:30.
	for i := 1; i+2 < len(cleaned); i++ {
		if cleaned[i] == ':' && cleaned[i-1] >= '0' && cleaned[i-1] <= '9' &&
			cleaned[i+1] >= '0' && cleaned[i+1] <= '5' && cleaned[i+2] >= '0' && cleaned[i+2] <= '9' {
			return true
		}
	}
	return false
}

func stripHTTPURLsForReview(s string) string {
	urls := extractDraftHTTPURLs(s)
	if len(urls) == 0 {
		return s
	}
	out := s
	for _, u := range urls {
		out = strings.ReplaceAll(out, u, " ")
	}
	return out
}

func hasASCIIWord(lowerHaystack, lowerWord string) bool {
	if lowerWord == "" {
		return false
	}
	for offset := 0; offset < len(lowerHaystack); {
		idx := strings.Index(lowerHaystack[offset:], lowerWord)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(lowerWord)
		beforeOK := start == 0 || !isASCIIIdentChar(lowerHaystack[start-1])
		afterOK := end == len(lowerHaystack) || !isASCIIIdentChar(lowerHaystack[end])
		if beforeOK && afterOK {
			return true
		}
		offset = start + 1
	}
	return false
}

func hasASCIIPhraseWordBounded(lowerHaystack, lowerPhrase string) bool {
	if lowerPhrase == "" {
		return false
	}
	for offset := 0; offset < len(lowerHaystack); {
		idx := strings.Index(lowerHaystack[offset:], lowerPhrase)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(lowerPhrase)
		beforeOK := start == 0 || !isASCIIIdentChar(lowerHaystack[start-1])
		afterOK := end == len(lowerHaystack) || !isASCIIIdentChar(lowerHaystack[end])
		if beforeOK && afterOK {
			return true
		}
		offset = start + 1
	}
	return false
}
