package models

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

const overrideUndoLifetime = 10 * time.Minute

var (
	errOverrideUndoInvalid = i18n.Err("assistant-models.err_override_undo_invalid")
	errOverrideUndoExpired = i18n.Err("assistant-models.err_override_undo_expired")
)

type overrideUndo struct {
	Manager   assistantwire.ManagerID `json:"manager"`
	ExpiresAt time.Time               `json:"expires_at"`
	Rows      []overrideUndoRow       `json:"rows"`
	// Tiers: the Agent presets a Switch all models changed (models_switch_tiers.go); absent from a reset's receipt.
	Tiers *overrideUndoTiers `json:"tiers,omitempty"`
}

// overrideUndoTiers is what a Switch all models changed in the active profile's Agent presets: the profile, the model
// profile catalog's database row revision after the switch, and each changed preset as it was. When a balanced switch
// created a new profile (CreatedProfile), Undo removes that profile and restores PreviousActive after checking both the
// catalog and state revisions.
type overrideUndoTiers struct {
	Profile            string               `json:"profile"`
	AfterRevision      int64                `json:"after_row_revision"`
	Before             map[string]ModelTier `json:"before,omitempty"`
	CreatedProfile     bool                 `json:"created_profile,omitempty"`
	StateAfterRevision int64                `json:"state_after_row_revision,omitempty"`
	PreviousActive     string               `json:"previous_active,omitempty"`
}

type overrideUndoRow struct {
	ID            assistantwire.ModelPurposeID   `json:"id"`
	AfterRevision int64                          `json:"after_row_revision"`
	Parents       []assistantwire.ModelPurposeID `json:"parents,omitempty"`
	Before        overrideFields                 `json:"before"`
}

func overrideParents(p ModelPurpose) []assistantwire.ModelPurposeID {
	var parents []assistantwire.ModelPurposeID
	if p.modelParent != "" {
		parents = append(parents, assistantwire.ModelPurposeID(p.modelParent))
	}
	if permission := PermissionParent(p); permission != "" && permission != p.modelParent {
		parents = append(parents, assistantwire.ModelPurposeID(permission))
	}
	return parents
}

func (c *Component) overrideManager() assistantwire.ManagerID {
	return assistantwire.ManagerID(cmp.Or(c.host.AssistantID(), assistantwire.AssistantID))
}

func (c *Component) overrideUndoKey() ([]byte, error) {
	if c.models.secret == nil {
		return nil, i18n.Err("assistant-models.err_override_undo_unavailable")
	}
	return c.models.secret.Derive("persona model override undo v1", 32)
}

func (c *Component) sealOverrideUndo(undo overrideUndo) (assistantwire.ModelOverrideUndoReceipt, error) {
	key, err := c.overrideUndoKey()
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(undo)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(raw)
	return assistantwire.ModelOverrideUndoReceipt(base64.RawURLEncoding.EncodeToString(mac.Sum(raw))), nil
}

func (c *Component) openOverrideUndo(receipt assistantwire.ModelOverrideUndoReceipt, now time.Time) (overrideUndo, error) {
	key, err := c.overrideUndoKey()
	if err != nil {
		return overrideUndo{}, err
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(string(receipt))
	if err != nil || len(data) <= sha256.Size {
		return overrideUndo{}, errOverrideUndoInvalid
	}
	raw, tag := data[:len(data)-sha256.Size], data[len(data)-sha256.Size:]
	mac := hmac.New(sha256.New, key)
	mac.Write(raw)
	var undo overrideUndo
	if !hmac.Equal(tag, mac.Sum(nil)) || json.Unmarshal(raw, &undo) != nil || undo.Manager != c.overrideManager() ||
		len(undo.Rows) == 0 && (undo.Tiers == nil || len(undo.Tiers.Before) == 0 && !undo.Tiers.CreatedProfile) {
		return overrideUndo{}, errOverrideUndoInvalid
	}
	if !now.Before(undo.ExpiresAt) {
		return overrideUndo{}, errOverrideUndoExpired
	}
	return undo, nil
}

// Prepare the receipt before writing so failure to seal it cannot leave a successful reset without Undo.
// The settings revision trigger advances every updated database row by one.
func (p *overridePlan) undoFor(planned []assistantwire.ModelOverridePlanned, now time.Time) overrideUndo {
	ids := make([]assistantwire.ModelPurposeID, 0, len(planned))
	for _, plan := range planned {
		ids = append(ids, plan.ID)
	}
	return p.undoForRows(ids, now)
}

// undoForRows is the receipt for the planned changes of ids. A row the write creates gets database revision 1.
func (p *overridePlan) undoForRows(ids []assistantwire.ModelPurposeID, now time.Time) overrideUndo {
	undo := overrideUndo{Manager: p.live.c.overrideManager(), ExpiresAt: now.Add(overrideUndoLifetime), Rows: make([]overrideUndoRow, 0, len(ids))}
	for _, plan := range ids {
		id := string(plan)
		row, _ := p.purpose(id)
		change := p.changes[id]
		undo.Rows = append(undo.Rows, overrideUndoRow{
			ID: plan, AfterRevision: change.row.revision + 1, Parents: overrideParents(row), Before: change.before,
		})
	}
	return undo
}

func (p *overridePlan) planRestore(undo overrideUndo) (assistantwire.ModelOverrideRestoreResult, error) {
	c, ctx := p.next.c, p.next.ctx
	out := assistantwire.ModelOverrideRestoreResult{Restored: []assistantwire.ModelOverrideApplied{}}
	// Check every saved row first. A replay finds the revision advanced by the first restore, even if its fields
	// now match the earlier value. Parent rows are re-evaluated under the lock using their current bindings.
	for _, entry := range undo.Rows {
		saved, err := p.readRow(string(entry.ID))
		if err != nil {
			return out, err
		}
		if saved.revision != entry.AfterRevision {
			return out, ErrModelConflict
		}
	}
	if undo.Tiers != nil {
		if err := p.planRestoreTiers(*undo.Tiers, &out); err != nil {
			return out, err
		}
	}
	catalog, err := c.projectInheritance(p.live, p.inputs, false)
	if err != nil {
		return out, err
	}
	for _, entry := range undo.Rows {
		id := string(entry.ID)
		purpose, found := p.purpose(id)
		if !found || !slices.Equal(entry.Parents, overrideParents(purpose)) {
			return out, &overrideIncompatible{entry.ID, assistantwire.ModelResetReasonCapabilityUnknown, i18n.Err("assistant-models.err_override_undo_purpose")}
		}
		next, _, err := p.rows[id].replace(id, entry.Before)
		if err != nil {
			return out, err
		}
		p.changes[id] = overrideChange{row: next}
		out.Restored = append(out.Restored, assistantwire.ModelOverrideApplied{ID: entry.ID, AfterRevision: next.record.Revision})
	}
	if _, triage := p.changes["inbox.triage"]; triage {
		if err := p.next.checkFinalTriage(p.live, true); err != nil {
			return out, err
		}
	}
	for _, id := range slices.Sorted(maps.Keys(p.changes)) {
		if id != "inbox.triage" && screeningPurpose(id) {
			if err := p.next.requireUsableScreening(id); err != nil {
				return out, err
			}
		}
	}
	for _, entry := range undo.Rows {
		purpose, _ := p.purpose(string(entry.ID))
		result, err := p.next.evaluate(purpose, nil, nil)
		if err != nil {
			return out, err
		}
		purpose.Effective, purpose.Override = result.effective, result.record.Binding
		if ok, code := c.overrideCompatibility(ctx, &purpose, result.from, overrideProvider(purpose.Effective.Provider, p.inputs.providers)); !ok.Or(false) {
			return out, &overrideIncompatible{entry.ID, code, i18n.Err("assistant-models.reset_" + string(code))}
		}
		if purpose.Kind == "launcher" && (purpose.Override.Model != "" || purpose.Override.Effort != "" || !purpose.Override.Orchestrator.Empty()) {
			if err := p.validateRestoredLauncher(purpose, result.effective); err != nil {
				return out, &overrideIncompatible{entry.ID, assistantwire.ModelResetReasonConnectionIncompatible, err}
			}
		}
		if role := result.record.Role; purpose.ID == PurposeSupervise && role != nil {
			for _, candidate := range role.Fallbacks {
				purpose.Override = bindingForTierCandidate(candidate)
				purpose.Effective = EffectiveModel(purpose, result.base, purpose.Override)
				if ok, code := c.overrideCompatibility(ctx, &purpose, result.from, overrideProvider(purpose.Effective.Provider, p.inputs.providers)); !ok.Or(false) {
					return out, &overrideIncompatible{entry.ID, code, i18n.Err("assistant-models.reset_" + string(code))}
				}
				if err := p.validateRestoredLauncher(purpose, EffectiveModel(purpose, result.base, purpose.Override)); err != nil {
					return out, &overrideIncompatible{entry.ID, assistantwire.ModelResetReasonConnectionIncompatible, err}
				}
			}
		}
	}
	if err := p.checkRetained(catalog); err != nil {
		return out, err
	}
	projected, err := c.projectInheritance(p.next, p.inputs, false)
	if err != nil {
		return out, err
	}
	out.Revision, out.Counts = projected.OverridesRevision, projected.Counts
	return out, nil
}

func (p *overridePlan) validateRestoredLauncher(purpose ModelPurpose, effective assistantwire.ModelBinding) error {
	c, ctx := p.next.c, p.next.ctx
	purpose.ProviderIDs = c.purposeProviderIDs(purpose, p.inputs.providers, c.StoredLaunchers(ctx), nil)
	return c.ValidateModel(ctx, purpose, effective, p.inputs.providers)
}

func (c *Component) restoreOverrides(ctx context.Context, receipt assistantwire.ModelOverrideUndoReceipt) (assistantwire.ModelOverrideRestoreResult, error) {
	c.models.Mu.Lock()
	defer c.models.Mu.Unlock()
	undo, err := c.openOverrideUndo(receipt, time.Now())
	if err != nil {
		return assistantwire.ModelOverrideRestoreResult{}, err
	}
	plan, err := c.newOverridePlan(ctx)
	if err != nil {
		return assistantwire.ModelOverrideRestoreResult{}, err
	}
	out, err := plan.planRestore(undo)
	if err != nil {
		return out, err
	}
	return out, plan.write()
}
