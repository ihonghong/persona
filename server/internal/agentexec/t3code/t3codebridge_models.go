package t3code

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/agentexec/agentutil"
	"github.com/nwverse/persona/server/internal/agentjson"
	"os"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The provider and model a thread Persona starts in T3 Code runs with (docs/integrations/engines.md "T3 Code"). T3
// Code starts a thread with the model its caller passes, else its default model for that project (the project's own,
// else the default for all projects: Settings › Threads › New threads › Model), options and all, and refuses a start
// when it has neither ("Pass modelSelection: the project has no default model"). That default may be unset, and a
// start with a launcher must run that launcher's kind of agent, so the bridge picks the provider and the model itself
// and passes them (`t3 thread start --provider --model`, t3_thread_launch's modelSelection), from the launcher and
// model the start asked for, T3 Code's default model (t3codeDefault) and what T3 Code offers (orchestrator_capabilities):
//
//   - The provider: T3 Code's provider instance named as the launcher; else the usable ones of the kind of agent the
//     launcher starts (t3codeDrivers): the default model's instance when it is one of them, else the one named after
//     the driver (the instance T3 Code makes by default), else the first T3 Code lists. Usable is enabled, installed
//     and signed in: no constraint listed.
//   - The model: the one picked for the start when that provider offers it; else the default model when it is that
//     provider's; else the first model T3 Code lists for it, the top of its model picker (the user's order).
//   - A start that names neither a launcher nor a model while T3 Code has a default model leaves both to T3 Code.
//   - A thread that runs the default's provider and model starts with the default's options, the thinking effort
//     among them, as T3 Code would start it (t3codebridge_modes.go): a named model with no options would run at that
//     model's own defaults.
//
// A launcher of a kind T3 Code has no usable provider of is refused (launcher_kind_missing) before anything is sent.
//
// The thinking effort and the permission mode picked go with it (t3codebridge_modes.go).

// t3codeDrivers is the T3 Code driver of each kind of Persona agent it runs.
var t3codeDrivers = map[string]string{
	"claude":   "claudeAgent",
	"codex":    "codex",
	agyAgent:   "antigravity",
	"cursor":   "cursor",
	"pi":       "pi",
	"opencode": "opencode",
}

// t3codeAsked is what a start asked a new thread to run with: its launcher, the kind of agent that launcher starts
// (the node's agent_type), the model, the thinking effort and the permission mode picked; all may be "".
type t3codeAsked struct {
	launcher, kind, model, effort, mode string
}

// t3codeModelSelection is T3 Code's ModelSelection: a provider instance, a model and its options (the thinking effort
// among them). A project's default may name the instance as provider (an older form T3 Code still reads).
type t3codeModelSelection struct {
	InstanceID string         `json:"instanceId"`
	Provider   string         `json:"provider"`
	Model      string         `json:"model"`
	Options    []t3codeOption `json:"options,omitempty"`
}

// t3codeOption is a model option of a ModelSelection: its id and value.
type t3codeOption struct {
	ID    string `json:"id"`
	Value any    `json:"value"`
}

func (s *t3codeModelSelection) instance() string {
	if s == nil {
		return ""
	}
	return agentutil.FirstNonEmpty(strings.TrimSpace(s.InstanceID), strings.TrimSpace(s.Provider))
}

// usable is s when it names a provider instance and a model, else nil.
func (s *t3codeModelSelection) usable() *t3codeModelSelection {
	if s.instance() == "" || strings.TrimSpace(s.Model) == "" {
		return nil
	}
	return s
}

// runs reports whether s is the provider instance and model of a thread.
func (s *t3codeModelSelection) runs(instance, model string) bool {
	return s != nil && s.instance() == instance && strings.TrimSpace(s.Model) == model
}

// t3codeDefault is T3 Code's default model for a new thread in project p: the project's own (t3_project_list names it
// only when the project sets one), else the default for all projects (t3codeAllProjectsDefault); nil when neither is
// set.
func (b *t3codeBridge) t3codeDefault(p t3codeProject) *t3codeModelSelection {
	if def := p.DefaultModelSelection.usable(); def != nil {
		return def
	}
	return t3codeAllProjectsDefault(b.settings)
}

// t3codeAllProjectsDefault is T3 Code's default model for new threads in every project that sets none (Settings ›
// Threads › New threads › Model): the defaultModelSelection of its server's settings, in the settings file beside the
// state file the bridge finds the server by. No MCP tool answers it. nil when the file is unread or names no provider
// instance and model: the bridge then knows only the projects' own defaults, as before T3 Code had this setting.
func t3codeAllProjectsDefault(path string) *t3codeModelSelection {
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var settings struct {
		DefaultModelSelection *t3codeModelSelection `json:"defaultModelSelection"`
	}
	if json.Unmarshal(raw, &settings) != nil {
		return nil
	}
	return settings.DefaultModelSelection.usable()
}

// t3codeProvider is a provider instance as orchestrator_capabilities lists it (the fields the bridge reads).
type t3codeProvider struct {
	ID            string              `json:"providerInstanceId"`
	Driver        string              `json:"driverKind"`
	DisplayName   *string             `json:"displayName"`
	Models        []t3codeModelListed `json:"models"`
	OmittedModels int                 `json:"omittedModels"`
	Constraints   []string            `json:"constraints"`
	// RuntimeModes are the runtime modes it runs; none listed: every one.
	RuntimeModes []string `json:"runtimeModes"`
}

// t3codeModelListed is a model as orchestrator_capabilities lists it, with the options it takes.
type t3codeModelListed struct {
	ID      string `json:"id"`
	Options []struct {
		ID     string `json:"id"`
		Values []any  `json:"values"`
	} `json:"options"`
}

func (p t3codeProvider) name() string {
	if p.DisplayName != nil && strings.TrimSpace(*p.DisplayName) != "" {
		return strings.TrimSpace(*p.DisplayName)
	}
	return p.ID
}

func (p t3codeProvider) lists(model string) bool {
	_, ok := p.model(model)
	return ok
}

// model is the model of that id among those T3 Code listed for p.
func (p t3codeProvider) model(id string) (t3codeModelListed, bool) {
	i := slices.IndexFunc(p.Models, func(m t3codeModelListed) bool { return m.ID == id })
	if i < 0 {
		return t3codeModelListed{}, false
	}
	return p.Models[i], true
}

// providers lists T3 Code's provider instances and their models; search narrows the models to those matching it.
func (b *t3codeBridge) providers(ctx context.Context, search string) ([]t3codeProvider, error) {
	args := agentjson.Object{}
	if search != "" {
		args["search"] = search
	}
	var res struct {
		Providers []t3codeProvider `json:"providers"`
	}
	if err := b.mcp.call(ctx, "orchestrator_capabilities", args, &res); err != nil {
		return nil, err
	}
	return res.Providers, nil
}

// modelFor is the provider and model a new thread in project p starts with for what its start asked, given T3 Code's
// default model def for p (t3codeDefault; nil: none), and that provider as T3 Code lists it; nil when T3 Code is to use
// its default model (t3codebridge_models.go's rules above). A start that asks for a thinking effort or a permission
// mode has them picked too: they depend on the provider and model it runs with.
func (b *t3codeBridge) modelFor(ctx context.Context, asked t3codeAsked, def *t3codeModelSelection) (*t3codeModelSelection, *t3codeProvider, error) {
	if asked.launcher == "" && asked.model == "" && asked.effort == "" && asked.mode == "" && def != nil {
		return nil, nil, nil
	}
	all, err := b.providers(ctx, "")
	if err != nil {
		if def != nil { // T3 Code would not say what it offers (an older server): its default model still starts
			if b.logf != nil {
				b.logf("t3code bridge: listing T3 Code's providers: %v; starting with its default model", err)
			}
			return nil, nil, nil
		}
		return nil, nil, err
	}
	var usable []t3codeProvider
	for _, pr := range all {
		if len(pr.Constraints) == 0 && pr.ID != "" {
			usable = append(usable, pr)
		}
	}
	prov, found := t3codeProviderFor(usable, asked, def)
	if !found {
		return nil, nil, errT3CodeNoProvider(asked, usable)
	}
	model := ""
	switch {
	case asked.model != "" && b.offers(ctx, prov, asked.model):
		model = asked.model
	case def != nil && def.instance() == prov.ID:
		model = strings.TrimSpace(def.Model)
	case len(prov.Models) > 0:
		model = prov.Models[0].ID
	default:
		return nil, nil, &rpc.Error{Code: proto.CodeLauncherKindMissing,
			Message: "T3 Code 的 " + prov.name() + " 没有列出可用的模型，没有启动。在 T3 Code 里给它配一个模型，或给这个项目设默认模型。"}
	}
	if asked.model != "" && model != asked.model && b.logf != nil {
		b.logf("t3code bridge: T3 Code's %s does not offer model %q; starting with %q", prov.ID, asked.model, model)
	}
	return &t3codeModelSelection{InstanceID: prov.ID, Model: model}, &prov, nil
}

// t3codeProviderFor picks the provider of a new thread among the usable ones (modelFor).
func t3codeProviderFor(usable []t3codeProvider, asked t3codeAsked, def *t3codeModelSelection) (t3codeProvider, bool) {
	if asked.launcher != "" {
		if i := slices.IndexFunc(usable, func(p t3codeProvider) bool { return p.ID == asked.launcher }); i >= 0 {
			return usable[i], true
		}
	}
	driver := ""
	switch {
	case asked.launcher != "" || asked.kind != "":
		driver = t3codeDrivers[agentutil.FirstNonEmpty(asked.kind, launcherAgentType(asked.launcher))]
	case def != nil: // a model picked with no launcher: the project's default provider
		if i := slices.IndexFunc(usable, func(p t3codeProvider) bool { return p.ID == def.instance() }); i >= 0 {
			return usable[i], true
		}
		driver = "codex"
	default:
		driver = "codex" // T3 Code's default provider
	}
	if driver == "" {
		return t3codeProvider{}, false
	}
	var kind []t3codeProvider
	for _, p := range usable {
		if p.Driver == driver {
			kind = append(kind, p)
		}
	}
	if len(kind) == 0 {
		return t3codeProvider{}, false
	}
	for _, want := range []string{def.instance(), driver} {
		if want == "" {
			continue
		}
		if i := slices.IndexFunc(kind, func(p t3codeProvider) bool { return p.ID == want }); i >= 0 {
			return kind[i], true
		}
	}
	return kind[0], true
}

// offers reports whether provider p offers model: among the models T3 Code listed for it, or, when it left some out,
// among those matching the model's id.
func (b *t3codeBridge) offers(ctx context.Context, p t3codeProvider, model string) bool {
	_, ok := b.listedModel(ctx, p, model)
	return ok
}

// listedModel is model as T3 Code lists it for provider p, with its options: from the short list, or, when T3 Code
// left some of p's models out of it, from those matching the model's id.
func (b *t3codeBridge) listedModel(ctx context.Context, p t3codeProvider, model string) (t3codeModelListed, bool) {
	if m, ok := p.model(model); ok {
		return m, true
	}
	if p.OmittedModels == 0 {
		return t3codeModelListed{}, false
	}
	found, err := b.providers(ctx, model)
	if err != nil {
		return t3codeModelListed{}, false
	}
	i := slices.IndexFunc(found, func(f t3codeProvider) bool { return f.ID == p.ID })
	if i < 0 {
		return t3codeModelListed{}, false
	}
	return found[i].model(model)
}

// errT3CodeNoProvider refuses a start whose launcher T3 Code has no usable provider for, naming those it has.
func errT3CodeNoProvider(asked t3codeAsked, usable []t3codeProvider) error {
	what := agentutil.FirstNonEmpty(asked.launcher, asked.kind, "codex")
	names := make([]string, 0, len(usable))
	for _, p := range usable {
		names = append(names, p.name())
	}
	msg := "T3 Code 里没有能跑 " + what + " 的可用 provider（没开、没装或没登录），这条消息没有发出。"
	if len(names) > 0 {
		msg += "它现在能用的：" + strings.Join(names, "、") + "。换一个启动器，或在 T3 Code 的设置里打开对应的 provider。"
	} else {
		msg += "在 T3 Code 的设置里打开一个 provider 后再试。"
	}
	return &rpc.Error{Code: proto.CodeLauncherKindMissing, Message: msg}
}

// isT3CodeRefusal reports whether err is a refusal the bridge made itself (an rpc.Error), not a failure to ask T3 Code.
func isT3CodeRefusal(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re)
}
