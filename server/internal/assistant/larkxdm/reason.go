package larkxdm

import (
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
)

// reasonLabelKeys maps the stable review reason codes this component produces (regex rules, the review model's
// short codes and failure policies) to localized human explanations. Codes produced only by the model stay as the
// raw code: the owner still sees the exact machine code.
var reasonLabelKeys = map[string]string{
	"possible_credential":                                    "assistant-feishu.larkx_dm_reason_possible_credential",
	"possible_personal_or_financial_data":                    "assistant-feishu.larkx_dm_reason_possible_personal_or_financial_data",
	"sensitive_question_possible_credential":                 "assistant-feishu.larkx_dm_reason_sensitive_question_possible_credential",
	"sensitive_question_possible_personal_or_financial_data": "assistant-feishu.larkx_dm_reason_sensitive_question_possible_personal_or_financial_data",
	"review_unavailable":                                     "assistant-feishu.larkx_dm_reason_review_unavailable",
	"internal_release_details":                               "assistant-feishu.larkx_dm_reason_internal_release_details",
	"model_allow":                                            "assistant-feishu.larkx_dm_reason_model_allow",
	"model_confirm":                                          "assistant-feishu.larkx_dm_reason_model_confirm",
	"model_block":                                            "assistant-feishu.larkx_dm_reason_model_block",
	"manual_approval_required":                               "assistant-feishu.larkx_dm_reason_manual_approval_required",
}

// ReasonText renders one review code as a human-readable explanation followed by the raw code, for owner-facing
// cards and feedback. An empty code yields "". An unknown code is returned verbatim so the exact model code is never
// hidden or invented.
func ReasonText(lang i18n.Lang, code string) string {
	code = strings.TrimSpace(code)
	if code == "" {
		return ""
	}
	labelKey, known := reasonLabelKeys[code]
	if !known {
		return code
	}
	label := i18n.T(lang, labelKey)
	return i18n.T(lang, "assistant-feishu.larkx_dm_reason_format", i18n.Args{"label": label, "code": code})
}

// reasonLine renders the card/feedback line that names why a draft was held or blocked. The returned string already
// contains the raw reason code; an empty code yields an empty string.
func reasonLine(lang i18n.Lang, code string) string {
	reason := ReasonText(lang, code)
	if reason == "" {
		return ""
	}
	return i18n.T(lang, "assistant-feishu.larkx_dm_decision_reason_line", i18n.Args{"reason": reason})
}
