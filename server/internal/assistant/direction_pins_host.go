package assistant

import (
	"context"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

var (
	_ models.DirectionLeadHost         = modelsHost{}
	_ models.DirectionLeadsHost        = modelsHost{}
	_ models.SwitchAllConversationHost = modelsHost{}
)

// SwitchAllConversation tells Switch all models sid's title, role and default purpose.
func (h modelsHost) SwitchAllConversation(ctx context.Context, machine, sid string) (string, assistantwire.ModelConversationRole, string) {
	s, cfg := h.s, h.s.settings(ctx)
	role, title := assistantwire.ModelConversationRoleOther, ""
	switch {
	case cfg.Main != "" && sid == cfg.Main:
		role, title = assistantwire.ModelConversationRoleMain, mainTitle
	case s.isLeader(ctx, sid):
		role = assistantwire.ModelConversationRoleSupervisor
		if n := s.leaderNames(ctx, []string{sid})[sid]; n != sid {
			title = n
		}
	default:
		if titles, ok := s.conversationTitles(); ok {
			title = strings.TrimSpace(titles[sid].title)
		}
	}
	if title == "" {
		if c, ok := s.session(ctx, s.conversationMachine(ctx, sid, machine), sid); ok {
			title = usableChatTitle(c)
		}
	}
	return title, role, s.conversationModelPurpose(ctx, machine, sid)
}

// DirectionLeads lists Settings.Leaders without the main conversation, in order.
func (h modelsHost) DirectionLeads(ctx context.Context) []string {
	cfg := h.s.settings(ctx)
	var out []string
	for _, id := range cfg.Leaders {
		if id != "" && id != cfg.Main && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

func (h modelsHost) IsDirectionLead(ctx context.Context, sid string) bool {
	return h.s.isLeader(ctx, sid)
}

// taskPinDirection is the direction lead plan task t follows, or "" for neither.
func (s *Service) taskPinDirection(ctx context.Context, t *PlanTask) string {
	if id := strings.TrimSpace(t.DirectionID); id != "" {
		return id
	}
	if id := s.taskDirection(ctx, t); s.isLeader(ctx, id) {
		return id
	}
	return ""
}

// callerDirection is the direction lead an Agent started by conversation self is for: self, when it is a lead.
func (s *Service) callerDirection(ctx context.Context, self string) string {
	if s.isLeader(ctx, self) {
		return self
	}
	return ""
}

// leadPinPick is a direction lead's pin when it has no model of its own and runs the same kind of agent in place.
func (s *Service) leadPinPick(ctx context.Context, machine, sid string) (models.ModelPick, bool) {
	if !s.isLeader(ctx, sid) {
		return models.ModelPick{}, false
	}
	l, model, effort, ok := s.models().DirectionPinLauncher(ctx, sid)
	if !ok {
		return models.ModelPick{}, false
	}
	if _, own, err := s.models().ReadModelPick(ctx, machine, sid); err != nil || own {
		return models.ModelPick{}, false
	}
	row, known := s.session(ctx, machine, sid)
	return convswitch.PlanLeadPin(machine, s.logicalExecutionMachine(ctx, machine, sid), row, known, l, model, effort,
		func(on, name string) string {
			return s.models().LauncherAgent(models.WithUnhidden(ctx, name), on, name)
		},
		func() bool { return s.logicalAdapterPick(ctx, machine, row, l) == nil }, s.models().LauncherLeavesProfile(ctx))
}

func (s *Service) logicalLeadPinPick(ctx context.Context, machine, sid, execMachine, curLauncher, curEngine, curModel string) (models.ModelPick, bool) {
	if !s.isLeader(ctx, sid) {
		return models.ModelPick{}, false
	}
	l, model, effort, ok := s.models().DirectionPinLauncher(ctx, sid)
	if !ok {
		return models.ModelPick{}, false
	}
	return convswitch.PlanLogicalLeadPin(machine, execMachine, curLauncher, curEngine, curModel, l, model, effort,
		func(on, name string) string {
			return s.models().LauncherAgent(models.WithUnhidden(ctx, name), on, name)
		},
		func(on, name string) (string, error) {
			t, err := s.logicalTarget(ctx, on, name)
			return t.Engine, err
		}, s.models().LauncherLeavesProfile(ctx))
}
