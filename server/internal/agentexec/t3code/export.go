package t3code

import (
	"context"
	"net"
	"path/filepath"

	visit "github.com/nwverse/persona/server/internal/agentexec/t3code/visit"
)

// Bridge is the in-process T3 Code bridge over one end of a net.Pipe.
type Bridge = t3codeBridge

// MCP is the bridge's MCP client to the T3 Code server.
type MCP = t3codeMCP

// Question is a pending T3 Code question/request.
type Question = t3codeQuestion

// WaitingFileBody is the persisted kept-waiting-session file shape.
type WaitingFileBody = t3codeWaitingFileBody

// Modes maps a Persona permission mode to T3 runtime/interaction modes.
var Modes = t3codeModes

// NewBasicBridge constructs a bridge without RuntimeHost wiring (unit tests).
func NewBasicBridge(mcp *MCP, conn net.Conn, logf func(string, ...any)) *Bridge {
	return newT3CodeBridge(mcp, conn, logf)
}

// ServerState is the running T3 server's server-runtime.json state.
type ServerState = t3codeServerState

// MCPEndpoint is the parsed loopback MCP endpoint.
func (s ServerState) MCPEndpoint() string { return s.mcpEndpoint }

// Settings is the server's settings file path.
func (s ServerState) Settings() string { return s.settings }

// StateDB is the server's state database path.
func (s ServerState) StateDB() string { return s.stateDB }

// NewMCP builds the MCP client for the given loopback endpoint and issued token.
func NewMCP(endpoint, token string) *MCP { return newT3CodeMCP(endpoint, token) }

// Home resolves the T3 Code home directory.
func Home() string { return t3codeHome() }

// ServerOf reads the running server state under home.
func ServerOf(home string) (ServerState, bool) { return t3codeServerOf(home) }

// NewBridge constructs a bridge with the RuntimeHost-owned wiring and restores
// its kept waiting sessions. seen tells T3 Code which threads Persona has seen;
// settings and stateDB are the T3 Code settings/state paths; waitDir is the
// RuntimeHost data directory holding the kept-waiting-session file.
func NewBridge(mcp *MCP, conn net.Conn, logf func(string, ...any), seen *visit.Visitor, settings, stateDB, waitDir string) *Bridge {
	b := newT3CodeBridge(mcp, conn, logf)
	b.seen = seen
	b.settings = settings
	b.stateDB = stateDB
	if waitDir != "" {
		b.waitFile = filepath.Join(waitDir, WaitingFile)
	}
	b.loadWaiting()
	return b
}

// Run serves the bridge until ctx ends or the connection fails.
func (b *Bridge) Run(ctx context.Context, version string) error { return b.run(ctx, version) }

// WithinCeiling reports whether a runtime mode is at/under the approval ceiling.
func WithinCeiling(runtimeMode string) bool { return t3codeWithinCeiling(runtimeMode) }
