package agyplan

import (
	"github.com/nwverse/persona/server/internal/agentexec/agy/agyplan"
	"github.com/nwverse/persona/server/internal/proto"
)

// Fresher forwards to the typed AGY plan codec.
func Fresher(current, candidate *proto.PlanInfo) *proto.PlanInfo {
	return agyplan.Fresher(current, candidate)
}
