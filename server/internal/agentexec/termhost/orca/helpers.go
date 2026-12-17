package orca

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/orcahost"
)

// Bracketed paste markers, and what an ESC inside the text becomes (Orca's own sanitizeAgentPromptText): an ESC in the
// text could end the paste early and turn the rest into keys.
const (
	PasteStart  = "\x1b[200~"
	PasteEnd    = "\x1b[201~"
	InertEscape = "<ESC>"
)

// SubmitGap is the base of PasteGap; tests adjust it.
var SubmitGap = 150 * time.Millisecond

// PasteGap is how long the agent gets to take a paste before the enter that submits it: a base, a little more per
// line, capped.
func PasteGap(text string) time.Duration {
	return min(SubmitGap+time.Duration(strings.Count(text, "\n"))*10*time.Millisecond, time.Second)
}

// KeyBytes is the key encoding Orca expects; it lives with the host protocol.
func KeyBytes(key string) (string, bool) { return orcahost.KeyBytes(key) }

// Parent is the worktree parent id for a child worktree.
func Parent(id, parent string) string { return orcahost.Parent(id, parent) }

// SpaceLabel names a worktree space from its branch and path.
func SpaceLabel(branch, path string) string { return orcahost.SpaceLabel(branch, path) }

// FindGitRoot finds the git root of a path.
func FindGitRoot(path string) (string, error) { return orcahost.FindGitRoot(path) }

// IsInsideOrEqual reports whether sub is inside or equal to base.
func IsInsideOrEqual(sub, base string) bool { return orcahost.IsInsideOrEqual(sub, base) }

// Unreachable reports whether err is Orca's "the runtime is unreachable" class.
func Unreachable(err error) bool { return orcahost.Unreachable(err) }

// RuntimeError normalizes an Orca runtime error for callers.
func RuntimeError(err error) error { return orcahost.RuntimeError(err) }

// Incompatible reports whether err is an incompatible Orca version.
func Incompatible(err error) bool { return orcahost.Incompatible(err) }

// orcaIncompatible is the engine-missing reason predicate.
func orcaIncompatible(err error) bool { return orcahost.Incompatible(err) }

// Engine probe constants re-exported for the node adapter.
const (
	EngineEvery = 10 * time.Second
	EngineWait  = 5 * time.Second
)

// Installed reports whether Orca is installed and the version its install says.
func Installed() (bool, string) { return orcahost.Installed() }
