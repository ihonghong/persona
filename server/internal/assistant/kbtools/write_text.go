package kbtools

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// UpdateWriteText is the words a kb_update writes (names, notes, summaries, log lines, profile items and retire
// reasons), not its ids, links or settings. The conversation write check runs these words through the policy.
func UpdateWriteText(args json.RawMessage) string {
	var u kbwire.Update
	if json.Unmarshal(args, &u) != nil {
		return ""
	}
	parts := []string{u.Name, u.Status, u.Goal, u.MyRole, u.Note, u.Summary, u.Log}
	if u.Pinned != nil {
		parts = append(parts, *u.Pinned)
	}
	if u.CommunicationStyle != nil {
		parts = append(parts, *u.CommunicationStyle)
	}
	parts = append(parts, u.Aliases...)
	parts = append(parts, u.Tags...)
	// retire_memory reasons are user/model words written into the tombstone and must pass the same write check.
	var retire struct {
		RetireMemory []struct {
			Reason string `json:"reason"`
		} `json:"retire_memory"`
	}
	if json.Unmarshal(args, &retire) == nil {
		for _, r := range retire.RetireMemory {
			parts = append(parts, r.Reason)
		}
	}
	if p := u.Profile; p != nil {
		for _, items := range [][]kbwire.ProfileItem{p.Facts, p.Views, p.Inferences} {
			for _, it := range items {
				parts = append(parts, it.Text, it.Basis)
			}
		}
		for _, c := range p.Commitments {
			parts = append(parts, c.Text)
		}
	}
	var b strings.Builder
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			b.WriteString(p)
			b.WriteByte('\n')
		}
	}
	return strings.TrimSpace(b.String())
}
