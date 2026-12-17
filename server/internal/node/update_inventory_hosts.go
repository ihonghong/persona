package node

import (
	"context"
	"github.com/nwverse/persona/server/internal/host"
)

// Display Snapshot alone is not a freshness contract: some hosts reuse cached
// observations. Only sources with an audited direct read implement this.
type updateSnapshotSource interface {
	SnapshotForUpdate(context.Context) (*host.Layout, error)
}

// SnapshotForUpdate on the classic host is provided by the moved
// agentexec/termhost/herdr/classic.Host (the herdrHost alias inherits it).
// (*herdrCoreHost).SnapshotForUpdate is provided by herdr.CoreHost likewise.
