package kbtools

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/kb"
)

// ErrRetireForbidden says the caller may not retire a project's memory records. Retiring changes what a direction
// lead and its workers see in snapshots and dispatches, so only the owner's main chat and the direction lead bound
// to that exact project may do it; task workers report stale memory to their supervisor instead (#33599).
var ErrRetireForbidden = errors.New(
	"retire_memory is allowed only in the main conversation or by the direction lead bound to this project")

// CallerFacts is the role/binding snapshot the root gathers from its supervision primitives. The component decides
// from these facts rather than reaching into the root package. Its fields stay unexported so the application-layer
// domain rule does not count a new exported-field record; the root builds it through NewCallerFacts.
type CallerFacts struct {
	conversation string
	isMain       bool
	isLeader     bool
	boundProject string // the direction's bound project stable slug
}

// NewCallerFacts builds the role snapshot for the root adapter.
func NewCallerFacts(conversation string, isMain, isLeader bool, boundProject string) CallerFacts {
	return CallerFacts{conversation: conversation, isMain: isMain, isLeader: isLeader, boundProject: boundProject}
}

// CallerAuthority is the narrow optional capability a Host may implement to supply the caller's role facts. It is
// deliberately not a growth of the main Host interface (the assistant-host-width ratchet only falls).
type CallerAuthority interface {
	RetireCallerFacts(ctx context.Context) (CallerFacts, error)
}

// AuthorizeRetire decides whether the caller may tombstone slug's records and returns the writer tag to store on the
// tombstone (kb.ProjectMemoryOwner or kb.ProjectMemoryLeader). slug is the canonical stable identifier of the
// requested target. A leader is allowed only on an exact slug match with its own binding: the binding is the same
// stable identifier snapshot reads use, so no name/normalization lookup is permitted. A display name that collides
// with another project's slug, a renamed project, or a normalized path value must not grant access. It fails closed
// on an empty caller.
func AuthorizeRetire(slug string, facts CallerFacts) (string, error) {
	if facts.conversation == "" {
		return "", ErrRetireForbidden
	}
	if facts.isMain {
		return kb.ProjectMemoryOwner, nil
	}
	if facts.isLeader && facts.boundProject == slug {
		return kb.ProjectMemoryLeader, nil
	}
	return "", ErrRetireForbidden
}
