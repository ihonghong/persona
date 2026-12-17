package discussion

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	stance   = lazyre.New(`(?i)\b(i (prefer|want|disagree|meant|said)|wrong|incorrect|actually|not|do not|don['’]t|only|cannot|should|require[ds]?)\b|不是|不对|不要|应该|需要|不能|只要|错误|我认为|我的意思|違い|違う|ではなく|修正|希望`) // i18n-ignore: transcript markers
	verified = lazyre.New(`(?i)\b(verified|measured|confirmed|limit|constraint|ceiling|budget)\b|已核实|已验证|实测|上限|预算|约束|確認済|実測|制約`)                                                                          // i18n-ignore: transcript markers
	anchor   = lazyre.New(`[^\s]+\.[a-zA-Z0-9]+(:[0-9]+|#\S+|\s+§\S+)`)
	number   = lazyre.New(`[0-9]+(\.[0-9]+)?\s*(%|[kKmMgGtT]?[bB]|ms|s\b|tokens?|万|亿|秒|件|倍)`)
	rejected = lazyre.New(`(?i)reject|ruled out|discard|否决|排除|不成立|却下|棄却`)
	decision = lazyre.New(`(?i)\b(decided?|correction|instead|must|never|approved?)\b|决定|纠正|改为|必须|禁止|同意|訂正|決定|必須`)
	open     = lazyre.New(`(?i)unresolved|pending|verify|open question|待验证|未定|待核实|未解決|要確認|[?？]$`)
)

// Collect accepts one native transcript record. The zero ledger starts an empty scan.
func (scan *Ledger) Collect(ctx context.Context, raw []byte, id string, seq int, p assistantwire.CompactionProfile) {
	l := &scan.entries
	var e struct {
		Type, SessionID, Timestamp            string
		IsCompactSummary, IsSidechain, IsMeta bool
		Message                               struct{ Content json.RawMessage }
	}
	if json.Unmarshal(raw, &e) != nil || e.SessionID != id || e.IsCompactSummary || e.IsSidechain || e.IsMeta || (e.Type != "assistant" && e.Type != "user") {
		return
	}
	if id == "" || scan.session != "" && (id != scan.session || p != scan.profile) {
		return
	}
	scan.session, scan.profile = id, p
	unit := (p.Budget() - 256) / 8
	var body string
	if len(e.Message.Content) == 0 {
		return
	}
	if e.Message.Content[0] == '"' {
		if json.Unmarshal(e.Message.Content, &body) != nil {
			return
		}
	} else {
		var texts strings.Builder
		var blocks []struct {
			Type, Text, Name string
			Input            json.RawMessage
		}
		if json.Unmarshal(e.Message.Content, &blocks) != nil {
			return
		}
		for _, b := range blocks {
			if b.Type == "text" {
				if texts.Len() > 0 {
					texts.WriteByte('\n')
				}
				texts.WriteString(b.Text)
			} else if e.Type == "assistant" && b.Type == "tool_use" && b.Name == "Read" {
				var read struct {
					Path   string `json:"file_path"`
					Offset int    `json:"offset"`
				}
				if json.Unmarshal(b.Input, &read) == nil && read.Path != "" {
					add(&l.Evidence, fmt.Sprintf("Read L%d: %s:%d", seq, read.Path, max(1, read.Offset)), 2*unit)
				}
			}
		}
		body = texts.String()
	}
	discuss := p == assistantwire.DiscussionProfile()
	user := e.Type == "user"
	if discuss && user && prompts.ItemSource(proto.Item{Role: e.Type, Kind: proto.KindText, Text: body}) != nil {
		return
	}
	body = compat.StripContextBlocks(body, "", true)
	trimmed := strings.TrimSpace(body)
	if !discuss {
		body = trimmed
	}
	if trimmed == "" || strings.HasPrefix(trimmed, "/compact") || strings.HasPrefix(trimmed, "/clear") {
		return
	}
	source := fmt.Sprintf("%s L%d", e.Type, seq)
	if discuss && len(e.Timestamp) > 0 && len(e.Timestamp) <= 40 {
		source += " " + e.Timestamp
	}
	// Preserve entire short positions, including continuation lines, spacing
	// and punctuation. For long documents retain only the matching excerpts.
	correctionsLimit := 2 * unit
	wholePosition := discuss && user && len(source)+2+len(body) <= correctionsLimit
	if discuss && user && len(l.Question) == 0 {
		add(&l.Question, source+": "+body, unit)
	}
	if wholePosition && (decision.MatchString(body) || stance.MatchString(body)) {
		add(&l.Corrections, quote(source, body, correctionsLimit), correctionsLimit)
	}
	for original := range strings.SplitSeq(body, "\n") {
		if ctx.Err() != nil {
			return
		}
		s := strings.TrimSpace(original)
		if s == "" {
			continue
		}
		line := source + ": " + s
		if discuss && user {
			line = source + ": " + original
		}
		position := user && (decision.MatchString(s) || discuss && stance.MatchString(s))
		if user {
			if len(l.Question) == 0 {
				add(&l.Question, line, unit)
			}
			if position && !wholePosition {
				if discuss {
					lineQuote := quote(source, original, unit)
					add(&l.Corrections, lineQuote, correctionsLimit)
				} else {
					add(&l.Corrections, line, unit)
				}
			}
		}
		if anchor.MatchString(s) {
			add(&l.Evidence, line, 2*unit)
		}
		constraint := number.MatchString(s) || user && decision.MatchString(s)
		if discuss {
			// Do not promote a speculative number or a rejected estimate to a verified constraint.
			constraint = user && constraint || verified.MatchString(s) || number.MatchString(s) && anchor.MatchString(s)
			constraint = constraint && !rejected.MatchString(s) && !open.MatchString(s)
		}
		if constraint {
			add(&l.Constraints, line, unit)
		}
		if rejected.MatchString(s) {
			add(&l.Rejected, line, unit)
		}
		if open.MatchString(s) && (e.Type == "assistant" || discuss && user && !strings.HasSuffix(s, "?") && !strings.HasSuffix(s, "？")) {
			add(&l.Open, line, unit)
		}
	}
}

// A clipped quote can invert a correction. If the original cannot fit
// after JSON escaping, retain a reference instead of a partial statement.
func quote(source, body string, limit int) string {
	if len(source)+2+len(body) <= limit {
		line := source + ": " + body
		if encoded, _ := json.Marshal(line); len(encoded) <= limit {
			return line
		}
	}
	return source + ": …"
}
