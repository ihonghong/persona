package node

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A terminal at the phone's size where the node cannot stream it (#19324, docs/integrations/terminal.md "32. Orca
// terminals at the phone's size"). When the hub asks to drive such a terminal for an app that can drive one by reading
// its screen (terminal.watch with control.fit), a host.Fitter gives the terminal the app's grid and the app reads the
// plain screen at that size; keys go the way they went before (POST …/keys). One fit per terminal per drive: a later
// size from the app does not fit it again, so a terminal someone at the computer took back is never fitted against
// them. However the drive ends — the hub lets go (unwatch, a watch that replaces it), its connection ends, the lease
// runs out, the engine switches, the terminal closes — the node gives the size back (Unfit); taken back, there is
// nothing of Persona's to give back and the host says so. A drive the hub forgot is not held: no frames come, so the
// lease alone keeps it.
//
// The node never leaves a user's terminal at a phone's size: every fit is recorded in the node's directory before it
// is made, and dropped once given back. A node that stopped without giving one back (killed, the computer slept and
// the process went) finds the record when it starts again and gives the size back first (sweepFits); so does a
// connection that finds a record no drive holds.

// fitCheckEvery: how often a drive looks whether its fit still holds (someone at the computer took the terminal
// back, it closed) and whether the hub still renews it.
var fitCheckEvery = 2 * time.Second

// fitUnfitWait bounds giving a fit back.
const fitUnfitWait = 10 * time.Second

// fitRecordMaxAge: a record a sweep could not give back for this long (the host never answered) is dropped: whatever
// held the fit is long gone with it.
const fitRecordMaxAge = 24 * time.Hour

// fitsFile is where a node keeps the fits it has not given back (in its directory, there only while one is).
const fitsFile = "terminal-fits.json"

// termFit is a drive's fit: the host that made it, the pane, the host's hold and the record that keeps it on disk.
type termFit struct {
	f          host.Fitter
	pane       host.PaneRef
	hold       string
	id         string // the record's id (fitBook)
	cols, rows int
}

// fitRecord is a fit on disk: enough to give it back after the node restarted.
type fitRecord struct {
	ID   string    `json:"id"`
	Kind string    `json:"kind"`
	Pane string    `json:"pane"`
	Hold string    `json:"hold"`
	At   time.Time `json:"at"`
}

// fitBook is what the node has fitted and not given back, by pane, kept in a file while anything is in it. One per
// node directory and process: a resident node makes a Node per hub connection, and the next connection's must know
// what the last one's left. live are the records a drive of this process holds now; any other is a sweep's to give
// back.
type fitBook struct {
	mu     sync.Mutex
	path   string
	loaded bool
	fits   map[string]fitRecord // pane -> its record
	live   map[string]bool      // record id -> a drive of this process holds it
	locks  map[string]*sync.Mutex
}

var fitBooks = struct {
	sync.Mutex
	by map[string]*fitBook
}{by: map[string]*fitBook{}}

// fitBook is the book of the node's directory (an in-memory one without a directory: tests).
func (n *Node) fitBook() *fitBook {
	fitBooks.Lock()
	defer fitBooks.Unlock()
	b := fitBooks.by[n.dir]
	if b == nil {
		b = &fitBook{}
		if n.dir != "" {
			b.path = filepath.Join(n.dir, fitsFile)
		}
		fitBooks.by[n.dir] = b
	}
	return b
}

// lock serializes what is done to one pane's fit (a fit, giving it back, a sweep): the next drive's fit waits until
// the last one let go.
func (b *fitBook) lock(pane string) func() {
	b.mu.Lock()
	if b.locks == nil {
		b.locks = map[string]*sync.Mutex{}
	}
	l := b.locks[pane]
	if l == nil {
		l = &sync.Mutex{}
		b.locks[pane] = l
	}
	b.mu.Unlock()
	l.Lock()
	return l.Unlock
}

func (b *fitBook) loadLocked() {
	if b.loaded {
		return
	}
	b.loaded = true
	b.fits, b.live = map[string]fitRecord{}, map[string]bool{}
	if b.path == "" {
		return
	}
	data, err := os.ReadFile(b.path)
	if err != nil {
		return
	}
	var recs []fitRecord
	if json.Unmarshal(data, &recs) != nil {
		return
	}
	for _, r := range recs {
		if r.ID != "" && r.Pane != "" {
			b.fits[r.Pane] = r
		}
	}
}

// saveLocked writes the records (tmp + rename), or removes the file when none is left.
func (b *fitBook) saveLocked() error {
	if b.path == "" {
		return nil
	}
	if len(b.fits) == 0 {
		if err := os.Remove(b.path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	recs := make([]fitRecord, 0, len(b.fits))
	for _, r := range b.fits {
		recs = append(recs, r)
	}
	data, err := json.Marshal(recs)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(b.path), 0o700); err != nil {
		return err
	}
	tmp := b.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, b.path)
}

// keep records a fit a drive of this process holds (under its pane's lock), replacing the pane's record.
func (b *fitBook) keep(r fitRecord) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadLocked()
	if old, ok := b.fits[r.Pane]; ok {
		delete(b.live, old.ID)
	}
	b.fits[r.Pane] = r
	b.live[r.ID] = true
	return b.saveLocked()
}

// drop removes the pane's record if it is still the record id (one a later drive wrote stays).
func (b *fitBook) drop(pane, id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadLocked()
	delete(b.live, id)
	if r, ok := b.fits[pane]; ok && r.ID == id {
		delete(b.fits, pane)
		_ = b.saveLocked()
	}
}

// orphan: no drive holds the record any more (it could not be given back): a sweep's to retry.
func (b *fitBook) orphan(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.live, id)
}

// left are the records no drive of this process holds: a node run before this one's, or a drive that could not
// give its fit back.
func (b *fitBook) left() []fitRecord {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadLocked()
	var out []fitRecord
	for _, r := range b.fits {
		if !b.live[r.ID] {
			out = append(out, r)
		}
	}
	return out
}

// still: the pane's record is still r and no drive holds it.
func (b *fitBook) still(r fitRecord) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	cur, ok := b.fits[r.Pane]
	return ok && cur.ID == r.ID && !b.live[r.ID]
}

func newFitID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// canFit: some host could fit a terminal it cannot stream.
func (n *Node) canFit() bool {
	for _, h := range n.hosts.All() {
		if f, ok := h.(host.Fitter); ok && f.CanFit() {
			return true
		}
	}
	return false
}

// terminalFit drives the session's terminal by fitting it to the app's grid. A drive before it on the same pane hands
// its fit over (no size given back in between); the fit waits until a drive letting go of the pane has. Returns the
// size given, control and fitted.
func (n *Node) terminalFit(ctx context.Context, id string, f host.Fitter, pane host.PaneRef, p termControl) (map[string]any, error) {
	book := n.fitBook()
	var inherited *termFit
	if old := n.termStreamOf(id); old != nil {
		old.mu.Lock()
		if old.fit != nil && old.fit.pane == pane {
			old.handover, inherited = true, old.fit
		}
		old.mu.Unlock()
		n.setTermStream(id, nil)
	}
	unlock := book.lock(pane.String())
	rec := fitRecord{ID: newFitID(), Kind: pane.Kind, Pane: pane.String(), At: time.Now()}
	kept := false
	cols, rows, hold, err := f.Fit(ctx, pane, p.Cols, p.Rows, p.Takeover, func(h string) error {
		rec.Hold = h
		if err := book.keep(rec); err != nil {
			return err
		}
		kept = true
		return nil
	})
	if err != nil {
		// Whatever may be at the phone's size now goes back: a fit whose outcome is unknown (hold), or the last drive's,
		// handed over to this one that did not come (under this drive's record once kept, else still under its own).
		switch {
		case hold != "":
			n.unfitRecord(f, pane.String(), rec.ID, hold)
		case inherited != nil && kept:
			n.unfitRecord(f, pane.String(), rec.ID, rec.Hold)
		case inherited != nil:
			n.unfitRecord(inherited.f, pane.String(), inherited.id, inherited.hold)
		case kept:
			book.drop(pane.String(), rec.ID)
		}
		unlock()
		switch {
		case errors.Is(err, host.ErrAttachBusy):
			return nil, &rpc.Error{Code: "attach_busy", Message: err.Error()}
		case errors.Is(err, host.ErrUnsupported): // an Orca without the call: the plain view, as before
			return nil, errNoTermStream
		}
		return nil, err
	}
	rec.Hold = hold
	if kerr := book.keep(rec); kerr != nil {
		n.logf("terminal %s: the fit's record could not be updated: %v", id, kerr)
	}
	unlock()
	sctx, cancel := context.WithCancel(rpc.ConnContext(ctx)) // ends with the connection, as terminalWatch's (#5331)
	s := &termStream{cancel: cancel, lease: time.Now(), leaseFor: termLease,
		fit: &termFit{f: f, pane: pane, hold: hold, id: rec.ID, cols: cols, rows: rows}}
	n.setTermStream(id, s)
	go n.fitLoop(sctx, id, s)
	n.logf("terminal %s: fitted %s to %d×%d for the app driving it", id, pane.String(), cols, rows)
	return map[string]any{"cols": cols, "rows": rows, "control": true, "fitted": true}, nil
}

// unfitRecord gives a fit back (the pane's lock held) and drops its record, or leaves the record for a sweep when the
// host could not tell.
func (n *Node) unfitRecord(f host.Fitter, pane, id, hold string) {
	ctx, cancel := context.WithTimeout(context.Background(), fitUnfitWait)
	defer cancel()
	book := n.fitBook()
	if err := f.Unfit(ctx, hold); err != nil {
		n.logf("terminal %s: the computer's size could not be given back yet (%v); it is tried again later", pane, err)
		book.orphan(id)
		return
	}
	book.drop(pane, id)
}

// fitLoop holds a fit until the hub lets go (unwatch, a watch that replaces it, its connection ending: ctx), the lease
// runs out, the fit is taken back at the computer or the terminal goes; then the size goes back, and when the end was
// not the hub's word, terminal.end tells it why (taken: it is not this app's to drive any more).
func (n *Node) fitLoop(ctx context.Context, id string, s *termStream) {
	t := time.NewTicker(fitCheckEvery)
	defer t.Stop()
	var why error
	for why == nil {
		select {
		case <-ctx.Done():
			n.letGoFit(s)
			return
		case <-t.C:
		}
		if s.leaseOver() {
			why = errors.New("the hub stopped renewing the terminal control")
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, fitCheckEvery*2)
		err := s.fit.f.FitHeld(cctx, s.fit.hold)
		cancel()
		if errors.Is(err, host.ErrTakenOver) || errors.Is(err, host.ErrGone) {
			why = err
		}
	}
	n.letGoFit(s)
	n.mu.Lock()
	mine := n.terms[id] == s
	if mine {
		delete(n.terms, id)
	}
	n.mu.Unlock()
	s.cancel()
	n.logf("terminal %s: the fit ended: %v", id, why)
	if mine && n.peer != nil {
		_ = n.peer.Notify("terminal.end", map[string]any{"session_id": id, "error": why.Error(), "control": true,
			"taken": errors.Is(why, host.ErrTakenOver), "taken_back": errors.Is(why, host.ErrTakenBack)})
	}
}

// letGoFit gives the drive's fit back, once, unless the next drive took it over as it is.
func (n *Node) letGoFit(s *termStream) {
	s.mu.Lock()
	if s.leaving {
		s.mu.Unlock()
		return
	}
	s.leaving = true
	handover, fit := s.handover, s.fit
	s.mu.Unlock()
	if fit == nil {
		return
	}
	unlock := n.fitBook().lock(fit.pane.String())
	defer unlock()
	if handover {
		return // the next drive's record replaces this one
	}
	n.unfitRecord(fit.f, fit.pane.String(), fit.id, fit.hold)
}

// fitSweepEvery: how often a connection looks again for fits it could not give back yet.
var fitSweepEvery = time.Minute

// sweepFits gives back the fits no drive holds (a node run before this one left them, or giving one back failed) at
// once and then every fitSweepEvery, as long as the connection lasts. A host the machine's engine set no longer holds
// is reached anyway: the size goes back wherever the fit was made.
func (n *Node) sweepFits(ctx context.Context) {
	for {
		n.sweepFitsOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(fitSweepEvery):
		}
	}
}

// sweepFitsOnce gives back what no drive holds now (one look at the book; nothing to do is a map read).
func (n *Node) sweepFitsOnce(ctx context.Context) {
	for _, r := range n.fitBook().left() {
		if ctx.Err() != nil {
			return
		}
		n.sweepFit(r)
	}
}

func (n *Node) sweepFit(r fitRecord) {
	book := n.fitBook()
	unlock := book.lock(r.Pane)
	defer unlock()
	if !book.still(r) {
		return // a drive fitted the pane since: its record replaced this one
	}
	f := n.fitterOf(r.Kind)
	if f == nil {
		book.drop(r.Pane, r.ID) // no host of that kind on this node: nothing can give it back
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), fitUnfitWait)
	defer cancel()
	if err := f.Unfit(ctx, r.Hold); err != nil {
		if time.Since(r.At) > fitRecordMaxAge {
			book.drop(r.Pane, r.ID)
		}
		return
	}
	n.logf("terminal: gave %s back its size from before a phone drove it (a fit an earlier run left)", r.Pane)
	book.drop(r.Pane, r.ID)
}

// fitterOf is the host that gives back a fit of kind: the registered one, else one made for it (the engine set no
// longer holds it).
func (n *Node) fitterOf(kind string) host.Fitter {
	if h := n.hosts.Get(kind); h != nil {
		if f, ok := h.(host.Fitter); ok {
			return f
		}
	}
	switch kind {
	case host.Orca:
		return newOrcaHost(orcahost.NewRuntime())
	}
	return nil
}
