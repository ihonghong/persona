package truth

import (
	"strings"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/lazyre"
)

var unsupported atomic.Uint64
var ownerClaim = lazyre.New(`(?i)^(?:#{1,6}\s*|[-*0-9. )]+)?(?:\*\*)?(?:waiting (?:on|for) (?:the )?(?:user|owner)\b|等(?:待)?用户|用户待确认|ユーザー待ち)(?:\*\*)?[\s:：]*(.*)$`) // i18n-ignore: multilingual summary headings
var empty = lazyre.New(`(?i)(?:^|[:：]\s*|[（(])(?:none\b|no\b|n/a|unknown|unverified|not waiting|nothing\b|无|暂无|没有|待核实|不确定|未确认|无需|无须|なし|ありません|未確認|0\b)`)             // i18n-ignore: negative or uncertain waits

// WaitClaim returns the first positive entry in the wait section. A bare
// heading, a quotation, or an empty or uncertain section proves nothing.
func WaitClaim(summary string) string {
	fenced := false
	heading := false
	for _, line := range strings.Split(summary, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			fenced = !fenced
			heading = false
			continue
		}
		if fenced || strings.HasPrefix(line, ">") {
			heading = false
			continue
		}
		if line == "" {
			continue
		}
		if m := ownerClaim.FindStringSubmatch(line); m != nil {
			line = strings.TrimSpace(m[1])
			heading = line == ""
			if heading {
				continue
			}
		} else if !heading || strings.HasPrefix(line, "#") {
			heading = false
			continue
		}
		heading = false
		value := strings.Trim(line, " -*\t：:")                                             // i18n-ignore: punctuation
		if value != "" && !empty.MatchString(value) && !strings.ContainsAny(value, "?？") { // i18n-ignore: punctuation
			return strings.ToLower(strings.Join(strings.Fields(value), " "))
		}
	}
	return ""
}
func ClaimsWait(summary string) bool { return WaitClaim(summary) != "" }

func (p Projection) Unsupported(summary string) bool {
	return p.Complete() && len(p.cards) == 0 && ClaimsWait(summary)
}

// AuditSummary counts suspect segment summaries without logging their contents.
func (p Projection) AuditSummary(summary string, logf func(string, ...any)) {
	if logf != nil && p.Unsupported(summary) {
		logf("event=unsupported_owner_wait source=segment_summary mode=shadow count=%d", unsupported.Add(1))
	}
}
