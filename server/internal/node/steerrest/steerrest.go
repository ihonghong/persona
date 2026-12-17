// Package steerrest holds the settled-state predicate for an interrupt/steer of
// a root-node agent turn. It is a leaf package so the root internal/node package
// keeps its size ratchet; the state set mirrors the runtime rest states.
//
//persona:layer library
package steerrest

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// InterruptWindow is interruptForSteer's settlement wait.
const InterruptWindow = 3 * time.Second

// SteerTick is the settlement poll interval.
const SteerTick = 50 * time.Millisecond

// WaitInterrupt performs one interrupt attempt then polls settled until the
// window elapses. It returns settled=true when the attempt reported done or
// the predicate first held. An interrupt error while the window is still live
// is returned verbatim for the root to map to its localized refusal; a window
// that ends without settlement returns (false, nil), which the root maps to
// steer_timeout. The poll loop mirrors interruptForSteer exactly (#33624).
func WaitInterrupt(ctx context.Context, interrupt func(context.Context) (bool, error), settled func(context.Context) bool) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, InterruptWindow)
	defer cancel()
	done, err := interrupt(ctx)
	if err != nil && ctx.Err() == nil {
		return false, err
	}
	tick := time.NewTicker(SteerTick)
	defer tick.Stop()
	for ctx.Err() == nil {
		if done || settled(ctx) {
			return true, nil
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
	return false, nil
}

// ScreenSettleQuiet is the short transcript-quiet window the interactive TUI
// bridge uses for a screen-only settle right after an explicit Esc, so it lands
// inside InterruptWindow instead of the normal 15 s idle quiet.
const ScreenSettleQuiet = 300 * time.Millisecond

// ScreenQuietForInterrupt returns the quiet threshold to use given the age of
// the last interrupt attempt.
func ScreenQuietForInterrupt(age time.Duration) time.Duration {
	if age > 0 && age < InterruptWindow {
		return ScreenSettleQuiet
	}
	return 0 // caller keeps its default idle quiet
}

// ScreenQuiet resolves the effective idle quiet, shortening it inside the
// steer window after a recent Esc attempt.
func (m *InterruptMarker) ScreenQuiet(defaultQuiet time.Duration, now time.Time) time.Duration {
	if short := ScreenQuietForInterrupt(m.Age(now)); short > 0 {
		return short
	}
	return defaultQuiet
}

// InterruptMarker binds TUI screen/transcript settle evidence to the latest Esc
// attempt. It is a leaf helper so the node root package keeps its size ratchet.
type InterruptMarker struct {
	mu sync.Mutex
	at time.Time
}

// Mark records an interrupt attempt at now.
func (m *InterruptMarker) Mark(now time.Time) {
	m.mu.Lock()
	m.at = now
	m.mu.Unlock()
}

// Age returns how long ago the last attempt was; zero when none.
func (m *InterruptMarker) Age(now time.Time) time.Duration {
	m.mu.Lock()
	at := m.at
	m.mu.Unlock()
	if at.IsZero() {
		return 0
	}
	return now.Sub(at)
}

// Take returns the attempt time and clears it once consumed by a matching settle.
func (m *InterruptMarker) Take() time.Time {
	m.mu.Lock()
	at := m.at
	m.at = time.Time{}
	m.mu.Unlock()
	return at
}

// AtRest reports whether a runtime status is a settled state after an
// interrupt: idle, done, explicitly interrupted, or offline. An interrupted
// request is settled even before the process busy flag is cleared (#33479).
func AtRest(status string) bool {
	switch status {
	case proto.StatusIdle, proto.StatusDone, proto.StatusInterrupted, proto.StatusOffline:
		return true
	default:
		return false
	}
}

// InterruptedResult reports whether a stream-json result text says the turn was
// stopped by the user (or by Persona on their behalf). The interactive TUI
// bridge translates "[Request interrupted by user]" into exactly this result,
// which is the authoritative settlement evidence for a Claude running in the
// bridge's private tmux pane (it is absent from n.agents) (#33624 review P1-2).
func InterruptedResult(result string) bool {
	t := strings.ToLower(strings.TrimSpace(result))
	for _, word := range []string{"interrupted by user", "request was aborted", "aborted by user", "user aborted"} {
		if strings.Contains(t, word) {
			return true
		}
	}
	return false
}

// InterruptEvidenceFresh reports whether an interrupted result observed at
// evidenceAt settles the interrupt issued at issuedAt (a zero evidence time or
// an older result from a previous turn does not count).
func InterruptEvidenceFresh(evidenceAt, issuedAt time.Time) bool {
	return !evidenceAt.IsZero() && !evidenceAt.Before(issuedAt)
}

// ParseInterruptAt parses the RFC3339Nano transcript time a TUI bridge attached
// to a result event. A missing or malformed value yields false so the caller
// keeps its read-time fallback (#33624 R2-Q3).
func ParseInterruptAt(raw string) (time.Time, bool) {
	if raw == "" {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, raw)
	return at, err == nil
}

// InterruptTime returns the transcript time when present, else the read time.
func InterruptTime(raw string, fallback time.Time) time.Time {
	if at, ok := ParseInterruptAt(raw); ok {
		return at
	}
	return fallback
}

// TranscriptInterrupt is the translator's latest "[Request interrupted by user]"
// transcript time. It lives in the leaf so the node root package stays small.
type TranscriptInterrupt struct{ at time.Time }

// Observe records a transcript row timestamp when parseable.
func (t *TranscriptInterrupt) Observe(timestamp string) {
	if at, ok := ParseInterruptAt(timestamp); ok {
		t.at = at
	}
}

// Apply stamps a result map with the bound interrupt time and clears it.
func (t *TranscriptInterrupt) Apply(result map[string]any) {
	if t.at.IsZero() {
		return
	}
	StampInterrupt(result, t.at)
	t.at = time.Time{}
}

// Result builds a stream-json result event and binds the interrupt time.
func (t *TranscriptInterrupt) Result(subtype string, failed bool, text string) map[string]any {
	r := map[string]any{"type": "result", "subtype": subtype, "is_error": failed, "result": text}
	t.Apply(r)
	return r
}

// StampInterrupt carries an interrupt attempt time onto a translator result
// map and reports whether it was stamped (#33624 R2-Q3).
func StampInterrupt(result map[string]any, at time.Time) bool {
	if at.IsZero() || result == nil {
		return false
	}
	result["interrupt_at"] = at.UTC().Format(time.RFC3339Nano)
	return true
}

// DenyAnswerOnly reports whether an answer-only recovery turn must block a
// tool and returns the deny reason. It keeps the root hook thin (#33624 R2-Q5).
func (g *AnswerOnlyGuards) Deny(session, tool string, now time.Time) (string, bool) {
	if !g.Blocked(session, tool, now) {
		return "", false
	}
	return "This recovery only asks for the missing reply; tools are disabled for it.", true
}

// BindResultInterrupt stamps a screen/transcript result event with the attempt
// time so the node accepts it only as the matching turn's settlement.
func BindResultInterrupt(ev map[string]any, at time.Time) {
	if at.IsZero() || ev == nil || ev["type"] != "result" {
		return
	}
	ev["interrupt_at"] = at.UTC().Format(time.RFC3339Nano)
}

// BindSettleEvents stamps every result event in a screen-only idle settle.
func BindSettleEvents(events []map[string]any, at time.Time) {
	for _, ev := range events {
		BindResultInterrupt(ev, at)
	}
}

// BindIdleSettle consumes the Esc marker and stamps the idle events only when
// at least one settle event is emitted; an apiPending idle() returning nil
// keeps the short quiet window for the next tick (#33624 R3-P2).
func BindIdleSettle(events []map[string]any, mark *InterruptMarker) {
	if len(events) == 0 || mark == nil {
		return
	}
	BindSettleEvents(events, mark.Take())
}

// ObserveInterrupt returns the interrupt evidence time for a result event: a
// recognized interrupted result records its transcript time (read-time
// fallback); any other result leaves the previous evidence untouched.
func ObserveInterrupt(prev time.Time, result, rawAt string, now time.Time) time.Time {
	if InterruptedResult(result) {
		return InterruptTime(rawAt, now)
	}
	return prev
}

// AnswerAgainExecutionTool reports whether a tool is an execution or write tool
// that the guarded missing-reply answer-again follow-up must not run: the
// follow-up only asks the model to supply the omitted answer text, so it must
// not re-run (or newly run) commands or mutate files (#33624 R2-Q5). Read-only
// tools (Read/Grep/Glob) stay available.
func AnswerAgainExecutionTool(name string) bool {
	switch name {
	case "Bash", "PowerShell", "Write", "Edit", "MultiEdit", "NotebookEdit",
		"Shell", "Exec", "Command", "Task":
		return true
	}
	return false
}

// AnswerOnlyTTL bounds a guard if the turn result is lost (a crashed hook
// process); a normal result disarms the guard immediately.
const AnswerOnlyTTL = 10 * time.Minute

// AnswerOnlyGuards is the turn-scoped execution block for answer-again
// follow-ups. It is a leaf type so the node root package keeps its size
// ratchet; the Node owns one instance.
type AnswerOnlyGuards struct {
	mu     sync.Mutex
	active map[string]time.Time // session -> expiry
}

// Arm marks session's next turn as answer-only until disarmed or ttl.
func (g *AnswerOnlyGuards) Arm(session string, now time.Time) {
	if g == nil || session == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.active == nil {
		g.active = map[string]time.Time{}
	}
	g.active[session] = now.Add(AnswerOnlyTTL)
}

// SyncSend arms the reply-only guard for an answer-again RPC and clears any
// guard left by a lost result when an ordinary send/resume starts a new turn,
// so a stale TTL guard cannot block the owner's next tool-using turn (#33624 Q5).
func (g *AnswerOnlyGuards) SyncSend(method, session string, now time.Time) {
	if method == assistantwire.DeviceAssistantAnswerAgain {
		g.Arm(session, now)
		return
	}
	g.Disarm(session)
}

// ClearOnError releases the guard when an answer-again RPC returns an error
// before its result event (resumable/handle/write refusal). Other methods are
// already cleared by SyncSend. Call from a defer so the named return error is
// observed after the return value is set (#33624 R3-B1).
func (g *AnswerOnlyGuards) ClearOnError(method, session string, err error) {
	if method == assistantwire.DeviceAssistantAnswerAgain && err != nil {
		g.Disarm(session)
	}
}

// Disarm clears the guard for session.
func (g *AnswerOnlyGuards) Disarm(session string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	delete(g.active, session)
	g.mu.Unlock()
}

// ObserveResult applies the result-event transition. A result that ends the
// turn releases the guard. When the node schedules a same-turn model recovery
// (recovering=true), the answer-again turn continues with an in-process retry
// that must stay reply-only, so the guard is retained until a terminal result,
// an owner send (SyncSend) or the TTL (#33624 R5-P2).
func (g *AnswerOnlyGuards) ObserveResult(session string, recovering bool) {
	if recovering {
		return
	}
	g.Disarm(session)
}

// Blocked reports whether toolName is an execution/write tool while session is
// in an armed answer-only turn at now. Expired guards are cleared lazily.
func (g *AnswerOnlyGuards) Blocked(session, toolName string, now time.Time) bool {
	if g == nil || !AnswerAgainExecutionTool(toolName) {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	expiry, ok := g.active[session]
	if !ok {
		return false
	}
	if now.After(expiry) {
		delete(g.active, session)
		return false
	}
	return true
}

// Settled is the steer settlement predicate. busy is the process busy flag;
// interruptedAt is the authoritative interrupted-result time the bridge/proc
// observed for this turn; issuedAt is when this steer's Esc/interrupt was sent;
// paneLive/paneStatus are the host-agent pane evidence (absent for the
// interactive TUI's private tmux pane, which reports via interruptedAt).
func Settled(busy bool, interruptedAt, issuedAt time.Time, paneLive bool, paneStatus string) bool {
	if !busy {
		return true
	}
	if InterruptEvidenceFresh(interruptedAt, issuedAt) {
		return true
	}
	return paneLive && AtRest(paneStatus)
}
