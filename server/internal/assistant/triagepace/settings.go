package triagepace

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Settings is the persisted pacing configuration, a contract shape the assistant's profile embeds so its keys stay
// flat. A nil field is unset: its default applies.
type Settings = assistantwire.InboxPaceSettings

// The defaults and bounds, in minutes where the settings take minutes.
const (
	DefaultCooldown    = 10 * time.Minute
	DefaultRecheck     = 60 * time.Minute
	CooldownMaxMinutes = 1440
	RecheckMinMinutes  = 5
	RecheckMaxMinutes  = 1440
)

// Cooldown is the shortest wait between two model sorts of one item the model already sorted (Book.Triage): the
// setting, else DefaultCooldown. Zero sorts every change again.
func Cooldown(s Settings) time.Duration {
	return time.Duration(IntValue(s, cooldownName)) * time.Minute
}

// RecheckEvery is how often an open "Needs you" item is looked at again for being handled elsewhere: the setting,
// else DefaultRecheck.
func RecheckEvery(s Settings) time.Duration {
	return time.Duration(IntValue(s, recheckName)) * time.Minute
}

// The settings' short names.
const (
	cooldownName = "inbox_triage_cooldown_minutes"
	recheckName  = "inbox_recheck_minutes"
)

// IntNames are the settings' short names, in the order the settings list them.
var IntNames = []string{cooldownName, recheckName}

// CatalogKey is the persona_settings key of a short name: inbox.triage_cooldown_minutes, inbox.recheck_minutes.
func CatalogKey(name string) string { return "inbox." + strings.TrimPrefix(name, "inbox_") }

// IntRange is the whole numbers a setting takes, both ends included.
func IntRange(name string) (lo, hi int) {
	if name == cooldownName {
		return 0, CooldownMaxMinutes
	}
	return RecheckMinMinutes, RecheckMaxMinutes
}

// IntValue is a setting's value in effect, in minutes: the stored one within its range, else the default.
func IntValue(s Settings, name string) int {
	p, def := s.InboxRecheckMinutes, DefaultRecheck
	if name == cooldownName {
		p, def = s.InboxTriageCooldownMinutes, DefaultCooldown
	}
	if lo, hi := IntRange(name); p != nil && *p >= lo && *p <= hi {
		return *p
	}
	return int(def / time.Minute)
}

// Field is the stored field of a setting in s.
func Field(s *Settings, name string) **int {
	if name == cooldownName {
		return &s.InboxTriageCooldownMinutes
	}
	return &s.InboxRecheckMinutes
}

// IntKeys are a setting's localized messages (assistant-settings_tool): a bad value, unchanged, the approval card's
// change line, and saved.
func IntKeys(name string) (bad, unchanged, change, saved string) {
	const p = "assistant-settings_tool."
	return p + "bad_" + name, p + name + "_unchanged", p + "change_" + name, p + name + "_saved"
}
