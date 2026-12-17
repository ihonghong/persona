package orcahost

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
)

// node.info finds Orca when its runtime answers with a protocol Persona speaks (running); an incompatible one is
// there, not available, with its version and the catalog's note; one that does not answer is stopped when it is
// installed (with the version its install says) and missing when it is not (#17037).
func TestOrcaEngineDetection(t *testing.T) {
	o := orcarttest.New(t)
	installed := func() (bool, string) { return false, "" }
	orcaEngine := func(ctx context.Context, client *orcart.Client) proto.Engine { return Probe(ctx, client, installed) }
	e := orcaEngine(context.Background(), &orcart.Client{MetaPath: o.MetaPath})
	if e != (proto.Engine{ID: "orca", Name: "Orca", Available: true, Version: "1.4.245", State: proto.EngineRunning}) {
		t.Errorf("engine %+v", e)
	}
	o.SetStatus(map[string]any{"runtimeProtocolVersion": 2})
	e = orcaEngine(context.Background(), &orcart.Client{MetaPath: o.MetaPath})
	if e.Available || e.Version != "1.4.245" || e.State != proto.EngineIncompatible ||
		e.Note != i18n.T(i18n.Default, "node-engine.orca_incompatible") {
		t.Errorf("incompatible: %+v", e)
	}
	// The hub words the note in each reader's language (i18n.EngineText).
	if got := i18n.EngineText(i18n.En, e.Note); got != i18n.T(i18n.En, "node-engine.orca_incompatible") || got == e.Note {
		t.Errorf("the note in English: %q", got)
	}
	absent := &orcart.Client{MetaPath: "/tmp/persona-no-such-dir/orca-runtime.json"}
	if e = orcaEngine(context.Background(), absent); e != (proto.Engine{ID: "orca", Name: "Orca", State: proto.EngineMissing}) {
		t.Errorf("absent: %+v", e)
	}
	installed = func() (bool, string) { return true, "1.4.277" }
	if e = orcaEngine(context.Background(), absent); e != (proto.Engine{ID: "orca", Name: "Orca", Version: "1.4.277", State: proto.EngineStopped}) {
		t.Errorf("installed, not running: %+v", e)
	}
}
