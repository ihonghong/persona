package a2ahop

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func codingTurn() collabwire.TurnDispatchRequest {
	p := collabwire.TurnPermit{GroupID: "g", RunID: "r", TurnID: "turn", SpeakerID: "dev", Epoch: 2}
	return collabwire.TurnDispatchRequest{
		Permit: p, Context: collabwire.TurnContextPack{Permit: p, GroupName: "Review"}, Prompt: "Review the change",
		Member: collabwire.GroupMember{
			GroupID: "g", ParticipantID: "dev", Kind: collabwire.ParticipantKindCodingAgent, Role: collabwire.GroupMemberRoleMember,
			Binding: collabwire.ParticipantBinding{EndpointKind: collabwire.BindingEndpointKindCodingA2a, AgentRef: &wireids.AgentRef{Machine: "box", Session: "dev-1"}},
		},
	}
}

func TestGroupTurnReceiptAndLease(t *testing.T) {
	for _, mode := range []string{"success", "input", "stale", "task", "target", "source", "event", "sender", "approval", "failure", "queued", "progress"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				var b, fresh GroupTurns
				req := codingTurn()
				to := assistantwire.A2AEndpoint{Machine: "box", Session: "dev-1"}
				var owner, request string
				open, revoked := true, false
				reads, releases := 0, 0
				live := func(context.Context) error {
					if revoked {
						return errors.New("revoked")
					}
					return nil
				}
				allow := func(_ context.Context, target assistantwire.A2AEndpoint, persona bool) bool {
					return open && target == to && !persona
				}
				start := func(o, r string, target assistantwire.A2AEndpoint) (string, error) {
					if !GroupOwner(o) || GroupOwner("session:"+o) || GroupOwner("device:"+o) || GroupSource(o).ConversationID != "" || target != to {
						t.Fatalf("unexpected actor or target: %q %+v", o, target)
					}
					owner, request = o, r
					return "task-1", nil
				}
				read := func(o, id string) (assistantwire.A2ATaskView, error) {
					reads++
					if o != owner || id != "task-1" || !b.Live(ctx, o, id, request, to, req.Prompt) {
						t.Fatal("missing lease for this request")
					}
					if fresh.Live(ctx, o, id, request, to, req.Prompt) || b.Live(ctx, o, id, request, to, "substitute") ||
						b.Live(ctx, o, "wrong", request, to, req.Prompt) || b.Live(ctx, o, id, "wrong", to, req.Prompt) {
						t.Fatal("lease survived restart or allowed mismatched delivery")
					}
					v := assistantwire.A2ATaskView{ID: id, Target: to, State: "completed", Events: []assistantwire.A2AEvent{
						{Kind: "message", ID: request, Text: req.Prompt, Delivery: relaypriority.A2ADelivered},
						{Kind: "status", State: "completed", Text: "Answer"},
						{Kind: "connection", Text: "Not an answer"},
					}}
					if reads == 1 {
						v.State = "auth_required"
						return v, nil
					}
					switch mode {
					case "input":
						v.State = "input_required"
						v.Events[1].State = v.State
					case "stale":
						revoked = true
					case "task":
						v.ID = "other"
					case "target":
						v.Target.Session = "other"
					case "source":
						v.Source = to
					case "event":
						v.Events[0].ID = "other"
					case "sender":
						v.Events[0].Text = "other"
					case "approval":
						open = false
					case "failure":
						v.State = "failed"
					case "queued":
						v.Events[0].Delivery = "discarded"
					case "progress":
						v.Events[1].Kind = "progress"
					}
					return v, nil
				}
				out, err := b.Dispatch(ctx, req, live, nil, allow, start, read, func(o, id string) {
					if o != owner || id != "task-1" {
						t.Fatal("wrong cancellation scope")
					}
					releases++
				})
				success := mode == "success" || mode == "input"
				if (err == nil) != success || success && out.Text != "Answer" || !success && out.Text != "" ||
					reads != 2 || releases != 1 || b.Live(ctx, owner, "task-1", request, to, req.Prompt) {
					t.Fatalf("output=%q err=%v reads=%d releases=%d", out.Text, err, reads, releases)
				}
			})
		})
	}
}

func TestGroupTurnRefusesInvalidLeaseOrEndpoint(t *testing.T) {
	for _, mode := range []string{"denied", "no lease", "stale", "speaker", "observer", "prefix", "wrong kind", "no conversation"} {
		t.Run(mode, func(t *testing.T) {
			var b GroupTurns
			req := codingTurn()
			live := func(context.Context) error { return nil }
			switch mode {
			case "no lease":
				live = nil
			case "stale":
				req.Permit.Epoch++
			case "speaker":
				req.Member.ParticipantID = "other"
			case "observer":
				req.Member.Role = collabwire.GroupMemberRoleObserver
			case "wrong kind":
				req.Member.Kind = collabwire.ParticipantKindPersonaAgent
			case "prefix", "no conversation":
				req.Member.Kind = collabwire.ParticipantKindPersonaAgent
				req.Member.Binding = collabwire.ParticipantBinding{EndpointKind: collabwire.BindingEndpointKindPersonaConversation, ConversationID: "prefix-1"}
			}
			resolve := func(context.Context, string) (proto.Session, error) {
				return proto.Session{Assistant: true, MachineID: "box", SessionID: "prefix-1-full"}, nil
			}
			if mode == "no conversation" {
				req.Member.Binding.ConversationID = ""
			}
			_, err := b.Dispatch(t.Context(), req, live, resolve, func(context.Context, assistantwire.A2AEndpoint, bool) bool { return mode != "denied" }, nil, nil, nil)
			if err == nil {
				t.Fatal("invalid request was accepted")
			}
		})
	}
}

// The durable worker may see a task before the caller has received its ID.
// Delivery must wait for the ID, then stop if the owner revoked the turn.
func TestGroupTurnEarlyClaimAndReplay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		req := codingTurn()
		to := assistantwire.A2AEndpoint{Machine: "box", Session: "dev-1"}
		var b GroupTurns
		started, finish := make(chan struct{}), make(chan struct{})
		var owner, request string
		start := func(o, r string, target assistantwire.A2AEndpoint) (string, error) {
			owner, request = o, r
			close(started)
			<-finish
			return "task", nil
		}
		live := func(ctx context.Context) error { return ctx.Err() }
		allow := func(context.Context, assistantwire.A2AEndpoint, bool) bool { return true }
		done := make(chan error, 1)
		go func() {
			_, err := b.Dispatch(ctx, req, live, nil, allow, start, nil, func(o, id string) {
				if o != owner || id != "task" {
					t.Error("canceling unrelated work")
				}
			})
			done <- err
		}()
		<-started
		claimed := make(chan bool, 1)
		go func() { claimed <- b.Live(ctx, owner, "task", request, to, req.Prompt) }()
		synctest.Wait()
		select {
		case <-claimed:
			t.Fatal("worker acted before task identity was known")
		default:
		}
		if _, err := b.Dispatch(ctx, req, live, nil, allow, nil, nil, nil); err == nil {
			t.Fatal("second delivery of an active turn")
		}
		close(finish)
		if !<-claimed {
			t.Fatal("matching claim refused")
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation: %v", err)
		}
		if b.Live(context.WithoutCancel(ctx), owner, "task", request, to, req.Prompt) {
			t.Fatal("canceled claim still live")
		}
	})
}

func TestGroupTurnInboxVisibility(t *testing.T) {
	const owner, session = "collab:g/r/1/t", "session:box/dev"
	if GroupVisible(owner, session, nil) || !GroupVisible(owner, owner, nil) || !GroupVisible(session, owner, nil) {
		t.Fatal("group request visible before enqueue, or unrelated task hidden")
	}
	for _, delivery := range []string{"queued", "sending", "uncertain", "discarded", "unconfirmed", "delivered"} {
		events := []assistantwire.A2AEvent{{Kind: "message", Delivery: delivery}, {Kind: "status", Delivery: "delivered"}}
		if GroupVisible(owner, session, events) != (delivery == "delivered") {
			t.Fatalf("unexpected recipient access when delivery=%s", delivery)
		}
	}
}
