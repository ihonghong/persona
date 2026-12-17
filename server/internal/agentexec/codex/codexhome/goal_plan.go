package codexhome

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Direction names the goal direction a sync is about: pause while a task wait
// is parked, resume when it ends.
func Direction(waiting bool) string {
	if waiting {
		return "pause"
	}
	return "resume"
}

// GoalSyncSnapshot is the last attempt's durable-visible state for the
// idempotent reply path. Fields are unexported; NewGoalSyncSnapshot builds it.
type GoalSyncSnapshot struct {
	lastFailure string
	lastCode    assistantwire.GoalSyncErrorCode
	pauseOwned  bool
}

// NewGoalSyncSnapshot builds the reply snapshot.
func NewGoalSyncSnapshot(lastFailure string, lastCode assistantwire.GoalSyncErrorCode, pauseOwned bool) GoalSyncSnapshot {
	return GoalSyncSnapshot{lastFailure: lastFailure, lastCode: lastCode, pauseOwned: pauseOwned}
}

// SyncReply builds the cached reply a repeated generation receives: a recorded
// failure is replayed, otherwise a guard-owned pause reports paused and
// anything else unchanged.
func SyncReply(s GoalSyncSnapshot) assistantwire.GoalSyncReply {
	if s.lastFailure != "" {
		return assistantwire.GoalSyncReply{
			Action: assistantwire.GoalSyncFailed,
			Error:  assistantwire.GoalSyncError(s.lastFailure),
			Code:   s.lastCode,
		}
	}
	if s.pauseOwned {
		return assistantwire.GoalSyncReply{Action: assistantwire.GoalSyncPaused}
	}
	return assistantwire.GoalSyncReply{Action: assistantwire.GoalSyncUnchanged}
}

// GoalErrorPorts supply the node-specific error identities the classifier
// cannot own: the terminal-finished sentinel, the typed Codex app-server error
// message and the shared goal-pause text code rules.
type GoalErrorPorts struct {
	terminalFinished func(error) bool
	codexMessage     func(error) (string, bool)
	textCode         func(string) assistantwire.GoalSyncErrorCode
}

// NewGoalErrorPorts builds the classifier ports.
func NewGoalErrorPorts(
	terminalFinished func(error) bool,
	codexMessage func(error) (string, bool),
	textCode func(string) assistantwire.GoalSyncErrorCode,
) GoalErrorPorts {
	return GoalErrorPorts{terminalFinished: terminalFinished, codexMessage: codexMessage, textCode: textCode}
}

// GoalErrorCode classifies a goal-sync failure into a stable wire code.
// Terminal classes (the terminal is gone, the thread/goal no longer exists) are
// safe to suppress durably: retrying after a manager restart can never succeed
// until the session is reopened. Everything else stays transient.
func GoalErrorCode(err error, p GoalErrorPorts) assistantwire.GoalSyncErrorCode {
	if err == nil {
		return ""
	}
	if p.terminalFinished != nil && p.terminalFinished(err) {
		return assistantwire.GoalSyncErrorTerminalFinished
	}
	var rpcErr *rpc.Error
	if errors.As(err, &rpcErr) {
		var data struct {
			Reason string `json:"reason"`
		}
		if rpcErr.Data != nil {
			_ = json.Unmarshal(rpcErr.Data, &data)
		}
		if data.Reason == "terminal_finished" {
			return assistantwire.GoalSyncErrorTerminalFinished
		}
	}
	if p.codexMessage != nil {
		if msg, ok := p.codexMessage(err); ok {
			if code := p.textCode(strings.ToLower(msg)); code != "" {
				return code
			}
		}
	}
	return p.textCode(strings.ToLower(err.Error()))
}

// TerminalGoalPlan is the planned terminal fallback mutation: the command to
// type, the rollout status that confirms it and the wire action to report.
type TerminalGoalPlan struct {
	command string
	want    string
	result  string
}

// NewTerminalGoalPlan builds a terminal goal plan.
func NewTerminalGoalPlan(command, want, result string) TerminalGoalPlan {
	return TerminalGoalPlan{command: command, want: want, result: result}
}

// Command is the "/goal <action>" command to type.
func (p TerminalGoalPlan) Command() string { return p.command }

// Want is the rollout goal status that confirms the transition.
func (p TerminalGoalPlan) Want() string { return p.want }

// Result is the assistantwire action to report on success.
func (p TerminalGoalPlan) Result() string { return p.result }

// PlanTerminalGoal builds the terminal fallback plan for an already-decided
// goalpause action and the rollout's Codex version. The status-only /goal pause
// exists from 0.172; an older build must leave the goal untouched. supported is
// false when the version predates the command.
func PlanTerminalGoal(action, version string, minVersion [3]int) (TerminalGoalPlan, bool) {
	if !VersionAtLeast(version, minVersion) {
		return TerminalGoalPlan{}, false
	}
	plan := TerminalGoalPlan{command: "/goal " + action, want: proto.GoalPaused, result: assistantwire.GoalSyncPaused}
	if action == "resume" {
		plan.want = proto.GoalActive
		plan.result = assistantwire.GoalSyncResumed
	}
	return plan, true
}

// GoalUpdateMatches reports whether a rollout goal update is the confirmation
// for a command typed at typedAt: matching status and at least the clock
// tolerance.
func GoalUpdateMatches(u GoalUpdate, status string, typedAt time.Time) bool {
	return u.status == status && u.updatedAt >= typedAt.Add(-time.Second).Unix()
}

// TextGoalAllowed reports whether a start goal may be delivered as a plain
// message. A leading slash would run as a command instead of text.
func TextGoalAllowed(goal string) bool {
	return !strings.HasPrefix(goal, "/")
}

// GoalLogState formats the native-goal confirmation log suffix: the observed
// status and any objective-length mismatch with what was requested.
func GoalLogState(goal string, g *proto.GoalInfo) string {
	state := "set"
	if g != nil && g.Status != proto.GoalActive {
		state = "set, now " + g.Status
	}
	if g != nil && g.Objective != goal {
		state += " (the rollout keeps its objective as " + strconv.Itoa(utf8.RuneCountInString(g.Objective)) +
			" characters, typed " + strconv.Itoa(utf8.RuneCountInString(goal)) + ")"
	}
	return state
}
