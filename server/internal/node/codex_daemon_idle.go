package node

import (
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/osproc"
)

// codexHomeHasActiveTurn reports whether the home has any evidence of a turn
// still running. The classification core lives in codexdaemon; these narrow
// ports keep the registry locks, process table and Node metadata reads here.
func (n *Node) codexHomeHasActiveTurn(home string) bool {
	r := n.codices
	if r == nil {
		return true
	} // No inventory means no evidence that restarting is safe.
	return codexdaemon.HomeHasActiveTurn(home, codexdaemon.NewHomePorts(
		time.Now,
		func(h string) string { return canonicalCodexHome(h, n.home) },
		func(home string) []codexdaemon.RemoteState {
			r.mu.Lock()
			var remotes []*codexRemote
			for _, c := range r.remotes {
				if c.spec.Home == home {
					remotes = append(remotes, c)
				}
			}
			r.mu.Unlock()
			states := make([]codexdaemon.RemoteState, 0, len(remotes))
			for _, c := range remotes {
				c.mu.Lock()
				seen := make([]codexdaemon.SeenState, 0, len(c.seen))
				for id, s := range c.seen {
					_, known := c.threads[id]
					seen = append(seen, codexdaemon.NewSeenState(s.ephemeral, known, s.cut, s.read))
				}
				threads := make([]codexdaemon.ThreadState, 0, len(c.threads))
				for _, t := range c.threads {
					threads = append(threads, codexdaemon.NewThreadState(t.status, t.turn, t.startingPersonaTurn))
				}
				states = append(states, codexdaemon.NewRemoteState(c.ready, c.wire != nil, len(c.slow), len(c.asks), seen, threads))
				c.mu.Unlock()
			}
			return states
		},
		func(home string) []codexdaemon.HookState {
			r.mu.Lock()
			sourceHome := map[string]string{}
			for id, src := range r.threads {
				if src.home == home {
					sourceHome[id] = src.home
				}
			}
			r.mu.Unlock()
			n.mu.Lock()
			defer n.mu.Unlock()
			var out []codexdaemon.HookState
			for id, hook := range n.codexHooks {
				hookHome := firstNonEmpty(hook.Home, codexHomeOf(hook.TranscriptPath), sourceHome[id])
				if canonicalCodexHome(hookHome, n.home) != home {
					continue
				}
				out = append(out, codexdaemon.NewHookState(hook.status, hook.Event, hook.subagent, hook.At, hook.ParentPID))
			}
			return out
		},
		func() (map[int][]string, bool, bool, bool) {
			r.mu.Lock()
			checked := r.checked
			r.mu.Unlock()
			if checked == nil {
				return nil, false, false, false
			}
			// Discovery may be using an earlier process snapshot.
			procSnapshot.Lock()
			procSnapshot.at = time.Time{}
			procSnapshot.Unlock()
			procs, listed := checked()
			writers, read := scanOpenRollouts(procs)
			return writers, listed, read, true
		},
		realPath,
		pathWithin,
		rolloutPath,
		func(home string) []codexdaemon.RolloutSource {
			r.mu.Lock()
			out := make([]codexdaemon.RolloutSource, 0, len(r.threads))
			for id, src := range r.threads {
				if src.home == home {
					out = append(out, codexdaemon.NewRolloutSource(id, src.path, src.thread, r.liveRollouts[id] != ""))
				}
			}
			r.mu.Unlock()
			return out
		},
		func(path string) codexdaemon.RolloutInspection {
			st, err := os.Stat(path)
			if err != nil {
				return codexdaemon.NewRolloutInspection(false, time.Time{}, false)
			}
			m := n.meta(path, st)
			return codexdaemon.NewRolloutInspection(true, st.ModTime(), m.turnOpen && !m.turnClosed)
		},
		n.codexDesktopTurn,
		func(home string) ([]string, bool) {
			rollouts, readable := rolloutsIn(home, nil)
			paths := make([]string, 0, len(rollouts))
			for _, src := range rollouts {
				paths = append(paths, src.path)
			}
			return paths, readable
		},
		codexFreshWorking,
	))
}

func (hook codexHookState) activeTurn() bool {
	return codexdaemon.NewHookState(hook.status, hook.Event, hook.subagent, hook.At, hook.ParentPID).
		Active(time.Now(), codexFreshWorking, osproc.AliveMine)
}
