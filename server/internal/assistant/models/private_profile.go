package models

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// LeavesPrivateProfile reports whether moving a conversation in place from from to to leaves the managed private profile
// its transcript lives in (ExecDecl.LeavesPrivateProfile). Such a pick is refused as a pick of another engine is
// (explicit_switch_required), on a switched conversation's segment and in the pick book alike. External adapters keep
// their own binding path, and a connection that is not managed (or no longer is) keeps no private profile: asked first,
// it spares every other conversation the execution catalog.
func (c *Component) LeavesPrivateProfile(ctx context.Context, from, to ModelPick) bool {
	if from.Launcher == to.Launcher && from.Runtime == to.Runtime && from.Channel == to.Channel ||
		proto.IsExternalLauncher(from.Launcher) || proto.IsExternalLauncher(to.Launcher) {
		return false
	}
	if _, managed := c.ManagedNamed(ctx, from.Launcher); !managed {
		return false
	}
	exec := func(p ModelPick) ConversationExecution {
		return ConversationExecution{Launcher: p.Launcher, Runtime: p.Runtime, Channel: p.Channel, Model: p.Model, Effort: p.Effort}
	}
	return c.ExecDecl(ctx).LeavesPrivateProfile(exec(from), exec(to))
}

// LauncherLeavesProfile is LeavesPrivateProfile between two launchers, for the direction pin planners
// (convswitch.PlanLeadPin): a pin that would leave the lead's managed private profile is skipped, as one of another kind.
func (c *Component) LauncherLeavesProfile(ctx context.Context) func(from, to string) bool {
	return func(from, to string) bool {
		return c.LeavesPrivateProfile(ctx, ModelPick{Launcher: from}, ModelPick{Launcher: to})
	}
}

// SignedOutPinMoved moves direction lead sid's pin off signedOut, the connection a committed Clear found signed out,
// onto fallback, the one the cleared conversation goes on with, as a model picked on a pinned lead moves its pin
// (pickChangedPinned). Its direction's work then starts on a connection that runs.
func (c *Component) SignedOutPinMoved(ctx context.Context, sid, signedOut, fallback string) {
	if pin, ok := c.DirectionModelPin(ctx, sid); ok && pin.Provider == LauncherProvider(signedOut) {
		c.pickChangedPinned(ctx, sid, ModelPick{Launcher: fallback})
	}
}

// privateProfilePickRefusal refuses picking in for conversation sid on machine, one that never switched segments, when
// it leaves the private profile of the launcher its session runs on: the pick book's counterpart of the check the
// root's logicalUpdatePick makes on a switched conversation's segment.
func (c *Component) privateProfilePickRefusal(ctx context.Context, machine, sid string, in proto.ModelPick) error {
	if row, ok := c.unswitchedRow(ctx, machine, sid); ok && c.LeavesPrivateProfile(ctx, ModelPick{Launcher: row.Launcher}, ModelPick{Launcher: in.Launcher, Runtime: in.Runtime, Channel: in.Channel}) {
		return c.host.LogicalRefusal(ctx, "explicit_switch_required")
	}
	return nil
}

// unswitchedRow is conversation sid's session row on machine while it never switched segments (its picks live in the
// pick book) and runs on a managed connection, the only kind with a private profile to leave.
func (c *Component) unswitchedRow(ctx context.Context, machine, sid string) (proto.Session, bool) {
	row, known := c.host.Session(ctx, machine, sid)
	if _, managed := c.ManagedNamed(ctx, row.Launcher); !known || !managed {
		return proto.Session{}, false // only a managed connection keeps a private profile
	}
	switched, err := c.host.LogicalPickConversation(ctx, machine, sid)
	return row, err == nil && switched == nil
}

// StalePickRefusal refuses a send of conversation sid on machine on pick when pick leaves the private profile its
// session runs in: a pick the book kept before picks were checked, which the node would refuse on every send
// (assistant_launcher_profile_switch). Nothing is sent, and the refusal names the connection to pick again.
func (c *Component) StalePickRefusal(ctx context.Context, machine, sid string, pick ModelPick, lang i18n.Lang) error {
	row, ok := c.unswitchedRow(ctx, machine, sid)
	if !ok || !c.LeavesPrivateProfile(ctx, ModelPick{Launcher: row.Launcher}, pick) {
		return nil
	}
	data, _ := json.Marshal(map[string]string{"delivered": "none", "launcher": pick.Launcher, "previous": row.Launcher})
	return &rpc.Error{Code: assistantwire.CodeBadRequest, Data: data, Message: i18n.T(lang, "assistant-conversation_segments.profile_pick_stale",
		i18n.Args{"launcher": pick.Launcher, "previous": row.Launcher})}
}

// DefaultLeavesProfile reports whether following purpose's default would move a conversation on machine running on
// current out of current's managed private profile to another Claude Code connection. Such a conversation keeps
// current, as ResetLogicalPick keeps a switched conversation's connection. A default of another kind hands off (the
// root's followHandoff), and a runtime adapter's waits for an explicit switch (MainDefaultExecution).
func (c *Component) DefaultLeavesProfile(ctx context.Context, machine, purpose, current string) bool {
	if _, managed := c.ManagedNamed(ctx, current); !managed {
		return false // only a managed connection keeps a private profile; asks nothing further for the others
	}
	b, err := c.ResolveModel(ctx, purpose)
	def, ok := strings.CutPrefix(b.Provider, "launcher.")
	return err == nil && ok && current != "" && def != current && AssistantKind(c.LauncherAgent(ctx, machine, def)) == "claude" &&
		c.LauncherRuntimeSource(ctx, machine, def) == "" && c.LeavesPrivateProfile(ctx, ModelPick{Launcher: current}, ModelPick{Launcher: def})
}

// SwitchConfigDir is the Claude Code profile a new segment on engine starts in: requested when a switch names one,
// else the assistant model binding's, for the native Claude Code launcher only. Runtime and external Claude adapters
// reject config_dir; sending one there would turn a valid switch into a prepare failure.
func (c *Component) SwitchConfigDir(ctx context.Context, engine, requested string) (string, error) {
	if engine != "claude" {
		return "", nil
	}
	if requested != "" {
		return requested, nil
	}
	binding, err := c.ResolveModel(ctx, "assistant")
	return binding.ConfigDir, err
}

// SignedOutFallback reports whether a direction Clear on machine should start its new conversation on ran, the
// launcher the conversation's session last ran on, instead of target, its current pick. A pick saved in place before
// the private profile boundary was checked can leave a conversation whose sends are refused; Clear then starts a new
// Claude Code conversation on target in its new-conversation profile, which the node refuses (not_logged_in) when
// Claude Code says it is signed out. Only that case moves: both launchers run Claude Code, target is not a managed
// connection (whose credentials need no sign-in), ran can run assistant conversations there, and the node answers
// claude.auth_status for that profile with signed out. Anything unknown keeps target, and the node's refusal says why.
func (c *Component) SignedOutFallback(ctx context.Context, machine, target, ran string) bool {
	if ran == "" || ran == target || proto.IsExternalLauncher(target) || proto.IsExternalLauncher(ran) {
		return false
	}
	if _, managed := c.ManagedNamed(ctx, target); managed || AssistantKind(c.LauncherAgent(ctx, machine, target)) != "claude" ||
		AssistantKind(c.LauncherAgent(ctx, machine, ran)) != "claude" || c.ModelPickRefusal(ctx, machine, ran, c.host.Lang(ctx), false) != nil {
		return false
	}
	dir, err := c.SwitchConfigDir(ctx, "claude", "")
	if err != nil {
		return false
	}
	params, err := json.Marshal(map[string]string{"name": target, "purpose": "assistant", "config_dir": dir})
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	raw, err := c.host.PhysicalDeviceLayer().CallNode(ctx, machine, assistantwire.DeviceClaudeAuthStatus, params)
	var st proto.ClaudeAuthStatus
	return err == nil && json.Unmarshal(raw, &st) == nil && st.State == proto.ClaudeNotLoggedIn
}
