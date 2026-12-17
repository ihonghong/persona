package rolepipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type fakeConnector string

func (fakeConnector) ConnectorTool(string) bool { return true }
func (c fakeConnector) CallTool(context.Context, string, string, string, json.RawMessage, bool) (proto.ToolResult, bool) {
	return proto.TextResult("External data:\n"+string(c), false), true
}

func TestPersonalStageDiscoveryUsesConnectorPermissions(t *testing.T) {
	const catalog fakeConnector = `{"accounts":[
   {"account_id":"read","status":"active","assistant_control":"read","can_start":true},
   {"account_id":"paused","status":"paused","assistant_control":"auto","can_start":true},
   {"name":"Research","account_id":"a","status":"active","assistant_control":"confirm","can_start":true,
    "sessions":[{"session_key":"chat","can_send":true},{"session_key":"readonly","can_send":false}]},
   {"name":"Review","account_id":"b","status":"active","assistant_control":"follow","sessions":[
    {"session_key":"check","can_send":true,"follow_lease":{"status":"active","remaining_turns":2,"allow_background":true}}]}
 ]}`
	list := PersonalAgents(t.Context(), catalog, "")
	if len(list) != 3 || list[0].AccountID != "a" || list[1].SessionKey != "chat" || !list[2].Background {
		t.Fatal(list)
	}
	target := &assistantwire.RolePersonalAgent{AccountID: "a", SessionKey: "chat", Background: true}
	if got, err := Resolve(t.Context(), catalog, target); err != nil || got.Background {
		t.Fatalf("unexpected background access: %+v %v", got, err)
	}
	target.SessionKey = "check"
	if _, err := Resolve(t.Context(), catalog, target); err == nil {
		t.Fatal("session from a different account")
	}
	_, err := Normalize("t", "test", assistantwire.RolePipelineStartRequest{Stages: []assistantwire.RolePipelineStage{{Role: "@dev", Prompt: "fix", PersonalAgent: target}}}, 2, time.Now(), rulesTestRoles())
	if err == nil {
		t.Fatal("personal Agent was allowed to use a local worktree")
	}
}

func TestPersonalStageRejectsUnrelatedOrIncompleteResponses(t *testing.T) {
	now := time.Now()
	p := testPipeline(t, 2)
	p.Stages[0].PersonalAgent = &assistantwire.RolePersonalAgent{AccountID: "a"}
	p.PersonalTurn = &assistantwire.RolePersonalTurn{ID: "expected", SessionKey: "chat", StartedAt: now}
	reply := func(key, role, turn string, truncated bool) fakeConnector {
		text := fmt.Sprintf(`{"turn":%q,"kind":"done","artifact_ref":"result.md"}`, turn)
		return fakeConnector(fmt.Sprintf(`{"session_key":%q,"status":"idle","messages":[{"role":%q,"text":%q,"truncated":%t}]}`, key, role, text, truncated))
	}
	for _, c := range []fakeConnector{reply("other", "assistant", "expected", false), reply("chat", "user", "expected", false), reply("chat", "assistant", "old", false), reply("chat", "assistant", "expected", true)} {
		if got := Poll(t.Context(), c, p, now); got != nil {
			t.Fatalf("accepted %+v", got)
		}
	}
	valid := reply("chat", "assistant", "expected", false)
	if got := Poll(t.Context(), valid, p, now); got == nil || got.ArtifactRef != "result.md" {
		t.Fatal(got)
	}
	if got := Poll(t.Context(), valid, p, now.Add(25*time.Hour)); got == nil || got.Kind != assistantwire.RoleReceiptBlocked {
		t.Fatal("missing timeout")
	}
	p.State = assistantwire.RolePipelineCancelled
	if got := Poll(t.Context(), valid, p, now); got != nil {
		t.Fatal("cancelled turn advanced")
	}
}

func TestPersonalStageReviewChecksProducedCommit(t *testing.T) {
	p := testPipeline(t, 2)
	p.Stages[2].PersonalAgent = &assistantwire.RolePersonalAgent{AccountID: "b", SessionKey: "review"}
	p.PersonalTurn = &assistantwire.RolePersonalTurn{ID: "turn", SessionKey: "review", StartedAt: time.Now()}
	p.Current = 2
	p.StageHeads = []string{"", strings.Repeat("f", 40), ""}
	if !strings.Contains(StageMessage(p, 2, "en", "review", ""), p.StageHeads[1]) {
		t.Fatal("missing exact head in review instructions")
	}
	text := fmt.Sprintf(`{"turn":"turn","kind":"done","head":"%s","verdict":"pass"}`, strings.Repeat("a", 40))
	c := fakeConnector(fmt.Sprintf(`{"session_key":"review","messages":[{"role":"assistant","text":%q}]}`, text))
	got := Poll(t.Context(), c, p, time.Now())
	if got == nil {
		t.Fatal("no review result")
	}
	if _, err := Decide(p, *got, time.Now()); err == nil {
		t.Fatal("approved a different commit")
	}
}

func TestPersonalAgentCannotJoinParallelVerification(t *testing.T) {
	_, err := Normalize("t1", "Parallel verify", assistantwire.RolePipelineStartRequest{Stages: []assistantwire.RolePipelineStage{
		{Role: "@dev", Kind: assistantwire.RoleStageImplement, Prompt: "fix it"},
		{Role: "@review", Kind: assistantwire.RoleStageReview, ParallelRoles: []assistantwire.CollaborationRoleSlug{"@review", "@qa"}, Prompt: "verify it",
			PersonalAgent: &assistantwire.RolePersonalAgent{AccountID: "a", Name: "Team"}},
	}}, 2, time.Now(), parallelRoles())
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("personal Agent joined a parallel group: %v", err)
	}
}

func TestPersonalTurnGuardAndHotSwap(t *testing.T) {
	p := testPipeline(t, 2)
	p.Stages[2].PersonalAgent = &assistantwire.RolePersonalAgent{AccountID: "b"}
	p.Current = 2
	p.PersonalTurn = &assistantwire.RolePersonalTurn{ID: "turn", SessionKey: "chat"}
	if CheckTurn(p, "") == nil || CheckTurn(p, "other") == nil || CheckTurn(p, "turn") != nil {
		t.Fatal("a receipt outside the live turn was admitted")
	}
	if !errors.Is(HotSwapPersonal(p, 2, "@review", assistantwire.RolePipelineHotSwapRequest{Role: "@codeinsight", Model: "x"}, time.Now()), ErrInvalid) {
		t.Fatal("a runtime override reached a personal stage")
	}
	if err := HotSwapPersonal(p, 2, "@review", assistantwire.RolePipelineHotSwapRequest{Role: "@codeinsight"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if p.PersonalTurn.ID != "" || p.Stages[2].PersonalAgent.SessionKey != "chat" || len(p.HotSwaps) != 1 {
		t.Fatalf("swap kept the old turn or lost the conversation: %+v", p)
	}
	p.Current = 0
	if CheckTurn(p, "") != nil || CheckTurn(p, "turn") == nil {
		t.Fatal("terminal stage guard")
	}
}

type personalStartReader struct {
	off   bool
	p     *assistantwire.RolePipeline
	err   error
	loads int
}

func (r *personalStartReader) On(context.Context) bool { return !r.off }
func (r *personalStartReader) Load(context.Context) (*assistantwire.RolePipeline, error) {
	r.loads++
	return r.p, r.err
}

func TestPersonalStagePlanRecoveryBeforeSend(t *testing.T) {
	readErr := errors.New("read failed")
	for _, tc := range []struct {
		name         string
		off, missing bool
		err          error
		current      int
		state        assistantwire.RolePipelineState
		turn         *assistantwire.RolePersonalTurn
		keep         bool
	}{
		{name: "disabled", off: true, keep: true},
		{name: "read error", err: readErr},
		{name: "missing pipeline", missing: true},
		{name: "before claim"},
		{name: "awaiting owner", turn: &assistantwire.RolePersonalTurn{}, keep: true},
		{name: "delivery unconfirmed", turn: &assistantwire.RolePersonalTurn{ID: "sent"}, keep: true},
		{name: "investigating", turn: &assistantwire.RolePersonalTurn{ID: "sent", SessionKey: "research"}, keep: true},
		{name: "rework before claim", state: assistantwire.RolePipelineStateRework},
		{name: "blocked", state: assistantwire.RolePipelineNeedsUser, keep: true},
		{name: "cancelled", state: assistantwire.RolePipelineCancelled, keep: true},
		{name: "terminal stage", current: 1, turn: &assistantwire.RolePersonalTurn{ID: "old"}},
		{name: "negative stage", current: -1},
		{name: "past last stage", current: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := testPipeline(t, 2)
			p.Stages[0].PersonalAgent = &assistantwire.RolePersonalAgent{AccountID: "a"}
			p.Current, p.PersonalTurn = tc.current, tc.turn
			if tc.state != "" {
				p.State = tc.state
			}
			if tc.missing {
				p = nil
			}
			r := &personalStartReader{p: p, off: tc.off, err: tc.err}
			keep, err := PreservePersonalStart(t.Context(), r)
			if keep != tc.keep || !errors.Is(err, tc.err) {
				t.Fatalf("got keep=%t err=%v, want keep=%t err=%v", keep, err, tc.keep, tc.err)
			}
			if tc.off && r.loads != 0 || !tc.off && r.loads != 1 {
				t.Fatalf("Labs off=%t, loaded %d times", tc.off, r.loads)
			}
		})
	}
}
