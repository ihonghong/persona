package askvalidation

import (
	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/askround/askroundwire"
)

// WhyOwners are the accepted why_owner reasons (the owner is the only one who can decide). They mirror decision.go's
// list; the root keeps its own copy for the unrelated ask_escalate parser.
var WhyOwners = []string{"irreversible", "visible_to_others", "priority", "acceptance", "only_owner_knows"}

// OwnerActions are the accepted owner-performed personal actions.
var OwnerActions = []string{"personal_unlock", "login", "second_factor", "experience_check", "spending"}

// Call is the parsed ask_user arguments. The shape lives in the askroundwire contract so the validator and the root
// share one record without the library package owning an exported-field record the ratchet counts.
type Call = askroundwire.AskUserArgs

// DeadlineArgs and Deadline are the deadline shapes askround owns, re-exported for the root aliases.
type DeadlineArgs = askround.DeadlineArgs

// Deadline is the parsed deadline result.
type Deadline = askround.Deadline
