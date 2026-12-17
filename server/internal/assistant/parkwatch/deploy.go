package parkwatch

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

var (
	deployCommit     = lazyre.New(`\b[0-9a-fA-F]{40}\b`)
	deployRepository = lazyre.New(`\b[a-z0-9_.-]+/[a-z0-9_.-]+\b`)
	deployHead       = lazyre.New(`(?i)(?:PR\s*(?:head|头)|commit|提交|head)\s*[:=：]?\s*([0-9a-f]{8,40})\b`) // i18n-ignore: literal Agent closeout labels.
)

// DeploymentCommit parses the unambiguous local-hub Persona commit a deployment report names. The
// caller supplies the two root closeout-regex verdicts (own unfinished PR work, a raw source URL)
// so this pure parser keeps the exact rejection policy without owning those shared patterns. It
// returns the lower-cased commit SHA and ok=false for any ambiguous, remote or owner-gated report.
func DeploymentCommit(text string, ownPRWork, sourceLink bool) (string, bool) {
	lower := strings.ToLower(text)
	if !WaitIntent(text) || !strings.Contains(lower, "nwverse/persona") ||
		!containsAny(lower, []string{"local_hub", "local hub", "local deployment", "本机部署"}) || // i18n-ignore: literal Agent input.
		!containsAny(lower, []string{"contain", "包含"}) { // i18n-ignore: literal Agent input.
		return "", false
	}
	// i18n-ignore: literal Agent own-work/negative-condition inputs.
	if ownPRWork || containsAny(lower, []string{"i will deploy", "we will deploy", "i need to deploy", "we need to deploy", "等我", "待我", "由我", "我来", "not contain", "不包含", "remote_hub", "remote hub", "not local", "远端", "非本机", "approval", "permission", "owner decision", "user decision", "用户批准", "用户决定", "用户拍板"}) {
		return "", false
	}
	if sourceLink {
		return "", false
	}
	repositories := deployRepository.FindAllString(lower, -1)
	slices.Sort(repositories)
	repositories = slices.Compact(repositories)
	if len(repositories) != 1 || repositories[0] != "nwverse/persona" {
		return "", false
	}
	commits := deployCommit.FindAllString(lower, -1)
	slices.Sort(commits)
	commits = slices.Compact(commits)
	if len(commits) != 1 || !IsFullSHA(commits[0]) {
		return "", false
	}
	return commits[0], true
}

// DeploymentCommits returns every full 40-hex SHA in text.
func DeploymentCommits(text string) []string { return deployCommit.FindAllString(text, -1) }

// ShortDeploymentHead returns the single short head SHA a report names, or ok=false when zero or
// several head labels occur.
func ShortDeploymentHead(text string) (string, bool) {
	heads := deployHead.FindAllStringSubmatch(text, -1)
	if len(heads) != 1 {
		return "", false
	}
	return heads[0][1], true
}

// OnlyPersonaRepository reports whether every owner/repo token in text is nwverse/persona (an empty
// set is accepted: the caller has already required the literal repository).
func OnlyPersonaRepository(text string) bool {
	for _, repo := range deployRepository.FindAllString(strings.ToLower(text), -1) {
		if repo != "nwverse/persona" {
			return false
		}
	}
	return true
}

// IsFullSHA reports whether s is exactly a 40-character hex commit SHA.
func IsFullSHA(s string) bool {
	if len(s) != 40 {
		return false
	}
	for _, c := range s {
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F') {
			return false
		}
	}
	return true
}

// WaitIntent reports whether text reads as a wait/until report. It mirrors taskapp.ReportedWaitIntent
// (parkwatch cannot import the application-layer taskapp without an import-direction breach).
func WaitIntent(text string) bool {
	return containsAny(strings.ToLower(text), []string{"wait", "until", "after", "等", "待", "需主对话", "まで", "以降"}) // i18n-ignore: multilingual wait-intent report keywords
}

func containsAny(text string, words []string) bool {
	return slices.ContainsFunc(words, func(word string) bool {
		return strings.Contains(text, word) || strings.Contains(word, text)
	})
}
