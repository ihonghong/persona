package codexdaemon

import (
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

// SeenState is one loaded thread's read/cut freshness from an app-server refresh.
type SeenState struct {
	ephemeral bool
	known     bool
	cut       time.Time
	read      time.Time
}

// NewSeenState builds a seen-thread snapshot.
func NewSeenState(ephemeral, known bool, cut, read time.Time) SeenState {
	return SeenState{ephemeral: ephemeral, known: known, cut: cut, read: read}
}

// ThreadState is one app-server thread's activity-relevant fields.
type ThreadState struct {
	status          string
	turn            string
	startingPersona bool
}

// NewThreadState builds a thread snapshot.
func NewThreadState(status, turn string, startingPersona bool) ThreadState {
	return ThreadState{status: status, turn: turn, startingPersona: startingPersona}
}

// RemoteState is one connected app-server's idle/active facts, captured under
// the connection lock by the node.
type RemoteState struct {
	ready   bool
	hasWire bool
	slow    int
	asks    int
	seen    []SeenState
	threads []ThreadState
}

// NewRemoteState builds a remote snapshot.
func NewRemoteState(ready, hasWire bool, slow, asks int, seen []SeenState, threads []ThreadState) RemoteState {
	return RemoteState{ready: ready, hasWire: hasWire, slow: slow, asks: asks, seen: seen, threads: threads}
}

// Classify reports whether the remote has an active turn and whether every
// loaded thread is provably idle. The node uses active to refuse a restart and
// idle (with !active) to mark the home verified idle.
func (r RemoteState) Classify() (active, idle bool) {
	active = r.asks != 0
	idle = r.ready && r.hasWire && r.slow == 0
	for _, seen := range r.seen {
		idle = idle && (seen.ephemeral || seen.known && !seen.cut.After(seen.read))
	}
	for _, t := range r.threads {
		idle = idle && (t.status == proto.StatusIdle || t.status == proto.StatusDone)
		if t.turn != "" || t.status == proto.StatusWorking || t.status == proto.StatusBlocked || t.startingPersona {
			active = true
			break
		}
	}
	return active, idle
}

// HookState is one Codex hook report's activity-relevant fields.
type HookState struct {
	status    string
	event     string
	subagent  bool
	at        time.Time
	parentPID int
}

// NewHookState builds a hook snapshot.
func NewHookState(status, event string, subagent bool, at time.Time, parentPID int) HookState {
	return HookState{status: status, event: event, subagent: subagent, at: at, parentPID: parentPID}
}

// HookActive reports whether a hook-backed turn is still active. Long-running
// tools can be quiet for minutes; elapsed time alone never proves their turn
// ended, so a non-stop hook stays active while its parent process is alive.
func (h HookState) Active(now time.Time, freshFor time.Duration, alive func(int) bool) bool {
	active := h.status == proto.StatusWorking || h.status == proto.StatusBlocked || h.subagent &&
		(h.event == codexhooks.EventSubagentStart || h.event == codexhooks.EventPrompt ||
			h.event == codexhooks.EventPreTool || h.event == codexhooks.EventPostTool)
	fresh := now.Sub(h.at) < freshFor
	return active && (fresh || h.event != codexhooks.EventStop && (h.parentPID == 0 || alive(h.parentPID)))
}

// RolloutSource is one indexed registry rollout for a home.
type RolloutSource struct {
	id     string
	path   string
	thread string
	live   bool
}

// NewRolloutSource builds an indexed rollout snapshot.
func NewRolloutSource(id, path, thread string, live bool) RolloutSource {
	return RolloutSource{id: id, path: path, thread: thread, live: live}
}

// RolloutInspection is the node's stat + metadata read of a rollout.
type RolloutInspection struct {
	exists       bool
	modTime      time.Time
	metaTurnOpen bool
}

// NewRolloutInspection builds a rollout inspection.
func NewRolloutInspection(exists bool, modTime time.Time, metaTurnOpen bool) RolloutInspection {
	return RolloutInspection{exists: exists, modTime: modTime, metaTurnOpen: metaTurnOpen}
}

// HomePorts are the node reads HomeHasActiveTurn needs. Every field is a narrow
// callback so the core stays free of *Node, locks and process types. Fields are
// unexported; NewHomePorts constructs the bundle.
type HomePorts struct {
	now             func() time.Time
	canonicalHome   func(string) string
	remotes         func(home string) []RemoteState
	hooks           func(home string) []HookState
	processWriters  func() (writers map[int][]string, listed, read, checker bool)
	realPath        func(string) string
	within          func(child, root string) bool
	rolloutPath     func(home, thread string) string
	indexedRollouts func(home string) []RolloutSource
	inspectRollout  func(path string) RolloutInspection
	desktopTurn     func(path string) string
	recentRollouts  func(home string) (paths []string, readable bool)
	freshWorking    time.Duration
}

// NewHomePorts builds the node read bundle.
func NewHomePorts(
	now func() time.Time,
	canonicalHome func(string) string,
	remotes func(home string) []RemoteState,
	hooks func(home string) []HookState,
	processWriters func() (map[int][]string, bool, bool, bool),
	realPath func(string) string,
	within func(child, root string) bool,
	rolloutPath func(home, thread string) string,
	indexedRollouts func(home string) []RolloutSource,
	inspectRollout func(path string) RolloutInspection,
	desktopTurn func(path string) string,
	recentRollouts func(home string) ([]string, bool),
	freshWorking time.Duration,
) HomePorts {
	return HomePorts{
		now: now, canonicalHome: canonicalHome, remotes: remotes, hooks: hooks,
		processWriters: processWriters, realPath: realPath, within: within,
		rolloutPath: rolloutPath, indexedRollouts: indexedRollouts,
		inspectRollout: inspectRollout, desktopTurn: desktopTurn,
		recentRollouts: recentRollouts, freshWorking: freshWorking,
	}
}

// HomeHasActiveTurn reports whether the home has any evidence of a turn still
// running. No inventory means no evidence that restarting is safe, so the answer
// defaults to active whenever a required read is incomplete.
func HomeHasActiveTurn(home string, p HomePorts) bool {
	if p.canonicalHome != nil {
		home = p.canonicalHome(home)
	}
	now := p.now()
	remotes := p.remotes(home)
	verified := false
	for _, r := range remotes {
		active, idle := r.Classify()
		verified = verified || idle && !active
		if active {
			return true
		}
	}
	for _, h := range p.hooks(home) {
		if h.Active(now, p.freshWorking, osproc.AliveMine) {
			return true
		}
	}
	if !verified {
		writers, listed, read, checker := p.processWriters()
		if !checker || !listed || !read {
			return true
		}
		for _, paths := range writers {
			for _, path := range paths {
				if p.within(p.realPath(path), home) {
					return true
				}
			}
		}
	}
	for _, src := range p.indexedRollouts(home) {
		path := src.path
		if path == "" {
			path = p.rolloutPath(home, src.thread)
		}
		if path == "" {
			if src.live {
				return true
			}
			continue
		}
		info := p.inspectRollout(path)
		if !info.exists {
			if src.live {
				return true
			}
			continue
		}
		if !src.live && now.Sub(info.modTime) >= p.freshWorking {
			continue
		}
		if info.metaTurnOpen {
			return true
		}
		if status := p.desktopTurn(path); status == proto.StatusWorking || status == proto.StatusUnknown {
			return true
		}
	}
	// A newly started CLI may not have reached the registry yet. Check recent rollouts in this home too.
	paths, readable := p.recentRollouts(home)
	if !readable {
		return true
	}
	sessionsDir := filepath.Join(home, "sessions")
	for _, path := range paths {
		info := p.inspectRollout(path)
		if !info.exists {
			continue
		}
		if now.Sub(info.modTime) < p.freshWorking && p.within(path, sessionsDir) {
			if info.metaTurnOpen {
				return true
			}
			if status := p.desktopTurn(path); status == proto.StatusWorking || status == proto.StatusUnknown {
				return true
			}
		}
	}
	return false
}
