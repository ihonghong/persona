package traex

import (
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// NativeStatus maps a host agent's native status onto the Persona status set,
// hiding the synthetic Idle a classic Herdr pane reports before a session exists.
// resumeSource is the node's custom-resume source marker.
func NativeStatus(a host.Agent, resumeSource string) string {
	switch a.AgentStatus {
	case proto.StatusWorking, proto.StatusDone, proto.StatusBlocked:
		return a.AgentStatus
	case proto.StatusIdle:
		if host.ParsePane(a.PaneID).Kind != host.Herdr {
			return a.AgentStatus
		}
		if a.AgentSession != nil && a.SessionID() != "" && a.AgentSession.Source != resumeSource {
			return a.AgentStatus
		}
		return ""
	default:
		return ""
	}
}

// AppliedStatus keeps a real foreground Idle from a distinct native reporter;
// otherwise it falls back to NativeStatus.
func AppliedStatus(a host.Agent, source, foregroundSource, resumeSource string) string {
	if source == foregroundSource && a.AgentStatus == proto.StatusIdle && a.AgentSession != nil && a.AgentSession.Source != "" && a.AgentSession.Source != resumeSource {
		return proto.StatusIdle
	}
	return NativeStatus(a, resumeSource)
}

var workedForRE = lazyre.New(`^\s*(?:─{2,}\s*)?Worked for \d`)

// ScreenStatus classifies the terminal screen (approval/question/dialog blocks;
// an active spinner or "esc to interrupt" works; otherwise done) reusing the
// screen reader that guards sends.
func ScreenStatus(text string) string {
	cs := screen.ReadCodex(text)
	switch cs.View {
	case screen.CodexApproval, screen.CodexQuestion, screen.CodexDialog:
		return proto.StatusBlocked
	}
	if cs.Working {
		return proto.StatusWorking
	}
	lines := strings.Split(screen.Plain(text), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if workedForRE.MatchString(lines[i]) {
			break
		}
		if strings.Contains(lines[i], "esc to interrupt") {
			return proto.StatusWorking
		}
	}
	return proto.StatusDone
}

// ancestorsMost caps the process-tree walk (matches the node lineage bound).
const ancestorsMost = 64

// lineage returns pid and up to ancestorsMost ancestors via parent.
func lineage(pid int, parent func(int) (int, error)) []int {
	var out []int
	for range ancestorsMost {
		out = append(out, pid)
		next, err := parent(pid)
		if err != nil || next <= 1 || next == pid {
			break
		}
		pid = next
	}
	return out
}

// PaneThread selects the owner thread for a pane: the preferred id wins when
// present; otherwise the root-most owner's first thread, with an empty result
// when the process tree is incomplete and there are multiple roots.
func PaneThread(owners map[int][]string, preferred string, parent func(int) (int, error)) string {
	pids := make([]int, 0, len(owners))
	for pid := range owners {
		pids = append(pids, pid)
	}
	sort.Ints(pids)
	roots := pids
	complete := true
	if len(pids) > 1 { // most panes have one writer process: no process-tree reads needed
		roots = nil
		for _, pid := range pids {
			ancestors := lineage(pid, func(pid int) (int, error) {
				next, err := parent(pid)
				if err != nil {
					complete = false
				}
				return next, err
			})
			if len(ancestors) == ancestorsMost {
				complete = false
			}
			nested := false
			for _, ancestor := range ancestors[1:] {
				if len(owners[ancestor]) > 0 {
					nested = true
					break
				}
			}
			if !nested {
				roots = append(roots, pid)
			}
		}
	}
	for _, pid := range roots {
		for _, id := range owners[pid] {
			if id == preferred {
				return id
			}
		}
	}
	if len(roots) == 0 || !complete && len(roots) > 1 {
		return ""
	}
	return owners[roots[0]][0]
}
