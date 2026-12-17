package node

import (
	"context"
	"os/exec"
	"sync"

	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/proto"
)

// externalStarts holds only pending sends. Stop cancels the current generation before waiting for the typing lock;
// sends registered afterwards are a new user operation and are not canceled by an older Stop or deferred cleanup.
type externalStarts struct {
	mu      sync.Mutex
	pending map[string]map[*externalStartup]struct{}
}

type externalStartup struct {
	ctx    context.Context
	cancel context.CancelFunc
	mu     sync.Mutex
	// kill ends the adapter this startup launched while it has not detached yet (nil: none launched): the hosted
	// adapter's child through its runner, or a directly started one's process group.
	kill func()
	// detached is the atomic handoff from initialization to a live conversation. Cancellation after that handoff must
	// not kill a process simply because the RPC that started it ended.
	detached bool
}

type externalStartupKey struct{}

func (n *Node) beginExternalStartup(ctx context.Context, id string) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	s := &externalStartup{ctx: ctx, cancel: cancel}
	n.externalStarts.mu.Lock()
	if n.externalStarts.pending == nil {
		n.externalStarts.pending = map[string]map[*externalStartup]struct{}{}
	}
	if n.externalStarts.pending[id] == nil {
		n.externalStarts.pending[id] = map[*externalStartup]struct{}{}
	}
	n.externalStarts.pending[id][s] = struct{}{}
	n.externalStarts.mu.Unlock()
	watch := context.AfterFunc(ctx, s.killPending)
	return context.WithValue(ctx, externalStartupKey{}, s), func() {
		n.externalStarts.mu.Lock()
		delete(n.externalStarts.pending[id], s)
		if len(n.externalStarts.pending[id]) == 0 {
			delete(n.externalStarts.pending, id)
		}
		n.externalStarts.mu.Unlock()
		cancel()
		s.killPending()
		watch()
	}
}

func (r *externalStarts) has(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.pending[id]) > 0
}

func (n *Node) cancelExternalStartups(id string) {
	n.externalStarts.mu.Lock()
	pending := make([]*externalStartup, 0, len(n.externalStarts.pending[id]))
	for s := range n.externalStarts.pending[id] {
		pending = append(pending, s)
	}
	n.externalStarts.mu.Unlock()
	for _, s := range pending {
		s.cancel()
	}
}

func externalStartupOf(ctx context.Context) *externalStartup {
	s, _ := ctx.Value(externalStartupKey{}).(*externalStartup)
	return s
}

// startExternalHosted launches an external adapter's command for conversation id in the stdio session host: the
// runner that runner holds (prepared by the caller, as for every runner-hosted conversation) runs it, so the adapter
// outlives this node process and a hot exit hands it over like any runner (runtime external:<adapter id>, adapter
// state externalAdapterState). Until the conversation is live (finishExternalStartup), a cancelled startup kills it.
func (n *Node) startExternalHosted(ctx context.Context, runner *runnerProcess, id, launcher string, cmd *exec.Cmd) error {
	target, ok := n.external.lookup(launcher)
	if !ok {
		return externalRefusal(ctx, "adapter_unavailable")
	}
	runner.runtime = externalRuntime(target.AdapterID)
	release := runner.cleanup
	runner.cleanup = func() {
		externalTargets.Delete(id)
		release()
	}
	launch := func() error {
		if err := runner.start(ctx, noderunner.CommandSpec(cmd)); err != nil {
			return err
		}
		externalTargets.Store(id, externalAdapterTarget{protocol: proto.ExternalAdapterProtocol, adapter: target.AdapterID,
			target: target.ID, revision: target.Revision})
		return nil
	}
	kill := func() { _ = runner.signal(true) }
	var err error
	if startup := externalStartupOf(ctx); startup != nil {
		err = startup.launch(launch, kill)
	} else if ctx.Err() != nil {
		err = ctx.Err()
	} else {
		err = launch()
	}
	return externalAdapterError(ctx, err)
}

// launch runs start under the startup's lock, so a cancellation racing it either prevents it or kills what it started.
func (s *externalStartup) launch(start func() error, kill func()) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if err := start(); err != nil {
		return err
	}
	s.kill = kill
	return nil
}

func (s *externalStartup) killPending() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.detached || s.kill == nil {
		return
	}
	s.kill()
	s.kill = nil
}

func (s *externalStartup) detach() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ctx.Err(); err != nil {
		return err
	}
	s.detached, s.kill = true, nil
	return nil
}

func finishExternalStartup(ctx context.Context) error {
	if s := externalStartupOf(ctx); s != nil {
		if err := s.detach(); err != nil {
			return externalAdapterError(ctx, err)
		}
	}
	return nil
}
