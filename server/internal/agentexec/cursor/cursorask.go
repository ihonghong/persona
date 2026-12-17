package cursor

// Cursor CLI approvals as cards (docs/integrations/launchers.md "Work agents"). A Cursor pane that is not in Allow all
// stops at Cursor's own approval box when a command is not in its allowlist (screen.ReadCursorApproval). The node
// lists that box as a permission card beside Codex's (codex.interactions, syncCodexCards), so the manager shows it
// instead of an unreadable screen card, and answers it with the box's own keys: y (run once), tab (add to the
// allowlist), n (skip). An answer is pressed only after the screen is read again and still shows the same box, and
// counts once the box is gone. The command comes from the pane's beforeShellExecution hook when it is the one on
// screen (the box cuts long ones), else from the box.

import (
	"strings"

	"time"
)

const cursorApprovalPrefix = "cra_"

var cursorApprovalWait = 5 * time.Second

// ApprovalWaitDuration is the poll window the node-side approval loop waits for
// the card to clear. Read through an accessor so test overrides of the package
// global reach the node loop instead of a copied alias.
func ApprovalWaitDuration() time.Duration { return cursorApprovalWait }

func cursorApprovalID(session, rev string) string {
	return cursorApprovalPrefix + shortHash(session+"\x00"+rev)
}

func cursorSameCommand(hooked, shown string) bool {
	norm := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	h, s := norm(hooked), norm(strings.TrimSuffix(strings.TrimSpace(shown), "…"))
	return s != "" && strings.HasPrefix(h, s)
}
