package nodekit

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// ApplyManagedProgress advances the row clock and reports whether to show the tool.
// Only newer parent text supersedes a tool. A stop reason or child stream event
// can advance the process clock while the parent tool is still running.
func ApplyManagedProgress(s *proto.Session, parentText, exchange, toolStart time.Time) bool {
	if parentText.After(s.UpdatedAt) {
		s.UpdatedAt = parentText.UTC()
	}
	if exchange.After(s.UpdatedAt) {
		s.UpdatedAt = exchange.UTC()
	}
	return !toolStart.IsZero() && !toolStart.Before(parentText)
}
