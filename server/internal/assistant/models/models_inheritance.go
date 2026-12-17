package models

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type inheritanceSnapshotKey struct{}

type inheritanceSnapshot struct {
	launchers []ZshrcLaunchers
	known     bool
}

func (s inheritanceSnapshot) on(machine string) []proto.Launcher {
	for _, m := range s.launchers {
		if m.MachineID == machine {
			return m.Launchers
		}
	}
	return nil
}

func inheritanceSnapshotFrom(ctx context.Context) (inheritanceSnapshot, bool) {
	snapshot, ok := ctx.Value(inheritanceSnapshotKey{}).(inheritanceSnapshot)
	return snapshot, ok
}

func (c *Component) withInheritanceSnapshot(ctx context.Context) context.Context {
	seen, known := c.ZshrcLaunchersLastSeen(ctx)
	// Reuse scheduled tasks' view-time baseline, including their immediate fallback without a recovery wait.
	ctx = WithLauncherViewMemo(WithSettingsMemo(ctx))
	return context.WithValue(ctx, inheritanceSnapshotKey{}, inheritanceSnapshot{seen, known})
}

type inheritanceCatalog struct {
	assistantwire.ModelInheritanceCatalog
	Purposes              []ModelPurpose  `json:"purposes"`
	Providers             []ModelProvider `json:"providers"`
	DefaultPermissionMode string          `json:"default_permission_mode"`
}

func (c *Component) serveInheritanceCatalog(ctx context.Context, w http.ResponseWriter) {
	catalog, err := c.readInheritanceCatalog(ctx)
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	apierr.WriteJSON(w, catalog)
}

func (c *Component) readInheritanceCatalog(ctx context.Context) (inheritanceCatalog, error) {
	inputs, err := c.inheritanceInputs(ctx)
	if err != nil {
		return inheritanceCatalog{}, err
	}
	catalog, err := c.projectInheritance(c.modelEvaluator(ctx), inputs, true)
	if err != nil {
		return inheritanceCatalog{}, err
	}
	_, canWrite := c.host.Store().(overrideStore)
	catalog.OverrideWrites = canWrite && c.models.secret != nil && c.host.Hello(ctx).ModelOverrideWrites
	catalog.SwitchAll = catalog.OverrideWrites && c.host.Hello(ctx).ModelSwitchAll
	c.addModelUsage(ctx, catalog.Purposes)
	return catalog, nil
}

type inheritanceInputs struct {
	purposes  []ModelPurpose
	providers []ModelProvider
}

func (c *Component) inheritanceInputs(ctx context.Context) (inheritanceInputs, error) {
	inputs := inheritanceInputs{providers: c.ModelProviders(ctx)}
	seen := make(map[string]bool)
	add := func(p ModelPurpose) {
		if seen[p.ID] {
			return
		}
		if p.Kind == "api" && p.ID != PurposeReviewPlan {
			p.MachineID = c.host.Settings(ctx).machineID // where a launcher picked for it runs
		}
		seen[p.ID] = true
		inputs.purposes = append(inputs.purposes, p)
	}
	addBuiltin := func(id string) error {
		if seen[id] {
			return nil
		}
		p, err := c.ModelPurposeDef(ctx, id)
		if err != nil {
			return err
		}
		add(p)
		return nil
	}
	for _, id := range ModelConfigIDs {
		if err := addBuiltin(id); err != nil {
			return inputs, err
		}
	}
	lang := c.RequestCtxLang(ctx)
	for _, x := range c.ModelExtensions(ctx) {
		p := extensionModelPurpose(assistantwire.ExtensionPurposePrefix + x.StorageKey())
		p.Name, p.Group = x.Name, Mc(lang, "group_extensions")
		add(p)
	}
	for _, p := range ModelPurposes {
		if err := addBuiltin(p.ID); err != nil {
			return inputs, err
		}
	}
	for _, v := range inputs.providers {
		if v.Kind == "plugin" {
			add(catalogPluginPurpose(lang, v.ID, v.Name))
		}
	}
	tasks := c.host.TaskViews(ctx)
	if tasks == nil {
		return inputs, i18n.Err("assistant-models.err_read_tasks")
	}
	for _, task := range tasks {
		add(c.catalogTaskPurpose(ctx, task))
	}
	return inputs, nil
}

// projectInheritance serves the catalog and derives revisions and counts for a projected command before it writes.
func (c *Component) projectInheritance(e modelEvaluator, inputs inheritanceInputs, details bool) (inheritanceCatalog, error) {
	ctx, providers := e.ctx, inputs.providers
	catalog := inheritanceCatalog{Providers: providers, DefaultPermissionMode: c.host.Settings(ctx).defaultPermissionMode}
	catalog.LayoutVersion = 1
	catalog.Counts.ByRoot = make(map[string]int, len(assistantwire.ModelInheritanceRoots))
	for _, root := range assistantwire.ModelInheritanceRoots {
		catalog.Counts.ByRoot[string(root)] = 0
	}
	stored, known := c.StoredLaunchersKnown(ctx)
	if known {
		ctx = WithManagedSnapshot(ctx, stored)
		e.ctx = ctx
	}
	revisions := make([]inheritanceRevisionRow, 0, len(inputs.purposes))
	for _, p := range inputs.purposes {
		if IsTaskPurpose(p.ID) {
			rec, err := e.record(p.ID)
			if err != nil {
				return catalog, i18n.Err("assistant-models.err_read_config", i18n.Args{"error": err.Error()})
			}
			if len(modelOverrideFields(rec.Binding)) == 0 {
				continue
			}
		}
		evaluated, err := e.evaluate(p, nil, nil)
		if err != nil {
			return catalog, err
		}
		p.Revision, p.Effective = evaluated.record.Revision, evaluated.effective
		if ModelRecordID(p) == p.ID {
			p.Override = evaluated.record.Binding
		}
		revisions = append(revisions, c.inheritanceRevisionRow(ctx, p, evaluated, providers))
		if details {
			p = c.describeModelPurpose(ctx, p, providers, stored, evaluated)
			p.Inheritance = c.purposeInheritance(ctx, p, evaluated, providers)
		} else {
			p.Inheritance = inheritanceMetadata(p)
		}
		catalog.Purposes = append(catalog.Purposes, p)
		if len(p.Inheritance.OverriddenFields) > 0 {
			switch {
			case p.Inheritance.Kind == assistantwire.ModelInheritanceKindChild:
				catalog.Counts.ByRoot[string(p.Inheritance.RootID)]++
				catalog.Counts.Total++
			case p.Kind == "plugin":
				catalog.Counts.Plugins++
			}
		}
	}

	slices.SortFunc(revisions, func(a, b inheritanceRevisionRow) int { return cmp.Compare(a.ID, b.ID) })
	raw, err := json.Marshal(struct {
		Manager, DefaultPermissionMode string
		Rows                           []inheritanceRevisionRow
	}{c.host.AssistantID(), catalog.DefaultPermissionMode, revisions})
	if err != nil {
		return catalog, err
	}
	sum := sha256.Sum256(raw)
	catalog.OverridesRevision = hex.EncodeToString(sum[:])
	return catalog, nil
}

func modelOverrideFields(binding assistantwire.ModelBinding) []assistantwire.ModelOverrideField {
	fields := []assistantwire.ModelOverrideField{}
	if binding.Provider != "" {
		fields = append(fields, assistantwire.ModelOverrideFieldProvider)
	}
	if binding.Model != "" {
		fields = append(fields, assistantwire.ModelOverrideFieldModel)
	}
	if binding.Effort != "" {
		fields = append(fields, assistantwire.ModelOverrideFieldEffort)
	}
	if !binding.Orchestrator.Empty() {
		fields = append(fields, assistantwire.ModelOverrideFieldOrchestrator)
	}
	return fields
}

func modelInheritanceRoot(p ModelPurpose) assistantwire.ModelInheritanceRoot {
	for p.modelParent != "" {
		p, _ = builtinModelPurpose(p.modelParent)
	}
	root := assistantwire.ModelInheritanceRoot(p.ID)
	if root.Valid() {
		return root
	}
	return ""
}

func (c *Component) purposeInheritance(ctx context.Context, p ModelPurpose, evaluated modelEvaluation, providers []ModelProvider) *assistantwire.ModelPurposeInheritance {
	view := inheritanceMetadata(p)
	if len(view.OverriddenFields) > 0 && (view.Kind == assistantwire.ModelInheritanceKindChild || p.Kind == "plugin") {
		view.Reset = c.inheritanceReset(ctx, p, evaluated, providers)
	}
	return view
}

func inheritanceMetadata(p ModelPurpose) *assistantwire.ModelPurposeInheritance {
	view := &assistantwire.ModelPurposeInheritance{
		RootID:           modelInheritanceRoot(p),
		ParentID:         assistantwire.ModelPurposeID(p.modelParent),
		ModelState:       assistantwire.ModelInheritanceStateDefault,
		OverriddenFields: modelOverrideFields(p.Override),
	}
	switch {
	case ModelRecordID(p) != p.ID:
		view.Kind = assistantwire.ModelInheritanceKindReadOnly
	case view.RootID == assistantwire.ModelInheritanceRoot(p.ID):
		view.Kind = assistantwire.ModelInheritanceKindRoot
	case view.RootID != "":
		view.Kind = assistantwire.ModelInheritanceKindChild
	default:
		view.Kind = assistantwire.ModelInheritanceKindIndependent
	}
	switch {
	case p.Disabled:
		view.ModelState = assistantwire.ModelInheritanceStateDisabled
	case len(view.OverriddenFields) > 0:
		view.ModelState = assistantwire.ModelInheritanceStateOverridden
	case view.ParentID != "":
		view.ModelState = assistantwire.ModelInheritanceStateInherited
	case p.ID == PurposeReviewPlan:
		view.ModelState = assistantwire.ModelInheritanceStateDisabled
	}
	return view
}

type inheritanceRevisionRow struct {
	ID, ParentID, MachineID string
	Revision                int64
	Effective, Baseline     inheritanceRevisionBinding
}

type inheritanceRevisionBinding struct {
	Settings                               string
	WrapperAgent, WrapperURL, WrapperModel string
}

func (c *Component) inheritanceRevisionRow(ctx context.Context, p ModelPurpose, evaluated modelEvaluation, providers []ModelProvider) inheritanceRevisionRow {
	// Use the shared execution fingerprints for the connection defaults and provider settings. They omit the
	// gateway's discovered catalog. Usage, status, launcher capabilities and display labels never enter the digest.
	base, effective := evaluated.base, evaluated.effective
	for _, v := range providers {
		if v.ID == base.Provider {
			base.Model = cmp.Or(base.Model, v.Model)
			base.Effort = cmp.Or(base.Effort, v.Effort)
		}
		if v.ID == effective.Provider {
			effective.Model = cmp.Or(effective.Model, v.Model)
		}
	}
	return inheritanceRevisionRow{
		ID: p.ID, ParentID: p.modelParent, MachineID: p.MachineID, Revision: p.Revision,
		Effective: c.inheritanceRevisionBinding(ctx, p.MachineID, effective),
		Baseline:  c.inheritanceRevisionBinding(ctx, p.MachineID, base),
	}
}

func (c *Component) inheritanceRevisionBinding(ctx context.Context, machine string, b assistantwire.ModelBinding) inheritanceRevisionBinding {
	source := inheritanceRevisionBinding{Settings: c.ModelBindingFingerprint(ctx, b)}
	if name, ok := strings.CutPrefix(b.Provider, "launcher."); ok {
		if wrapper, found := c.ConfiguredLauncher(ctx, machine, name); found {
			source.WrapperAgent, source.WrapperURL, source.WrapperModel = wrapper.AgentType, wrapper.BaseURL, wrapper.Model
		}
	}
	return source
}
