package claude

import "strings"

// assistantSafeguardsRefusal reports whether a model reply is a safeguards
// refusal. It mirrors the node assistant classifier's stable predicate so the
// prune core stands alone; the wording is part of the transcript contract.
func assistantSafeguardsRefusal(result string) bool {
	t := strings.ToLower(result)
	return strings.Contains(t, "safeguards flagged") ||
		strings.Contains(t, "can't help with this") && strings.Contains(t, "start a new session to continue")
}
