package convswitch

import (
	"context"
	"encoding/json"
	"io"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// SegmentsKey controls admission of new switches. Existing segments keep routing.
const SegmentsKey = "assistant.segments"

// SegmentsEnabled reports whether this manager accepts new segment switches.
func (c *Component) SegmentsEnabled(ctx context.Context) bool {
	if c.host.Store() == nil {
		return false
	}
	var v struct {
		Enabled *bool `json:"enabled"`
	}
	_, err := c.host.Store().Setting(ctx, SegmentsKey, &v)
	return err == nil && (v.Enabled == nil || *v.Enabled)
}

// LogicalRoutes registers segment settings, explicit switches and operation receipts.
func (c *Component) LogicalRoutes(begin func(context.Context, string, string, LogicalSwitchRequest) (*Receipt, error)) {
	c.host.Handle("GET /api/v1/assistant/segments", func(w http.ResponseWriter, r *http.Request) {
		apierr.WriteJSON(w, map[string]any{"enabled": c.SegmentsEnabled(r.Context()), "feature": "assistant_segments", "routing": true})
	})
	c.host.Handle("PUT /api/v1/assistant/segments", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, 403, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		var p struct {
			Enabled bool `json:"enabled"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&p); err != nil {
			apierr.Write(w, 400, err)
			return
		}
		if c.host.Store() == nil {
			apierr.Call(w, c.host.Refusal(r.Context(), "unavailable"))
			return
		}
		if err := c.host.Store().PutSetting(r.Context(), SegmentsKey, p); err != nil {
			apierr.Call(w, err)
			return
		}
		apierr.WriteJSON(w, p)
	})
	start := func(w http.ResponseWriter, r *http.Request, machine string, request LogicalSwitchRequest) {
		op, err := begin(r.Context(), machine, r.PathValue("id"), request)
		if err != nil {
			apierr.Call(w, err)
			return
		}
		apierr.WriteJSON(w, struct {
			OperationID string `json:"operation_id"`
			Phase       string `json:"phase"`
			Epoch       int64  `json:"epoch,omitempty"`
		}{op.id, op.phase, op.epoch})
	}
	c.host.Handle("POST /api/v1/assistant/conversations/{id}/new-segment", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		// The manager alone resolves the current execution, including a segment on another computer.
		var body assistantwire.NewSegmentRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		dec.DisallowUnknownFields()
		if dec.Decode(&body) != nil || dec.Decode(new(any)) != io.EOF || !body.Carry.Valid() {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-conversation_segments.unavailable"))
			return
		}
		start(w, r, string(body.MachineID), LogicalSwitchRequest{
			OperationID: string(body.OperationID), ExpectedEpoch: body.ExpectedEpoch, FreshSegment: true, Carry: body.Carry,
		})
	})
	c.host.Handle("POST /api/v1/assistant/conversations/{id}/switch", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, 403, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		var p struct {
			LogicalSwitchRequest
			SourceMachine string `json:"source_machine_id"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&p); err != nil {
			apierr.Write(w, 400, err)
			return
		}
		if p.AutoFreshSegment {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-conversation_segments.internal_auto_fresh_segment",
				i18n.Args{"field": "auto_fresh_segment"}))
			return
		}
		p.AllowOfflineSource, p.MachineFallback, p.FollowsDefault = false, nil, false
		if p.Carry != assistantwire.SegmentCarryUnset {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-conversation_segments.unavailable"))
			return
		}
		start(w, r, p.SourceMachine, p.LogicalSwitchRequest)
	})
	c.host.Handle("GET /api/v1/assistant/conversations/{id}/switch/{operation}", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, 403, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		switches := c.host.ConversationSwitch()
		if switches == nil {
			apierr.Call(w, c.host.Refusal(r.Context(), "unavailable"))
			return
		}
		k := OperationKey{ref: assistantwire.SessionRef{MachineID: r.URL.Query().Get("machine_id"), SessionID: r.PathValue("id")}, id: r.PathValue("operation"), public: true}
		op, err := switches.Observe(r.Context(), k)
		if err != nil {
			apierr.Call(w, err)
			return
		}
		if op.phase == "" {
			http.NotFound(w, r)
			return
		}
		apierr.WriteJSON(w, struct {
			OperationID   string                `json:"operation_id"`
			Phase         string                `json:"phase"`
			ExpectedEpoch int64                 `json:"expected_epoch"`
			Error         string                `json:"error"`
			BlockedInput  *db.ConversationInput `json:"blocked_input"`
		}{op.id, op.phase, op.epoch, op.reason, op.blocked})
	})
}
