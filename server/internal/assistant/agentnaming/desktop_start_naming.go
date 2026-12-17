package agentnaming

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
)

// A new session in Claude's desktop app is seeded under a placeholder title, its folder's name
// (node/claudedesktop_new.go, #13728): the app shows the title the transcript starts with, and the first message made
// an unreadable one that said nothing of the task. Once the start has ended, the hub reports the session for an app's
// start (StartEnded.Started), and the manager's own call says it for a start the manager sent (DesktopStartCalled:
// agent_start, dispatch and the others). The manager names it from what the start asked, off the start's path, with
// the prompt, model and check of every automatic Agent name (NameFromDialogue) and in its ledger. The name stands
// over the placeholder in the apps' lists as a requested one does (agent_naming_request.go): nothing is typed into the
// session, and a rename in the app or in Claude still wins.
//
// Fallback: with the automatic-naming switch off or nothing to name it from, nothing is asked; when the model is not
// set up, fails, times out or gives no usable title, the placeholder stays (never the first message), the reason is
// logged and kept in the ledger (last_failure), and Auto Rename can name it later. A start is named once: reports of it
// share one model call with each other and with a requested name, and a session already named or renamed is not asked
// about again.

// NameDesktopStart names the desktop session a start made, in the background: the start was answered before.
func (c *Component) NameDesktopStart(machine string, started assistantwire.StartedSession) {
	text := cutRunes(strings.TrimSpace(started.NameFrom), FirstRunes) // what is read of it; no more is held
	id := string(started.SessionID)
	if machine == "" || id == "" || text == "" {
		return
	}
	b := &c.agentNames
	b.mu.Lock()
	if c.host.RunCtx().Err() != nil {
		b.mu.Unlock()
		return
	}
	b.runs.Add(1)
	b.mu.Unlock()
	go func() {
		defer b.runs.Done()
		ctx, cancel := context.WithTimeout(c.host.RunCtx(), agentNamingTimeout+15*time.Second)
		defer cancel()
		if canonical, _, ok := c.host.FleetMachine(machine); ok {
			machine = canonical // an id another one absorbed names that one
		} else if c.host.FleetOn() {
			return
		}
		prefs, ok := c.host.NamingPrefs(ctx)
		if !ok || !prefs.on || c.SwitchedOff(ctx) {
			return // switched off: the placeholder is the title
		}
		result := b.requests.DoChan(Key(machine, id), func() (any, error) {
			return c.nameDesktopStartNow(ctx, machine, id, started.Title, text)
		})
		if hook := b.requestJoined; hook != nil {
			hook()
		}
		<-result
	}()
}

// nameDesktopStartNow asks the model for the name of machine's session sid, seeded under seeded, from text, and keeps
// it in the ledger. It answers as nameAgentNow does, for a requested name that joined the call.
func (c *Component) nameDesktopStartNow(ctx context.Context, machine, sid, seeded, text string) (agentNameResult, error) {
	key := Key(machine, sid)
	b := &c.agentNames
	b.mu.Lock()
	loaded := c.agentNamesLocked(ctx)
	before := b.records[key]
	b.mu.Unlock()
	if !loaded {
		c.host.Logf("agent naming: desktop start session=%q/%q reason=ledger_unavailable", machine, sid)
		return agentNameResult{}, errAgentNameLedger // a write over an unread ledger would drop every other name
	}
	if before.Title != "" || before.Manual {
		return agentNameResult{Title: before.Title}, nil // named or renamed already: not asked again
	}
	callCtx, cancel := context.WithTimeout(ctx, agentNamingTimeout)
	title, reason := c.NameFromDialogue(callCtx, text, "")
	cancel()
	// The raw node row, as the background pass reads it: the name is kept against the native title.
	current, found := c.RawSession(ctx, machine, sid)
	b.mu.Lock()
	r := b.records[key]
	r.Machine, r.Session = machine, sid
	if reason != "" {
		r.LastFailure = reason
		err := c.putAgentNameLocked(ctx, key, r)
		b.mu.Unlock()
		if err != nil {
			c.host.Logf("agent naming: desktop start session=%q/%q reason=failure_record_write_failed", machine, sid)
		}
		c.host.Logf("agent naming: desktop start session=%q/%q reason=%s", machine, sid, reason)
		refusal, known := agentNameRefusals[reason]
		if !known {
			refusal = agentNameRefusals["model_call_failed"]
		}
		return agentNameResult{}, &refusal
	}
	raw := seeded
	if found {
		raw = current.Title
	}
	// Renamed while the model was out, the later wish: in the app (the ledger's record) or in Claude (a title other
	// than the one the start seeded).
	if r.Manual || r.Title != "" || found && (current.Assistant || seeded != "" && !sameAgentRawTitle(seeded, current.Title)) {
		b.mu.Unlock()
		c.host.Logf("agent naming: desktop start session=%q/%q reason=renamed_meanwhile", machine, sid)
		return agentNameResult{}, errAgentNameRenamed
	}
	r.Title, r.RawTitle = title, raw
	// An automatic name over a custom title, as a requested one: it holds until the native title changes.
	r.Manual, r.Requested = false, true
	r.NamedAt, r.NamedOutput = time.Now(), int(current.OutputTokensValue())
	r.Failures, r.LastFailure, r.NextAttempt = 0, "", time.Time{}
	err := c.putAgentNameLocked(ctx, key, r)
	b.mu.Unlock()
	if err != nil {
		c.host.Logf("agent naming: desktop start session=%q/%q reason=result_write_failed", machine, sid)
		return agentNameResult{}, errAgentNameSave
	}
	c.host.PublishSessions(machine) // decorating takes the ledger lock: published after it is released
	c.host.Logf("agent naming: desktop start session=%q/%q result=named", machine, sid)
	return agentNameResult{Title: title, Changed: title != raw}, nil
}

// StartsInDesktopApp says a new start runs in Claude's desktop app, which has no tab to name (AgentStartParams): by
// what its launcher runs, or by its name when that is unknown (the computer's list could not be read and the last one
// seen there does not name it, fitLauncher).
func StartsInDesktopApp(agent models.StartAgent, params map[string]any) bool {
	if source := compat.Source(agent.Source); source != "" {
		return source == proto.SourceClaudeDesktop
	}
	launcher, _ := params["launcher"].(string)
	return launcher == models.ClaudeDesktopLauncher
}

// StartsSession says a node call is session.start. Service.call reads its answer after the call; the start is its
// caller's (start_paths_test.go).
func StartsSession(method string) bool { return method == assistantwire.DeviceSessionStart }

// DesktopStartCalled is the session a manager's session.start (params, answered res) made in Claude's desktop app, to
// be named as one an app's start made: the hub reports only those (StartEnded.Started). Named from the name hint or
// the prompt, as the hub does; a resume made nothing.
func DesktopStartCalled(params any, res json.RawMessage) (assistantwire.StartedSession, bool) {
	p, ok := params.(map[string]any)
	if !ok || len(res) == 0 {
		return assistantwire.StartedSession{}, false
	}
	if resume, _ := p["resume_session_id"].(string); resume != "" {
		return assistantwire.StartedSession{}, false
	}
	var answer struct {
		Session struct {
			SessionID  string `json:"session_id"`
			Title      string `json:"title"`
			SourceKind string `json:"source_kind"`
		} `json:"session"`
	}
	if json.Unmarshal(res, &answer) != nil || answer.Session.SessionID == "" || answer.Session.SourceKind != proto.SourceClaudeDesktop {
		return assistantwire.StartedSession{}, false
	}
	text, _ := p["prompt"].(string)
	if hint, _ := p["name_hint"].(string); strings.TrimSpace(hint) != "" {
		text = hint
	}
	return assistantwire.StartedSession{SessionID: assistantwire.AgentSessionID(answer.Session.SessionID), Title: answer.Session.Title,
		NameFrom: text}, true
}
