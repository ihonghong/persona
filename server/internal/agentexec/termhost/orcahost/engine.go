package orcahost

import (
	"cmp"
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
)

// Probe reports Orca as found on this machine (#17037): available, and running, when its runtime answers with a
// protocol Persona speaks; incompatible, with its version and a note the hub words in each reader's language
// (node-engine.orca_incompatible), when it answers with another; stopped when it does not answer but is installed
// (installed: its app or a data directory a runtime used), with the version its install says; else missing.
func Probe(ctx context.Context, c *orcart.Client, installed func() (bool, string)) proto.Engine {
	e := proto.Engine{ID: proto.EngineOrca, Name: proto.EngineNames[proto.EngineOrca]}
	st, err := c.Probe(ctx)
	if st != nil {
		e.Version = st.AppVersion
	}
	switch {
	case err == nil:
		e.Available, e.State = true, proto.EngineRunning
	case errors.Is(err, orcart.ErrIncompatible):
		e.State, e.Note = proto.EngineIncompatible, i18n.T(i18n.Default, "node-engine.orca_incompatible")
	default:
		e.State = proto.EngineMissing
		if found, v := installed(); found {
			e.State, e.Version = proto.EngineStopped, cmp.Or(e.Version, v)
		}
	}
	return e
}

// Unreachable: err says Orca is not running or speaks a protocol Persona does not (what orcaMissing words).
func Unreachable(err error) bool {
	return errors.Is(err, orcart.ErrNotRunning) || errors.Is(err, orcart.ErrIncompatible)
}

func Incompatible(err error) bool { return errors.Is(err, orcart.ErrIncompatible) }

func Client(logf func(string, ...any)) *orcart.Client {
	client := orcart.New()
	client.Log = logf
	return client
}

type Runtime = orcart.Client
type Worktree = orcart.Worktree

func NewRuntime() *Runtime      { return orcart.New() }
func Installed() (bool, string) { return orcart.Installed() }
func NoScreen(err error) bool   { return errors.Is(err, orcart.ErrNoScreen) }
