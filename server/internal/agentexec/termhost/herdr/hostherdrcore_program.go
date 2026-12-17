package herdr

import (
	"context"
	"os"

	"github.com/nwverse/persona/server/internal/herdrcore"
)

// coreProgramKey carries a prepared native start through context. It is a
// private key type so only this package can set/read it; the node sets it
// through WithCoreProgram after building the program via NewCoreProgram.
type coreProgramKey struct{}

// CoreProgram is a prepared Windows Herdr App start. It is carried through
// creation, so terminal.run starts the program before any screen or readiness
// checks. Fields stay unexported; the node reads the start file and script
// through accessors.
type CoreProgram struct {
	opts              herdrcore.RunOpts
	expectedSessionID string
	startFile         string
	script            []byte
}

// NewCoreProgram builds a prepared start from the run options, the expected
// session id and the generated start-file path/content.
func NewCoreProgram(opts herdrcore.RunOpts, expectedSessionID, startFile string, script []byte) *CoreProgram {
	return &CoreProgram{opts: opts, expectedSessionID: expectedSessionID, startFile: startFile, script: script}
}

// RunOpts is the terminal.run options the prepared program starts with.
func (p *CoreProgram) RunOpts() herdrcore.RunOpts { return p.opts }

// Argv is the prepared program's argv.
func (p *CoreProgram) Argv() []string { return p.opts.Argv }

// ExpectedSessionID is the session the local workspace backend dispatches.
func (p *CoreProgram) ExpectedSessionID() string { return p.expectedSessionID }

// StartFile is the generated PowerShell start script path.
func (p *CoreProgram) StartFile() string { return p.startFile }

// Script is the generated start script content.
func (p *CoreProgram) Script() []byte { return p.script }

// WithCoreProgram stores a prepared start in ctx.
func WithCoreProgram(ctx context.Context, p *CoreProgram) context.Context {
	return context.WithValue(ctx, coreProgramKey{}, p)
}

// CoreProgramFromContext returns the prepared start, nil when none.
func CoreProgramFromContext(ctx context.Context) *CoreProgram {
	p, _ := ctx.Value(coreProgramKey{}).(*CoreProgram)
	return p
}

// cleanupCoreStart removes a prepared start's script file.
func cleanupCoreStart(ctx context.Context) {
	if p := CoreProgramFromContext(ctx); p != nil && p.startFile != "" {
		_ = os.Remove(p.startFile)
	}
}

// CleanupCoreStart is the node-facing cleanup for a prepared start.
func CleanupCoreStart(ctx context.Context) { cleanupCoreStart(ctx) }
