package uiplacementshttp

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"slices"

	w "github.com/nwverse/persona/server/internal/assistantwire"
)

func operations(state w.UIPlacementState, action string, raw json.RawMessage) ([]w.UIPlacementOp, *undoLayout, error) {
	defaults, err := recommended(state)
	if err != nil {
		return nil, nil, err
	}
	offered := indexBuckets(defaults)
	if action == "reset" {
		ops, err := resetOperations(state, offered, raw)
		return ops, nil, err
	}
	var in struct {
		Operations []jsontext.Value `json:"operations"`
		Restore    *undoLayout      `json:"restore"`
	}
	if action != "set" || jsonv2.Unmarshal(raw, &in, jsonv2.RejectUnknownMembers(true)) != nil {
		return nil, nil, errors.New("set expects an object with operations")
	}
	if in.Restore != nil && in.Operations == nil {
		return nil, in.Restore, nil
	}
	if in.Restore != nil || len(in.Operations) == 0 || len(in.Operations) > maxOperations || len(raw) > w.UIPlacementBodyMax {
		return nil, nil, fmt.Errorf("provide 1 to %d placement operations", maxOperations)
	}
	accepted := indexBuckets(state.Effective)
	var ops []w.UIPlacementOp
	var bindings []w.UIPlacementConfirmation
	// Adoption seeds visibility. Also adopt any offered slot and variant so clearing a
	// first edit restores the same defaults shown by get.
	adopt := func(t w.UIPlacementTarget) {
		c := w.UIPlacementConfirmation{Target: t, Leaf: w.UIPlacementLeafBinding}
		if containsTarget(accepted, t) || slices.Contains(bindings, c) {
			return
		}
		bindings = append(bindings, c)
		b := offered[w.UIPlacementTarget{Scope: t.Scope, RegionID: t.RegionID}]
		for _, e := range b.Entries {
			if e.ID != t.ID {
				continue
			}
			if e.Slot != "" {
				bindings = append(bindings, w.UIPlacementConfirmation{Target: t, Leaf: w.UIPlacementLeafSlot})
			}
			if e.Variant != "" {
				bindings = append(bindings, w.UIPlacementConfirmation{Target: t, Leaf: w.UIPlacementLeafEntryVariant})
			}
		}
	}
	for i, raw := range in.Operations {
		var op w.UIPlacementOp
		if err := jsonv2.Unmarshal(raw, &op); err != nil || op.Target == nil || op.Target.ID == "" {
			return nil, nil, fmt.Errorf("operation %d requires a target with scope, region_id and id", i+1)
		}
		t := *op.Target
		if !containsTarget(offered, t) {
			return nil, nil, fmt.Errorf("operation %d: unknown location, surface or entry %s/%s/%s", i+1, t.Scope, t.RegionID, t.ID)
		}
		// The wire union tolerates future fields. Tool edits must match just the requested variant.
		want := w.UIPlacementOp{Op: op.Op, Target: op.Target}
		switch op.Op {
		case w.UIPlacementOpSetVisibility:
			want.Visibility = op.Visibility
		case w.UIPlacementOpSetSlot:
			want.Slot = op.Slot
		case w.UIPlacementOpSetEntryVariant:
			want.EntryVariant = op.EntryVariant
		case w.UIPlacementOpMoveBefore:
			want.BeforeID = op.BeforeID
		default:
			return nil, nil, fmt.Errorf("operation %d: unsupported layout operation %q", i+1, op.Op)
		}
		encoded, _ := json.Marshal(want)
		canonical := jsontext.Value(encoded)
		if raw.Canonicalize() != nil || canonical.Canonicalize() != nil || !bytes.Equal(raw, canonical) {
			return nil, nil, fmt.Errorf("operation %d: unexpected fields for %s", i+1, op.Op)
		}
		adopt(t)
		if op.Op == w.UIPlacementOpMoveBefore {
			t.ID = op.BeforeID
			if t.ID == "" || !containsTarget(offered, t) {
				return nil, nil, fmt.Errorf("operation %d: invalid before_id", i+1)
			}
			adopt(t)
		}
		ops = append(ops, op)
	}
	if len(bindings) > 0 {
		ops = slices.Insert(ops, 0, w.UIPlacementOp{Op: w.UIPlacementOpAdoptRecommendation, Revision: state.Layout.Revision, RecommendationDigest: state.Recommendation.Digest, Confirmed: bindings})
	}
	return ops, nil, nil
}

func containsTarget(index map[w.UIPlacementTarget]w.UIPlacementBucket, t w.UIPlacementTarget) bool {
	id := t.ID
	t.ID = ""
	entries := index[t].Entries
	return len(entries) > 0 && (id == "" || slices.ContainsFunc(entries, func(e w.UIPlacementEntry) bool { return e.ID == id }))
}

func resetOperations(state w.UIPlacementState, offered map[w.UIPlacementTarget]w.UIPlacementBucket, raw json.RawMessage) ([]w.UIPlacementOp, error) {
	var req struct {
		w.UIPlacementTarget
		All bool `json:"all"`
	}
	if jsonv2.Unmarshal(raw, &req, jsonv2.RejectUnknownMembers(true)) != nil ||
		req.All && req.UIPlacementTarget != (w.UIPlacementTarget{}) || !req.All && !containsTarget(offered, req.UIPlacementTarget) {
		return nil, errors.New("reset requires a known scope and region_id, optionally id, or {\"all\":true}")
	}
	var ops []w.UIPlacementOp
	clear := func(t w.UIPlacementTarget, leaf w.UIPlacementLeaf) {
		ops = append(ops, w.UIPlacementOp{Op: w.UIPlacementOpClearOverride, Target: &t, Leaf: leaf})
	}
	for _, b := range state.Layout.Overrides {
		if !req.All && (b.Scope != req.Scope || b.RegionID != req.RegionID) {
			continue
		}
		t := region(b)
		if req.ID == "" {
			if b.Limit != nil {
				clear(t, w.UIPlacementLeafLimit)
			}
			if b.Variant != "" {
				clear(t, w.UIPlacementLeafVariant)
			}
			if b.Indent != nil {
				clear(t, w.UIPlacementLeafIndent)
			}
		}
		for _, e := range b.Entries {
			if req.ID != "" && e.ID != req.ID {
				continue
			}
			t.ID = e.ID
			if e.Visibility != "" {
				clear(t, w.UIPlacementLeafVisibility)
			}
			if e.Slot != "" {
				clear(t, w.UIPlacementLeafSlot)
			}
			if e.Variant != "" {
				clear(t, w.UIPlacementLeafEntryVariant)
			}
		}
		for _, id := range b.Order {
			if req.ID == "" || req.ID == id {
				t.ID = id
				clear(t, w.UIPlacementLeafOrder)
			}
		}
	}
	return ops, nil
}
