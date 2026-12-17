//go:build windows

package codexdesktop

import cdxdesktop "github.com/nwverse/persona/server/internal/agentexec/codex/codexdesktop"

type PipeProbe = cdxdesktop.PipeProbe

// BundledCLI is implemented in the Windows-only target file of the moved
// package, so it is forwarded here under the same Windows constraint.
var BundledCLI = cdxdesktop.BundledCLI
