package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/herdr"
)

// herdrCoreProgram is the moved prepared-start carrier.
type herdrCoreProgram = herdr.CoreProgram

func cleanupHerdrCoreStart(ctx context.Context) {
	herdr.CleanupCoreStart(ctx)
}

func herdrCoreProgramIn(ctx context.Context) *herdrCoreProgram {
	return herdr.CoreProgramFromContext(ctx)
}
