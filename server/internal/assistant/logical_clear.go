package assistant

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	directionClearHandoff = `{"clear":true}`

	clearConfirmationRequired = "segment_confirmation_required"
	clearConfirmationExpired  = string(assistantwire.SegmentConfirmExpired)
	clearTurnChanged          = string(assistantwire.SegmentTurnChanged)
	clearTurnUnverified       = string(assistantwire.SegmentTurnUnverified)
	clearInteractionPending   = string(assistantwire.SegmentInteraction)
	clearInterruptUnconfirmed = string(assistantwire.SegmentInterruptUnknown)
	clearUnsupported          = "segment_clear_unsupported"
	clearIneligible           = "segment_clear_ineligible"
	clearEpochChanged         = "segment_clear_epoch_changed"
	clearUnavailable          = "segment_clear_unavailable"
	clearNotLoggedIn          = "segment_clear_not_logged_in" // the node refused the new conversation's signed-out profile
)

type directionClearConfirmation struct {
	TurnID    assistantwire.SegmentTurnID `json:"turn_id"`
	ExpiresAt time.Time                   `json:"expires_at"`
}

type directionClearIntent struct {
	Target       logicalSwitchRequest        `json:"target"`
	Confirmation *directionClearConfirmation `json:"confirmation,omitempty"`
	SignedOut    string                      `json:"signed_out,omitempty"` // the pick Clear left: its profile is signed out
}

// The regular switch endpoint cannot accept this envelope. A previous manager has no runnable target at the top
// level and cannot activate a clear operation as a regular switch during a rollback.
type directionClearOperation struct {
	Clear *directionClearIntent `json:"direction_clear"`
}

type directionClearPreflight struct {
	Machine, Session, PhysicalMachine, PhysicalSession string
	Epoch                                              int64
	OperationID                                        assistantwire.DirectionClearOperationID
	Proof                                              directionClearConfirmation
	TokenHash                                          string
}

func clearPreflightKey(machine, session string) string {
	return "assistant.direction_clear." + logicalNodeOperation(&db.LogicalConversation{MachineID: machine, SessionID: session}, "preflight")
}

func clearTokenHash(token string) string {
	digest := sha256.Sum256([]byte(token))
	return hex.EncodeToString(digest[:])
}

func clearIntent(op *db.ConversationSwitch) *directionClearIntent {
	if op == nil {
		return nil
	}
	var p directionClearOperation
	_ = json.Unmarshal(op.Request, &p)
	return p.Clear
}

func (s *Service) directionClearRoutes() {
	s.handle("POST /api/v1/assistant/conversations/{id}/clear", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		var p assistantwire.DirectionClearRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&p); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if p.MachineID == "" || p.OperationID == "" || len(p.OperationID) > 128 || p.ExpectedEpoch <= 0 {
			apierr.Call(w, logicalRefusal(r.Context(), "unavailable"))
			return
		}
		out, err := s.clearDirection(r.Context(), r.PathValue("id"), p)
		if err != nil {
			apierr.Call(w, err)
			return
		}
		status := http.StatusOK
		switch {
		case out.Code != "":
			status = http.StatusConflict
		case out.Phase != assistantwire.DirectionClearAccepted:
			status = http.StatusAccepted
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		apierr.WriteJSON(w, out)
	})
}

func clearRefusal(ctx context.Context, out assistantwire.DirectionClearResponse, code string) assistantwire.DirectionClearResponse {
	out.Code = code
	key := code
	if code == assistantwire.CodeConversationBusy {
		key = "busy"
	}
	out.Message = i18n.T(i18n.From(ctx), "assistant-conversation_segments."+key, i18n.Args{"launcher": out.Launcher})
	return out
}

func (s *Service) directionClearEligible(ctx context.Context, id string) bool {
	seat, ok := s.activeSupervisor(ctx, id)
	if !ok || seat.IsSpace() {
		return ok
	}
	d, _, loaded := s.directionSnapshot(ctx, id)
	return loaded && d.Outside == nil && d.EndedAt == nil
}

func (s *Service) supportsDirectionClear(machine string) bool {
	nodes, ok := s.physicalDevices().(nodeAnnouncer)
	return ok && nodes.NodeAnnounced(machine, nodeproto.AssistantSegmentClear)
}

func (s *Service) directionClearTurn(ctx context.Context, machine, session string) (*assistantwire.DirectionClearTurn, error) {
	body, err := s.logicalPhysical(readOnlyPhysical(ctx), machine, "assistant.segment.turn", map[string]any{"session_id": session})
	if err != nil {
		return nil, err
	}
	var state assistantwire.DirectionClearTurn
	if err := json.Unmarshal(body, &state); err != nil {
		return nil, err
	}
	if !state.Status.Valid() {
		state.Status = assistantwire.DirectionClearTurnUnknown
	}
	return &state, nil
}

func (s *Service) issueClearConfirmation(ctx context.Context, p assistantwire.DirectionClearRequest, id, machine, session string, state *assistantwire.DirectionClearTurn) (string, error) {
	token := randomHex(32)
	proof := directionClearPreflight{Machine: string(p.MachineID), Session: id, PhysicalMachine: machine, PhysicalSession: session,
		Epoch: p.ExpectedEpoch, OperationID: p.OperationID, Proof: directionClearConfirmation{TurnID: state.TurnID, ExpiresAt: state.ExpiresAt}, TokenHash: clearTokenHash(token)}
	if err := s.store().PutSetting(ctx, clearPreflightKey(string(p.MachineID), id), proof); err != nil {
		return "", err
	}
	return token, nil
}

func (s *Service) openClearConfirmation(ctx context.Context, p assistantwire.DirectionClearRequest, id, machine, session string) (*directionClearConfirmation, error) {
	var proof directionClearPreflight
	found, err := s.store().Setting(ctx, clearPreflightKey(string(p.MachineID), id), &proof)
	if err != nil || !found {
		return nil, err
	}
	if subtle.ConstantTimeCompare([]byte(proof.TokenHash), []byte(clearTokenHash(p.ConfirmationToken))) != 1 || proof.Machine != string(p.MachineID) || proof.Session != id ||
		proof.PhysicalMachine != machine || proof.PhysicalSession != session || proof.Epoch != p.ExpectedEpoch || proof.OperationID != p.OperationID ||
		proof.Proof.TurnID == "" || !time.Now().Before(proof.Proof.ExpiresAt) {
		return nil, nil
	}
	return &proof.Proof, nil
}

func directionClearTurnAtRest(status assistantwire.DirectionClearTurnStatus) bool {
	switch status {
	case assistantwire.DirectionClearTurnIdle,
		assistantwire.DirectionClearTurnDone,
		assistantwire.DirectionClearTurnInterrupted,
		assistantwire.DirectionClearTurnOffline:
		return true
	default:
		return false
	}
}

func (s *Service) clearHasInteraction(machine, id, physicalMachine, physicalSession string) bool {
	for _, ix := range s.pendingInteractions() {
		if ix.MachineID == machine && ix.SessionID == id || s.physicalSameMachine(ix.MachineID, physicalMachine) && ix.SessionID == physicalSession {
			return true
		}
	}
	return false
}

func (s *Service) clearDirection(ctx context.Context, id string, p assistantwire.DirectionClearRequest) (assistantwire.DirectionClearResponse, error) {
	out := assistantwire.DirectionClearResponse{OperationID: p.OperationID, Epoch: 1}
	rootMachine, operation := string(p.MachineID), string(p.OperationID)
	st, ok := s.store().(logicalSwitchStore)
	if !ok {
		return clearRefusal(ctx, out, clearUnavailable), nil
	}
	if rootMachine != s.settings(ctx).MachineID || !s.directionClearEligible(ctx, id) {
		return clearRefusal(ctx, out, clearIneligible), nil
	}
	c, err := s.physicalLogicalConversation(ctx, st, rootMachine, id)
	if err != nil {
		return out, err
	}
	machine, session := rootMachine, id
	if c != nil {
		a, active := c.Active()
		if c.MachineID != rootMachine || c.SessionID != id || !active {
			return clearRefusal(ctx, out, clearIneligible), nil
		}
		out.Epoch, machine, session = c.Epoch, a.MachineID, a.SessionID
	}
	if old, err := st.ConversationSwitch(ctx, rootMachine, id, operation); err != nil {
		return out, err
	} else if old != nil {
		if clearIntent(old) == nil || old.ExpectedEpoch != p.ExpectedEpoch {
			return clearRefusal(ctx, out, clearEpochChanged), nil
		}
		if c == nil {
			c, err = st.LogicalConversation(ctx, rootMachine, id)
			if err != nil {
				return out, err
			}
			if c == nil || c.Deleted {
				return out, db.ErrConversationDeleted
			}
		}
		return s.directionClearReceipt(ctx, st, c, old, out)
	}
	if !s.segmentsEnabled(ctx) {
		return clearRefusal(ctx, out, clearUnavailable), nil
	}
	_, guest, err := s.guestOf(ctx, rootMachine, id)
	if err != nil {
		return out, err
	}
	row, known := s.session(ctx, rootMachine, id)
	if !known || !row.Assistant || row.PaneID != "" || row.LogicalPlaceholder || guest {
		return clearRefusal(ctx, out, clearIneligible), nil
	}
	if !s.supportsDirectionClear(machine) {
		return clearRefusal(ctx, out, clearUnsupported), nil
	}
	state, err := s.directionClearTurn(ctx, machine, session)
	if err != nil {
		return clearRefusal(ctx, out, clearUnavailable), nil
	}
	out.State = state
	if out.Epoch != p.ExpectedEpoch {
		return clearRefusal(ctx, out, clearEpochChanged), nil
	}
	if state.Status == assistantwire.DirectionClearTurnBlocked || row.PendingInteractions > 0 || s.clearHasInteraction(rootMachine, id, machine, session) {
		return clearRefusal(ctx, out, clearInteractionPending), nil
	}
	if c != nil && c.Switch != nil {
		return clearRefusal(ctx, out, assistantwire.CodeConversationBusy), nil
	}
	var proof *directionClearConfirmation
	if p.ConfirmationToken != "" {
		proof, err = s.openClearConfirmation(ctx, p, id, machine, session)
		if err != nil {
			return out, err
		}
		if proof == nil {
			return clearRefusal(ctx, out, clearConfirmationExpired), nil
		}
		if state.TurnID != proof.TurnID || state.Status != assistantwire.DirectionClearTurnWorking {
			return clearRefusal(ctx, out, clearTurnChanged), nil
		}
		if state.Reason != "" {
			return clearRefusal(ctx, out, string(state.Reason)), nil
		}
	} else if state.Status == assistantwire.DirectionClearTurnWorking {
		if state.TurnID == "" || state.ExpiresAt.IsZero() || state.Reason != "" {
			return clearRefusal(ctx, out, clearStoredCode(cmp.Or(string(state.Reason), clearTurnUnverified))), nil
		}
		out.ConfirmationToken, err = s.issueClearConfirmation(ctx, p, id, machine, session, state)
		if err != nil {
			return out, err
		}
		return clearRefusal(ctx, out, clearConfirmationRequired), nil
	} else if !directionClearTurnAtRest(state.Status) {
		return clearRefusal(ctx, out, clearStoredCode(cmp.Or(string(state.Reason), clearTurnUnverified))), nil
	} else if state.Reason != "" && state.Reason != assistantwire.SegmentTurnUnverified && state.Reason != assistantwire.SegmentTurnChanged {
		return clearRefusal(ctx, out, clearStoredCode(string(state.Reason))), nil
	} else if backgroundRunning(row) {
		return clearRefusal(ctx, out, string(assistantwire.SegmentBackground)), nil
	} else if row.Starting || len(row.Queued) > 0 || (row.Compaction != nil && row.Compaction.State == proto.CompactionRunning) {
		return clearRefusal(ctx, out, assistantwire.CodeConversationBusy), nil
	}
	exec := models.ExecutionNow(machine, row, c)
	target := logicalSwitchRequest{OperationID: operation, ExpectedEpoch: p.ExpectedEpoch, MachineID: machine, Launcher: exec.Launcher,
		Runtime: exec.Runtime, Channel: exec.Channel, Model: exec.Model, Effort: exec.Effort, PermissionMode: cmp.Or(row.PermissionMode, exec.PermissionMode, "default")}
	if target.Launcher == "" {
		return clearRefusal(ctx, out, clearUnavailable), nil
	}
	// A pick saved in place out of a managed private profile left sends refused; Clear moves on where it last ran, and
	// says so once it commits (signedOut, clearSignedOutNotice).
	var signedOut string
	if ran, known := s.physicalDevices().Session(machine, session); known && s.models().SignedOutFallback(ctx, machine, target.Launcher, ran.Launcher) {
		signedOut, target.Launcher, target.Runtime, target.Channel, target.Model, target.Effort = target.Launcher, ran.Launcher, "", "", "", ""
	}
	check, err := s.logicalTarget(ctx, machine, target.Launcher)
	if err != nil {
		return out, err
	}
	if !check.SupervisionPolicy {
		return out, s.supervisionRuntimeRefusal(ctx, machine)
	}
	target.ConfigDir, err = s.models().SwitchConfigDir(ctx, check.Engine, "")
	if err != nil {
		return out, err
	}
	if c == nil {
		c, err = s.adoptLogicalSwitchSource(ctx, st, rootMachine, id, row, known, false)
		if err != nil {
			return out, err
		}
	}
	if c == nil || c.Deleted || c.MachineID != rootMachine || c.SessionID != id {
		return clearRefusal(ctx, out, clearIneligible), nil
	}
	a, ok := c.Active()
	if !ok || a.MachineID != machine || a.SessionID != session || c.Epoch != p.ExpectedEpoch {
		out.Epoch = c.Epoch
		return clearRefusal(ctx, out, clearEpochChanged), nil
	}
	raw, err := json.Marshal(directionClearOperation{Clear: &directionClearIntent{Target: target, Confirmation: proof, SignedOut: signedOut}})
	if err != nil {
		return out, err
	}
	op := db.ConversationSwitch{OperationID: operation, ExpectedEpoch: p.ExpectedEpoch, SourceSegment: a.ID, Request: raw, Phase: "preparing"}
	if err := st.BeginConversationSwitch(ctx, c.MachineID, c.SessionID, op); err != nil {
		if errors.Is(err, db.ErrConversationSwitchBusy) {
			return clearRefusal(ctx, out, assistantwire.CodeConversationBusy), nil
		}
		if errors.Is(err, db.ErrConversationEpoch) {
			return clearRefusal(ctx, out, clearEpochChanged), nil
		}
		return out, err
	}
	s.logicalChanged()
	c.Switch = &op
	return s.directionClearReceipt(ctx, st, c, &op, out)
}

func (s *Service) directionClearReceipt(ctx context.Context, st logicalSwitchStore, c *db.LogicalConversation, op *db.ConversationSwitch, out assistantwire.DirectionClearResponse) (assistantwire.DirectionClearResponse, error) {
	if op.Phase != "accepted" && op.Phase != "rejected" {
		if err := s.advanceDirectionClear(context.WithoutCancel(ctx), st, c, op.OperationID); err != nil {
			s.logf("assistant: direction clear awaits reconciliation: %v", err)
		}
		s.historyWake()
		var err error
		op, err = st.ConversationSwitch(ctx, c.MachineID, c.SessionID, op.OperationID)
		if err != nil || op == nil {
			return out, err
		}
		c, err = st.LogicalConversation(ctx, c.MachineID, c.SessionID)
		if err != nil {
			return out, err
		}
		if c == nil || c.Deleted {
			return out, db.ErrConversationDeleted
		}
	}
	out.Phase = assistantwire.DirectionClearPhase(op.Phase)
	if !out.Phase.Valid() {
		out.Phase = assistantwire.DirectionClearUnknown
	}
	out.Epoch, out.ClearFloorSeq, out.History = c.Epoch, c.ClearFloorSeq, c.History
	if c.ClearFloorAt != nil {
		out.ClearFloorAt = *c.ClearFloorAt
	}
	if out.Phase == assistantwire.DirectionClearRejected {
		if a, ok := c.Active(); ok && s.supportsDirectionClear(a.MachineID) {
			out.State, _ = s.directionClearTurn(ctx, a.MachineID, a.SessionID)
		}
		if intent := clearIntent(op); intent != nil && clearStoredCode(op.Error) == clearNotLoggedIn {
			out.Launcher = intent.Target.Launcher // which connection's sign-in the refusal is about
		}
		out = clearRefusal(ctx, out, clearStoredCode(op.Error))
	}
	return out, nil
}

type directionClearFirstTurnKey struct{}

func directionClearContext(ctx context.Context, st logicalConversationStore, c *db.LogicalConversation) (context.Context, error) {
	a, active := c.Active()
	switches, ok := st.(logicalSwitchStore)
	if !active || !ok {
		return ctx, nil
	}
	handoff, err := conversationInputHandoff(ctx, switches, c, a.ID)
	if err != nil || len(handoff) == 0 {
		return ctx, err
	}
	var h segmentHandoff
	if err := json.Unmarshal(handoff, &h); err != nil || !h.Clear {
		return ctx, err
	}
	return context.WithValue(ctx, directionClearFirstTurnKey{}, true), nil
}

func (s *Service) directionClearInProgress(ctx context.Context, machine, id string) bool {
	st, ok := s.store().(logicalConversationStore)
	if !ok || !s.supervisionRoleOf(ctx, id).IsLeader() {
		return false
	}
	c, err := st.LogicalConversation(ctx, machine, id)
	return err != nil || c != nil && clearIntent(c.Switch) != nil
}

func clearStoredCode(reason string) string {
	switch reason {
	case clearConfirmationExpired, clearTurnChanged, clearTurnUnverified, clearInteractionPending, clearInterruptUnconfirmed,
		clearUnsupported, clearIneligible, assistantwire.CodeConversationBusy, string(assistantwire.SegmentBackground), clearNotLoggedIn:
		return reason
	default:
		return clearUnavailable
	}
}

// The existing switch row blocks dispatch at the public identity. The named lease gives the request and background
// sweeps one driver for the clear, including when another manager resumes it after a restart.
type directionClearLeaseStore interface {
	AcquireManagerBackgroundLease(context.Context, string, string, time.Duration) (*db.ManagerBackgroundLease, error)
	ReleaseManagerBackgroundLease(context.Context, *db.ManagerBackgroundLease) error
}

func (s *Service) advanceDirectionClear(ctx context.Context, st logicalSwitchStore, c *db.LogicalConversation, operation string) error {
	leases, ok := st.(directionClearLeaseStore)
	if !ok {
		return logicalRefusal(ctx, "unavailable")
	}
	name := "direction-clear:" + logicalNodeOperation(c, operation)
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	lease, err := leases.AcquireManagerBackgroundLease(ctx, name, randomHex(16), logicalLeaseTTL)
	if err != nil || lease == nil {
		return err
	}
	defer func() {
		release, done := context.WithTimeout(context.WithoutCancel(ctx), logicalLeaseOpTimeout)
		defer done()
		_ = leases.ReleaseManagerBackgroundLease(release, lease)
	}()
	current, err := st.LogicalConversation(ctx, c.MachineID, c.SessionID)
	if err != nil || current == nil || current.Switch == nil || current.Switch.OperationID != operation {
		return err
	}
	intent := clearIntent(current.Switch)
	if intent == nil {
		return db.ErrConversationEpoch
	}
	if s.expireLogicalSwitch(ctx, st, current, time.Now()) {
		return nil
	}
	if !s.directionClearEligible(ctx, current.SessionID) {
		return s.rejectDirectionClear(ctx, st, current, clearIneligible)
	}
	if !s.supportsDirectionClear(intent.Target.MachineID) {
		if s.machinePhysicallyOffline(ctx, intent.Target.MachineID) {
			return apierr.ErrOffline
		}
		return s.rejectDirectionClear(ctx, st, current, clearUnsupported)
	}
	return s.advanceLogicalSwitch(ctx, st, current, intent)
}

func (s *Service) rejectDirectionClear(ctx context.Context, st logicalSwitchStore, c *db.LogicalConversation, reason string) error {
	cancelled, err := st.CancelConversationSwitch(ctx, c.MachineID, c.SessionID, c.Switch.OperationID, c.Epoch, reason)
	if cancelled {
		s.afterLogicalSwitchCancel(ctx, st, c.MachineID, c.SessionID)
		s.resumeDirectionClearDeliveries(c.MachineID, c.SessionID)
	}
	return err
}

func (s *Service) resumeDirectionClearDeliveries(machine, session string) {
	s.schedule().WakeSchedule()
	s.wakeRelaysFor(machine, session)
}

func (s *Service) prepareDirectionClear(ctx context.Context, st logicalSwitchStore, c *db.LogicalConversation, intent *directionClearIntent) error {
	a, ok := c.Active()
	if !ok || a.ID != c.Switch.SourceSegment || a.MachineID != intent.Target.MachineID {
		return db.ErrConversationEpoch
	}
	var reason string
	switch {
	case !s.supportsDirectionClear(a.MachineID):
		return apierr.ErrOffline
	case s.clearHasInteraction(c.MachineID, c.SessionID, a.MachineID, a.SessionID):
		reason = clearInteractionPending
	case intent.Confirmation != nil:
		var err error
		reason, err = s.interruptDirectionTurn(ctx, st, c, intent.Confirmation)
		if err != nil {
			return err
		}
	}
	if reason != "" {
		err := st.ResolveConversationPreparation(ctx, c.MachineID, c.SessionID, c.Switch.OperationID, "rejected", reason)
		if err == nil {
			s.logicalChanged()
			s.resumeDirectionClearDeliveries(c.MachineID, c.SessionID)
		}
		return err
	}
	// This receipt also lets the existing preparation claim proceed. The new segment's normal node context request
	// supplies current direction state on its first input, without a transcript handoff.
	return st.PutConversationHandoff(ctx, c.MachineID, c.SessionID, c.Switch.OperationID, json.RawMessage(directionClearHandoff))
}

// clearSignedOutNotice tells conversation c, once its clear committed, that it continues on the connection the session
// last ran on because the picked one's new-conversation profile is signed out, and moves a direction pin on that one
// there too. It is dated after the clear floor, so the cleared feed shows it, and a clear that never commits writes none.
func (s *Service) clearSignedOutNotice(ctx context.Context, c *db.LogicalConversation, operation string, intent *directionClearIntent) {
	if a, ok := c.Active(); ok && intent.SignedOut != "" && c.ClearFloorAt != nil {
		s.models().SignedOutPinMoved(ctx, c.SessionID, intent.SignedOut, a.Launcher)
		text := i18n.T(s.lang(ctx), "assistant-conversation_segments.clear_signed_out_notice", i18n.Args{"launcher": intent.SignedOut, "fallback": a.Launcher})
		_, _, _ = s.appendFeedItem(ctx, "clear-signed-out-"+operation, true, c.SessionID, feedNotice, "", noticeBody{Text: text}, c.ClearFloorAt.Add(time.Microsecond))
	}
}

func (s *Service) activateDirectionClear(ctx context.Context, st logicalSwitchStore, c *db.LogicalConversation) error {
	activation, ok := st.(interface {
		ActivateClearedConversationSegment(context.Context, string, string, string, int64, int) error
	})
	a, active := c.Active()
	if !ok || !active {
		return db.ErrConversationEpoch
	}
	end, err := s.logicalSwitchTail(withLiveHistoryRead(ctx), c, a)
	if err != nil {
		return err
	}
	return activation.ActivateClearedConversationSegment(ctx, c.MachineID, c.SessionID, c.Switch.OperationID, c.Epoch, end)
}

func (s *Service) interruptDirectionTurn(ctx context.Context, st logicalSwitchStore, c *db.LogicalConversation, proof *directionClearConfirmation) (string, error) {
	if !time.Now().Before(proof.ExpiresAt) {
		return clearConfirmationExpired, nil
	}
	lease, current, err := s.acquireLogicalLease(ctx, st, c.MachineID, c.SessionID, c.Epoch, db.LeaseControl, "assistant.segment.interrupt", "", false)
	if err != nil {
		return "", err
	}
	defer lease.release()
	if current.Switch == nil || current.Switch.OperationID != c.Switch.OperationID {
		return "", db.ErrConversationEpoch
	}
	a, ok := current.Active()
	if !ok || a.ID != current.Switch.SourceSegment {
		return "", db.ErrConversationEpoch
	}
	data, err := s.logicalPhysical(lease.physical(), a.MachineID, "assistant.segment.interrupt", map[string]any{
		"session_id": a.SessionID, "expected_turn_id": proof.TurnID, "expires_at": proof.ExpiresAt, "segment_epoch": current.Epoch,
	})
	if err != nil {
		var refusal *rpc.Error
		if errors.As(busError(err), &refusal) {
			return clearStoredCode(refusal.Code), nil
		}
		return clearInterruptUnconfirmed, nil
	}
	var reply struct {
		Settled bool                                   `json:"settled"`
		Status  assistantwire.DirectionClearTurnStatus `json:"status"`
	}
	if json.Unmarshal(data, &reply) != nil || !reply.Settled || reply.Status != assistantwire.DirectionClearTurnIdle {
		return clearInterruptUnconfirmed, nil
	}
	return "", nil
}
