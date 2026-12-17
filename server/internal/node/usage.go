package node

import (
	"context"
	"hash/fnv"
	"io"
	"os"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/node/usagezst"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sysmon"
	"github.com/nwverse/persona/server/internal/tokenuse"
	usagemeterlocal "github.com/nwverse/persona/server/internal/usagemeter/local"
)

// Token usage of every agent on this machine, for the Dynamic Island's TPM / today's tokens / requests (docs/apple/live-activity.md).
// The agents' records are the record: each agent's adapter (usage_adapters.go) says which files hold its usage and
// parses them (tokenuse): Claude Code writes each reply's usage on its assistant lines (main and subagent files), Codex
// and compatible variants a token_count event per request. The meter reads only what the files gained since the last
// scan, sums it per minute and model for the last usageWindow, and reports changed minutes to the hub as "usage".
// A node starts with the hub connection, so a fresh meter re-reads the window from the files and sends it whole
// ("full"): nothing is stored, and restarting either side recounts the same numbers; the manager keeps the week
// (docs/server/machines.md "Token usage"). Runtime reports are separate deltas (runtime_usage.go).
//
// Each bucket also says which launcher ran it (the session's, as Persona started it; "" for one typed in a terminal)
// and which agent (its adapter's), and a reply is counted once in the window even when it is in more than one file: a
// fork (Claude Code's --fork-session, Codex's fork) copies the history it starts from, timestamps and all, into the
// new file.

const (
	usageWindow  = 26 * time.Hour // "today" in any time zone, and the hour before
	usageEvery   = 10 * time.Second
	usageMaxRead = 64 << 20                // per file and scan; a backlog continues on the next scan
	usageMaxLine = usagemeterlocal.MaxLine // longer lines (pictures) are skipped: usage lines are small
)

var usageOpen = os.Open // replaceable in tests to assert zero re-opens

type usageKey struct {
	minute   int64
	model    string
	launcher string
	agent    string
	dir      string // where its session started (usage_dirs.go); "" while the manager does not keep it
}

type usageFile struct {
	session string // its session or thread id (UsageSource.Session)
	dir     string // where that session started, as a bucket names it (usage_dirs.go); "" when not kept
	off     int64
	parser  tokenuse.Parser
	// The request of the file's latest record that was not More: skip, it was not counted (before the window, after
	// the backfill's end, a copy counted in another file), so its More records are not either; else at, its bucket.
	skip      bool
	at        usageKey
	atSession string // More belongs to the same request, even for a database row
	zst       usagezst.LiveStamp
}

type usageMeter struct {
	files   map[string]*usageFile
	buckets map[usageKey]*proto.UsageReportBucket
	dirty   map[usageKey]bool
	// counted: every reply counted in the window (its record's Key: Claude's message id, Codex's timestamp and running
	// total), and the minute it is in, so a fork's copy of it in another file is not counted again.
	counted map[string]int64
	// launcherOf names the launcher of a session ("" unknown); nil: none.
	launcherOf  func(session string) string
	sessions    bool   // live reports only, negotiated once per connection
	legacyCodex string // the only registered home whose session IDs are raw thread IDs
	sent        bool   // the first report (full) is out
	sentAt      time.Time
	// The backfill's (usage_backfill.go): step, its buckets' seconds (0: a minute); until, where it stops counting
	// (the live window's start); seen instead of counted, the replies it counted by a hash (a year of reply ids would
	// be large).
	step  int64
	until time.Time
	seen  map[uint64]struct{}
	// With a manager that keeps directories (usage.features): fileDir names where a file's session started, recordDir
	// where a database row's did, and dirs has what they resolved to for the reports. nil: buckets have no directory.
	fileDir   func(usagePath) string
	recordDir func(q usageQuery, session string) string
	dirs      *usageDirs
}

func newUsageMeter() *usageMeter {
	return &usageMeter{files: map[string]*usageFile{}, buckets: map[usageKey]*proto.UsageReportBucket{}, dirty: map[usageKey]bool{},
		counted: map[string]int64{}}
}

// usagePath is a file usageFiles lists, with the stat that found it in the window (scan reads up to its size) and the
// adapter of the agent it is of.
type usagePath struct {
	path string
	st   os.FileInfo
	ad   usagemeterlocal.UsageSource
}

// usageFiles lists the files that may hold usage of the window, every adapter's (usageAdapters): Claude Code's
// transcripts (every config directory, their subagents and their workflow runs' agents), Codex's and the compatible
// CLI's rollouts.
func (n *Node) usageFiles(cutoff time.Time) []usagePath {
	var out []usagePath
	for _, ad := range n.usageAdapters() {
		for _, p := range ad.Paths(cutoff) {
			if st, err := os.Stat(p); err == nil && st.ModTime().After(cutoff) && n.scopedTranscriptAllows(p) {
				out = append(out, usagePath{p, st, ad})
			}
		}
	}
	return out
}

// meterUsage scans every usageEvery and reports what changed.
func (n *Node) meterUsage(ctx context.Context, stateLoaded <-chan struct{}) {
	// A first full scan cannot be reattributed after offsets and reply IDs are consumed. Do not replace the hub's
	// window until launcher state has loaded successfully (stateReady); a failed first try leaves this waiting until a
	// later try on this connection loads it (reloadState), or the connection ends.
	select {
	case <-ctx.Done():
		return
	case <-stateLoaded:
	}
	if ctx.Err() != nil {
		return
	}
	m := newUsageMeter()
	m.launcherOf = func(session string) string {
		st, _ := n.state.get(session)
		return st.Launcher
	}
	if keeps, temps, sessions := n.usageKeepsDirs(ctx); keeps {
		dirs := newUsageDirs(n.home)
		dirs.temps, dirs.sessions = temps, sessions
		m.sessions = sessions
		if sessions && n.codices != nil {
			m.legacyCodex = n.legacyCodexHome()
		}
		go dirs.run(ctx)
		n.usageDirs.p.Store(dirs)
		defer n.usageDirs.p.CompareAndSwap(dirs, nil)
		n.meterDirs(m, dirs)
	}
	queries := n.usageQueries()
	t := time.NewTicker(usageEvery)
	defer t.Stop()
	for {
		now := time.Now()
		cutoff := now.Add(-usageWindow)
		for _, f := range n.usageFiles(cutoff) {
			if ctx.Err() != nil {
				return
			}
			m.scan(f, cutoff)
		}
		for _, q := range queries {
			for _, r := range q.poll(ctx, n, cutoff) {
				m.add(&usageFile{dir: m.dirOfRecord(q, r)}, r, cutoff)
			}
		}
		m.prune(cutoff)
		n.flushRuntimeUsage()
		if n.peer != nil {
			if params, ok := m.report(now); ok {
				params["load"], params["cpus"] = loadAverage(), runtime.NumCPU()
				_ = n.peer.Notify("usage", params)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// newUsageFile is the meter's state of a file it reads for the first time, read from off.
func newUsageFile(f usagePath, off int64) *usageFile {
	return &usageFile{session: f.ad.Session(f.path), off: off, parser: f.ad.Parser()}
}

// scan reads what f gained since the last scan (a file seen for the first time: from about the cutoff), up to the
// size its stat (usageFiles') says; what it gains after that is read on the next sweep.
func (m *usageMeter) scan(f usagePath, cutoff time.Time) {
	if usagezst.IsZst(f.path) {
		m.scanZst(f, cutoff)
		return
	}
	uf := m.files[f.path]
	if uf == nil {
		uf = m.newFile(f, startOffset(f.path, f.st.Size(), cutoff))
		m.files[f.path] = uf
	}
	if f.st.Size() < uf.off { // rewritten: read again, its session's start directory kept
		*uf = usageFile{dir: uf.dir, session: uf.session, parser: f.ad.Parser()}
	}
	if f.st.Size() == uf.off {
		return
	}
	fh, err := usageOpen(f.path)
	if err != nil {
		return
	}
	defer fh.Close()
	end := min(f.st.Size(), uf.off+usageMaxRead)
	uf.off += eachLine(io.NewSectionReader(fh, uf.off, end-uf.off), func(line []byte) {
		if r, ok := uf.parser.Line(line); ok {
			m.add(uf, r, cutoff)
		}
	})
}

// scanZst streams a compressed .jsonl.zst rollout once per (size, mtime) snapshot through usagezst.
func (m *usageMeter) scanZst(f usagePath, cutoff time.Time) {
	uf := m.files[f.path]
	if uf != nil && uf.zst.Unchanged(f.st.Size(), f.st.ModTime()) {
		return
	}
	if uf == nil {
		uf = m.newFile(f, 0)
		m.files[f.path] = uf
	} else {
		*uf = usageFile{dir: uf.dir, session: uf.session, parser: f.ad.Parser()}
	}
	if off, ok := usagezst.StreamLive(f.path, f.st.Size(), usageOpen, eachLine, func(line []byte) {
		if r, ok := uf.parser.Line(line); ok {
			m.add(uf, r, cutoff)
		}
	}); ok {
		uf.off = off
		uf.zst.Mark(f.st.Size(), f.st.ModTime())
	}
}

// add counts a record of uf's session: a request, or more of the one before it (More). A request before cutoff or
// from the meter's until on is not counted, nor one whose Key was counted already (a copy in another file); a record
// without a Key is counted as it is.
func (m *usageMeter) add(uf *usageFile, r tokenuse.Record, cutoff time.Time) {
	if r.More {
		if !uf.skip {
			m.addTo(uf.at, uf.atSession, r.Tokens, false)
		}
		return
	}
	uf.skip = true
	if r.TimeNanos < cutoff.UnixNano() || !m.until.IsZero() && r.TimeNanos >= m.until.UnixNano() {
		return
	}
	step := m.step
	if step <= 0 {
		step = 60
	}
	minute := r.TimeNanos / 1_000_000_000 / step * step
	if r.Key != "" && m.seen != nil {
		h := fnv.New64a()
		h.Write([]byte(r.Key))
		if _, ok := m.seen[h.Sum64()]; ok {
			return
		}
		m.seen[h.Sum64()] = struct{}{}
	} else if r.Key != "" {
		if _, ok := m.counted[r.Key]; ok {
			return
		}
		m.counted[r.Key] = minute
	}
	model := r.Model
	if model == "" {
		model = "unknown"
	}
	session := uf.session
	if r.Session != "" { // a database's row says its session
		session = r.Session
	}
	launcher := ""
	if m.launcherOf != nil && session != "" {
		launcher = m.launcherOf(session)
	}
	uf.skip, uf.at = false, usageKey{minute, model, launcher, r.Agent, uf.dir}
	uf.atSession = session
	m.addTo(uf.at, session, r.Tokens, true)
}

// addTo adds t to bucket k, and a request with request.
func (m *usageMeter) addTo(k usageKey, session string, t tokenuse.Tokens, request bool) {
	b := m.buckets[k]
	if b == nil {
		b = &proto.UsageReportBucket{UsageBucket: proto.UsageBucket{Minute: k.minute, Model: k.model, Launcher: k.launcher, Agent: k.agent, Dir: k.dir}}
		m.buckets[k] = b
	}
	delta := proto.UsageCounts{Input: t.Input, CacheWrite: t.CacheWrite, CacheRead: t.CacheRead, Output: t.Output}
	if request {
		delta.Requests = 1
	}
	b.Add(session, m.sessions, delta)
	m.dirty[k] = true
}

func (m *usageMeter) prune(cutoff time.Time) {
	for k := range m.buckets {
		if k.minute < cutoff.Unix()/60*60 {
			delete(m.buckets, k)
			delete(m.dirty, k)
		}
	}
	for r, minute := range m.counted {
		if minute < cutoff.Unix()/60*60 {
			delete(m.counted, r)
		}
	}
	for p := range m.files {
		if st, err := os.Stat(p); err != nil || st.ModTime().Before(cutoff) {
			delete(m.files, p)
		}
	}
}

// report returns the "usage" notification: every bucket the first time (full), then the changed ones; nothing when
// nothing changed, except a load update each minute. "launchers": the buckets say their launcher (an older node's
// have none, and the apps cannot filter its usage by launcher).
func (m *usageMeter) report(now time.Time) (map[string]any, bool) {
	full := !m.sent
	if !full && len(m.dirty) == 0 && now.Sub(m.sentAt) < time.Minute {
		return nil, false
	}
	list := []proto.UsageReportBucket{}
	for k, b := range m.buckets {
		if full || m.dirty[k] {
			list = append(list, *b)
		}
	}
	m.dirty = map[usageKey]bool{}
	m.sent, m.sentAt = true, now
	params := map[string]any{"buckets": list, "full": full, "launchers": true}
	if dirs := m.dirs.take(full); len(dirs) > 0 {
		params["dirs"] = dirs
	}
	return params, true
}

// startOffset finds where in a big file the window starts: lines are written in time order, so step back from the
// end until a line is older than the cutoff. Small files are read whole (lines before the cutoff are skipped anyway).
func startOffset(path string, size int64, cutoff time.Time) int64 {
	off, _ := startOffsetFrom(path, size, cutoff, 4<<20)
	return off
}

// startOffsetFrom is startOffset with files of up to small bytes read whole (the backfill's weeks take less); probed
// is what the search read (the backfill counts it against its rate).
func startOffsetFrom(path string, size int64, cutoff time.Time, small int64) (off, probed int64) {
	return usagezst.StartOffsetFrom(path, size, cutoff, small)
}

// firstTime is the first "timestamp" or "created_at" value in b (escaped quotes inside messages do not match).
func firstTime(b []byte) time.Time { return usagezst.FirstTime(b) }

// loadAverage is the 1-minute load average (0 when unknown). It uses sysmon's kernel read: the old path ran
// `sysctl -n vm.loadavg` and parsed its text, which under a decimal-comma locale (de_DE, fr_FR) made ParseFloat
// fail and the usage notification report a load of 0.
func loadAverage() float64 { return sysmon.LoadAverage() }
