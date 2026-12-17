package cursor

// Cursor CLI panes (docs/integrations/runtimes.md "Cursor CLI panes"). herdr runs cursor-agent in a pane and the node
// lists it under its native conversation id (cursor-cli-<uuid>) once known, falling back to cursor-<pane> until then
// (matching Claude Code / Codex / omp's single-ID model). Which Cursor conversation the pane runs comes from:
//  1. Persona's report-only hooks (cursorhooks.go, nodeclient.RunCursorHook): sessionStart and beforeSubmitPrompt name
//     the conversation, the turn runs from beforeSubmitPrompt to stop.
//  2. The foreground process's open Cursor files (chats/<ws>/<uuid>/store.db or agent-transcripts/<uuid>.jsonl), which
//     survives node restarts, manual starts, and --resume without hooks.
//  3. The pane's persisted binding (n.panes, restored from n.state on restart).
//  4. A unique guess for a pane Persona started: a conversation in chats/<md5(cwd)>/ created after Persona started
//     the pane whose title is the pane's terminal title. More than one candidate links none.
//
// A linked pane reads that conversation's transcript like a stored one (cursor_history.go), whether or not Cursor's
// history is switched on: Persona started it or the person runs it in a pane Persona shows. Because the live pane uses
// cursor-cli-<uuid> directly (and also marks it in seen / linked), the conversation is one row in the live list and
// in sessions.history.

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"

	"os"
	"path/filepath"
	"slices"
	"strings"

	"time"
)

const (
	// cursorReportBytes bounds one report's input; the command in it is at most 4 KiB.
	cursorReportBytes = 16 << 10
	// cursorGuessEvery is how often an unlinked pane's guess is tried again.
	cursorGuessEvery = 3 * time.Second
	// cursorLaunchSlack is how far before the node's record of a start a conversation's creation may be (the record of
	// a start the node took over is written once herdr reports the agent, after Cursor created it).
	cursorLaunchSlack = 2 * time.Minute
	// cursorTurnStale bounds how long a reported turn with no further event and an idle screen counts as running.
	cursorTurnStale = 30 * time.Minute
	// cursorWriteFresh is how recently an unfinished transcript must have been written to read as a running turn when
	// no hook reports the pane.
	cursorWriteFresh = 20 * time.Second
	// cursorCommandFresh is how long a hook's command stays the one an approval on screen is about.
	cursorCommandFresh = 10 * time.Minute
	// cursorOpenFilesTimeout bounds one open-file probe of a Cursor foreground process.
	cursorOpenFilesTimeout = 2 * time.Second
)

var cursorOpenFiles = agyOpenFiles

func isCursorSessionID(id string) bool {
	_, ok := cursorNativeID(id)
	return ok
}

func cursorNativeID(id string) (string, bool) {
	native, ok := strings.CutPrefix(id, cursorIDPrefix)
	if !ok || !cursorUUID.MatchString(native) {
		return "", false
	}
	return strings.ToLower(native), true
}

type cursorPaneReport struct {
	conversation string // the conversation's uuid
	path         string // its transcript, once a hook named it
	event        string
	at           time.Time
	turnAt       time.Time // when the running turn began; zero when none runs
	command      string    // the shell command or MCP tool a before*Execution is about, until postToolUse
	commandAt    time.Time
}

type cursorLaunch struct {
	cwd string
	at  time.Time
}

type cursorGuess struct {
	native  string
	checked time.Time
}

type cursorProcProbe struct {
	pid     int
	native  string
	checked time.Time
}

type cursorTail struct {
	size  int64
	mtime time.Time
	ended bool
}

// pane -> what its hooks last said
// pane -> Persona's last start there
// pane -> its last guess
// pane -> its foreground pid's open-file probe
// uuid -> transcript path
// uuid -> when its transcript was last looked for in vain
// transcript path -> its tail
// cursor-cli-<uuid> -> the pane row that runs it, from the last list

func cursorOpenConversation(root string, files []string) string {
	if root == "" || len(files) == 0 {
		return ""
	}
	roots := []string{filepath.Clean(root)}
	if real, err := filepath.EvalSymlinks(root); err == nil {
		if clean := filepath.Clean(real); !slices.Contains(roots, clean) {
			roots = append(roots, clean)
		}
	}
	found := ""
	for _, raw := range files {
		p := strings.TrimSuffix(strings.TrimSpace(raw), " (deleted)")
		if !filepath.IsAbs(p) {
			continue
		}
		p = filepath.Clean(p)
		native := ""
		for _, r := range roots {
			rel, err := filepath.Rel(r, p)
			if err != nil || rel == "." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || rel == ".." {
				continue
			}
			parts := strings.Split(filepath.ToSlash(rel), "/")
			switch {
			case len(parts) >= 3 && parts[0] == "chats" && cursorUUID.MatchString(parts[2]):
				native = strings.ToLower(parts[2])
			case len(parts) >= 4 && parts[0] == "projects" && parts[2] == "agent-transcripts":
				cand := strings.TrimSuffix(parts[3], ".jsonl")
				if cursorUUID.MatchString(cand) {
					native = strings.ToLower(cand)
				}
			}
			if native != "" {
				break
			}
		}
		if native == "" {
			continue
		}
		if found != "" && found != native {
			return ""
		}
		found = native
	}
	return found
}

func cursorWorkspaceDir(root, cwd string) string {
	sum := md5.Sum([]byte(cwd))
	return filepath.Join(root, "chats", hex.EncodeToString(sum[:]))
}

type cursorChatMeta struct {
	CreatedAtMs int64  `json:"createdAtMs"`
	Title       string `json:"title"`
	Cwd         string `json:"cwd"`
}

func readCursorChatMeta(path string) (cursorChatMeta, bool) {
	var m cursorChatMeta
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() == 0 || st.Size() > cursorMetaMax {
		return m, false
	}
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &m) != nil {
		return m, false
	}
	return m, true
}
