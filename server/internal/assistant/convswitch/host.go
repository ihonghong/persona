// Package convswitch is the assistant's conversation switch book (docs/assistant/assistant.md "Logical assistant
// conversations", #14222): conversations_switch and POST /api/v1/assistant/conversation-switches, the durable batches
// of logical switches they plan, run, restore and report, and the loop that moves a queued item on once its
// conversation's turn ends. It moved out of the root package as one component (docs/server/architecture.md "The
// assistant root package"): it reaches the rest of the assistant only through its Host, and the root reaches it only
// through its exported methods. The logical switch each item runs, and the root's own automatic batches (the
// usage-limit fallback, the cross-machine failover), stay in the root, and the idle fresh_segment rotation is
// internal/assistant/autofresh; a file or function a comment here names without a package is the root's unless this
// package declares it.
//
//persona:layer application
package convswitch

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ConversationSwitch owns one conversation, including its execution, input queue and operation receipts.
// The book journals an operation before Apply and observes that same operation after a restart.
type ConversationSwitch interface {
	Inspect(context.Context, OperationKey, proto.Session) (SwitchSnapshot, error)
	Apply(context.Context, ConditionalSwitch) (Receipt, error)
	Observe(context.Context, OperationKey) (Receipt, error)
	CancelBeforeActivation(context.Context, OperationKey, string) (Receipt, error)
	AcceptIdle(context.Context, OperationKey) (Receipt, error)
}

// SwitchModels supplies declarations and policy for planning. Only the conversation can change a pick.
type SwitchModels interface {
	ExecDecl(context.Context) models.ExecDecl
	SameExecutionNow(context.Context, models.ConversationExecution, models.ConversationExecution) bool
	ChatTargetExecution(context.Context, assistantwire.ChatModelSwitchReq, models.ConversationExecution) (models.ConversationExecution, []proto.ExecutionSpec, error)
	LimitFallbackStillAllowed(context.Context, models.ConversationExecution, models.ConversationExecution, proto.Session) (allowed, known bool)
}

// RotationPolicy checks a queued rotation and records only committed results.
type RotationPolicy interface {
	Valid(context.Context, ConversationSwitchState, ConversationSwitchItem, ConversationSwitchAutoFresh) bool
	Committed(ConversationSwitchBatch)
}

// Host is what the switch book takes from the rest of the assistant: the platform's base and routes, and what it asks
// of the other parts, each the root Service's member it names (docs/server/architecture.md "The assistant root
// package"). The root's convswitch_wire.go implements it.
type Host interface {
	platform.Base
	platform.Routes
	AutoFresh() RotationPolicy

	// AccessibleConversationOnMachine checks caller access, searching configured machines when none is named.
	AccessibleConversationOnMachine(ctx context.Context, machine string, self string, id string) (proto.Session, error)
	// ConversationSwitch is unavailable when the store does not support logical conversations.
	ConversationSwitch() ConversationSwitch
	// ConfirmOutbound is Service.confirmOutbound: the owner's confirmation of the tool's batch on the phone (1 uses).
	ConfirmOutbound(ctx context.Context, machine string, self string, tool string, text string, summary string, input json.RawMessage) (bool, string, error)
	// ConversationSwitchBlocked is Service.conversationSwitchBlocked: work other than the active turn
	// prevents a switch.
	ConversationSwitchBlocked(machine string, id string, row proto.Session, fresh bool) bool
	// DirectionMachine is Service.directionMachineNow: the computer hosting conversation id, by the settings as they
	// are (1 uses).
	DirectionMachine(ctx context.Context, id string) string
	// LimitFallbackStatus holds busy quota switches before a live or resume pick can commit.
	LimitFallbackStatus(context.Context, ConversationSwitchItem, proto.Session, ConversationSwitchFallback) (valid, held bool)
	// HistoryWake is Service.historyWake: the history loop looks again (3 uses).
	HistoryWake()
	// KnownSpace is Service.knownSpace: the conversation space of the tool's caller (1 uses).
	KnownSpace(ctx context.Context, self string) (string, error)
	// LimitRestoreNodeOffline is Service.limitRestoreNodeOffline: the machine is a registered node that cannot be
	// reached now, so an automatic return waits for it (1 uses).
	LimitRestoreNodeOffline(ctx context.Context, machine string) bool
	// LinkDown says whether err is the hub saying the machine is offline or its node link closed: an automatic
	// return that could not start then is tried again on a later pass (1 uses).
	LinkDown(err error) bool
	// LogicalChanged is Service.logicalChanged: the logical conversations' index is read again (3 uses).
	LogicalChanged()
	// MachineID is the assistant's own machine (its settings' MachineID), where a switch looks for a conversation no
	// machine was named for (2 uses).
	MachineID(ctx context.Context) string
	Models() SwitchModels
	// Refusal is logicalRefusal: the logical switch's refusal with code, which the apps and tools read as the
	// switch's own (2 uses).
	Refusal(ctx context.Context, code string) error
}

// Policy settles automatic batches on a private snapshot after the session steps.
// It reports whether it changed the snapshot.
type Policy func(context.Context, *ConversationSwitchState, time.Time) bool

// Component coordinates batch progress and schedules background checks.
type Component struct {
	host                 Host
	policies             []Policy
	conversationSwitches conversationSwitchBook
}

// New runs policies in order on each working copy.
func New(h Host, policies ...Policy) *Component { return &Component{host: h, policies: policies} }
