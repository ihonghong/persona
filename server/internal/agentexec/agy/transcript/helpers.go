package transcript

import (
	"github.com/nwverse/persona/server/internal/agentexec/agy/promptnotice"
	"github.com/nwverse/persona/server/internal/compat"
)

func cleanUserText(text string) string { return compat.CleanAgyUserText(text) }

// InterruptedErrorStep reports an interrupted/cancelled error step.
func InterruptedErrorStep(step AgyStep) bool {
	return promptnotice.InterruptedErrorStep(step.typ, step.status, step.error, step.content)
}

// CancelledErrorStep reports a cancelled error step.
func CancelledErrorStep(step AgyStep) bool {
	return promptnotice.CancelledErrorStep(step.typ, step.status)
}
