package t3code

import (
	"context"
	"github.com/nwverse/persona/server/internal/agentexec/agentutil"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The thinking effort and the permission mode a thread Persona starts in T3 Code runs with (docs/integrations/engines.md
// "T3 Code"). New Agent sends the ones picked with the start (effort, permission_mode); T3 Code takes the effort as a
// model option and the mode as the thread's runtime and interaction modes, and neither can be changed from outside T3
// Code once the thread runs (t3_thread_configure keeps the modes), so they go with the start that makes the thread:
//
//   - The effort is the model's thinking option (t3codeEffortOptions: Claude's effort, Codex's reasoningEffort,
//     Antigravity's thought_level), set to the level picked when the model takes it, else to the nearest level it
//     takes below it, else the lowest above it (proto.EffortWords' order). A model that lists no such option, or
//     one T3 Code does not describe, starts without it, at T3 Code's default.
//   - A start that picks no effort runs at T3 Code's: a thread on the provider and model of T3 Code's default model
//     for its project (t3codeDefault) starts with that default's options, the thinking option among them, as T3 Code
//     starts a thread that names no model; one on another model at that model's own default. A picked effort replaces
//     only the thinking option of the default's options.
//   - The permission mode is T3 Code's runtime mode of the same reach (t3codeModes, the reverse of t3codeMode), passed
//     as the thread's mode. A provider that does not run it runs the broadest mode it has below it, and the session
//     shows the mode the thread runs in; one with none below it is refused, never started in a broader mode. A start
//     that picks no mode gets T3 Code's default for the project, as before.
//
// `t3 thread start` takes model options (--option) but no mode, so a start that picks a mode is launched through T3
// Code's MCP tool t3_thread_launch: with the bridge's own session when the mode is approval-required, the ceiling it
// was issued with, else with a full-access session signed in for that start and revoked after
// (t3codebridge_pictures.go's signInFullAccess). T3 Code never starts a thread above the mode its caller asks for.

// t3codeEffortOptions are the ids of the model options that set a thread's thinking effort, by T3 Code driver.
var t3codeEffortOptions = []string{"effort", "reasoningEffort", "thought_level"}

// t3codeModes are T3 Code's runtime and interaction modes for each Persona permission mode (proto.PermissionModes).
var t3codeModes = map[string][2]string{
	proto.ModeDefault: {"approval-required", "default"},
	"acceptEdits":     {"auto-accept-edits", "default"},
	"auto":            {"auto", "default"},
	proto.ModeBypass:  {"full-access", "default"},
	proto.ModePlan:    {"approval-required", "plan"},
}

// t3codeRuntimeModes are T3 Code's runtime modes, narrowest first.
var t3codeRuntimeModes = []string{"approval-required", "auto-accept-edits", "auto", "full-access"}

// t3codeStart is what a new thread starts with: the provider and model passed to T3 Code (sel, its options holding the
// effort; nil: T3 Code's default model), the provider and model it runs with as far as the bridge knows, its effort
// level as far as the bridge knows (one of proto.EffortWords; "": the model's own default) and the runtime and
// interaction modes passed ("": T3 Code's default).
type t3codeStart struct {
	sel                          *t3codeModelSelection
	instance, model              string
	effort                       string
	runtimeMode, interactionMode string
	generateTitle                bool // the launch asks T3 Code to name the thread (t3codebridge_titles.go)
}

// startFor is what a new thread in project p starts with for what its start asked (modelFor, then the effort and the
// mode). A permission mode T3 Code would run only broader is refused (an rpc.Error), as is one it does not know.
func (b *t3codeBridge) startFor(ctx context.Context, p t3codeProject, asked t3codeAsked) (t3codeStart, error) {
	def := b.t3codeDefault(p)
	sel, prov, err := b.modelFor(ctx, asked, def)
	if err != nil {
		return t3codeStart{}, err
	}
	st := t3codeStart{sel: sel}
	switch {
	case sel != nil:
		st.instance, st.model = sel.InstanceID, sel.Model
		if def.runs(sel.InstanceID, sel.Model) {
			// As T3 Code starts a thread that names no model: with its default's options, not the model's own defaults.
			sel.Options = slices.Clone(def.Options)
			st.effort = t3codeEffortIn(sel.Options)
		}
	case def != nil:
		st.instance, st.model = def.instance(), strings.TrimSpace(def.Model)
		st.effort = t3codeEffortIn(def.Options)
	}
	if asked.effort != "" {
		set := false
		if sel != nil && prov != nil {
			if m, ok := b.listedModel(ctx, *prov, sel.Model); ok {
				if id, level, ok := t3codeEffortOption(m, asked.effort); ok {
					sel.Options = t3codeWithOption(sel.Options, id, level)
					st.effort, set = level, true
				}
			}
		}
		if !set && b.logf != nil {
			b.logf("t3code bridge: %s/%s takes no thinking effort T3 Code lists; starting it at its default, not %q",
				st.instance, st.model, asked.effort)
		}
	}
	if asked.mode != "" {
		var supported []string
		if prov != nil {
			supported = prov.RuntimeModes
		}
		if st.runtimeMode, st.interactionMode, err = t3codeModeFor(asked.mode, supported, st.instance); err != nil {
			return t3codeStart{}, err
		}
	}
	return st, nil
}

// t3codeEffortIn is the thinking effort model options set: the level of their thinking option (t3codeEffortOptions)
// when it is one of proto.EffortWords, else "".
func t3codeEffortIn(opts []t3codeOption) string {
	for _, o := range opts {
		if level, _ := o.Value.(string); slices.Contains(t3codeEffortOptions, o.ID) && slices.Contains(proto.EffortWords, level) {
			return level
		}
	}
	return ""
}

// t3codeWithOption is opts with option id set to value: in its place when opts has it, else added.
func t3codeWithOption(opts []t3codeOption, id string, value any) []t3codeOption {
	if i := slices.IndexFunc(opts, func(o t3codeOption) bool { return o.ID == id }); i >= 0 {
		opts[i].Value = value
		return opts
	}
	return append(opts, t3codeOption{ID: id, Value: value})
}

// t3codeEffortOption is the thinking option of model m and the level of it a start that asked for effort runs with:
// effort when m takes it, else the nearest level m takes below it, else the lowest above it. ok is false when m lists
// no thinking option, or none of its levels is one of proto.EffortWords, or effort is not one of them.
func t3codeEffortOption(m t3codeModelListed, effort string) (id, level string, ok bool) {
	want := slices.Index(proto.EffortWords, effort)
	if want < 0 {
		return "", "", false
	}
	for _, opt := range m.Options {
		if !slices.Contains(t3codeEffortOptions, opt.ID) {
			continue
		}
		below, above := -1, -1
		for _, v := range opt.Values {
			s, _ := v.(string)
			r := slices.Index(proto.EffortWords, s)
			switch {
			case r < 0:
			case r <= want && r > below:
				below = r
			case r > want && (above < 0 || r < above):
				above = r
			}
		}
		switch {
		case below >= 0:
			return opt.ID, proto.EffortWords[below], true
		case above >= 0:
			return opt.ID, proto.EffortWords[above], true
		}
	}
	return "", "", false
}

// t3codeModeFor is the runtime and interaction mode a thread on provider instance starts in for the Persona permission
// mode asked: T3 Code's of the same reach, else, where the provider does not run that runtime mode (supported: the
// ones it runs; none listed: all), the broadest it runs below it. A mode with none below it, or one T3 Code has no
// equal of, is refused: the thread would run broader than asked.
func t3codeModeFor(mode string, supported []string, instance string) (runtime, interaction string, err error) {
	m, ok := t3codeModes[mode]
	if !ok {
		return "", "", &rpc.Error{Code: "unsupported", Message: "unsupported: T3 Code 没有和权限模式 " + mode + " 对应的模式，没有启动。"}
	}
	runtime, interaction = m[0], m[1]
	if len(supported) == 0 || slices.Contains(supported, runtime) {
		return runtime, interaction, nil
	}
	for i := slices.Index(t3codeRuntimeModes, runtime); i >= 0; i-- {
		if slices.Contains(supported, t3codeRuntimeModes[i]) {
			return t3codeRuntimeModes[i], interaction, nil
		}
	}
	return "", "", &rpc.Error{Code: "unsupported", Message: "unsupported: T3 Code 的 " + agentutil.FirstNonEmpty(instance, "这个 provider") +
		" 只能以 " + strings.Join(supported, "、") + " 模式运行，都比选的权限模式宽，没有启动。换一个权限模式或启动器再试。"}
}

// t3codeEffort is the thinking effort Persona started a thread with, kept for its session's row: T3 Code does not list
// a thread's model options. listed: T3 Code has listed the thread; it is forgotten once T3 Code no longer does.
type t3codeEffort struct {
	level  string
	listed bool
}

// rememberEffortLocked keeps the thinking effort th was started with, for its row. b.mu held.
func (b *t3codeBridge) rememberEffortLocked(th t3codeThreadListed) {
	if th.effort != "" && th.ThreadID != "" {
		b.efforts[th.ThreadID] = &t3codeEffort{level: th.effort}
	}
}
