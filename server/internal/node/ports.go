package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/localport"
	"github.com/nwverse/persona/server/internal/machineops/local/portscan"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/streams"
)

// The ports the agents listen on (docs/operations/ports.md): each live agent's processes — what runs under it and what else
// runs on its terminal — and the TCP ports they listen on that answer HTTP, with the page's title. They go out with
// the session list; the list is pushed again only when they change.
//
// A scan costs a process listing and a socket listing: on Linux both are read from /proc, on macOS the kern.proc sysctl
// (ports_sysctl_darwin.go, ~2 ms with ~1,700 processes) and `lsof` (~0.08 s), on Windows a Toolhelp snapshot and
// GetExtendedTcpTable (ports_windows.go). It runs every portSweep while there are live agents, and sooner
// (portKickGap after the last) when an agent's transcript grew — a dev server is usually started by a tool call — or
// a forward found its port gone. The host is asked for a pane's foreground processes only when its first one is no
// longer the process it was (#5515): with agents at work, asking for each pane on each scan was ~10 herdr calls/s.
// On macOS a scan a transcript kicked runs `lsof` only when a process the agents own appeared within portQuiet or the
// last listing is portSweep old (listenerCache, #21939): with agents at work it ran on every kick, about 15 times a
// minute.

const (
	portSweep   = 15 * time.Second
	portKickGap = 4 * time.Second
	// portQuiet: how long after a new owned process appears a kicked scan still lists the sockets on macOS. A dev server
	// is a new process that starts listening seconds later; a port an older process opens later waits until the last
	// listing is portSweep old.
	portQuiet = 30 * time.Second
)

type portState struct {
	mu     sync.Mutex
	byPane map[string][]proto.Port // pane -> its ports, as last found
	probes map[string]portProbe    // "pid:port" -> what asking it found
	kick   chan struct{}
	// scanErr: the last scan's error, logged when it first happens and when scans work again, not every scan
	// (only scanPorts, on watchPorts' goroutine, touches it).
	scanErr string
	// roots: each live pane's foreground processes as the host last reported them (only scanPorts touches it).
	roots map[string]paneRoots
	// lsof: the last socket listing on macOS (only scanPorts touches it); relist: the next scan that gets as far as
	// the socket listing reads it even if kicked (a forward found nothing listening on a port the list has).
	lsof    listenerCache
	procs   map[int]proc
	procsAt time.Time
	relist  atomic.Bool
}

// listenerCache keeps the last socket listing where reading one runs a command (lsof on macOS, #21939). A kicked scan
// reuses it unless a process the agents own appeared within portQuiet: a dev server is a new process that starts
// listening seconds later, so the kicks after it appears still list. A listing is reused only while it is younger
// than portSweep, so a port an older process opens later shows up at the first scan after that, even when kicks keep
// winning over the sweep's tick in watchPorts. A process that exited needs no new listing: its listeners are dropped
// from the reused one.
type listenerCache struct {
	seen   map[int]proc // the owned processes at the last scan
	fresh  time.Time    // when one of them last appeared (a pid not seen before, or seen as another process)
	listed time.Time    // when ls was read
	ls     []listener   // the last listing
	ok     bool         // ls is usable: there was one, and the last attempt did not fail
}

// listeners are pids' listeners: from list on a sweep (kicked false), after a new process, after a failed listing or
// once the last listing is portSweep old, else the last listing's for those of pids still there.
func (c *listenerCache) listeners(pids []int, procs map[int]proc, kicked bool, now time.Time,
	list func(pids []int) ([]listener, error)) ([]listener, error) {
	seen := make(map[int]proc, len(pids))
	for _, pid := range pids {
		p := procs[pid]
		if q, in := c.seen[pid]; !in || q != p {
			c.fresh = now
		}
		seen[pid] = p
	}
	c.seen = seen
	if kicked && c.ok && now.Sub(c.fresh) >= portQuiet && now.Sub(c.listed) < portSweep {
		var out []listener
		for _, l := range c.ls {
			if _, in := seen[l.pid]; in {
				out = append(out, l)
			}
		}
		return out, nil
	}
	ls, err := list(pids)
	c.ls, c.ok, c.listed = ls, err == nil, now
	return ls, err
}

// paneRoots is a pane's foreground processes and what the process table said of each then (seen[0] is the first
// one: claude / codex itself). They are used again while the first is still there unchanged, each other one only while
// its own entry is (a pid that exited may be reused by an unrelated process); the rest of what the scan walks (their
// children, the processes on their terminals) comes from the process table, which every scan reads anyway.
type paneRoots struct {
	pids []int
	seen []proc
}

// reuse is r's pids still in procs as they were, or ok false when the first is not (ask the host again). Dropping a
// changed one loses nothing: the foreground processes are on the first one's terminal or under it.
func (r paneRoots) reuse(procs map[int]proc) (kept paneRoots, ok bool) {
	if len(r.pids) == 0 {
		return paneRoots{}, false
	}
	if p, in := procs[r.pids[0]]; !in || p != r.seen[0] {
		return paneRoots{}, false
	}
	for i, pid := range r.pids {
		if p, in := procs[pid]; in && p == r.seen[i] {
			kept.pids, kept.seen = append(kept.pids, pid), append(kept.seen, p)
		}
	}
	return kept, true
}

type portProbe struct {
	localport.Result
	tries int
}

// listener is one listening TCP socket.
type listener struct {
	pid  int
	port int
	addr string // what it is bound to: 127.0.0.1, 0.0.0.0, ::, ::1, a LAN address
	cmd  string
}

// proc is one process: its parent and its controlling terminal ("" when none).
type proc struct {
	ppid int
	tty  string
	cmd  string
}

// kickPorts asks for a scan soon (a transcript grew: a tool call may have started a server).
func (n *Node) kickPorts() {
	select {
	case n.ports.kick <- struct{}{}:
	default:
	}
}

// recheckPorts asks for a scan soon that lists the sockets again (a forward found nothing listening: the port may be
// gone, which a reused listing would not show).
func (n *Node) recheckPorts() {
	n.ports.relist.Store(true)
	n.kickPorts()
}

// mayReuseListing: whether a scan about to list the sockets may reuse the last listing: only a kicked one, and not
// when a recheck was asked for since the last listing. Called only where the listing happens, so a scan that ends
// before it (no processes to list, a failed process table) leaves the recheck to the next one.
func (n *Node) mayReuseListing(kicked bool) bool {
	return !n.ports.relist.Swap(false) && kicked
}

// watchPorts scans while the node serves the hub.
func (n *Node) watchPorts(ctx context.Context) {
	t := time.NewTicker(portSweep)
	defer t.Stop()
	var last time.Time
	for {
		kicked := false
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-n.ports.kick:
			kicked = true
			select {
			case <-ctx.Done():
				return
			case <-time.After(max(500*time.Millisecond, time.Until(last.Add(portKickGap)))):
			}
		}
		last = time.Now()
		if n.scanPorts(ctx, kicked) {
			n.notifySessions()
		}
	}
}

// scanPorts finds each live agent's ports; changed: they differ from the last scan. kicked: a transcript asked for
// it, so on macOS the last socket listing may do unless a recheck is pending (listenerCache, mayReuseListing).
func (n *Node) scanPorts(ctx context.Context, kicked bool) (changed bool) {
	n.mu.Lock()
	panes := map[string]bool{}
	for _, a := range n.agents {
		if a.PaneID != "" {
			panes[a.PaneID] = true
		}
	}
	n.mu.Unlock()
	failed := func(err error) bool {
		if e := err.Error(); e != n.ports.scanErr {
			n.logger.Printf("ports: %v (logged again only if it changes)", err)
			n.ports.scanErr = e
		}
		return false
	}
	var procs map[int]proc
	if len(panes) > 0 {
		now := time.Now()
		if kicked && runtime.GOOS == "linux" && n.ports.procs != nil && now.Sub(n.ports.procsAt) < time.Second {
			procs = n.ports.procs
		} else {
			var err error
			if procs, err = listProcs(ctx); err != nil {
				return failed(err)
			}
			n.ports.procs, n.ports.procsAt = procs, now
		}
	}
	roots := map[string][]int{}
	kept := map[string]paneRoots{}
	for pane := range panes {
		if r, ok := n.ports.roots[pane].reuse(procs); ok {
			roots[pane], kept[pane] = r.pids, r
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		pids, err := n.paneProcesses(pctx, pane)
		cancel()
		if err != nil || len(pids) == 0 {
			continue
		}
		roots[pane] = pids
		// Kept only for the agent itself: a shell first (claude not started yet) stays while claude starts under it, and
		// claude's own sockets would then count as the pane's servers. A process not in the table (it started after
		// the table was read, or a host's pid from elsewhere) is asked for again next scan.
		if lead, ok := procs[pids[0]]; ok && !shellProgram(lead.cmd) {
			r := paneRoots{pids: pids, seen: make([]proc, len(pids))}
			for i, pid := range pids {
				r.seen[i] = procs[pid] // one not in the table is zero, so it is dropped on reuse
			}
			kept[pane] = r
		}
	}
	// Saved before the listener scan, which can still fail (lsof, the Windows table; never on Linux): kept is what
	// this scan checked against the process table, every reusable root included, so a failed scan loses nothing and
	// the panes asked for just now are not asked again next scan. A failed process listing returns above, with the
	// cache untouched.
	n.ports.roots = kept
	var found map[string][]listener
	if len(roots) > 0 {
		var err error
		lsof := func(ctx context.Context, pids []int) ([]listener, error) {
			reuse := n.mayReuseListing(kicked)
			return n.ports.lsof.listeners(pids, procs, reuse, time.Now(), func(pids []int) ([]listener, error) {
				return defaultOSListeners(ctx, pids)
			})
		}
		if found, err = scanListeners(ctx, procs, roots, n.panesOfPID, lsof); err != nil {
			return failed(err)
		}
	}
	if n.ports.scanErr != "" {
		n.logger.Printf("ports: scanning again")
		n.ports.scanErr = ""
	}
	next := n.probePanes(ctx, found)
	n.ports.mu.Lock()
	defer n.ports.mu.Unlock()
	changed = portsKey(next) != portsKey(n.ports.byPane)
	n.ports.byPane = next
	return changed
}

// panesOfPID are the panes a process's engine pane variables name (its environment, cached per process), as the
// hosts write PaneIDs.
func (n *Node) panesOfPID(pid int) []string { return n.enginePaneRefs(paneEnvOfPID(pid)) }

// portsOf is a pane's ports from the last scan.
func (n *Node) portsOf(pane string) []proto.Port {
	if pane == "" {
		return nil
	}
	n.ports.mu.Lock()
	defer n.ports.mu.Unlock()
	return n.ports.byPane[pane]
}

// listedPort is the listener the last scan found on port, if any (where to dial it).
func (n *Node) listedPort(port int) (proto.Port, bool) {
	n.ports.mu.Lock()
	defer n.ports.mu.Unlock()
	for _, ps := range n.ports.byPane {
		for _, p := range ps {
			if p.Port == port {
				return p, true
			}
		}
	}
	return proto.Port{}, false
}

func portsKey(m map[string][]proto.Port) string {
	panes := make([]string, 0, len(m))
	for p := range m {
		panes = append(panes, p)
	}
	slices.Sort(panes)
	var b strings.Builder
	for _, pane := range panes {
		b.WriteString(pane)
		for _, p := range m[pane] {
			fmt.Fprintf(&b, "|%d/%d/%s/%s", p.Port, p.PID, p.Process, p.Title)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// probePanes is each pane's listeners that answer HTTP. The results of asking are kept for every pid:port this scan
// found, in any pane; the others go (a process gone, or no longer listening there).
func (n *Node) probePanes(ctx context.Context, found map[string][]listener) map[string][]proto.Port {
	next := map[string][]proto.Port{}
	live := map[string]bool{}
	for pane, ls := range found {
		if ps := n.httpPorts(ctx, ls, live); len(ps) > 0 {
			next[pane] = ps
		}
	}
	n.ports.mu.Lock()
	for key := range n.ports.probes {
		if !live[key] {
			delete(n.ports.probes, key)
		}
	}
	n.ports.mu.Unlock()
	return next
}

// httpPorts keeps the listeners that answer HTTP, one per port, with their titles; each pid:port is asked once
// (again while it has not answered). It adds the pid:ports it saw to live.
func (n *Node) httpPorts(ctx context.Context, ls []listener, live map[string]bool) []proto.Port {
	var out []proto.Port
	seen := map[int]bool{}
	for _, l := range ls {
		if seen[l.port] {
			continue
		}
		key := strconv.Itoa(l.pid) + ":" + strconv.Itoa(l.port)
		live[key] = true
		n.ports.mu.Lock()
		if n.ports.probes == nil {
			n.ports.probes = map[string]portProbe{}
		}
		pr, ok := n.ports.probes[key]
		n.ports.mu.Unlock()
		if !ok || (pr.Pending() && pr.tries < 5) {
			got := portProbe{Result: localport.Probe(ctx, l.port, l.addr)}
			got.tries = pr.tries + 1
			pr = got
			n.ports.mu.Lock()
			n.ports.probes[key] = pr
			n.ports.mu.Unlock()
		}
		if !pr.HTTP() {
			continue
		}
		seen[l.port] = true
		out = append(out, proto.Port{Port: l.port, Addr: l.addr, PID: l.pid, Process: l.cmd, Title: pr.Title()})
	}
	slices.SortFunc(out, func(a, b proto.Port) int { return a.Port - b.Port })
	return out
}

// portDialer is how port.dial reaches a port here; a variable for tests, which stand in for Screen Sharing.
var portDialer = localport.Dial

// listProcs reads the process table: in-process on Linux (/proc), macOS (the kern.proc sysctl; ps if that fails) and
// Windows (a Toolhelp snapshot), with ps elsewhere.
func listProcs(ctx context.Context) (map[int]proc, error) {
	procs, err := portscan.ListProcs(ctx, updateProcessArgv)
	if err != nil {
		return nil, err
	}
	return fromPortscanProcs(procs), nil
}

// scanListeners finds, for each pane, the listeners of the processes it owns (owned) in procs. On Windows, where Git
// Bash breaks the process tree, also those of a process whose environment names the pane (panesOf, paneListeners).
// Elsewhere lsof lists them (lsofListeners, through the node's listenerCache).
func scanListeners(ctx context.Context, procs map[int]proc, roots map[string][]int,
	panesOf func(pid int) []string, lsof func(ctx context.Context, pids []int) ([]listener, error)) (map[string][]listener, error) {
	var err error
	owners := map[int]string{} // pid -> pane
	var all []int
	children := procChildren(procs)
	var byTTY map[string][]int
	for pid, p := range procs {
		if p.tty != "" {
			if byTTY == nil {
				byTTY = map[string][]int{}
			}
			byTTY[p.tty] = append(byTTY[p.tty], pid)
		}
	}
	for pane, pids := range roots {
		if len(pids) == 0 {
			continue
		}
		agent := pids[0]
		// A cached foreground group may contain only the wrapper. Resolve its
		// nearest Agent each scan, without searching unrelated processes on the tty.
		if lead, ok := procs[agent]; ok && host.AgentProgram(lead.cmd) == "" && !host.ClaudeVersionName(lead.cmd) {
			if pid := agentBelow(procs, children, agent); pid != 0 {
				agent = pid
				// Windows also excludes the first PID during environment attribution.
				if runtime.GOOS == "windows" {
					roots[pane] = append([]int{pid}, pids...)
				}
			}
		}
		for pid := range ownedWithIndex(pids, procs, children, byTTY) {
			if pid == agent {
				continue
			}
			if _, dup := owners[pid]; !dup {
				owners[pid] = pane
				all = append(all, pid)
			}
		}
	}
	// Windows reads every listener anyway, and a server whose process tree Git Bash broke is in none of roots' trees.
	if len(all) == 0 && runtime.GOOS != "windows" {
		return nil, nil
	}
	var ls []listener
	switch runtime.GOOS {
	case "windows":
		ls, err = winListeners(owners, roots, panesOf) // adds to owners the processes it finds by their environment
	default:
		ls, err = lsof(ctx, all)
	}
	if err != nil {
		return nil, err
	}
	out := map[string][]listener{}
	for _, l := range ls {
		if pane, ok := owners[l.pid]; ok {
			if l.cmd == "" {
				l.cmd = procs[l.pid].cmd
			}
			out[pane] = append(out[pane], l)
		}
	}
	return out, nil
}

func defaultOSListeners(ctx context.Context, pids []int) ([]listener, error) {
	ls, err := portscan.DefaultOSListeners(ctx, pids)
	if err != nil {
		return nil, err
	}
	return fromPortscanListeners(ls), nil
}

// owned are the processes under roots, and those on the same terminal as a root (a server started with `&` whose
// shell has exited is no longer under it, but keeps the terminal).
func owned(roots []int, procs map[int]proc) map[int]bool {
	return ownedWithIndex(roots, procs, procChildren(procs), nil)
}

func ownedWithIndex(roots []int, procs map[int]proc, children map[int][]int, byTTY map[string][]int) map[int]bool {
	return portscan.OwnedWithIndex(roots, toPortscanProcs(procs), children, byTTY)
}

// psProcs lists processes with ps: "pid ppid tty comm" (macOS when its sysctl fails, other Unix systems).
func psProcs(ctx context.Context) (map[int]proc, error) {
	procs, err := portscan.PsProcs(ctx)
	if err != nil {
		return nil, err
	}
	return fromPortscanProcs(procs), nil
}

func parsePs(out string) map[int]proc {
	return fromPortscanProcs(portscan.ParsePs(out))
}

// lsofListeners: the TCP listeners of pids (macOS), from `lsof -Fpcn`: "p<pid>", "c<command>", "n<addr>:<port>".
func lsofListeners(ctx context.Context, pids []int) ([]listener, error) {
	ls, err := portscan.LsofListeners(ctx, pids)
	if err != nil {
		return nil, err
	}
	return fromPortscanListeners(ls), nil
}

func parseLsof(out string) []listener {
	return fromPortscanListeners(portscan.ParseLsof(out))
}

func parseStat(b []byte) (proc, bool) {
	ppid, tty, cmd, ok := portscan.ParseProcStat(b)
	return proc{ppid: ppid, tty: tty, cmd: cmd}, ok
}

// procfsListeners: the TCP listeners of pids (Linux): the sockets in /proc/net/tcp{,6} in state LISTEN, matched by
// inode to the pids' file descriptors.
func procfsListeners(root string, pids []int) []listener {
	return fromPortscanListeners(portscan.ProcfsListeners(root, pids))
}

func parseProcNet(data string) map[uint64]listener {
	in := portscan.ParseProcNet(data)
	out := make(map[uint64]listener, len(in))
	for ino, l := range in {
		out[ino] = listener{port: l.Port(), addr: l.Addr()}
	}
	return out
}

// portDial is port.dial: a stream (streams.Mux) to the port on this machine, at the address the scan found it on,
// else at loopback. Only this machine's own addresses are ever dialed.
func (n *Node) portDial(ctx context.Context, params json.RawMessage) (any, error) {
	var p devicewire.PortDial
	if err := json.Unmarshal(params, &p); err != nil || p.ID == "" || p.Port <= 0 || p.Port > 65535 {
		return nil, errors.New("port.dial: need id and port")
	}
	link := p.Link && p.Port == screenPort && p.Pair != "" && n.screenLinks() != nil
	if link && p.Attach {
		return n.reattachScreen(p.ID, p.Pair, false)
	}
	addr := ""
	if l, ok := n.listedPort(p.Port); ok {
		addr = l.Addr
	}
	dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c, err := portDialer(dctx, p.Port, addr)
	if err != nil {
		n.recheckPorts() // it may be gone: the list says so sooner
		return nil, &rpc.Error{Code: "port_gone", Message: fmt.Sprintf("nothing is listening on port %d", p.Port)}
	}
	if err := n.streams.Open(p.ID); err != nil {
		_ = c.Close()
		return nil, err
	}
	if p.KeepAwake {
		c = &watchedConn{Conn: c, done: awake.watch()}
	}
	if p.Port == screenPort && p.Pair != "" {
		c = n.screens.observe(p.Pair, c) // follow Screen Sharing's login so screen.dial can bind to it (#3954)
		if n.screenStart != nil {
			n.askScreenPermission(p.Pair, nil) // once it signs in: macOS asks for the helper's grant, once per version
		}
		if n.inputs != nil {
			c = n.inputs.wrap(p.Pair, c) // the phone's scroll records out of the stream, to Persona Input (#7775)
		}
	}
	if link {
		// The hub can disable sessions while the TCP dial is in flight.
		n.linksMu.Lock()
		links := n.screenLinks()
		if links != nil {
			relay := links.Open(p.Pair, c)
			n.linksMu.Unlock()
			n.streams.Start(p.ID, relay)
			return map[string]any{"link": 1}, nil
		}
		n.linksMu.Unlock()
	}
	if tcp, ok := c.(streams.HalfCloseConn); ok && p.StreamVersion == devicewire.PortStreamHalfCloseV1 {
		n.streams.StartHalfClose(p.ID, tcp, true)
		return devicewire.PortDialReply{StreamVersion: p.StreamVersion}, nil
	}
	n.streams.Start(p.ID, c)
	return map[string]any{}, nil
}

// reattachScreen is a hub relay rejoining the live screen session for pair (#6398): its RFB channel, or with video
// its current video channel. Nothing is dialed or started; the relay must send the session's token first. session_gone
// when there is no such session (or no live video in it): the phone starts over.
func (n *Node) reattachScreen(id, pair string, video bool) (any, error) {
	s := n.screenSession(pair)
	if s == nil || (video && !s.HasVideo()) {
		return nil, &rpc.Error{Code: "session_gone", Message: "no live screen session for this pair"}
	}
	if err := n.streams.Open(id); err != nil {
		return nil, err
	}
	relay, ok := s.Reattach(video)
	if !ok {
		n.streams.Abort(id, errors.New("the screen session ended"))
		return nil, &rpc.Error{Code: "session_gone", Message: "the screen session ended"}
	}
	n.streams.Start(id, relay)
	return map[string]any{"link": 1}, nil
}

// portProbeRPC is port.probe: whether anything answers on the port here, and its page's title.
func (n *Node) portProbeRPC(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		Port int `json:"port"`
	}
	if err := json.Unmarshal(params, &p); err != nil || p.Port <= 0 || p.Port > 65535 {
		return nil, errors.New("port.probe: need a port")
	}
	addr := ""
	if l, ok := n.listedPort(p.Port); ok {
		addr = l.Addr
	}
	pr := localport.Probe(ctx, p.Port, addr)
	if !pr.HTTP() && pr.Title() == "" {
		// Not HTTP, or nothing there: tell them apart by connecting.
		dctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		c, err := localport.Dial(dctx, p.Port, addr)
		cancel()
		if err != nil {
			return map[string]any{"port": p.Port, "listening": false}, nil
		}
		_ = c.Close()
	}
	return map[string]any{"port": p.Port, "listening": true, "http": pr.HTTP(), "title": pr.Title()}, nil
}
