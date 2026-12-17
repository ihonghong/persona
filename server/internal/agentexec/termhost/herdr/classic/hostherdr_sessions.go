package classic

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
)

// The account's other herdr sessions (#2196, herdr/sessions.go). A node on the default herdr server drives every
// running named session too (`herdr --session <name>`): the herdr host lists their agents next to its own server's
// and sends each call to the session its id names. Their ids are "@<session>:<id>" (herdr.QualifyID), the own server's
// stay as they always were, so nothing stored or sent before changes. Left alone: stopped sessions, the sessions of
// other nodes' data directories (persona-<hash>, session.go), and every other session on a node that runs on a session
// of its own (it is not the user's everyday node). Pane-less work (new workspaces) stays on the own server.
//
// A named session is asked alongside the own server, never in its way: what it has not answered within NamedWait is
// taken from its last answer, and it is not asked again while a call to it is still out, so a server that hangs costs
// one call at a time and never holds up the own server's list.

// sessionsEvery is how long the list of running sessions is used before herdr is asked again.
const sessionsEvery = 5 * time.Second

// NamedWait is how long a listing waits for the named sessions, from its start: for their list (the first time) and
// their answers.
var NamedWait = 2 * time.Second

// lookupWait is how long a call on an id of a session not known waits for herdr's list of sessions (`herdr session
// list` gives up after 5 s).
const lookupWait = 6 * time.Second

// namedCallTimeout bounds one call to a named session that goes on after the listing stopped waiting for it.
const namedCallTimeout = 15 * time.Second

// Sessions are the running named sessions a herdr host drives besides its own server.
type Sessions struct {
	Own  *herdr.Client
	List func(ctx context.Context) ([]herdr.SessionInfo, error) // herdr session list
	Logf func(format string, args ...any)                       // nil: silent

	Mu       sync.Mutex
	At       time.Time     // the last time herdr answered or failed to (zero: never)
	listing  chan struct{} // closed when the ask now out ends; nil: none out
	Sessions map[string]*Session
	blocked  map[string]bool // named sessions kept out of Persona (#14898)
	skipped  map[string]bool // names logged once as left alone
	fails    herdr.LogBackoff
}

// Session is one named session: its client and its last answers.
type Session struct {
	name string
	c    *herdr.Client
	Busy atomic.Bool // a call to it is out

	mu        sync.Mutex
	Layout    *host.Layout // its last snapshot, ids qualified; nil: none yet
	LayoutRev uint64       // increments when a pane is evicted during a snapshot read
	spaces    []host.Space // its last workspace list
}

// Name is the named session's name.
func (s *Session) Name() string { return s.name }

// Client is the named session's herdr client.
func (s *Session) Client() *herdr.Client { return s.c }

// newHerdrSessions are the named sessions next to own: nil when own is not the default server at its usual socket (a
// node on a session of its own, or pointed elsewhere by HERDR_SOCKET_PATH) or on Windows (herdr's named-pipe layout
// there is not checked).
func newHerdrSessions(own *herdr.Client, logf func(format string, args ...any)) *Sessions {
	if runtime.GOOS == "windows" || !own.OnDefaultServer() {
		return nil
	}
	return &Sessions{Own: own, List: own.ListSessions, Logf: logf}
}

// NewSessions builds the named-session tracker next to own, or nil when own
// is not the default server or on Windows.
func NewSessions(own *herdr.Client, logf func(format string, args ...any)) *Sessions {
	return newHerdrSessions(own, logf)
}

func (s *Sessions) log(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

// SetBlocked replaces the named sessions kept out of Persona (#14898), dropping newly blocked ones immediately and
// clearing the list's freshness timestamp so unblocked sessions are picked up on the next listing.
func (s *Sessions) SetBlocked(names []string) {
	if s == nil {
		return
	}
	next := make(map[string]bool, len(names))
	for _, name := range names {
		if name != "" {
			next[name] = true
		}
	}
	s.Mu.Lock()
	s.blocked = next
	for name := range s.Sessions {
		if next[name] {
			delete(s.Sessions, name)
		}
	}
	s.At = time.Time{}
	s.Mu.Unlock()
}

// running are the running named sessions, by name. A list sessionsEvery old is asked for again in the background
// (callers get it as it was meanwhile); only the very first call waits for herdr's answer, until until at most.
func (s *Sessions) Running(ctx context.Context, until time.Time) []*Session {
	if s == nil {
		return nil
	}
	s.Mu.Lock()
	first := s.At.IsZero()
	var done chan struct{}
	if first || time.Since(s.At) >= sessionsEvery {
		done = s.listLocked(ctx)
	}
	s.Mu.Unlock()
	if first {
		WaitUntil(ctx, done, until)
	}
	s.Mu.Lock()
	defer s.Mu.Unlock()
	return s.sortedLocked()
}

// lookup is the running named session called name. One not known is looked for again, at most once a second (it may
// have just started), and waited for while an ask is out (its answer may have it).
func (s *Sessions) Lookup(ctx context.Context, name string) *Session {
	if s == nil {
		return nil
	}
	s.Mu.Lock()
	if s.blocked[name] {
		s.Mu.Unlock()
		return nil
	}
	ns := s.Sessions[name]
	var done chan struct{}
	if ns == nil && (s.listing != nil || time.Since(s.At) >= time.Second) {
		done = s.listLocked(ctx)
	}
	s.Mu.Unlock()
	if done == nil {
		return ns
	}
	WaitUntil(ctx, done, time.Now().Add(lookupWait))
	s.Mu.Lock()
	defer s.Mu.Unlock()
	return s.Sessions[name]
}

// listLocked asks herdr for its sessions in the background unless an ask is out already, and returns the channel
// closed when the ask out ends. s.Mu is held.
func (s *Sessions) listLocked(ctx context.Context) chan struct{} {
	if s.listing != nil {
		return s.listing
	}
	done := make(chan struct{})
	s.listing = done
	go func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), namedCallTimeout)
		defer cancel()
		s.Refresh(cctx)
		s.Mu.Lock()
		s.listing = nil
		s.Mu.Unlock()
		close(done)
	}()
	return done
}

// WaitUntil waits for done, at most until until (and while ctx lasts).
func WaitUntil(ctx context.Context, done <-chan struct{}, until time.Time) {
	t := time.NewTimer(time.Until(until))
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
	case <-ctx.Done():
	}
}

// refresh asks herdr for its sessions and keeps the running named ones it may drive; a failed ask keeps the ones it
// had.
func (s *Sessions) Refresh(ctx context.Context) {
	infos, err := s.List(ctx)
	s.Mu.Lock()
	defer s.Mu.Unlock()
	s.At = time.Now()
	if err != nil {
		if s.fails.Due(time.Now()) {
			s.log("herdr sessions: %v (the named sessions stay as they were)", err)
		}
		return
	}
	s.fails.Reset()
	next := map[string]*Session{}
	for _, info := range infos {
		if info.Default || !info.Running || info.Name == "" {
			continue
		}
		why := ""
		switch {
		case s.blocked[info.Name]:
			continue // explicitly blocked by user setting (#14898)
		case herdr.IsOwnSession(info.Name):
			continue // another node's data directory: that node drives it
		case !herdr.ValidSessionName(info.Name):
			why = "its name cannot stand in an id"
		case info.Socket != "" && SameSocket(info.Socket, s.Own.Socket):
			continue
		}
		if why != "" {
			if !s.skipped[info.Name] {
				if s.skipped == nil {
					s.skipped = map[string]bool{}
				}
				s.skipped[info.Name] = true
				s.log("herdr sessions: %q left alone: %s", info.Name, why)
			}
			continue
		}
		if ns := s.Sessions[info.Name]; ns != nil && (info.Socket == "" || SameSocket(ns.c.Socket, info.Socket)) {
			next[info.Name] = ns
			continue
		}
		c := s.Own.ForSession(info.Name, info.Socket)
		if s.Logf != nil {
			name, logf := info.Name, s.Logf
			c.Log = func(format string, args ...any) { logf("[herdr session %s] "+format, append([]any{name}, args...)...) }
		}
		next[info.Name] = &Session{name: info.Name, c: c}
	}
	for name := range next {
		if s.Sessions[name] == nil {
			s.log("herdr sessions: driving session %q too", name)
		}
	}
	for name := range s.Sessions {
		if next[name] == nil {
			s.log("herdr sessions: session %q is gone", name)
		}
	}
	s.Sessions = next
}

func (s *Sessions) sortedLocked() []*Session {
	out := make([]*Session, 0, len(s.Sessions))
	for _, name := range slices.Sorted(maps.Keys(s.Sessions)) {
		out = append(out, s.Sessions[name])
	}
	return out
}

func SameSocket(a, b string) bool {
	return a != "" && b != "" && filepath.Clean(a) == filepath.Clean(b)
}

func (ns *Session) LastLayout() (*host.Layout, bool) {
	ns.mu.Lock()
	defer ns.mu.Unlock()
	return ns.Layout, ns.Layout != nil
}

func (s *Sessions) EvictPane(pane string) {
	session, _ := herdr.SplitID(pane)
	if s == nil || session == "" {
		return
	}
	s.Mu.Lock()
	ns := s.Sessions[session]
	s.Mu.Unlock()
	if ns == nil {
		return
	}
	ns.mu.Lock()
	defer ns.mu.Unlock()
	ns.LayoutRev++
	if ns.Layout != nil {
		l := *ns.Layout
		l.Agents = withoutPane(l.Agents, pane)
		l.Panes = withoutPane(l.Panes, pane)
		l.PaneIndex = maps.Clone(l.PaneIndex)
		delete(l.PaneIndex, pane)
		ns.Layout = &l
	}
}

func (ns *Session) LastSpaces() ([]host.Space, bool) {
	ns.mu.Lock()
	defer ns.mu.Unlock()
	if ns.spaces == nil && ns.Layout != nil {
		return ns.Layout.Spaces, true
	}
	return ns.spaces, ns.spaces != nil
}

// FromNamed asks every named session at once (get) and gives each one's answer as it comes by until, else its last
// one (last; nothing for a session that never answered). A session with a call still out is not asked again.
func FromNamed[T any](ctx context.Context, until time.Time, sessions []*Session, get func(context.Context, *Session) (T, error), last func(*Session) (T, bool)) []T {
	type answer struct {
		i  int
		v  T
		ok bool
	}
	answers := make(chan answer, len(sessions))
	asked := 0
	for i, ns := range sessions {
		if !ns.Busy.CompareAndSwap(false, true) {
			continue
		}
		asked++
		go func() {
			defer ns.Busy.Store(false)
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), namedCallTimeout)
			defer cancel()
			v, err := get(cctx, ns)
			answers <- answer{i: i, v: v, ok: err == nil}
		}()
	}
	got := make([]*T, len(sessions))
	timer := time.NewTimer(time.Until(until))
	defer timer.Stop()
wait:
	for ; asked > 0; asked-- {
		select {
		case a := <-answers:
			if a.ok {
				got[a.i] = &a.v
			}
		case <-timer.C:
			break wait
		case <-ctx.Done():
			break wait
		}
	}
	out := make([]T, 0, len(sessions))
	for i, ns := range sessions {
		if got[i] != nil {
			out = append(out, *got[i])
		} else if v, ok := last(ns); ok {
			out = append(out, v)
		}
	}
	return out
}

// Route is where an id of the herdr host lives: the client of its session, the session ("" the own server) and
// herdr's own id there.
type Route struct {
	c       *herdr.Client
	session string
	id      string
}

// Client is the route's herdr client.
func (t Route) Client() *herdr.Client { return t.c }

// SessionName is the route's session ("" the own server).
func (t Route) SessionName() string { return t.session }

// PaneID is the bare id within the route's session.
func (t Route) PaneID() string { return t.id }

// Qualify writes an id herdr gave in the target's session the way the host hands ids out.
func (t Route) Qualify(id string) string { return herdr.QualifyID(t.session, id) }

// ErrNoSuchSession: an id names a herdr session this node does not drive (stopped, or never one of its own).
var ErrNoSuchSession = errors.New("herdr session not running here")

// Target is where id lives: a plain id is the own server's; "@<session>:<id>" one of a running named session.
func (h *Host) Target(ctx context.Context, id string) (Route, error) {
	session, bare := herdr.SplitID(id)
	if session == "" {
		return Route{c: h.c, id: id}, nil
	}
	ns := h.named.Lookup(ctx, session)
	if ns == nil {
		return Route{}, fmt.Errorf("%w: %q (%s)", ErrNoSuchSession, session, id)
	}
	return Route{c: ns.c, session: session, id: bare}, nil
}

// Targets is Target for a pane and the tab / workspace ids that go with it, which must be of the same session.
func (h *Host) Targets(ctx context.Context, pane string, ids ...string) (Route, []string, error) {
	t, err := h.Target(ctx, pane)
	if err != nil {
		return t, nil, err
	}
	bare := make([]string, len(ids))
	for i, id := range ids {
		session, b := herdr.SplitID(id)
		if id != "" && session != t.session {
			return t, nil, fmt.Errorf("herdr: %s and %s are in different sessions", pane, id)
		}
		bare[i] = b
	}
	return t, bare, nil
}

// OwnSession is the session of the host's own server ("" the default one): what a process's HERDR_SESSION is in its
// panes, which the host writes without a session.
func (h *Host) OwnSession() string { return h.c.OwnName() }

// SessionLabel is a named session's workspace label as the host shows it: "<session> · <label>", so the apps say
// which session a space is in; the own server's as it is.
func SessionLabel(session, label string) string {
	if session == "" {
		return label
	}
	if label == "" {
		return session
	}
	return session + SessionLabelSep + label
}

const SessionLabelSep = " · "
