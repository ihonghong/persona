package collab

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// A roundtable group: the owner, a chair and two speakers, all reached by the fake transport.
func newRoundtableGroup(t *testing.T, eng *Engine) collabwire.GroupID {
	t.Helper()
	ctx := context.Background()
	g, err := eng.CreateGroup(ctx, collabwire.CreateGroupRequest{Name: "Panel", Topic: "Cadence"})
	if err != nil {
		t.Fatal(err)
	}
	conv := func(id string) collabwire.ParticipantBinding {
		return collabwire.ParticipantBinding{EndpointKind: collabwire.BindingEndpointKindPersonaConversation, ConversationID: wireids.ConversationID("conv-" + id)}
	}
	for _, m := range []collabwire.AddMemberRequest{
		{ParticipantID: "owner", DisplayName: "Owner", Kind: collabwire.ParticipantKindHuman, Role: collabwire.GroupMemberRoleOwner,
			Binding: collabwire.ParticipantBinding{EndpointKind: collabwire.BindingEndpointKindHumanDevice}},
		{ParticipantID: "host", DisplayName: "Host", Kind: collabwire.ParticipantKindPersonaAgent, Role: collabwire.GroupMemberRoleChair, Binding: conv("host")},
		{ParticipantID: "ann", DisplayName: "Ann", Kind: collabwire.ParticipantKindPersonaAgent, Role: collabwire.GroupMemberRoleMember, Binding: conv("ann")},
		{ParticipantID: "bob", DisplayName: "Bob", Kind: collabwire.ParticipantKindPersonaAgent, Role: collabwire.GroupMemberRoleMember, Binding: conv("bob")},
	} {
		m.GroupID = g.ID
		if _, err := eng.AddMember(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	return g.ID
}

func summaryRun(t *testing.T, x *Executor, group collabwire.GroupID, run collabwire.GroupRunID) error {
	t.Helper()
	done := make(chan error, 1)
	x.Summarize(group, run, "English", func(err error) { done <- err })
	return <-done
}

// The owner's summary of a roundtable that waits for its chair closes it as converged, with the chair's words.
func TestSummarizeClosesARoundtableWaitingForItsChair(t *testing.T) {
	eng := NewEngine(NewMemoryStore())
	tr := newFakeTransport()
	tr.answers["ann"], tr.answers["bob"], tr.answers["host"] = "two weeks", "monthly", "Ann: two weeks; Bob objects: monthly."
	x := startExecutor(t, eng, tr)
	ctx := context.Background()
	group := newRoundtableGroup(t, eng)
	run, err := eng.StartRoundtable(ctx, collabwire.StartRoundtableRequest{GroupID: group, Topic: "Cadence", AutoConfirm: true,
		InitiatedByID: "owner", Policy: collabwire.RunPolicy{Mode: collabwire.RunPolicyModeRoundtable, ChairID: "host",
			ParticipantOrder: []collabwire.ParticipantID{"bob"}}})
	if err != nil {
		t.Fatal(err)
	}
	x.Wait()
	if got := tr.dispatched(); len(got) != 1 || got[0] != "bob" {
		t.Fatalf("ParticipantOrder [bob] dispatched %v", got)
	}
	if r, _ := eng.SummaryRun(ctx, group); r.ID != run.ID {
		t.Fatalf("SummaryRun = %s, want %s", r.ID, run.ID)
	}
	if err := summaryRun(t, x, group, run.ID); err != nil {
		t.Fatal(err)
	}
	after, _ := eng.GetRun(ctx, run.ID)
	if after.Status != collabwire.GroupRunStatusConverged {
		t.Fatalf("run %s, want converged", after.Status)
	}
	if p := tr.prompts["host"]; !strings.Contains(p, "Bob: monthly") || !strings.Contains(p, "Write the summary in English.") {
		t.Fatalf("the chair's prompt:\n%s", p)
	}
	msgs, _ := eng.listAllMessages(ctx, group)
	last := msgs[len(msgs)-1]
	if last.Kind != collabwire.GroupMessageKindChairSummary || last.SenderID != "host" || last.TurnID == "" || last.Text != tr.answers["host"] {
		t.Fatalf("last message %+v", last)
	}
}

// A later handoff cannot renew a revoked chair permit.
func TestSummarizeAfterATakeoverCannotReopenTheRoundtable(t *testing.T) {
	eng := NewEngine(NewMemoryStore())
	tr := newFakeTransport()
	tr.answers["ann"], tr.answers["bob"], tr.answers["host"] = "two weeks", "monthly", "sum"
	x := startExecutor(t, eng, tr)
	ctx := context.Background()
	group := newRoundtableGroup(t, eng)
	run, err := eng.StartRoundtable(ctx, collabwire.StartRoundtableRequest{GroupID: group, Topic: "Cadence", AutoConfirm: true,
		InitiatedByID: "owner", Policy: collabwire.RunPolicy{Mode: collabwire.RunPolicyModeRoundtable, ChairID: "host"}})
	if err != nil {
		t.Fatal(err)
	}
	x.Wait()
	if _, _, err := eng.Takeover(ctx, group, "owner", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{GroupID: group, SenderID: "owner", Text: "@ann and the QA week?",
		Mentions: []collabwire.ParticipantID{"ann"}}); err != nil {
		t.Fatal(err)
	}
	x.Wait()
	if r, _ := eng.SummaryRun(ctx, group); r.ID != run.ID {
		t.Fatalf("SummaryRun = %s, want the roundtable %s", r.ID, run.ID)
	}
	before, _ := eng.GetRun(ctx, run.ID)
	if err := summaryRun(t, x, group, run.ID); err != ErrInvalidTransition {
		t.Fatalf("expected a revoked roundtable, got %v", err)
	}
	after, _ := eng.GetRun(ctx, run.ID)
	if after.Status != before.Status || after.Status != collabwire.GroupRunStatusPaused || tr.prompts["host"] != "" {
		t.Fatalf("revoked summary dispatched: %+v", after)
	}
}

// No chair, no summary; nothing is posted.
func TestSummarizeNeedsAChair(t *testing.T) {
	eng := NewEngine(NewMemoryStore())
	tr := newFakeTransport()
	x := startExecutor(t, eng, tr)
	ctx := context.Background()
	group := newRelayGroup(t, eng)
	res, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{GroupID: group, SenderID: "owner", Text: "@codex go",
		Mentions: []collabwire.ParticipantID{"codex"}})
	if err != nil || res.Run == nil {
		t.Fatalf("%v %v", res, err)
	}
	x.Wait()
	if err := summaryRun(t, x, group, res.Run.ID); err != ErrNoChair {
		t.Fatalf("err = %v, want ErrNoChair", err)
	}
	if _, err := eng.PostChairSummary(ctx, group, res.Run.ID, "codex", " "); err == nil {
		t.Fatal("an empty summary was posted")
	}
}

func TestSummarizeRevokesPendingChairTurn(t *testing.T) {
	ctx := context.Background()
	eng := NewEngine(NewMemoryStore())
	tr := newFakeTransport()
	tr.answers["bob"], tr.answers["host"], tr.block["host"] = "first turn", "late summary", true
	x := startExecutor(t, eng, tr)
	group := newRoundtableGroup(t, eng)
	run, err := eng.StartRoundtable(ctx, collabwire.StartRoundtableRequest{GroupID: group, Topic: "Review", AutoConfirm: true,
		InitiatedByID: "owner", Policy: collabwire.RunPolicy{Mode: collabwire.RunPolicyModeRoundtable, ChairID: "host", ParticipantOrder: []collabwire.ParticipantID{"bob"}}})
	if err != nil {
		t.Fatal(err)
	}
	waitStarted(t, tr, "bob")
	x.Wait()
	done := make(chan error, 1)
	x.Summarize(group, run.ID, "English", func(err error) { done <- err })
	waitStarted(t, tr, "host")
	current, err := eng.GetRun(ctx, run.ID)
	if err != nil || current.ActiveTurn == nil || current.ActiveTurn.SpeakerID != "host" {
		t.Fatalf("missing chair permit: %+v, %v", current, err)
	}
	if err := summaryRun(t, x, group, run.ID); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("duplicate chair request: %v", err)
	}
	if _, _, err := eng.Takeover(ctx, group, "owner", "interrupt"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("revoked summary: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("chair approval was not canceled")
	}
	msgs, err := eng.listAllMessages(ctx, group)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if m.Kind == collabwire.GroupMessageKindChairSummary {
			t.Fatal("published a revoked chair answer")
		}
	}
}
