// Package uiplacementshttp serves the Manager's placement resource over HTTP.
//
//persona:layer application
package uiplacementshttp

import (
	"context"
	"crypto/rand"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/reqbody"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementsadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	maxOperations      = 64
	maxConfirmedLeaves = 256
	maxRecordBytes     = 256 << 10
)

// Store provides a read of the committed row and an atomic edit, including first write.
type Store interface {
	Setting(context.Context, string, any) (bool, error)
	UpdateSetting(context.Context, string, func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error)
}

type handler struct {
	manager       assistantwire.UIPlacementManagerID
	store         func() Store
	publish       func(context.Context, assistantwire.UIPlacementInvalidation)
	initialPublic func() []assistantwire.UIPlacementBucket
	public        assistantwire.UIPlacementRecommendation
	presentation  assistantwire.UIPlacementRecommendation
}

// Routes binds each exact resource to this Manager and its independently stored owner records.
func Routes(bind func(string, http.HandlerFunc), manager string, store func() Store, publish func(context.Context, assistantwire.UIPlacementInvalidation), initialPublic func() []assistantwire.UIPlacementBucket) {
	h := handler{manager: assistantwire.UIPlacementManagerID(manager), store: store, publish: publish,
		initialPublic: initialPublic, public: publicRecommendation()}
	h.presentation = presentationRecommendation(h.public)
	bind(assistantwire.RouteUIPlacementsGet, h.serve)
	bind(assistantwire.RouteUIPlacementsPatch, h.serve)
	bind(assistantwire.RoutePrivatePlacementsGet, h.serve)
	bind(assistantwire.RoutePrivatePlacementsPatch, h.serve)
}

func (h handler) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !requestrole.Full(r) {
		apierr.Write(w, http.StatusForbidden, requestrole.ErrAnswerOnly)
		return
	}
	owner := assistantwire.UIPlacementOwnerRef{
		HubScope: r.Header.Get(assistantwire.UIPlacementHubHeader), ManagerID: h.manager,
		Kind: assistantwire.UIPlacementOwnerKindHubPublic,
	}
	if id := r.PathValue("id"); id != "" {
		if id != h.manager.String() {
			reject(w, assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeOwnerMismatch})
			return
		}
		owner.Kind = assistantwire.UIPlacementOwnerKindAssistantPrivate
	}
	st := h.store()
	if owner.HubScope == "" || st == nil {
		unavailable(w)
		return
	}
	view := placementView{recommendation: h.public}
	if values, requested := r.URL.Query()["view"]; requested {
		if owner.Kind != assistantwire.UIPlacementOwnerKindHubPublic || len(values) != 1 || values[0] != assistantwire.CapabilityUIPlacementsEntryPresentationV1 {
			reject(w, assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeInvalidOperation})
			return
		}
		view = placementView{recommendation: h.presentation, unified: true}
	} else if owner.Kind == assistantwire.UIPlacementOwnerKindAssistantPrivate {
		var err error
		view.recommendation, err = privateRecommendation(r.Context(), st)
		if err != nil {
			unavailable(w)
			return
		}
	}
	if r.Method == http.MethodPatch {
		h.patch(w, r, st, owner, view)
	} else {
		h.get(w, r, st, owner, view)
	}
}

type placementView struct {
	recommendation assistantwire.UIPlacementRecommendation
	unified        bool
}

func (view placementView) record(raw json.RawMessage) uiplacementsadapt.Record {
	return uiplacementsadapt.Record{Stored: raw, EntryPresentation: view.unified}
}

// A Manager can be rebound to another Hub. A previously accepted layout belongs to its original complete owner.
func settingKey(owner assistantwire.UIPlacementOwnerRef) string {
	return strings.Join([]string{"ui_placements", string(owner.Kind), owner.HubScope, owner.ManagerID.String()}, "/")
}

func (h handler) get(w http.ResponseWriter, r *http.Request, st Store, owner assistantwire.UIPlacementOwnerRef, view placementView) {
	ctx, key := r.Context(), settingKey(owner)
	var stored json.RawMessage
	found, err := st.Setting(ctx, key, &stored)
	if err == nil && !found {
		stored, err = st.UpdateSetting(ctx, key, func(current json.RawMessage) (json.RawMessage, error) {
			if len(current) != 0 {
				return nil, nil
			}
			baseline := view.recommendation.Baseline
			if owner.Kind == assistantwire.UIPlacementOwnerKindHubPublic {
				baseline = h.public.Baseline
				if h.initialPublic != nil {
					baseline = h.initialPublic()
				}
			}
			row, err := uiplacementsadapt.Initialize(uiplacementsadapt.Record{}, owner, newRevision(), baseline)
			if len(row.Stored) > maxRecordBytes {
				return nil, errRecordTooLarge
			}
			return row.Stored, err
		})
	}
	if err != nil {
		unavailable(w)
		return
	}
	state, err := uiplacementsadapt.Read(view.record(stored), view.recommendation)
	if err != nil || state.Layout.Owner != owner {
		unavailable(w)
		return
	}
	apierr.WriteJSON(w, state)
}

var errRecordTooLarge = errors.New("placement setting exceeds its size limit")

func (h handler) patch(w http.ResponseWriter, r *http.Request, st Store, owner assistantwire.UIPlacementOwnerRef, view placementView) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, assistantwire.UIPlacementBodyMax))
	if err != nil {
		reqbody.WriteErr(w, err, err)
		return
	}
	var req assistantwire.UIPlacementPatch
	if err := jsonv2.Unmarshal(body, &req); err != nil {
		reject(w, assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeInvalidOperation})
		return
	}
	var result uiplacementsadapt.Record
	_, err = st.UpdateSetting(r.Context(), settingKey(owner), func(current json.RawMessage) (json.RawMessage, error) {
		switch {
		case req.Owner != owner:
			result.Rejection = &assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeOwnerMismatch}
		case !validBatchSize(req.Operations):
			result.Rejection = &assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeInvalidOperation}
		case len(current) == 0:
			result.Rejection = &assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeRevisionConflict, Reread: true}
		default:
			update, err := uiplacementsadapt.Patch(view.record(current), view.recommendation, req, newRevision())
			if err != nil {
				return nil, err
			}
			if len(update.Stored) > maxRecordBytes {
				return nil, errRecordTooLarge
			}
			result = update
		}
		return result.Stored, nil
	})
	switch {
	case errors.Is(err, errRecordTooLarge):
		apierr.WriteCode(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge, errors.New(http.StatusText(http.StatusRequestEntityTooLarge)))
	case err != nil:
		unavailable(w)
	case result.Rejection != nil:
		reject(w, *result.Rejection)
	default:
		notify(r.Context(), h.publish, assistantwire.UIPlacementInvalidation{
			Owner: owner, Revision: result.Receipt.Layout.Revision, Scopes: changedScopes(req.Operations),
		})
		apierr.WriteJSON(w, result.Receipt)
	}
}

func notify(ctx context.Context, publish func(context.Context, assistantwire.UIPlacementInvalidation), event assistantwire.UIPlacementInvalidation) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	publish(ctx, event)
}

func validBatchSize(operations []assistantwire.UIPlacementOp) bool {
	if len(operations) == 0 || len(operations) > maxOperations {
		return false
	}
	var confirmed int
	for _, op := range operations {
		confirmed += len(op.Confirmed)
	}
	return confirmed <= maxConfirmedLeaves
}

func changedScopes(operations []assistantwire.UIPlacementOp) []assistantwire.UIPlacementScope {
	var scopes []assistantwire.UIPlacementScope
	add := func(scope assistantwire.UIPlacementScope) {
		if !slices.Contains(scopes, scope) {
			scopes = append(scopes, scope)
		}
	}
	for _, op := range operations {
		if op.Op == assistantwire.UIPlacementOpAdoptRecommendation {
			for _, confirmed := range op.Confirmed {
				add(confirmed.Target.Scope)
			}
		} else {
			add(op.Target.Scope)
		}
	}
	return scopes
}

func newRevision() assistantwire.UIPlacementRevision {
	return assistantwire.UIPlacementRevision(rand.Text())
}

func reject(w http.ResponseWriter, rejection assistantwire.UIPlacementRejection) {
	status := http.StatusBadRequest
	switch {
	case rejection.Reread:
		status = http.StatusConflict
	case rejection.Code == assistantwire.UIPlacementRejectCodeOwnerMismatch:
		status = http.StatusForbidden
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	apierr.WriteJSON(w, rejection)
}

func unavailable(w http.ResponseWriter) {
	apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeUIPlacementsUnavailable, errors.New(http.StatusText(http.StatusServiceUnavailable)))
}
