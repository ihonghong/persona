package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func init() { Routes = append(Routes, "POST /api/v1/assistant/conversations/{id}/clear") }

type DirectionClearOperationID string
type SegmentTurnID string

type SegmentTurnRefusal string

const (
	SegmentTurnChanged      SegmentTurnRefusal = "segment_turn_changed"
	SegmentTurnUnverified   SegmentTurnRefusal = "segment_turn_unverified"
	SegmentConfirmExpired   SegmentTurnRefusal = "segment_confirmation_expired"
	SegmentInteraction      SegmentTurnRefusal = "segment_interaction_pending"
	SegmentBackground       SegmentTurnRefusal = "segment_background_work"
	SegmentBusy             SegmentTurnRefusal = CodeConversationBusy
	SegmentInterruptUnknown SegmentTurnRefusal = "segment_interrupt_unconfirmed"
)

// DirectionClearRequest identifies one attempt at clearing a direction's conversation.
type DirectionClearRequest struct {
	MachineID         wireids.MachineID         `json:"machine_id"`
	OperationID       DirectionClearOperationID `json:"operation_id"`
	ExpectedEpoch     int64                     `json:"expected_epoch"`
	ConfirmationToken string                    `json:"confirmation_token,omitempty"`
}

// DirectionClearTurnStatus is the Node's observed physical session status.
type DirectionClearTurnStatus string

const (
	DirectionClearTurnIdle        DirectionClearTurnStatus = proto.StatusIdle
	DirectionClearTurnWorking     DirectionClearTurnStatus = proto.StatusWorking
	DirectionClearTurnBlocked     DirectionClearTurnStatus = proto.StatusBlocked
	DirectionClearTurnDone        DirectionClearTurnStatus = proto.StatusDone
	DirectionClearTurnInterrupted DirectionClearTurnStatus = proto.StatusInterrupted
	DirectionClearTurnOffline     DirectionClearTurnStatus = proto.StatusOffline
	DirectionClearTurnUnknown     DirectionClearTurnStatus = proto.StatusUnknown
)

// Valid reports whether the Node reported a recognized session status.
func (s DirectionClearTurnStatus) Valid() bool {
	switch s {
	case DirectionClearTurnIdle, DirectionClearTurnWorking, DirectionClearTurnBlocked, DirectionClearTurnDone,
		DirectionClearTurnInterrupted, DirectionClearTurnOffline, DirectionClearTurnUnknown:
		return true
	default:
		return false
	}
}

// DirectionClearPhase is the durable switch lifecycle exposed by the clear receipt.
type DirectionClearPhase string

const (
	DirectionClearPreparing DirectionClearPhase = "preparing"
	DirectionClearPrepared  DirectionClearPhase = "prepared"
	DirectionClearActive    DirectionClearPhase = "active"
	DirectionClearAccepted  DirectionClearPhase = "accepted"
	DirectionClearRejected  DirectionClearPhase = "rejected"
	DirectionClearInDoubt   DirectionClearPhase = "in_doubt"
	DirectionClearUnknown   DirectionClearPhase = "unknown"
)

// Valid reports whether the phase is part of the known switch lifecycle.
func (p DirectionClearPhase) Valid() bool {
	switch p {
	case DirectionClearPreparing, DirectionClearPrepared, DirectionClearActive, DirectionClearAccepted, DirectionClearRejected, DirectionClearInDoubt:
		return true
	default:
		return false
	}
}

// DirectionClearTurn is the current state reported by the node.
type DirectionClearTurn struct {
	Status    DirectionClearTurnStatus `json:"status"`
	TurnID    SegmentTurnID            `json:"turn_id,omitempty"`
	ExpiresAt time.Time                `json:"expires_at,omitzero"`
	Reason    SegmentTurnRefusal       `json:"reason,omitempty"`
}

// DirectionClearResponse is the operation receipt or a refusal with current state.
type DirectionClearResponse struct {
	OperationID       DirectionClearOperationID `json:"operation_id"`
	Epoch             int64                     `json:"epoch,omitempty"`
	Phase             DirectionClearPhase       `json:"phase,omitempty"`
	Code              string                    `json:"code,omitempty"`
	Message           string                    `json:"message,omitempty"`
	State             *DirectionClearTurn       `json:"state,omitempty"`
	ConfirmationToken string                    `json:"confirmation_token,omitempty"`
	History           string                    `json:"history,omitempty"`
	ClearFloorAt      time.Time                 `json:"clear_floor_at,omitzero"`
	ClearFloorSeq     *int                      `json:"clear_floor_seq,omitempty"`
	// Launcher is the connection a refusal is about: the one whose new-conversation profile is signed out
	// (segment_clear_not_logged_in).
	Launcher string `json:"launcher,omitempty"`
}
