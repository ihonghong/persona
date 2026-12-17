// Package sessionhandoff prepares non-task context for a fresh chat. Older
// managers and ordinary Agent starts still need the same preparation at the Hub.
//
//persona:layer library
package sessionhandoff

import (
	"cmp"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Available checks the session snapshot. The owner also checks machine trust and its current main conversation.
func Available(s *proto.Session, machine, manager string) bool {
	return (s.MachineID == "" || s.MachineID == machine) && (s.Manager == "" || s.Manager == manager) &&
		!s.Archived && !s.IsSubagent && s.ReadOnlyReason == "" && (s.Compaction == nil || s.Compaction.State != "running")
}

func Space(s *proto.Session) string { return cmp.Or(s.Space, identity.SpaceOf(s.Cwd)) }

// SameTarget prevents a legacy read from crossing a change of space or Agent launch target.
func SameTarget(before, after *proto.Session) bool {
	if before.Assistant {
		return after.Assistant && Space(before) == Space(after)
	}
	return !after.Assistant && before.Cwd == after.Cwd && before.Launcher == after.Launcher &&
		before.Agent == after.Agent && before.SpaceKind == after.SpaceKind
}

// Prompt returns an empty string when there is nothing to carry. Strip terminal
// controls before the template escapes context tags, including tags split by a control.
func Prompt(c assistantwire.HandoffContext) string {
	clean := func(text string) string {
		return strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
				return -1
			}
			return r
		}, text))
	}
	if summary := clean(c.Summary); summary != "" {
		return prompts.RenderSessionHandoff(summary, nil)
	}
	recent := make([]prompts.HandoffTurn, 0, len(c.Recent))
	for _, turn := range c.Recent {
		if text := clean(turn.Text); text != "" {
			recent = append(recent, prompts.HandoffTurn{Role: string(turn.Role.Normalized()), Text: text})
		}
	}
	if len(recent) == 0 {
		return ""
	}
	return prompts.RenderSessionHandoff("", recent)
}
