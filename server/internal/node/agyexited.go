package node

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
)

// Conversations whose agy CLI exited outside Persona are offline history (#21257). The Antigravity companion lists the
// recent conversations in agy's store whoever ran them, also those an agy in a terminal ran and has since left: its
// pane closed, agy quit, or another conversation started in it. Nothing said those had stopped, so they stayed done
// or idle, and under By Project each one's folder became a project of its own, where a Claude Code pane closed the
// same way is offline.
//
// The companion says which rows are conversations Persona neither started nor continued (agy_native; one Persona sends
// a message to is Persona's from then on, docs/integrations/runtimes.md "Antigravity CLI"). An at-rest row can go
// offline when its presence lock is free or both the lock and its workspace are gone. A reported working row with
// a completed foreground reply and unfinished background entries also goes offline once the CLI has exited (#25468).
// Windows uses the process snapshot for this decision because a readable presence file cannot establish lock ownership. A held lock, a possible
// owner, or an inconclusive read keeps the work visible. The lock is never taken (#14561). The stop cause stays unknown.
//
// The row stays the companion's: its history and search keep it, and a message to it goes to the companion as before,
// which makes the conversation Persona's.
//
// A conversation whose lock is held while no pane the node knows runs it is open in agy in a terminal no engine runs
// (Warp, Terminal…). When that agy was started with a language-server token the node can read (`personad agy`,
// agyoutside.go), a message goes to it and the row stays as it is. Otherwise the node refuses to drive it
// (agy_in_terminal, agypresence.go): nothing can reach that agy's language server (#22517). Its row is listed view only
// with a reason, so the app says so before a message is typed rather than after it fails. Any row of the companion's,
// whoever started it, as the refusal is; not while the companion itself runs a turn on it.

// markAgyExited lists the companion's rows whose agy CLI exited as offline, and those an agy in an unknown terminal
// has open as view only (above).
func (n *Node) markAgyExited(list []proto.Session) { n.markAgyExitedIn(list, nil) }

// markAgyExitedIn is markAgyExited with the list pass's path resolutions and guest-directory memo (nil for fresh checks).
func (n *Node) markAgyExitedIn(list []proto.Session, pass *codexListPass) {
	n.projectAgyExits(list, true, pass)
}

func (n *Node) projectAgyExits(list []proto.Session, terminalCapabilities bool, pass *codexListPass) {
	companion := n.runtimes.agyCompanionRows()
	if len(companion) == 0 {
		return
	}
	root := n.agyDataRoot()
	var rows []int
	var conversations, locks []string
	var inRoot []bool // the conversation is in agy's default directory, the only one whose exits are marked
	for i := range list {
		s := &list[i]
		if s.PaneID != "" || s.Starting || s.Assistant || n.runtimeAssistantIn(s.SessionID, pass) {
			continue
		}
		conversation, ok := agyConversationID(s.SessionID)
		if _, listed := companion[s.SessionID]; !ok || !listed {
			continue
		}
		dir := n.agyRootKnownFor(conversation)
		rows = append(rows, i)
		conversations = append(conversations, conversation)
		locks = append(locks, filepath.Join(dir, "presence", conversation+".lock"))
		inRoot = append(inRoot, dir == root)
	}
	if len(rows) == 0 {
		return
	}
	var panes map[string]agyLivePane // read once, and only when a lock is held
	now := agyPresenceNow()
	processes := sync.OnceValue(agyExitProcesses)
	for k, state := range agyPresenceLockSweep(locks) {
		s := &list[rows[k]]
		conversation := conversations[k]
		source := companion[s.SessionID]
		if state == agyLockHeld {
			if len(s.Background) == 0 && len(source.paneBackground) > 0 {
				agyBackgroundTasks{running: source.paneBackground, ended: s.BackgroundEnded()}.apply(s)
				n.agyRuntimeTaskLogs(s, conversation, pass)
			}
			if !terminalCapabilities {
				continue
			}
			if panes == nil {
				panes = n.agyLivePanes()
			}
			if _, inPane := panes[conversation]; !inPane && !n.runtimes.agyCompanionOwnsWrite(conversation, now, now) &&
				!n.agyOutsideReachable(conversation) {
				agyInTerminalRow(s)
			}
			continue
		}
		if !inRoot[k] || !source.native || s.StartedByPersona || source.acpActive ||
			s.Status != proto.StatusWorking && !agyAtRest(s.Status) ||
			len(s.Queued) > 0 || s.PendingInteractions > 0 {
			continue
		}
		if state != agyLockFree && state != agyLockMissing && state != agyLockUnprobed {
			continue
		}
		reportedTasks := len(s.Background) > 0 || len(source.paneBackground) > 0
		checkWork := s.Status == proto.StatusWorking || reportedTasks
		if checkWork {
			p := processes()
			if !p.complete || p.external || p.acp && !source.acpKnown {
				continue
			}
			// The companion prefers the full export. An unfinished foreground turn, a partial export, and
			// an unreadable export each leave the companion's status in place.
			meta, ok := n.agyTranscriptMetaIn(root, conversation, now, agyFullTranscriptPath)
			if !ok || !meta.completeRead || s.Status == proto.StatusWorking &&
				(meta.Turn().FinalSeq() == 0 || !reportedTasks && len(meta.background.running) == 0) {
				continue
			}
		} else if state != agyLockFree &&
			(state != agyLockMissing || !agyHasConversation(root, conversation) || !folderGone(s.Cwd)) {
			continue
		}
		if n.runtimes.agyCompanionOwnsWrite(conversation, now, now) {
			continue
		}
		s.Status = proto.StatusOffline
		s.Background = nil // discard stale running entries without inventing outcomes
	}
}

// agyRuntimeReadRow gives per-session reads the same projection as the session list.
func (n *Node) agyRuntimeReadRow(h *runtimeConn, row proto.Session) proto.Session {
	if h.id() != agyRuntimeID || !n.runtimes.owns(h, row.SessionID) {
		return row
	}
	rows := [1]proto.Session{row}
	n.projectAgyExits(rows[:], false, nil)
	return rows[0]
}

type agyExitProcessSnapshot struct{ complete, external, acp bool }

// agyExitProcesses checks for a CLI that might still own work without a presence lock. Platforms that cannot
// attribute an agy process to a conversation, including Windows, keep ambiguous rows until that process exits.
func agyExitProcesses() agyExitProcessSnapshot {
	ctx, cancel := context.WithTimeout(context.Background(), agyPresenceProbeTimeout)
	defer cancel()
	procs, err := agyListProcs(ctx)
	if err != nil {
		return agyExitProcessSnapshot{}
	}
	found, self := agyExitProcessSnapshot{}, os.Getpid()
	for pid, proc := range procs {
		if ctx.Err() != nil {
			return agyExitProcessSnapshot{}
		}
		if strings.TrimSuffix(strings.ToLower(proc.cmd), ".exe") != agyAgent {
			continue
		}
		// The companion's row describes its own worker. An ACP process outside the node still
		// could be driving this conversation through another companion.
		if !procUnder(procs, pid, self) || !agyIsACP(pid) {
			return agyExitProcessSnapshot{complete: true, external: true}
		}
		found.acp = true
	}
	found.complete = ctx.Err() == nil
	return found
}

// agyInTerminalRow lists s view only: no sending, no stopping, and why.
func agyInTerminalRow(s *proto.Session) {
	caps := proto.SessionCapabilities{Read: true}
	if s.Capabilities != nil {
		caps = *s.Capabilities // the runtime's own row may be shared with its list
	}
	caps.Send, caps.Interrupt = false, false
	s.Capabilities, s.ReadOnlyReason = &caps, proto.ReadOnlyAgyTerminal
}

// agyAtRest: the companion lists the row as not running (done, idle, or a state it cannot tell).
func agyAtRest(status string) bool {
	return status == proto.StatusDone || status == proto.StatusIdle || status == proto.StatusUnknown
}

// folderGone: dir no longer exists. A row without a folder says nothing about one.
func folderGone(dir string) bool {
	if dir == "" {
		return false
	}
	_, err := os.Stat(dir)
	return errors.Is(err, fs.ErrNotExist)
}
