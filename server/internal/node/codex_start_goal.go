package node

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// A new Codex start's goal (docs/integrations/agent-goal.md "A goal set at the start"): Codex's `/goal <objective>`,
// typed into its terminal once the start found its thread, whose first message is the task (startCodex). Codex takes
// the command at once, mid-turn too, and writes thread_goal_updated to the rollout; with the goal active it starts
// another turn toward it each time one ends. When the command cannot set the goal (an older Codex, a screen that is
// not ready, a rollout that never confirms it), the same condition goes in as an ordinary message instead
// (codexTextGoal), read back from the rollout's user messages. As for Claude Code, a goal never fails a start.

// codexGoalWait bounds how long the rollout has to show the goal after /goal went in; tests shorten it.
var codexGoalWait = 15 * time.Second

// codexGoalMinVersion is the first Codex whose TUI has /goal on by default (goals stable): an older one shows the
// command as unknown, or would send it as a message.
var codexGoalMinVersion = [3]int{0, 169, 0}

// codexGoalOutcome is what came of the native /goal step. set: the rollout confirmed the goal. fallback: a plain
// text goal may still be delivered (codexTextGoal) — false when the input box may still hold the command, the
// rollout is unknown or the terminal cannot be typed into, which keep the log-only behavior. path and typedAt are
// what the fallback needs: its readback, and the late-confirmation recheck when /goal went in unconfirmed.
type codexGoalOutcome struct {
	set      bool
	fallback bool
	path     string
	typedAt  time.Time // when /goal went in, zero when it never did
}

// codexGoalAfterStart sets the goal of the new Codex thread id in pane, in the background; nothing when goal is empty.
// The session's typing lock is taken before it returns, so a message sent right after the start waits until the
// command is typed; the answer is read without it. The text fallback takes the lock again for its own message.
func (n *Node) codexGoalAfterStart(id, pane, goal string) {
	if goal == "" || id == "" || pane == "" {
		return
	}
	unlock := n.execution().Writes().Take(id)
	parent := n.firstPromptParent
	if parent == nil {
		parent = context.Background()
	}
	n.firstWait.Add(1)
	go func() {
		defer n.firstWait.Done()
		// Room for both steps: each may spend a submission confirmation and a rollout wait.
		ctx, cancel := context.WithTimeout(parent, 2*(codexGoalWait+codexConfirm)+30*time.Second)
		defer cancel()
		out := n.codexStartGoal(ctx, id, pane, goal, unlock)
		if out.set || !out.fallback {
			return
		}
		n.codexTextGoal(ctx, id, pane, goal, out)
	}()
}

// codexStartGoal types /goal <goal> into the Codex in pane, calls unlock once the command is typed (or nothing was),
// then waits for the rollout to show the goal. It is the best it can do; what it saw is logged. Its outcome says
// whether a plain text goal may still be delivered; the lock is released before it returns either way. The pure
// flow lives in codexhome.StartGoal; this method supplies the node capabilities and keeps the test-facing outcome.
func (n *Node) codexStartGoal(ctx context.Context, id, pane, goal string, unlock func()) codexGoalOutcome {
	out := codexhome.StartGoal(ctx, id, pane, goal, unlock, codexhome.NewStartPorts(
		n.logf,
		n.codexPath,
		codexRolloutVersion,
		codexGoalMinVersion,
		func(ctx context.Context, pane string) error { return n.checkPane(ctx, pane, "codex", "") },
		n.prompt,
		deliveryRefusal,
		n.codexGoalSubmitted,
		n.codexGoalRecorded,
		func(pane, cmd string) { n.execution().Input().Typed(pane, cmd) },
		n.logGoalSet,
		codexGoalWait,
		goalVerdictPoll,
	))
	return codexGoalOutcome{set: out.Set(), fallback: out.Fallback(), path: out.Path(), typedAt: out.TypedAt()}
}

// codexGoalSubmitted confirms that /goal, typed at typedAt, went in: the composer emptied, or this thread's rollout
// (path, the new thread's own file) recorded a goal updated since. The rollout is the stronger proof and needs no
// screen: Codex may keep a view over the composer (a pager, a dialog) or leave the command on screen after taking it.
// recorded says the rollout already showed the goal (g, nil when only the direct read at the end saw it). Neither seen
// before codexConfirm runs out is uncertain, as codexSubmitted's: the command may still sit in the box, and nothing is
// cleared, typed again or sent after it.
func (n *Node) codexGoalSubmitted(ctx context.Context, pane, path string, typedAt time.Time) (recorded bool, g *proto.GoalInfo, err error) {
	return codexhome.ConfirmSubmitted(ctx, pane, path, typedAt, codexhome.NewConfirmPorts(
		n.codexGoalRecorded,
		func(ctx context.Context, pane string) (bool, error) {
			s, err := n.codexScreen(ctx, pane)
			if err != nil {
				return false, err
			}
			return s.View == screen.CodexComposer && s.Draft == "", nil
		},
		func(err error) bool { return errors.Is(err, errTerminalFinished) },
		n.refreshFinishedHerdrPane,
		uncertain,
		codexConfirm,
		codexStep,
	))
}

// codexGoalRecorded is the goal this thread's rollout shows as updated since typedAt (a second of clock tolerance), nil
// when it shows none: a goal from before the command, a cleared goal or another thread's rollout never counts. A new
// thread has no goal but the one just typed. Codex may keep a long objective another way (a paste placeholder, a file
// reference), so a goal updated since is this one whatever its objective reads.
func (n *Node) codexGoalRecorded(path string, typedAt time.Time) *proto.GoalInfo {
	_, _, g, _ := n.backgroundTasks(path)
	if g == nil || g.UpdatedAt.Before(typedAt.Add(-time.Second)) {
		return nil
	}
	return g
}

// logGoalSet logs a native goal the rollout confirmed; g is what it shows, nil when only the direct read saw it.
func (n *Node) logGoalSet(id, goal string, g *proto.GoalInfo) {
	n.logf("start %s: goal %s", id, codexhome.GoalLogState(goal, g))
}

// codexTextGoal delivers a start's goal as an ordinary message when Codex's own /goal could not be set: the same
// condition as text, after the task's first message, confirmed from the rollout's user messages. It is a delivery
// fallback, not a native goal: nothing about Session.goal is invented. It never fails a start — a screen still not
// ready, a typing failure or a rollout that never shows the message is logged, and the work goes on either way.
func (n *Node) codexTextGoal(ctx context.Context, id, pane, goal string, native codexGoalOutcome) {
	nativeCore := codexhome.NewStartOutcome(native.set, native.fallback, native.path, native.typedAt)
	codexhome.TextGoal(ctx, id, pane, goal, nativeCore, codexhome.NewTextPorts(
		n.logf,
		func(id string) func() { return n.execution().Writes().Take(id) },
		n.sessionOfPane,
		func(ctx context.Context, pane string) error { return n.checkPane(ctx, pane, "codex", "") },
		n.prompt,
		n.codexSubmitted,
		func(pane, goal string) { n.execution().Input().Typed(pane, goal) },
		codexGoalWait,
		goalVerdictPoll,
	))
}

// codexRolloutUserMessage says whether the rollout has a later user message carrying text (see codexhome.UserMessage).
func codexRolloutUserMessage(path, text string, since time.Time) bool {
	return codexhome.UserMessage(path, text, since)
}

// codexRolloutGoalSet says whether the rollout has a thread_goal_updated with a non-null goal since (see codexhome.GoalSet).
func codexRolloutGoalSet(path string, since time.Time) bool {
	return codexhome.GoalSet(path, since)
}

// codexRolloutVersion is the Codex version a rollout's session_meta names. The
// rollout may be zstd-compressed, so the node opens the decompressing reader
// and hands it to the pure scanner.
func codexRolloutVersion(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	reader, closeReader, err := codexRolloutReader(f)
	if err != nil {
		return ""
	}
	defer closeReader()
	return codexhome.RolloutVersion(reader)
}
