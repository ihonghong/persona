package assistant

// This overlay exists only in the live-stack test binary. The manager owns the entire lifecycle after a
// synthetic planner proposes the two stages. Shorten the production connector polling interval for this test.
import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func FixtureWorkflow(ctx context.Context, s *Service, dir string, seed bool) error {
	clubAgentPollEvery = 400 * time.Millisecond
	if !seed {
		return nil
	}
	now := time.Now().UTC()
	spec := &assistantwire.RolePipelinePlanSpec{Enabled: true, Stages: []assistantwire.RolePipelineStage{
		{ID: "investigate", Role: "@codeinsight", Kind: "investigate", ReadOnly: true, Prompt: "Read retry.go and report the failing condition.", Contract: assistantwire.RolePipelineStageContract{Artifact: true}},
		{ID: "implement", Role: "@dev", Kind: "implement", Prompt: "Correct the retry limit, test the boundary and commit.", Contract: assistantwire.RolePipelineStageContract{Commit: true}},
	}}
	p := &TaskPlan{ID: "plan_workflow", Conversation: "main-chat", State: planOpen, CreatedAt: now, UpdatedAt: now,
		Tasks: []PlanTask{{Title: "Retry limit · 3 attempts", Prompt: "Limit transient failures to three attempts. Include a regression test.", Machine: "box", Cwd: dir, Role: "worker", DoneWhen: []string{"The regression test proves the three-attempt limit."}, RolePipeline: spec}}}
	if err := s.savePlan(ctx, p); err != nil {
		return err
	}
	if _, err := s.appendFeed(ctx, p.Conversation, feedPlan, p.ID, map[string]any{"plan": p}); err != nil {
		return err
	}
	s.publishTaskPlan(ctx, p)
	return nil
}
