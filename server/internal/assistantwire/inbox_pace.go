package assistantwire

// InboxPaceSettings is how often the Inbox asks the triage model again about an item it already sorted
// (assistant/triagepace). The assistant root profile embeds it so the JSON keys stay flat. A nil pointer is unset: the
// component's default applies. InboxTriageCooldownMinutes is the shortest wait between two model sorts of one item
// (0 turns the pacing off); InboxRecheckMinutes is how often an open "Needs you" item is looked at for being
// handled elsewhere.
type InboxPaceSettings struct {
	InboxTriageCooldownMinutes *int `json:"inbox_triage_cooldown_minutes,omitempty"`
	InboxRecheckMinutes        *int `json:"inbox_recheck_minutes,omitempty"`
}
