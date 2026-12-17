package codextakeover

// RowFacts are the already-resolved facts the takeover capability row decision
// needs. The node gathers them from the origin cache, live process state,
// writer locks, desktop bus and host selection; this package only applies the
// decision table. Fields are unexported so the library adds no exported-field
// record; NewRowFacts constructs the value.
type RowFacts struct {
	running              bool
	encryptedFailed      bool
	canResumeTarget      bool
	desktop              bool
	desktopAppRunning    bool
	desktopProbeComplete bool
	desktopWriterGate    bool // legacy-home/thread/turn/lock condition that blocks a desktop resume
	writerLockHeld       bool
	quitBlocked          bool // Windows or a live holder that cannot quit gracefully
}

// NewRowFacts constructs the row decision inputs.
func NewRowFacts(running, encryptedFailed, canResumeTarget, desktop,
	desktopAppRunning, desktopProbeComplete, desktopWriterGate,
	writerLockHeld, quitBlocked bool) RowFacts {
	return RowFacts{
		running:              running,
		encryptedFailed:      encryptedFailed,
		canResumeTarget:      canResumeTarget,
		desktop:              desktop,
		desktopAppRunning:    desktopAppRunning,
		desktopProbeComplete: desktopProbeComplete,
		desktopWriterGate:    desktopWriterGate,
		writerLockHeld:       writerLockHeld,
		quitBlocked:          quitBlocked,
	}
}

// RowDecision is the resolved capability state. Reason is "" when resume is
// allowed; the node maps the stable reason strings into proto.CodexTakeover.
// Fields are unexported to keep the library record-free.
type RowDecision struct {
	running   bool
	canResume bool
	reason    string
}

// Running reports whether a live writer is present.
func (d RowDecision) Running() bool { return d.running }

// CanResume reports whether takeover may proceed.
func (d RowDecision) CanResume() bool { return d.canResume }

// Reason is the stable refusal key ("" when resumable).
func (d RowDecision) Reason() string { return d.reason }

// DecideRow applies the takeover capability decision table. It is a faithful
// port of the node's codexTakeoverRowIn switch, with every OS/state read
// resolved by the caller.
func DecideRow(f RowFacts) RowDecision {
	d := RowDecision{running: f.running, canResume: f.canResumeTarget}
	switch {
	case f.encryptedFailed:
		d.canResume, d.reason = false, "encrypted_context"
	case !f.canResumeTarget:
		d.canResume, d.reason = false, "unavailable"
	case f.desktop:
		switch {
		case f.desktopAppRunning:
			d.canResume, d.reason = false, "app_running"
		case !f.desktopProbeComplete:
			d.canResume, d.reason = false, "unavailable"
		}
		// App takeover, like ordinary terminal resume, is supported only in the legacy home.
		if d.canResume && f.desktopWriterGate {
			d.canResume, d.reason = false, "unavailable"
		}
	case !f.running && f.writerLockHeld:
		d.running = true
		d.canResume, d.reason = false, "unavailable"
	case f.running && f.quitBlocked:
		d.canResume, d.reason = false, "unavailable"
	}
	return d
}
