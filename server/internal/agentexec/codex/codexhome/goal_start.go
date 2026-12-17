package codexhome

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// StartOutcome is what came of the native /goal step. set means the rollout
// confirmed the goal; fallback means a plain text goal may still be delivered
// (false when the input box may hold the command, the rollout is unknown or the
// terminal cannot be typed into). path and typedAt feed the fallback readback
// and the late-confirmation recheck.
type StartOutcome struct {
	set      bool
	fallback bool
	path     string
	typedAt  time.Time
}

// NewStartOutcome builds a start-goal outcome.
func NewStartOutcome(set, fallback bool, path string, typedAt time.Time) StartOutcome {
	return StartOutcome{set: set, fallback: fallback, path: path, typedAt: typedAt}
}

// Set reports whether the native goal was confirmed.
func (o StartOutcome) Set() bool { return o.set }

// Fallback reports whether a text goal may still be delivered.
func (o StartOutcome) Fallback() bool { return o.fallback }

// Path is the thread rollout path.
func (o StartOutcome) Path() string { return o.path }

// TypedAt is when /goal went in (zero when it never did).
func (o StartOutcome) TypedAt() time.Time { return o.typedAt }

// StartPorts are the node capabilities the start-goal flow needs. Locks, the
// execution input tracker, screen reads and process/host calls stay in node.
type StartPorts struct {
	logf    func(format string, args ...any)
	path    func(id string) string
	version func(path string) string
	// versionMin is the minimum Codex version whose TUI has /goal.
	versionMin [3]int

	checkReady func(ctx context.Context, pane string) error
	prompt     func(ctx context.Context, pane, cmd string) error
	// deliveryRefusal classifies a prompt error as a refusal that typed nothing.
	deliveryRefusal func(err error) error
	// confirmSubmitted runs the bounded composer/rollout confirmation.
	confirmSubmitted func(ctx context.Context, pane, path string, typedAt time.Time) (bool, *proto.GoalInfo, error)
	// recordedGoal reads the background task's goal for the thread.
	recordedGoal func(path string, typedAt time.Time) *proto.GoalInfo
	// typed records the command in the execution input tracker.
	typed func(pane, cmd string)
	// logSet logs a confirmed native goal.
	logSet func(id, goal string, g *proto.GoalInfo)

	goalWait    time.Duration
	verdictPoll time.Duration
}

// NewStartPorts builds the start-goal ports.
func NewStartPorts(
	logf func(format string, args ...any),
	path func(id string) string,
	version func(path string) string,
	versionMin [3]int,
	checkReady func(ctx context.Context, pane string) error,
	prompt func(ctx context.Context, pane, cmd string) error,
	deliveryRefusal func(err error) error,
	confirmSubmitted func(ctx context.Context, pane, path string, typedAt time.Time) (bool, *proto.GoalInfo, error),
	recordedGoal func(path string, typedAt time.Time) *proto.GoalInfo,
	typed func(pane, cmd string),
	logSet func(id, goal string, g *proto.GoalInfo),
	goalWait, verdictPoll time.Duration,
) StartPorts {
	return StartPorts{
		logf: logf, path: path, version: version, versionMin: versionMin,
		checkReady: checkReady, prompt: prompt, deliveryRefusal: deliveryRefusal,
		confirmSubmitted: confirmSubmitted, recordedGoal: recordedGoal, typed: typed, logSet: logSet,
		goalWait: goalWait, verdictPoll: verdictPoll,
	}
}

func (p StartPorts) log(format string, args ...any) {
	if p.logf != nil {
		p.logf(format, args...)
	}
}

// StartGoal types /goal <goal> into the Codex in pane, calls unlock once the
// command is typed (or nothing was), then waits for the rollout to show the
// goal. It never fails the start; the outcome says whether a text fallback may
// follow. The lock is released before it returns either way.
func StartGoal(ctx context.Context, id, pane, goal string, unlock func(), p StartPorts) StartOutcome {
	var once sync.Once
	release := func() { once.Do(unlock) }
	defer release()
	if host.ParsePane(pane).Kind == host.Botmux { // checkStartGoal refuses it; botmux may hand /goal over as a message
		p.log("start %s: goal not set: the terminal cannot be read or typed into", id)
		return StartOutcome{}
	}
	path := p.path(id)
	if path == "" {
		p.log("start %s: goal not set: the thread's rollout is not found", id)
		return StartOutcome{}
	}
	if v := p.version(path); !VersionAtLeast(v, p.versionMin) {
		p.log("start %s: goal not set: Codex %q has no /goal (0.169 or later has)", id, v)
		return NewStartOutcome(false, true, path, time.Time{})
	}
	// The look a send takes first: never type onto a draft (the two would go as one message) or into an approval.
	if err := p.checkReady(ctx, pane); err != nil {
		p.log("start %s: goal not set: the terminal is not ready for it: %v", id, err)
		return NewStartOutcome(false, true, path, time.Time{})
	}
	cmd := "/goal " + goal
	typedAt := time.Now()
	if err := p.prompt(ctx, pane, cmd); err != nil {
		p.log("start %s: goal not typed: %v", id, err)
		// Only a refusal that typed nothing may be followed by the text: any other error may have left a draft.
		return NewStartOutcome(false, p.deliveryRefusal(err) != nil, path, time.Time{})
	}
	recorded, g, err := p.confirmSubmitted(ctx, pane, path, typedAt)
	if err != nil {
		p.log("start %s: the /goal command may still be in the input box: %v", id, err)
		return StartOutcome{} // the box is uncertain: more text could join the command's draft
	}
	p.typed(pane, cmd)
	release() // typed: another message may follow now
	if recorded {
		p.logSet(id, goal, g)
		return NewStartOutcome(true, false, "", time.Time{})
	}
	deadline := time.Now().Add(p.goalWait)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			p.log("start %s: the rollout did not show the goal: %v", id, ctx.Err())
			return NewStartOutcome(false, true, path, typedAt)
		case <-time.After(p.verdictPoll):
		}
		if g := p.recordedGoal(path, typedAt); g != nil {
			p.logSet(id, goal, g)
			return NewStartOutcome(true, false, "", time.Time{})
		}
	}
	p.log("start %s: the rollout did not show the goal", id)
	return NewStartOutcome(false, true, path, typedAt)
}

// ConfirmPorts are the node reads ConfirmSubmitted needs.
type ConfirmPorts struct {
	recordedGoal func(path string, typedAt time.Time) *proto.GoalInfo
	screenClear  func(ctx context.Context, pane string) (bool, error)
	isTerminal   func(error) bool
	refreshPane  func(pane string)
	uncertain    func(error) error
	confirmWait  time.Duration
	step         time.Duration
	now          func() time.Time
}

// NewConfirmPorts builds the confirmation ports.
func NewConfirmPorts(
	recordedGoal func(path string, typedAt time.Time) *proto.GoalInfo,
	screenClear func(ctx context.Context, pane string) (bool, error),
	isTerminal func(error) bool,
	refreshPane func(pane string),
	uncertain func(error) error,
	confirmWait, step time.Duration,
) ConfirmPorts {
	return ConfirmPorts{
		recordedGoal: recordedGoal, screenClear: screenClear, isTerminal: isTerminal,
		refreshPane: refreshPane, uncertain: uncertain, confirmWait: confirmWait, step: step,
	}
}

// ConfirmSubmitted confirms that /goal typed at typedAt went in: the composer
// emptied, or the rollout recorded a goal updated since. The rollout is the
// stronger proof and needs no screen. recorded says the rollout already showed
// the goal (g nil when only the direct read at the end saw it).
func ConfirmSubmitted(ctx context.Context, pane, path string, typedAt time.Time, p ConfirmPorts) (recorded bool, g *proto.GoalInfo, err error) {
	wait, cancel := context.WithTimeout(ctx, p.confirmWait)
	defer cancel()
	// lastLook reads the rollout file itself before giving up: a goal the incremental scan has not caught up with
	// still counts. A cancelled parent is no reason to doubt a recorded goal.
	lastLook := func(cause error) (bool, *proto.GoalInfo, error) {
		if g := p.recordedGoal(path, typedAt); g != nil {
			return true, g, nil
		}
		if GoalSet(path, typedAt) {
			return true, nil, nil
		}
		return false, nil, p.uncertain(cause)
	}
	for {
		select {
		case <-wait.Done():
			return lastLook(fmt.Errorf("Codex submission was not confirmed; check the computer before sending again: %w", wait.Err()))
		case <-time.After(p.step):
		}
		if g := p.recordedGoal(path, typedAt); g != nil {
			return true, g, nil
		}
		clear, err := p.screenClear(wait, pane)
		if err != nil {
			if p.isTerminal != nil && p.isTerminal(err) {
				p.refreshPane(pane)
			}
			return lastLook(err)
		}
		if clear {
			return false, nil, nil
		}
	}
}

// TextPorts are the node capabilities TextGoal needs.
type TextPorts struct {
	logf          func(format string, args ...any)
	takeWrite     func(id string) func()
	sessionOfPane func(pane string) string
	checkReady    func(ctx context.Context, pane string) error
	prompt        func(ctx context.Context, pane, goal string) error
	submitted     func(ctx context.Context, pane string) error
	typed         func(pane, goal string)
	goalSet       func(path string, since time.Time) bool
	userMessage   func(path, text string, since time.Time) bool
	goalWait      time.Duration
	verdictPoll   time.Duration
}

// NewTextPorts builds the text-fallback ports.
func NewTextPorts(
	logf func(format string, args ...any),
	takeWrite func(id string) func(),
	sessionOfPane func(pane string) string,
	checkReady func(ctx context.Context, pane string) error,
	prompt func(ctx context.Context, pane, goal string) error,
	submitted func(ctx context.Context, pane string) error,
	typed func(pane, goal string),
	goalWait, verdictPoll time.Duration,
) TextPorts {
	return TextPorts{
		logf: logf, takeWrite: takeWrite, sessionOfPane: sessionOfPane, checkReady: checkReady,
		prompt: prompt, submitted: submitted, typed: typed,
		goalSet: GoalSet, userMessage: UserMessage, goalWait: goalWait, verdictPoll: verdictPoll,
	}
}

func (p TextPorts) log(format string, args ...any) {
	if p.logf != nil {
		p.logf(format, args...)
	}
}

// TextGoal delivers a start goal as an ordinary message when the native /goal
// could not be set, confirmed from the rollout's user messages. It never fails
// the start. native carries the native outcome's path and late timestamp.
func TextGoal(ctx context.Context, id, pane, goal string, native StartOutcome, p TextPorts) {
	if !TextGoalAllowed(goal) { // Codex would take a leading slash for a command, not for text
		p.log("start %s: text goal not sent: it starts with / and would run as a command", id)
		return
	}
	unlock := p.takeWrite(id) // the native step released the lock; this message takes it again
	var once sync.Once
	release := func() { once.Do(unlock) }
	defer release()
	if err := ctx.Err(); err != nil {
		p.log("start %s: text goal not sent: %v", id, err)
		return
	}
	if current := p.sessionOfPane(pane); current != id { // an engine switch may have replaced the agent in the pane
		p.log("start %s: text goal not sent: the pane is no longer this session (%q)", id, current)
		return
	}
	// The same look a send takes first: a draft or an approval is still the user's, for this message too.
	if err := p.checkReady(ctx, pane); err != nil {
		p.log("start %s: text goal not sent: the terminal is not ready for it: %v", id, err)
		return
	}
	if !native.typedAt.IsZero() { // /goal may have landed after its wait ran out: never restate a goal that is set
		// Read the rollout itself, not a background scan that may not have caught up with a late confirmation. This
		// look and the send below are not atomic: a native goal recorded in between still gets the text too. That
		// leaves both the native goal and the same condition as a message, which is harmless, never a second command.
		if p.goalSet(native.path, native.typedAt) {
			p.log("start %s: goal set, confirmed after its wait; no text goal sent", id)
			return
		}
	}
	typedAt := time.Now()
	if err := p.prompt(ctx, pane, goal); err != nil {
		p.log("start %s: text goal not typed: %v", id, err)
		return
	}
	if err := p.submitted(ctx, pane); err != nil {
		p.log("start %s: the text goal may still be in the input box: %v", id, err)
		return
	}
	p.typed(pane, goal)
	release() // typed: another message may follow now, behind this one
	deadline := time.Now().Add(p.goalWait)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			p.log("start %s: the rollout did not show the text goal: %v", id, ctx.Err())
			return
		case <-time.After(p.verdictPoll):
		}
		if p.userMessage(native.path, goal, typedAt) {
			p.log("start %s: goal delivered as text, confirmed in the rollout", id)
			return
		}
	}
	p.log("start %s: the rollout did not show the text goal", id)
}
