package autofresh

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/assistant/turnrecovery"
	"github.com/nwverse/persona/server/internal/proto"
)

// Compaction carries only error text. Use the bare 400 matcher behind models.UpstreamInvalidArgument
// and the same input limits as failed turns. Other 400s can be configuration errors.
func segmentRefused(c *proto.Compaction) bool {
	if c == nil || c.State != proto.CompactionFailed {
		return false
	}
	text := strings.TrimSpace(c.Error)
	if text == "INVALID_ARGUMENT (code 400)" || turnrecovery.InvalidArgumentWords(text) {
		return true
	}
	switch models.TurnErrorCode(text) {
	case proto.TurnErrorContextTooLong, proto.TurnErrorImagesTooLarge:
		return true
	}
	// HTTP 413 also appears under these names instead of "request too large".
	lower := strings.ToLower(text)
	return strings.Contains(lower, "payload too large") || strings.Contains(lower, "request entity too large") ||
		strings.Contains(lower, "request payload size exceeds")
}

// Compaction timestamps belong to the attempt. The session revision can advance while
// the node keeps reporting the same failure.
func compactionTime(c *proto.Compaction) time.Time {
	if c.StartedAt.IsZero() && c.FinishedAt != nil {
		return *c.FinishedAt
	}
	return c.StartedAt
}

// ObserveCompactions runs after maincompact has seen the list. Keep the ordered session
// queue free of switch I/O, even for a conversation already on a later physical segment.
func (s *Component) ObserveCompactions(machine string, rows []proto.Session) {
	for i := range rows {
		row := &rows[i]
		if row.Compaction == nil || row.SessionID == "" || machine == "" || !idleAssistant(row) || !segmentRefused(row.Compaction) {
			continue
		}
		ref := segmentrotate.NewRef(machine, row.SessionID)
		at := compactionTime(row.Compaction)
		if !at.IsZero() && s.host.Convswitch().Rotations().ClaimCompaction(ref, at) {
			go s.recoverCompaction(ref, at)
		}
	}
}

func (s *Component) recoverCompaction(ref segmentrotate.Ref, at time.Time) {
	ctx, cancel := context.WithTimeout(s.host.RunCtx(), segmentrotate.SweepTimeout)
	defer cancel()
	if !s.Ready(ctx) {
		return
	}
	s.start(ctx, ref, s.host.Convswitch().Rotations().Now(), s.Policy(), segmentrotate.Trigger{}, &at)
}
