package codexhome

import (
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexrewrite"
	"github.com/nwverse/persona/server/internal/host"
)

// PaneQuery is the resolved identity question for one Codex pane. Fields are
// unexported; the node builds it through NewPaneQuery and the core reads them.
type PaneQuery struct {
	home     string
	reported string
	bound    string
	title    string
	hook     string

	waiting  bool
	verified bool
	moved    bool
}

// NewPaneQuery builds a pane identity query.
func NewPaneQuery(home, reported, bound, title, hook string, waiting, verified, moved bool) PaneQuery {
	return PaneQuery{
		home: home, reported: reported, bound: bound, title: title, hook: hook,
		waiting: waiting, verified: verified, moved: moved,
	}
}

// PaneMatch is the resolved pane identity.
type PaneMatch struct {
	id     string
	named  string
	titled string
}

// NewPaneMatch builds a pane match.
func NewPaneMatch(id, named, titled string) PaneMatch {
	return PaneMatch{id: id, named: named, titled: titled}
}

// ID is the resolved public thread id.
func (m PaneMatch) ID() string { return m.id }

// Named is the thread name the pane reported.
func (m PaneMatch) Named() string { return m.named }

// Titled is the thread id discovered from the pane title.
func (m PaneMatch) Titled() string { return m.titled }

// PanePorts are the node reads the pane identity core needs. Thread registry,
// rollout caches, title indexes and process enumeration stay in node.
type PanePorts struct {
	mainThread          func(home, id string) (string, string)
	source              func(pub string) (thread, path, home string, ok bool)
	legacyHome          func() string
	rolloutSnapshot     func(home string) (byID map[string]string, byForkParent map[string][]string)
	rolloutPath         func(home, tid string) string
	forkParent          func(home, path string) (forkedFrom string, sub bool)
	scanOpenRollouts    func(pids []int) (map[int][]string, bool)
	rewritePIDs         func(a host.Agent) []int
	sourceID            func(home, id, legacy string) string
	publicID            func(home, id string) string
	titleThread         func(home string, a host.Agent) string
	byTitle             func(home string, a host.Agent, prefer string, taken map[string]host.Agent) (string, bool)
	register            func(home, thread, path string) (publicID string, ok bool)
	threadTitle         func(home, id string) string
	threadFormerlyNamed func(home, id string, match func(string) bool) bool
}

// NewPanePorts bundles the pane identity node capabilities.
func NewPanePorts(
	mainThread func(home, id string) (string, string),
	source func(pub string) (thread, path, home string, ok bool),
	legacyHome func() string,
	rolloutSnapshot func(home string) (byID map[string]string, byForkParent map[string][]string),
	rolloutPath func(home, tid string) string,
	forkParent func(home, path string) (forkedFrom string, sub bool),
	scanOpenRollouts func(pids []int) (map[int][]string, bool),
	rewritePIDs func(a host.Agent) []int,
	sourceID func(home, id, legacy string) string,
	publicID func(home, id string) string,
	titleThread func(home string, a host.Agent) string,
	byTitle func(home string, a host.Agent, prefer string, taken map[string]host.Agent) (string, bool),
	register func(home, thread, path string) (publicID string, ok bool),
	threadTitle func(home, id string) string,
	threadFormerlyNamed func(home, id string, match func(string) bool) bool,
) PanePorts {
	return PanePorts{
		mainThread: mainThread, source: source, legacyHome: legacyHome,
		rolloutSnapshot: rolloutSnapshot, rolloutPath: rolloutPath, forkParent: forkParent,
		scanOpenRollouts: scanOpenRollouts, rewritePIDs: rewritePIDs, sourceID: sourceID,
		publicID: publicID, titleThread: titleThread, byTitle: byTitle, register: register,
		threadTitle: threadTitle, threadFormerlyNamed: threadFormerlyNamed,
	}
}

// ResolvePane identifies the thread a Codex pane shows, following rollout
// rewrites, title renames and the reported/bound/hook ids. It is the pure
// decision body behind Node.readCodexPane; all filesystem and process reads are
// injected through p.
func ResolvePane(q PaneQuery, a host.Agent, taken map[string]host.Agent, p PanePorts) PaneMatch {
	id, path, rewritten := q.reported, "", false
	if id != "" {
		id, path = p.mainThread(q.home, id)
		if nextID, nextPath, ancestors := p.followRewrite(q, a, id, path, taken); len(ancestors) > 0 {
			id, path, rewritten = nextID, nextPath, true
			if _, match, ok := codexrewrite.TitleName(a.Title); ok && codexrewrite.MatchesAncestorTitle(ancestors, match,
				func(t string) string { return p.threadTitle(q.home, t) },
				func(t string, m func(string) bool) bool { return p.threadFormerlyNamed(q.home, t, m) }) {
				a.Title = ""
			}
		}
		// A rename can leave the former title on screen. When another thread
		// still uses that name, neither title lookup should take its rollout.
		if _, match, ok := codexrewrite.TitleName(a.Title); ok && path != "" && (id == q.reported || rewritten) &&
			p.threadFormerlyNamed(q.home, id, match) && (q.hook == "" || q.hook == p.publicID(q.home, id)) {
			a.Title = ""
		}
	}
	if q.hook != "" {
		if titled := p.titleThread(q.home, a); titled != "" && (titled != q.hook || q.reported == "") {
			return PaneMatch{id: titled, titled: titled}
		}
	}
	if id != "" && !q.verified && path == "" {
		return PaneMatch{}
	}
	if q.waiting {
		m := PaneMatch{titled: p.titleThread(q.home, a)}
		if id != "" {
			m.named = p.publicID(q.home, id)
		} else if m.titled == "" {
			m.named = q.hook
		}
		return m
	}
	sub := id != q.reported
	if id == "" {
		id = q.bound
	}
	if named, claimed := p.byTitle(q.home, a, id, taken); named != "" {
		if id != named && (q.hook == "" || q.reported == "" || p.publicID(q.home, named) != q.hook) {
			id, path = named, ""
		}
	} else if claimed {
		return PaneMatch{}
	} else if _, match, ok := codexrewrite.TitleName(a.Title); ok && (q.hook == "" || q.reported != "") {
		if q.moved || (!sub && id != "" && p.threadTitle(q.home, id) != "" && !p.threadFormerlyNamed(q.home, id, match)) {
			return PaneMatch{}
		}
	}
	if id == "" {
		return PaneMatch{}
	}
	if path != "" {
		if public, ok := p.register(q.home, id, path); ok {
			return PaneMatch{id: public}
		}
	}
	return PaneMatch{id: p.publicID(q.home, id)}
}

// followRewrite walks the fork/rewrite chain from the reported thread to the
// deepest live descendant, using hook/bound ids, the rollout snapshot and the
// processes holding rollouts open.
func (p PanePorts) followRewrite(q PaneQuery, a host.Agent, id, path string, taken map[string]host.Agent) (string, string, []string) {
	legacy := p.legacyHome()
	// Capture one immutable published snapshot for the whole walk, matching the
	// node core that loaded it once before resolving path/children.
	byID, byForkParent := p.rolloutSnapshot(q.home)
	rawInHome := func(pub string) (string, string) {
		if pub == "" {
			return "", ""
		}
		if srcThread, srcPath, srcHome, ok := p.source(pub); ok {
			if srcHome == q.home {
				return srcThread, srcPath
			}
			return "", ""
		}
		if q.home == legacy && codexrewrite.IsUUID(pub) {
			return pub, ""
		}
		return "", ""
	}
	hookThread, hookPath := rawInHome(q.hook)
	boundThread, boundPath := rawInHome(q.bound)
	pathOf := func(tid string) string {
		if cached := byID[tid]; cached != "" {
			return cached
		}
		if tid == hookThread && hookPath != "" {
			return hookPath
		}
		if tid == boundThread && boundPath != "" {
			return boundPath
		}
		return p.rolloutPath(q.home, tid)
	}
	var probed, readable bool
	var open map[string]bool
	processHolds := func(tid, _ string) (bool, bool) {
		if !probed {
			probed = true
			if pids := p.rewritePIDs(a); len(pids) > 0 {
				open, readable = codexrewrite.CollectOpenThreads(pids, q.home, func() (map[int][]string, bool) {
					return p.scanOpenRollouts(pids)
				})
			}
		}
		return open[tid], readable
	}
	childrenOf := func(parent string) []string { return byForkParent[parent] }
	parentOf := func(tid string) string {
		if candidate := pathOf(tid); candidate != "" {
			if forkedFrom, sub := p.forkParent(q.home, candidate); !sub && forkedFrom != "" && forkedFrom != tid {
				return forkedFrom
			}
		}
		return ""
	}
	return codexrewrite.Resolve(id, path, hookThread, boundThread, childrenOf, parentOf, pathOf,
		func(tid string) bool { _, used := taken[p.sourceID(q.home, tid, legacy)]; return used }, processHolds)
}
