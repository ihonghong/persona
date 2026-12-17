package uiplacementshttp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementsadapt"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

// Setting uses the public owner's presentation view for persona_settings.
type Setting struct {
	manager w.UIPlacementManagerID
	hello   func(context.Context) w.Hello
	store   func() Store
	publish func(context.Context, w.UIPlacementInvalidation)
}

// NewSetting binds the same store and publisher as Routes. Discovery does no IO.
func NewSetting(manager string, hello func(context.Context) w.Hello, store func() Store, publish func(context.Context, w.UIPlacementInvalidation)) Setting {
	return Setting{w.UIPlacementManagerID(manager), hello, store, publish}
}

var errLayoutChanged = errors.New("Interface Layout changed. Get the current layout and try again")

func (s Setting) read(ctx context.Context) (w.UIPlacementState, json.RawMessage, error) {
	owner, st := s.hello(ctx).UIPlacementsOwner, s.store()
	if owner.Kind != w.UIPlacementOwnerKindHubPublic || owner.HubScope == "" || owner.ManagerID != s.manager || st == nil {
		return w.UIPlacementState{}, nil, errors.New("shared Interface Layout is unavailable on this manager")
	}
	var raw json.RawMessage
	found, err := st.Setting(ctx, settingKey(owner), &raw)
	if err != nil {
		return w.UIPlacementState{}, nil, err
	}
	if !found {
		// Preview the same initial state as the apps without committing a row before approval.
		initial, err := uiplacementsadapt.Initialize(uiplacementsadapt.Record{}, owner, "initial", UpgradeBaseline())
		if err != nil {
			return w.UIPlacementState{}, nil, err
		}
		raw = initial.Stored
	}
	state, err := readPresentation(raw)
	if err == nil && state.Layout.Owner != owner {
		err = errLayoutChanged
	}
	return state, raw, err
}

func readPresentation(raw json.RawMessage) (w.UIPlacementState, error) {
	return uiplacementsadapt.Read(uiplacementsadapt.Record{Stored: raw, EntryPresentation: true}, presentationRecommendation(publicRecommendation()))
}

// A restore may remove a newly adopted binding. Only the exact previous row can
// do this. Bind its bytes and a fresh nonce to the committed opaque revision.
type undoLayout struct {
	Nonce    w.UIPlacementRevision `json:"nonce"`
	Scopes   []w.UIPlacementScope  `json:"scopes"`
	Previous []byte                `json:"previous"`
}

func (u undoLayout) revision() w.UIPlacementRevision {
	raw, _ := json.Marshal(u)
	return w.UIPlacementRevision(fmt.Sprintf("%x", sha256.Sum256(raw)))
}

type proposal struct {
	setting Setting
	owner   w.UIPlacementOwnerRef
	base    w.UIPlacementRevision
	next    w.UIPlacementRevision
	stored  json.RawMessage
	undo    undoLayout
	scopes  []w.UIPlacementScope
	changes []layoutDiff
	digest  string
}

// Prepare validates the entire edit in memory. A nil proposal means no visible change.
func (s Setting) Prepare(ctx context.Context, action string, value json.RawMessage) (*proposal, error) {
	state, raw, err := s.read(ctx)
	if err != nil {
		return nil, err
	}
	ops, restore, err := operations(state, action, value)
	if err != nil || len(ops) == 0 && restore == nil {
		return nil, err
	}
	p := &proposal{setting: s, owner: state.Layout.Owner, base: state.Layout.Revision, undo: undoLayout{Nonce: newRevision(), Previous: raw}}
	if restore != nil {
		p.scopes = restore.Scopes
	} else {
		p.scopes = changedScopes(ops)
	}
	p.undo.Scopes = p.scopes
	p.next = p.undo.revision()
	if restore != nil {
		if restore.revision() != p.base {
			return nil, errLayoutChanged
		}
		var row map[string]json.RawMessage
		if err := json.Unmarshal(restore.Previous, &row); err != nil {
			return nil, err
		}
		row["revision"], _ = json.Marshal(p.next)
		p.stored, err = json.Marshal(row)
	} else {
		req := w.UIPlacementPatch{Owner: p.owner, Revision: p.base, Operations: ops}
		result, err := uiplacementsadapt.Patch(uiplacementsadapt.Record{Stored: raw, EntryPresentation: true}, state.Recommendation, req, p.next)
		if err != nil {
			return nil, err
		}
		if result.Rejection != nil {
			return nil, fmt.Errorf("layout edit rejected (%s). Check the entry choices and order with get", result.Rejection.Code)
		}
		p.stored = result.Stored
	}
	if err != nil {
		return nil, err
	}
	if len(p.stored) > maxRecordBytes {
		return nil, errRecordTooLarge
	}
	after, err := readPresentation(p.stored)
	if err != nil {
		return nil, err
	}
	if after.Layout.Owner != p.owner {
		return nil, errLayoutChanged
	}
	p.changes = diffLayouts(state.Effective, after.Effective, p.scopes)
	if len(p.changes) == 0 {
		return nil, nil
	}
	// Approval replay must compare the complete proposal without its fresh revision.
	after.Layout.Revision = p.base
	b, _ := json.Marshal(after.Layout)
	p.digest = fmt.Sprintf("%x", sha256.Sum256(b))
	return p, nil
}

// Digest identifies the exact proposed state for durable and batch approvals.
func (p *proposal) Digest() string { return p.digest }

// Audit captures changed values and a single-use restore call for reversible settings history.
func (p *proposal) Audit() (json.RawMessage, json.RawMessage, json.RawMessage) {
	before, after := make([]any, 0, len(p.changes)), make([]any, 0, len(p.changes))
	for _, d := range p.changes {
		before = append(before, d.before)
		after = append(after, d.after)
	}
	a, _ := json.Marshal(before)
	b, _ := json.Marshal(after)
	undo, _ := json.Marshal(map[string]any{"action": "set", "key": "appearance.ui_placements", "value": map[string]any{"restore": p.undo}})
	return a, b, undo
}

// Restore replays only the previous version recorded by an autonomous edit.
func (s Setting) Restore(ctx context.Context, args json.RawMessage) (string, error) {
	var call struct {
		Value struct {
			Restore *undoLayout `json:"restore"`
		} `json:"value"`
	}
	if json.Unmarshal(args, &call) != nil || call.Value.Restore == nil {
		return "", errLayoutChanged
	}
	raw, _ := json.Marshal(call.Value)
	p, err := s.Prepare(ctx, "set", raw)
	if err != nil {
		return "", err
	}
	if p == nil {
		return "", errLayoutChanged
	}
	return p.Apply(ctx)
}

// Apply compares the approved revision under the same row lock as HTTP edits.
func (p *proposal) Apply(ctx context.Context) (string, error) {
	st := p.setting.store()
	if st == nil || p.setting.hello(ctx).UIPlacementsOwner != p.owner {
		return "", errLayoutChanged
	}
	_, err := st.UpdateSetting(ctx, settingKey(p.owner), func(current json.RawMessage) (json.RawMessage, error) {
		if len(current) == 0 && p.base == "initial" || slices.Equal(current, p.undo.Previous) {
			return p.stored, nil
		}
		return nil, errLayoutChanged
	})
	if err != nil {
		return "", err
	}
	notify(ctx, p.setting.publish, w.UIPlacementInvalidation{Owner: p.owner, Revision: p.next, Scopes: p.scopes})
	return "Interface Layout saved.", nil
}
