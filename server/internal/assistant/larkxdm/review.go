package larkxdm

import (
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// review is one draft decision: allow, confirm or block.
type reviewDecision struct {
	Action string
	Reason string
}

var secretPatterns = []*lazyre.Regexp{
	lazyre.New(`(?i)-----BEGIN [A-Z ]*PRIVATE KEY-----`),
	lazyre.New(`\b(?:sk|rk|pk)-[A-Za-z0-9_-]{16,}\b`),
	lazyre.New(`\bgh[pousr]_[A-Za-z0-9_]{20,}\b`),
	lazyre.New(`\bgithub_pat_[A-Za-z0-9_]{20,}\b`),
	lazyre.New(`(?i)\b(?:access[_-]?token|refresh[_-]?token|client[_-]?secret|password|passwd|cookie)\b\s*[:=]\s*\S+`),
}

var privatePatterns = []*lazyre.Regexp{
	lazyre.New(`[\w.+-]+@[\w.-]+\.[A-Za-z]{2,}`),
	lazyre.New(`(?m)(?i)\b(?:\+?86[- ]?)?1[3-9]\d{9}\b`),
	lazyre.New(`(?i)(?:salary|compensation|bonus|equity|performance review|medical|diagnosis|家庭|私事|工资|薪资|奖金|股票|期权|体检|诊断|人事|裁员|离职|离婚|情感|财务|账户余额|身份证|护照|住址)`), // i18n-ignore: detects Chinese private-data wording in visitor answers
}

func reviewRules(answer string) reviewDecision {
	for _, re := range secretPatterns {
		if re.MatchString(answer) {
			return reviewDecision{Action: "confirm", Reason: "possible_credential"}
		}
	}
	for _, re := range privatePatterns {
		if re.MatchString(answer) {
			return reviewDecision{Action: "confirm", Reason: "possible_personal_or_financial_data"}
		}
	}
	return reviewDecision{Action: "allow"}
}

func validReviewDecision(action string) bool {
	switch strings.TrimSpace(action) {
	case "allow", "confirm", "block":
		return true
	default:
		return false
	}
}
