// Package orcawire holds the typed JSON wire shapes the Orca terminal-host bridge and the node exchange across the
// seam: the runtime.sessions row and its capabilities, and the refusal data a host local attaches. The application
// package orcahost keeps the protocol behavior; these records are the contract both sides decode.
//
//persona:layer contract
package orcawire

import "time"

// SessionID is a Persona session id on the wire.
type SessionID string

// SpaceID is a worktree/space id on the wire.
type SpaceID string

// SessionCaps are a session row's capabilities object. Open chats carry only rewind (and, for another provider,
// permission_modes); a chat closed in Orca carries the three explicit false flags the book row lists. Modes/Model are
// pointers so a nil field is absent while an explicit false is still written.
type SessionCaps struct {
	Model           *bool    `json:"model,omitempty"`
	Modes           *bool    `json:"modes,omitempty"`
	PermissionModes []string `json:"permission_modes,omitempty"`
	Rewind          bool     `json:"rewind"`
}

// SessionRow is one runtime.sessions row the bridge pushes. Its JSON tags and presence match the historical untyped
// map row exactly; the node decodes it into proto.Session plus its own extras.
type SessionRow struct {
	Agent            string       `json:"agent"`
	AgentLabel       string       `json:"agent_label,omitempty"`
	BypassAvailable  bool         `json:"bypass_available,omitempty"`
	Capabilities     *SessionCaps `json:"capabilities,omitempty"`
	CodexThread      string       `json:"codex_thread,omitempty"`
	Cwd              string       `json:"cwd"`
	Effort           string       `json:"effort,omitempty"`
	Efforts          []string     `json:"efforts,omitempty"`
	Launcher         string       `json:"launcher,omitempty"`
	LastText         string       `json:"last_text,omitempty"`
	Model            string       `json:"model,omitempty"`
	ParentSpaceID    SpaceID      `json:"parent_space_id,omitempty"`
	PermissionMode   string       `json:"permission_mode,omitempty"`
	Rev              int64        `json:"rev"`
	SessionID        SessionID    `json:"session_id"`
	SpaceID          SpaceID      `json:"space_id"`
	SpaceName        string       `json:"space_name"`
	StartedByPersona bool         `json:"started_by_persona,omitempty"`
	Status           string       `json:"status"`
	Title            string       `json:"title"`
	Transcript       string       `json:"transcript,omitempty"`
	UpdatedAt        time.Time    `json:"updated_at"`
}

// RefusalData is the structured data attached to a host Local.Refusal. The node's refusal constructor stamps the
// delivery state; the bridge passes nil for the terminal/worktree refusals it owns.
type RefusalData struct {
	Delivered string `json:"delivered,omitempty"`
}

// BookEntry is one structured chat the Orca bridge listed, persisted in the node's private chat book and projected
// into a closed SessionRow once Orca no longer lists it.
type BookEntry struct {
	Orca     string `json:"orca"`
	Persona  string `json:"persona"`
	Agent    string `json:"agent"`
	Provider string `json:"provider,omitempty"`
	Cwd      string `json:"cwd,omitempty"`
	Space    string `json:"space,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Parent   string `json:"parent,omitempty"`
	Title    string `json:"title,omitempty"`
	// Updated is the chat's last change (epoch ms), Seen when the bridge last saw it open in Orca.
	Updated int64 `json:"updated,omitempty"`
	Seen    int64 `json:"seen"`
}

// EngineMissingData is the rpc.Error.Data of an engine_missing refusal: the engine id, the machine-facing reason and
// Orca's own detail.
type EngineMissingData struct {
	Engine    string `json:"engine"`
	Reason    string `json:"reason"`
	Detail    string `json:"detail,omitempty"`
	Delivered string `json:"delivered,omitempty"`
}

// TerminalChangedData is the rpc.Error.Data of an agent_busy refusal whose terminal changed or is in use.
type TerminalChangedData struct {
	Reason    string `json:"reason"`
	Delivered string `json:"delivered"`
}

// TaskSpaceCloseResult is the result of retiring a task's Orca terminals: whether at least one stopped terminal was
// closed. Its JSON is the historical {"closed": bool} map.
type TaskSpaceCloseResult struct {
	Closed bool `json:"closed"`
}
