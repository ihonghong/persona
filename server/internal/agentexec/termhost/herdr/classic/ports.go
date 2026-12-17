package classic

import (
	"context"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/herdr"
)

// PIDNSState is the closed set of how a peer process's PID namespace relates
// to this node's own. It is a struct value rather than a named integer so no
// caller can convert another integer into a state or do arithmetic on one; the
// three values below are the only valid states. The zero value is no relation
// and classify never returns it.
type PIDNSState struct{ kind uint8 }

var (
	// PIDNSSame is the peer confirmed in this node's own PID namespace.
	PIDNSSame = PIDNSState{kind: 1}
	// PIDNSForeign is the peer confirmed in a different, inspectable namespace.
	PIDNSForeign = PIDNSState{kind: 2}
	// PIDNSUnknown means the namespace could not be determined.
	PIDNSUnknown = PIDNSState{kind: 3}
)

// deps are the Node/platform capabilities the classic driver needs but cannot
// own: the platform process scan, PID-namespace translation and the Windows
// PowerShell guard. Every field is optional; a nil port gets the portable
// default (same namespace, identity translation, no Windows guard), which is
// what the non-Linux node and the package tests use.
type deps struct {
	procLister    hostproc.Lister
	classifyPIDNS func(peerPID int) (PIDNSState, string)
	translatePIDs func(c *herdr.Client, pids []int) []int
	translatePID  func(c *herdr.Client, pid int) (int, bool)
	windowsGuard  func(ctx context.Context, c *herdr.Client) error
}

// Option configures a Host.
type Option func(*Host)

// WithProcLister injects the platform process scan.
func WithProcLister(l hostproc.Lister) Option {
	return func(h *Host) { h.listProcs = l }
}

// WithClassifyPIDNS injects the PID-namespace relation classifier.
func WithClassifyPIDNS(f func(peerPID int) (PIDNSState, string)) Option {
	return func(h *Host) { h.deps.classifyPIDNS = f }
}

// WithTranslatePIDs injects container-to-host PID translation for many PIDs.
func WithTranslatePIDs(f func(c *herdr.Client, pids []int) []int) Option {
	return func(h *Host) { h.deps.translatePIDs = f }
}

// WithTranslatePID injects single-PID translation.
func WithTranslatePID(f func(c *herdr.Client, pid int) (int, bool)) Option {
	return func(h *Host) { h.deps.translatePID = f }
}

// WithWindowsGuard injects the Windows PowerShell 7 pre-pane guard.
func WithWindowsGuard(f func(ctx context.Context, c *herdr.Client) error) Option {
	return func(h *Host) { h.deps.windowsGuard = f }
}

func (d deps) classify(peerPID int) (PIDNSState, string) {
	if d.classifyPIDNS != nil {
		return d.classifyPIDNS(peerPID)
	}
	return PIDNSSame, ""
}

func (d deps) translateMany(c *herdr.Client, pids []int) []int {
	if d.translatePIDs != nil {
		return d.translatePIDs(c, pids)
	}
	return append([]int(nil), pids...)
}

func (d deps) translateOne(c *herdr.Client, pid int) (int, bool) {
	if d.translatePID != nil {
		return d.translatePID(c, pid)
	}
	if pid <= 0 {
		return 0, false
	}
	return pid, true
}

func (d deps) guard(ctx context.Context, c *herdr.Client) error {
	if d.windowsGuard != nil {
		return d.windowsGuard(ctx, c)
	}
	return nil
}
