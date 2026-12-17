package cindy

import (
	"context"
	"io"
	"time"

	"github.com/nwverse/persona/server/internal/agentjson"
)

// Endpoint is a discovered Cindy host endpoint or database location.
type Endpoint = cindyEndpoint

// DBRow is one row of Cindy's session database / API listing.
type DBRow = cindyDBRow

// MapSessionRow maps a Cindy row to the Persona runtime session row and its id.
func MapSessionRow(r cindyDBRow, isRunning, isBlocked bool, aliases map[string]string) (agentjson.Object, string) {
	return mapCindySessionRow(r, isRunning, isBlocked, aliases)
}

// NewBridge constructs the in-process Cindy bridge over one end of a net.Pipe.
func NewBridge(ep *Endpoint, conn io.ReadWriteCloser, logf func(string, ...any)) *cindyBridge {
	return newCindyBridge(ep, conn, logf)
}

// Run serves the bridge until ctx ends or the connection fails.
func (b *cindyBridge) Run(ctx context.Context, version string) error { return b.run(ctx, version) }

// SetPollInterval overrides the session refresh interval (tests and the node lifecycle).
func (b *cindyBridge) SetPollInterval(d time.Duration) { b.pollInterval = d }

// DiscoverEndpoint finds a running Cindy host endpoint or its profile database.
func DiscoverEndpoint(ctx context.Context, dirs []string) (*Endpoint, bool) {
	return discoverCindyEndpoint(ctx, dirs)
}

// DataDirs returns the Cindy data directories to scan.
func DataDirs() []string { return cindyDataDirs() }

// InstalledVersion reports the installed Cindy version for bin/dirs.
func InstalledVersion(bin string, dirs []string) string { return cindyInstalledVersion(bin, dirs) }

// FindBin locates the installed Cindy executable.
func FindBin() string { return cindyBin() }
