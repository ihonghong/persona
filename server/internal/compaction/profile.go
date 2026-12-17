// Package compaction owns session budgets and local transcript checkpoints.
//
//persona:layer library
package compaction

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compaction/discussion"
)

type CompactionProfile = assistantwire.CompactionProfile

func Delivery() CompactionProfile   { return assistantwire.DeliveryProfile() }
func Discussion() CompactionProfile { return assistantwire.DiscussionProfile() }

func Select(delivery bool) CompactionProfile {
	if delivery {
		return Delivery()
	}
	return Discussion()
}

func Restore(raw string, p CompactionProfile) string {
	return discussion.Render(raw, p)
}
