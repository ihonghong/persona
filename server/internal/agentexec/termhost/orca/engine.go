package orca

import (
	"context"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/proto"
)

// Probe asks the Orca runtime once for its engine row, using the install probe. The node keeps the swappable client
// and installed vars for tests; this is the default composition.
func Probe(ctx context.Context, client *orcahost.Runtime) proto.Engine {
	return orcahost.Probe(ctx, client, Installed)
}
