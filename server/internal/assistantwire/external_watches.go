package assistantwire

import "time"

const (
	ExternalWatchesPath        = "/api/v1/assistant/watches"
	ExternalWatchesListRoute   = "GET " + ExternalWatchesPath
	ExternalWatchesPauseRoute  = "POST " + ExternalWatchesPath + "/{id}/pause"
	ExternalWatchesResumeRoute = "POST " + ExternalWatchesPath + "/{id}/resume"
	ExternalWatchesDeleteRoute = "DELETE " + ExternalWatchesPath + "/{id}"
)

func init() {
	Routes = append(Routes,
		ExternalWatchesListRoute,
		ExternalWatchesPauseRoute,
		ExternalWatchesResumeRoute,
		ExternalWatchesDeleteRoute,
	)
}

// ExternalWatchesEventType names the WebSocket event telling clients to reload the assistant's watches.
type ExternalWatchesEventType string

// EventExternalWatchesChanged is broadcast over ws.broadcast whenever a watch rule is created,
// paused, resumed, deleted, or matched.
const EventExternalWatchesChanged ExternalWatchesEventType = "assistant_watches"

// ExternalWatchesChangedEvent tells full-access clients that the assistant's watches changed.
type ExternalWatchesChangedEvent struct {
	Type ExternalWatchesEventType `json:"type"`
}

// ExternalWatchCounts summarizes the watches in the response's manager/space scope across all statuses.
type ExternalWatchCounts struct {
	Active    int `json:"active"`
	Paused    int `json:"paused"`
	Completed int `json:"completed"`
	Total     int `json:"total"`
}

// ExternalWatchView is the plain-language representation of a watch rule returned by
// /api/v1/assistant/watches for everyday app UIs without exposing raw external_ref,
// pre_filter, binding IDs, or opaque provider identifiers.
type ExternalWatchView struct {
	ID              ExternalWatchID     `json:"id"`
	Title           string              `json:"title"`
	Source          ExternalProvider    `json:"source"`
	SourceLabel     string              `json:"source_label"`
	SourceDetail    string              `json:"source_detail,omitempty"`
	Senders         []string            `json:"senders,omitempty"`
	Keywords        []string            `json:"keywords,omitempty"`
	Mentions        []string            `json:"mentions,omitempty"`
	Kinds           []string            `json:"kinds,omitempty"`
	MatchSummary    string              `json:"match_summary"`
	OnMatch         ExternalWatchAction `json:"on_match"`
	OnMatchLabel    string              `json:"on_match_label"`
	Instruction     string              `json:"instruction,omitempty"`
	AckText         string              `json:"ack_text,omitempty"`
	OneShot         bool                `json:"one_shot"`
	LifecycleLabel  string              `json:"lifecycle_label"`
	Status          ExternalWatchStatus `json:"status"`
	StatusLabel     string              `json:"status_label"`
	TriggerCount    int                 `json:"trigger_count"`
	LastTriggeredAt time.Time           `json:"last_triggered_at,omitzero"`
	CreatedAt       time.Time           `json:"created_at"`
	UpdatedAt       time.Time           `json:"updated_at"`
	Space           string              `json:"space,omitempty"`
	SpaceLabel      string              `json:"space_label,omitempty"`
}

// ExternalWatchListResponse answers GET /api/v1/assistant/watches.
type ExternalWatchListResponse struct {
	Watches []ExternalWatchView `json:"watches"`
	Counts  ExternalWatchCounts `json:"counts"`
}

// ExternalWatchResponse answers POST /api/v1/assistant/watches/{id}/pause and /resume.
type ExternalWatchResponse struct {
	Watch ExternalWatchView `json:"watch"`
}
