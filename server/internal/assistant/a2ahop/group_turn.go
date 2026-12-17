package a2ahop

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const groupPrefix = "collab:"

var errTurn = errors.New("collaboration turn is unavailable")

// GroupTurns holds the current manager generation's live permits. The task
// itself remains durable. A restarted worker cannot dispatch a queued message
// on the authority of a persisted owner string alone.
type GroupTurns struct {
	mu     sync.Mutex
	active map[string]*groupTurn
}

type groupTurn struct {
	ctx           context.Context
	check         func(context.Context) error
	target        assistantwire.A2AEndpoint
	request, text string
	ready         chan struct{}
	id            string
}

// GroupOwner recognizes only the internal owner namespace. Machine, session
// and device owners have disjoint prefixes.
func GroupOwner(owner string) bool { return strings.HasPrefix(owner, groupPrefix) }

// GroupVisible prevents a recipient from reading a queued or withdrawn request
// through the ordinary A2A inbox before its delivery has been acknowledged.
func GroupVisible(owner, caller string, events []assistantwire.A2AEvent) bool {
	return owner == caller || !GroupOwner(owner) || len(events) > 0 && events[0].Delivery == relaypriority.A2ADelivered
}

// Live checks the exact persisted task, including the race where a worker
// claims its row before the enqueue operation returns the server task ID.
func (b *GroupTurns) Live(ctx context.Context, owner, id, request string, target assistantwire.A2AEndpoint, text string) bool {
	b.mu.Lock()
	t := b.active[owner]
	b.mu.Unlock()
	if t == nil || id == "" || request != t.request || target != t.target || text != t.text {
		return false
	}
	select {
	case <-ctx.Done():
		return false
	case <-t.ctx.Done():
		return false
	case <-t.ready:
	}
	if id != t.id || t.ctx.Err() != nil || t.check(ctx) != nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.active[owner] == t && ctx.Err() == nil && t.ctx.Err() == nil
}

// GroupSource distinguishes manager-originated work from an owner message,
// without attaching another conversation's identity.
func GroupSource(owner string) *proto.MessageSource {
	return &proto.MessageSource{Kind: proto.SourceConversation, Title: "Persona · " + owner}
}

// Dispatch registers a lease before enqueueing a fresh request. The only
// operations available to the caller concern this exact, server-derived turn.
func (b *GroupTurns) Dispatch(ctx context.Context, req collabwire.TurnDispatchRequest,
	live func(context.Context) error,
	resolve func(context.Context, string) (proto.Session, error),
	allow func(context.Context, assistantwire.A2AEndpoint, bool) bool,
	start func(string, string, assistantwire.A2AEndpoint) (string, error),
	read func(string, string) (assistantwire.A2ATaskView, error),
	cancel func(string, string),
) (collabwire.TurnDispatchOutput, error) {
	var empty collabwire.TurnDispatchOutput
	m, p := req.Member, req.Permit
	if live == nil || p.GroupID == "" || p.RunID == "" || p.TurnID == "" || p.SpeakerID == "" ||
		!collabwire.PermitMatches(p, req.Context.Permit) || m.GroupID != p.GroupID || m.ParticipantID != p.SpeakerID ||
		m.Role == collabwire.GroupMemberRoleObserver || !relaypriority.ValidA2AText(req.Prompt) {
		return empty, errTurn
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	if err := live(ctx); err != nil {
		return empty, err
	}
	var to assistantwire.A2AEndpoint
	persona := m.Binding.EndpointKind == collabwire.BindingEndpointKindPersonaConversation
	switch {
	case persona && (m.Kind == collabwire.ParticipantKindPersonaAgent || m.Kind == collabwire.ParticipantKindLeaderAgent):
		id := string(m.Binding.ConversationID)
		if !relaypriority.ValidA2AID(id) {
			return empty, errTurn
		}
		row, err := resolve(ctx, id)
		if err != nil || row.SessionID != id || !row.Assistant {
			return empty, errTurn
		}
		to = assistantwire.A2AEndpoint{Machine: row.MachineID, Session: id}
	case m.Binding.EndpointKind == collabwire.BindingEndpointKindCodingA2a &&
		m.Kind == collabwire.ParticipantKindCodingAgent && m.Binding.AgentRef != nil:
		to = assistantwire.A2AEndpoint{Machine: string(m.Binding.AgentRef.Machine), Session: string(m.Binding.AgentRef.Session)}
	default:
		return empty, errTurn
	}
	if !relaypriority.ValidA2AID(to.Machine) || !relaypriority.ValidA2AID(to.Session) {
		return empty, errTurn
	}
	// The engine, not the model, allocates all three IDs and the epoch.
	owner := fmt.Sprintf("%s%s/%s/%d/%s", groupPrefix, p.GroupID, p.RunID, p.Epoch, p.TurnID)
	request := "turn-" + string(p.TurnID)
	check := func(ctx context.Context) error {
		if !allow(ctx, to, persona) {
			return errTurn
		}
		return live(ctx)
	}
	if err := check(ctx); err != nil {
		return empty, err
	}
	b.mu.Lock()
	if _, busy := b.active[owner]; busy {
		b.mu.Unlock()
		return empty, errTurn
	}
	if b.active == nil {
		b.active = make(map[string]*groupTurn)
	}
	slot := &groupTurn{ctx: ctx, check: check, target: to, request: request, text: req.Prompt, ready: make(chan struct{})}
	b.active[owner] = slot
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		delete(b.active, owner)
		b.mu.Unlock()
	}()
	id, err := start(owner, request, to)
	if err == nil {
		slot.id = id
	}
	close(slot.ready)
	if err != nil || id == "" {
		return empty, errTurn
	}
	// Cancellation never interrupts a receiver's session. At most it
	// discards this turn's queued work, or closes its input request.
	defer cancel(owner, id)
	poll := time.NewTicker(time.Second)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			return empty, ctx.Err()
		case <-poll.C:
		}
		if err := live(ctx); err != nil {
			return empty, err
		}
		task, err := read(owner, id)
		if err != nil {
			return empty, err
		}
		if task.ID != id || task.Target != to || task.Source != (assistantwire.A2AEndpoint{}) || len(task.Events) == 0 {
			return empty, errTurn
		}
		input := task.Events[0]
		if input.ID != request || input.Kind != "message" || input.Text != req.Prompt {
			return empty, errTurn
		}
		switch task.State {
		case "submitted", "queued", "working", "auth_required":
			continue
		case "completed", "input_required":
			if input.Delivery != relaypriority.A2ADelivered || check(ctx) != nil {
				return empty, errTurn
			}
			for i := len(task.Events) - 1; i > 0; i-- {
				e := task.Events[i]
				if e.Kind == "status" && e.State == task.State && strings.TrimSpace(e.Text) != "" {
					return collabwire.TurnDispatchOutput{Text: e.Text}, nil
				}
			}
		}
		return empty, errTurn
	}
}
