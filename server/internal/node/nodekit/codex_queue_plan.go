package nodekit

import "github.com/nwverse/persona/server/internal/rpc"

// codexSubmission describes the information needed to match a queue entry.
// The app-server wire format stays with the connection that decodes it.
type codexSubmission interface {
	HasID() bool
	Text() string
	TextOnly() bool
}

// PlanCodexQueuedNow decides which persistent Codex queue entry a Send-now for `want`
// (the first message Persona shows as queued) must steer into the running turn.
//
// The app-server offers no atomic "send this queued item now": the node steers the same
// text (`turn/steer`, delivered at the next tool boundary without interrupting) and then
// deletes the persistent entry so Codex does not deliver it again at turn end. The match
// therefore has to be unique: with no entries the queue lives only in the TUI's memory
// (nothing safe to reconcile), and several same-text entries cannot be told apart.
func PlanCodexQueuedNow[T codexSubmission](want string, entries []T) (T, *rpc.Error) {
	return planCodexQueuedEntry(want, entries, true)
}

// PlanCodexQueuedStart selects a unique persistent Codex queue entry to start on an idle
// interrupted thread via `thread/queue/start`. Unlike steering into a running turn, Codex
// starts the stored submission intact by ID, so attachments and non-text inputs stay preserved.
func PlanCodexQueuedStart[T codexSubmission](want string, entries []T) (T, *rpc.Error) {
	var zero T
	if len(entries) == 0 {
		return zero, &rpc.Error{Code: "nothing_queued", Message: "Nothing is queued for the Codex conversation any more."}
	}
	if want == "" && len(entries) == 1 && entries[0].HasID() {
		return entries[0], nil
	}
	return planCodexQueuedEntry(want, entries, false)
}

func planCodexQueuedEntry[T codexSubmission](want string, entries []T, requireTextOnly bool) (T, *rpc.Error) {
	var zero T
	if want == "" {
		return zero, &rpc.Error{Code: "nothing_queued", Message: "Nothing is queued for the Codex conversation any more."}
	}
	if len(entries) == 0 {
		return zero, &rpc.Error{Code: "send_now_unsupported", Message: "This Codex surface keeps its queue in the terminal, so Persona cannot send it now without risking a duplicate."}
	}
	var matches []T
	for _, e := range entries {
		if !e.HasID() {
			continue
		}
		if codexQueueTextMatches(want, e.Text()) {
			// Deleting the submission removes ALL of its input, while the steer only carries
			// its text. An entry with an image, skill or other non-text item cannot be reconciled
			// without dropping that input, so refuse it even when its text is the unique match.
			if requireTextOnly && !e.TextOnly() {
				return zero, &rpc.Error{Code: "send_now_unsupported", Message: "The queued Codex entry carries an attachment or non-text input, so Persona cannot safely send only its text and remove it."}
			}
			matches = append(matches, e)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return zero, &rpc.Error{Code: "send_now_unrecognized", Message: "The queued Codex message is not in its app-server queue, so it cannot be sent safely."}
	default:
		return zero, &rpc.Error{Code: "send_now_unrecognized", Message: "Several identical Codex messages are queued; Persona cannot tell which one to send now."}
	}
}

// codexQueueTextMatches compares the queue text Persona projected (parsed from the screen
// or transcript) with the app-server's stored text. Codex prefixes terminal queue rows with
// "↳ " and Persona's parse may trim surrounding whitespace; compare trimmed, and accept a
// projected prefix only when the stored text is longer (a one-line truncation).
func codexQueueTextMatches(projected, stored string) bool {
	p := codexNormalizeQueueText(projected)
	s := codexNormalizeQueueText(stored)
	if p == "" || s == "" {
		return false
	}
	if p == s {
		return true
	}
	const minPrefix = 24
	if len(p) >= minPrefix && len(s) > len(p) && s[:len(p)] == p {
		return true
	}
	if len(s) >= minPrefix && len(p) > len(s) && p[:len(s)] == s {
		return true
	}
	return false
}

func codexNormalizeQueueText(s string) string {
	out := make([]rune, 0, len(s))
	space := false
	for _, r := range s {
		if r == '↳' {
			continue
		}
		if r == ' ' || r == '\n' || r == '\t' || r == '\r' {
			space = true
			continue
		}
		if space && len(out) > 0 {
			out = append(out, ' ')
		}
		space = false
		out = append(out, r)
	}
	return string(out)
}
