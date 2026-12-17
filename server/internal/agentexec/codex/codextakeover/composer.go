package codextakeover

import (
	"strings"

	"github.com/nwverse/persona/server/internal/screen"
)

// ComposerQuitReady reports whether a captured terminal screen shows the idle
// Codex composer with no unsent draft and no queued items, so Ctrl+D can be
// sent to request the graceful shutdown-first path. It normalizes the known
// context-percentage footer that the screen reader can otherwise mistake for a
// draft.
func ComposerQuitReady(text string) bool {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	// Some CLI status bars show remaining context instead of a directory. Keep
	// every draft row, but do not mistake this exact final footer pair for one.
	if len(lines) >= 3 {
		status := strings.TrimRight(screen.Plain(lines[len(lines)-2]), " \t")
		hint := strings.TrimSpace(screen.Plain(lines[len(lines)-1]))
		if strings.HasPrefix(status, "  ") && strings.Contains(status, " \u00b7 Context ") &&
			strings.HasSuffix(status, " window") && hint == "\u2190 for agents \u00b7 ? for shortcuts" {
			lines[len(lines)-2] = ""
			text = strings.Join(lines, "\n")
		}
	}
	s := screen.ReadCodex(text)
	return s.View == screen.CodexComposer && strings.TrimSpace(s.Draft) == "" && len(s.Queued) == 0
}
