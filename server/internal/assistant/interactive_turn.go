package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/startops"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type queuedMainVersion struct{}

type interactiveTurnInput struct {
	MainVersion string                 `json:"main_version,omitempty"`
	Start       *appConversationStart  `json:"start,omitempty"`
	Workspace   *db.ExtensionTurnInput `json:"workspace,omitempty"`
	Handoff     *queuedInboxHandoff    `json:"handoff,omitempty"`
	Lang        i18n.Lang              `json:"lang,omitempty"`
}

type interactiveTurnResult struct {
	Session      *proto.Session `json:"session,omitempty"`
	LauncherNote string         `json:"launcher_note,omitempty"`
	Error        map[string]any `json:"error,omitempty"`
}

type interactiveTurnReply struct {
	interactiveTurnResult
	ID     string      `json:"operation_id"`
	State  string      `json:"state"`
	Target *SessionRef `json:"target,omitempty"`
}

// Serialize admitted turns that share a destination. New side conversations
// get their IDs from the launcher and have no earlier work to wait behind.
func (in interactiveTurnInput) targetKey() string {
	if in.Handoff != nil && in.Handoff.Session != nil {
		return in.Handoff.Session.MachineID + "/" + in.Handoff.Session.SessionID
	}
	if (in.Handoff != nil && in.Handoff.Main) || (in.Start != nil && in.Start.Start.Main) {
		return "main"
	}
	return ""
}

// admitInteractiveTurn answers only after Postgres has the input. A replay
// reads the existing receipt, even if runtime execution has gone ahead.
func (s *Service) admitInteractiveTurn(w http.ResponseWriter, r *http.Request, id string, input interactiveTurnInput) bool {
	st, ok := s.store().(startops.InteractiveStore)
	if !ok {
		return false
	}
	// Replay compares only intent. Language and route version are admission metadata.
	digest, err := startops.Digest(input)
	if err != nil {
		apierr.Call(w, err)
		return true
	}
	if input.Start != nil && input.Start.Start.Main {
		v, ok := s.savedSettings(r.Context())
		if !ok {
			apierr.Call(w, errAssistantSettingsUnread)
			return true
		}
		input.MainVersion = v.mainStamp(v.MainSelection)
	}
	input.Lang = i18n.From(r.Context()).Or(i18n.FromRequest(r))
	raw, err := json.Marshal(input)
	if err != nil {
		apierr.Call(w, err)
		return true
	}
	turn := db.AssistantTurn{ID: id, Digest: digest, Input: raw, TargetKey: input.targetKey()}
	startops.AdmitTurn(w, r, st, turn, s.interactiveTurnWake, s.interactiveTurnTiming, writeInteractiveTurn)
	return true
}

func (s *Service) readInteractiveTurn(w http.ResponseWriter, r *http.Request) {
	st, _ := s.store().(startops.InteractiveStore)
	startops.ReadTurn(w, r, st, writeInteractiveTurn)
}

func writeInteractiveTurn(w http.ResponseWriter, row *db.AssistantTurn, status int) {
	reply := interactiveTurnReply{ID: row.ID, State: row.State, Target: startops.TurnReceiptTarget(row)}
	_ = json.Unmarshal(row.Result, &reply.interactiveTurnResult)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	apierr.WriteJSON(w, reply)
}

func (s *Service) interactiveTurnsLoop(ctx context.Context) {
	startops.RunInteractiveTurns(ctx, func() startops.InteractiveStore {
		store, _ := s.store().(startops.InteractiveStore)
		return store
	}, s.interactiveTurnWake, s.runInteractiveTurn, s.logf)
}

func (s *Service) workspaceTurns() startops.WorkspaceTurns {
	store, _ := s.store().(startops.WorkspaceStore)
	return startops.NewWorkspaceTurns(store, func(ctx context.Context) (string, string) {
		return s.settings(ctx).MachineID, s.launcherNow(ctx)
	}, s.models().AssistantLaunchers, newGuestSessionID, s.interactiveTurnWake)
}

func (s *Service) runInteractiveTurn(ctx context.Context, st startops.InteractiveStore, row db.AssistantTurn) {
	var in interactiveTurnInput
	var result interactiveTurnResult
	state, delay := "done", time.Duration(0)
	if err := json.Unmarshal(row.Input, &in); err != nil {
		state, result = "failed", interactiveTurnError(err)
	} else {
		call, cancel := context.WithTimeout(i18n.With(ctx, in.Lang), startops.DefaultExecTimeout)
		state, result, delay = s.executeInteractiveTurn(call, row, in)
		cancel()
	}
	raw, err := json.Marshal(result)
	if err == nil {
		err = startops.SettleTurn(ctx, st, row, state, raw, delay)
	}
	if err != nil {
		s.logf("assistant turns: could not store %s outcome: %v", state, err)
	}
}

func (s *Service) executeInteractiveTurn(ctx context.Context, row db.AssistantTurn, in interactiveTurnInput) (string, interactiveTurnResult, time.Duration) {
	if len(row.Result) != 0 {
		var result interactiveTurnResult
		if err := json.Unmarshal(row.Result, &result); err != nil || result.Session == nil || !validSessionID(result.Session.SessionID) || result.Session.MachineID == "" {
			return "unknown", interactiveTurnResult{}, 0
		}
		if in.Start != nil {
			return "done", result, 0
		}
		if in.Handoff == nil {
			return "unknown", interactiveTurnResult{}, 0
		}
		started := time.Now()
		err := s.completeQueuedInboxHandoff(ctx, *in.Handoff, row.ID, result.Session)
		s.interactiveTurnTiming("record_handoff", result.Session.Launcher, started, err)
		if err != nil {
			return "recording", result, 5 * time.Second // delivery is already confirmed, only retry the record
		}
		return "done", result, 0
	}
	var result interactiveTurnResult
	var err error
	switch {
	case in.Start != nil || in.Workspace != nil:
		if in.Workspace != nil {
			params, err := s.workspaceTurns().Prepare(ctx, *in.Workspace, row.ID)
			if err != nil {
				return "failed", interactiveTurnError(err), 0
			}
			in.Start = &appConversationStart{Start: params, Device: wireids.DeviceID(row.DeviceID)}
		} else {
			// This ID belongs only to the queue and the first transcript line.
			in.Start.Start.ClientMsgID = row.ID
			if in.Start.Start.Main { // an older row without a selection cannot replace the current main
				ctx = context.WithValue(ctx, queuedMainVersion{}, in.MainVersion)
			}
		}
		call, attempt := startops.Track(ctx, nil)
		started, launchErr := s.launchAppConversation(call, *in.Start)
		if launchErr != nil {
			return attempt.TurnFailure(launchErr), interactiveTurnError(launchErr), 0
		}
		if in.Workspace != nil && (started.Session.MachineID != in.Workspace.Root.MachineID || started.Session.SessionID != in.Workspace.Root.SessionID) {
			return "unknown", interactiveTurnError(startops.ErrWorkspaceStartUnavailable), 0
		}
		result = interactiveTurnResult{Session: &started.Session, LauncherNote: started.LauncherNote}
	case in.Handoff != nil:
		result, err = s.deliverQueuedInboxHandoff(ctx, *in.Handoff, row.ID, wireids.DeviceID(row.DeviceID))
	default:
		err = errors.New("missing assistant turn input")
	}
	if err != nil {
		if startResultUnknown(err) || nodeMayHaveTaken(err) || relayInDoubt(err) {
			return "unknown", interactiveTurnError(err), 0
		}
		return "failed", interactiveTurnError(err), 0
	}
	if result.Session == nil || !validSessionID(result.Session.SessionID) || result.Session.MachineID == "" {
		return "unknown", interactiveTurnResult{}, 0
	}
	if in.Handoff != nil {
		return "recording", result, 0
	}
	return "done", result, 0
}

func interactiveTurnError(err error) interactiveTurnResult {
	return interactiveTurnResult{Error: apierr.CallStatusBody(nil, http.StatusBadGateway, err)}
}

func (s *Service) interactiveTurnTiming(phase, launcher string, started time.Time, err error) {
	s.logf("assistant_turn_timing phase=%s launcher=%q elapsed_ms=%d ok=%t", phase, launcher, time.Since(started).Milliseconds(), err == nil)
}
