package orca

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// deliveredNone is the delivery state every terminal/bridge refusal carries until a delivery layer says otherwise. It
// mirrors sessionexec.DeliveredNone without dragging the session-execution package into this domain.
const deliveredNone = "none"

// TerminalChangedData and EngineMissingData are the typed rpc.Error.Data shapes; they live in the orcawire contract
// package so the application package declares no exported-field record.
type (
	TerminalChangedData  = orcawire.TerminalChangedData
	EngineMissingData    = orcawire.EngineMissingData
	TaskSpaceCloseResult = orcawire.TaskSpaceCloseResult
)

// CodedError builds a rpc.Error with typed JSON data.
func CodedError(code, message string, data any) error {
	raw, _ := json.Marshal(data)
	return &rpc.Error{Code: code, Message: message, Data: raw}
}

// TerminalChangedRefusal refuses a close of a stopped Agent whose terminal changed or is in use (Orca's or herdr's,
// close_after_exit.go): agent_busy, which the hub words by its reason (apierr's reasonKeys, #17057); the words here
// stay English, as they were for a hub that does not.
func TerminalChangedRefusal() error {
	return CodedError("agent_busy", i18n.T(i18n.En, "rpc-errors.agent_busy_terminal_changed"),
		TerminalChangedData{Reason: "terminal_changed", Delivered: deliveredNone})
}

// Engine missing reasons (engine_missing's data reason, the hub's rpc-errors.engine_<reason>): Orca's and, since
// #17057, any engine's.
const (
	EngineNotRunning        = "not_running"
	EngineNotInstalled      = "not_installed"
	EngineIncompatible      = "incompatible"
	EngineUnavailable       = "unavailable"
	EngineStartFailed       = "start_failed"
	EngineResumeUnavailable = "resume_unavailable"
	EngineNotEnabled        = "not_enabled"
	EngineNone              = "none"
)

// EngineMissingCode is the engine_missing RPC code.
const EngineMissingCode = "engine_missing"

// EngineMissingReason decides the machine-facing reason for an Orca start failure: incompatible first, then not
// installed when Orca is absent, else not running. installed is the Orca install probe.
func EngineMissingReason(err error, installed bool) string {
	reason := EngineNotRunning
	if orcaIncompatible(err) {
		reason = EngineIncompatible
	} else if !installed {
		reason = EngineNotInstalled
	}
	return reason
}

// EngineMissingError builds the engine_missing refusal naming Orca and what to do on the computer (open it, install
// it, update it), not herdr's words (#17037). The message is the default language's; the hub words it in the
// reader's by its data (engine, reason: apierr's engine_missing). Orca's own error is the detail.
func EngineMissingError(err error, reason string) error {
	name := proto.EngineNames[proto.EngineOrca]
	data := EngineMissingData{Engine: proto.EngineOrca, Reason: reason, Detail: err.Error(), Delivered: deliveredNone}
	return CodedError(EngineMissingCode, i18n.T(i18n.Default, "rpc-errors.engine_"+reason, i18n.Args{"engine": name}), data)
}
