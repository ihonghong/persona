package node

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestSummarizeAgyTurnClassifies503NoCapacity(t *testing.T) {
	const msg = "API error (attempt 1): transport error (Unavailable, HTTP 503): No capacity available for model gemini-4-neon-high"

	// Structured TurnError from integrations/antigravity/src/errors.ts passes through intact.
	structured := summarizeAgyTurn([]agyStep{*newAgyStep().SetSeq(1).SetType("USER_INPUT").SetSource("USER_EXPLICIT").SetContent("Run tests"), *newAgyStep().SetSeq(2).SetType("ERROR_MESSAGE").SetContent(msg).SetTurnError(newAgyStepTurnError().SetTurnError(msg).SetTurnErrorKind(proto.TurnErrorTransient).SetTurnErrorCode(proto.TurnErrorCapacityUnavailable))})
	if structured.TurnErrorKind() != proto.TurnErrorTransient || structured.TurnErrorCode() != proto.TurnErrorCapacityUnavailable {
		t.Fatalf("structured 503: kind=%q code=%q, want transient/%s", structured.TurnErrorKind(), structured.TurnErrorCode(), proto.TurnErrorCapacityUnavailable)
	}

	// Text-only exported step (without structured TurnError) falls back to transient + capacity_unavailable.
	exported := summarizeAgyTurn([]agyStep{*newAgyStep().SetSeq(1).SetType("USER_INPUT").SetSource("USER_EXPLICIT").SetContent("Run tests"), *newAgyStep().SetSeq(2).SetType("ERROR_MESSAGE").SetError(msg)})
	if exported.TurnErrorKind() != proto.TurnErrorTransient || exported.TurnErrorCode() != proto.TurnErrorCapacityUnavailable {
		t.Fatalf("exported 503: kind=%q code=%q, want transient/%s", exported.TurnErrorKind(), exported.TurnErrorCode(), proto.TurnErrorCapacityUnavailable)
	}

	// Real usage-limit quota exhaustion must keep usage_limit and must not become capacity_unavailable.
	quota := summarizeAgyTurn([]agyStep{*newAgyStep().SetSeq(1).SetType("USER_INPUT").SetSource("USER_EXPLICIT").SetContent("Run tests"), *newAgyStep().SetSeq(2).SetType("ERROR_MESSAGE").SetError("Individual quota reached. Resets in 5h.")})
	if quota.TurnErrorKind() != proto.TurnErrorUsageLimit || quota.TurnErrorCode() == proto.TurnErrorCapacityUnavailable {
		t.Fatalf("quota exhaustion misclassified: kind=%q code=%q", quota.TurnErrorKind(), quota.TurnErrorCode())
	}
}
