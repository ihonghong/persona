package node

import (
	"github.com/nwverse/persona/server/internal/agentexec/termhost/herdr/classic"
)

// pidNSState is the closed set of how a peer process's PID namespace relates
// to this node's own. It now lives in the classic execution package so the
// extracted driver can classify and translate without importing node; these
// aliases keep every node call site and the platform files unchanged.
type pidNSState = classic.PIDNSState

var (
	pidNSSame    = classic.PIDNSSame
	pidNSForeign = classic.PIDNSForeign
	pidNSUnknown = classic.PIDNSUnknown
)
