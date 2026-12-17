package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	localws "github.com/nwverse/persona/server/internal/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/transcript"
)

// A start types its command into a fresh pane a moment after the tab is made, often before the shell's line editor
// has taken the terminal: until then the tty is in canonical mode, whose line limit is 1024 bytes on macOS
// (MAX_CANON), and herdr refuses a longer line up front (pane_send_failed). The whole command — the unset of the
// assistant's environment, PERSONA_HOME, HERDR_AGENT, a managed launcher's flags, the first message — is often longer
// (#2022). herdr-core pastes it into the same canonical tty, and Orca writes it there as is: past 1024 bytes the rest
// and the Enter are dropped and the line sits unrun at the prompt (#5450). So in a herdr, herdr-core or Orca pane
// whose shell can source a file, the node writes the command to a file only the user can read and types `. <file>`:
// the shell runs the same command as if typed (a launcher that is an alias or a function still works), and the file
// removes itself first. Other hosts get the command typed as before.

// terminalNotReady is the refusal for a start whose pane would not take the typed command: nothing ran, the tab is
// closed, a retry may work.
const terminalNotReady = proto.CodeTerminalNotReady

// startScriptPrefix names the files a start writes in the node's directory.
const startScriptPrefix = "agent-start-"

// isStartScriptTitle reports whether title is the shell's terminal title for Persona's own sourced agent-start-*.sh
// command (typedstart.go), which must never stand as a session's display title.
func isStartScriptTitle(title string) bool {
	return transcript.IsStartScriptTitle(title)
}

// startScript is the start file at path that runs cmd: it removes itself, then runs cmd. prelude, when not empty, runs
// first (startPrelude).
func startScript(path, cmd, prelude string) string {
	return prelude + "command rm -f -- " + shellQuote(path) + "\n" + cmd + "\n"
}

// startPrelude is the line a start file runs before the command, for a pane that needs one, else "". Sourcing a file
// makes fish read it non-interactively (reader/reader.rs: `is_interactive = fd == STDIN_FILENO && isatty(STDIN_FILENO)`),
// and fish's default `status job-control interactive` then keeps each job of it in fish's own process group without
// handing it the terminal (parse_execution.rs setup_group → JobGroup::create). The agent runs, but the terminal's
// foreground group stays fish's. herdr-core reads exactly that group (platform/unix.rs `tcgetpgrp`, foreground.rs),
// so it names the shell in front and no agent in the pane, and a start waits for a claude that never shows.
// `full` gives the job its own group and the terminal, as bash's `.` already does. Only herdr-core is given it: the
// other hosts do not read the foreground group, and their fish panes keep the shell's own job-control setting.
func startPrelude(launch host.Launcher, shells ...string) string {
	if _, ok := launch.(*herdrCoreHost); !ok {
		return ""
	}
	for _, s := range shells {
		if strings.TrimPrefix(filepath.Base(s), "-") == "fish" {
			return "status job-control full\n"
		}
	}
	return ""
}

// startLine is what is typed into a pane whose shell is shells to run the start file at path: `source` in fish, `.`
// elsewhere. A start's anchor (its session id, which startProbe finds the echo of the typed command by) follows as a
// word of a no-op: the file's path does not hold it, and the shell's not-found lines for the file's command start with
// that path (shellMisses skips the lines that hold the anchor).
func startLine(path, anchor string, shells ...string) string {
	line := ". " + shellQuote(path)
	for _, s := range shells {
		if strings.TrimPrefix(filepath.Base(s), "-") == "fish" {
			line = "source " + shellQuote(path)
		}
	}
	if anchor != "" {
		line += " && true " + shellQuote(anchor)
	}
	return line
}

// startLineChoice is the line typed for cmd: cmd itself when the pane cannot use a start file, the POSIX source line
// for a shell that can, or a native PowerShell script invocation on Windows.
func startLineChoice(cmd, path, anchor, bash string, useStartFile bool, shells ...string) string {
	if !useStartFile {
		return cmd
	}
	if powerShellPane(shells...) {
		return powerShellStartLine(bash, path, anchor)
	}
	return startLine(path, anchor, shells...)
}

// writeStartScript writes the start file for cmd in dir (0600; dir made 0700 when missing) and returns its path.
// prelude runs before cmd (startPrelude; "" for none).
func writeStartScript(dir, cmd, prelude string) (string, error) {
	path, _, err := writeStartScriptContent(dir, cmd, prelude)
	return path, err
}

// writeStartScriptContent is writeStartScript that also returns the exact bytes written, so a failed start can
// preserve the script after its first line and done() delete it (#21297).
func writeStartScriptContent(dir, cmd, prelude string, shells ...string) (string, []byte, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, err
	}
	ext := ".sh"
	if powerShellPane(shells...) {
		ext = ".ps1"
	}
	f, err := os.CreateTemp(dir, startScriptPrefix+"*"+ext)
	if err != nil {
		return "", nil, err
	}
	path := f.Name()
	content := []byte(startScript(path, cmd, prelude))
	if powerShellPane(shells...) {
		content = []byte(powerShellStartScript(path, cmd, prelude))
	}
	_, err = f.Write(content)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return "", nil, err
	}
	return path, content, nil
}

// runAgentCommand types cmd, built with agentCommand for shells, into the new pane created (typeStart). The returned
// typedStart's done removes the start file if the shell has not read it yet; call done once the start is over. The
// typedStart itself stays available after done for preserving its script as failure evidence (#21297).
func (n *Node) runAgentCommand(ctx context.Context, launch host.Launcher, created *host.Created, ws, anchor, cmd string, shells ...string) (*typedStart, error) {
	t, err := n.typeStart(ctx, launch, created, ws, anchor, cmd, shells...)
	if err != nil {
		return t, err
	}
	return t, nil
}

// typedStart is a start's line typed into its new pane (typeStart): the line, and the start file it sources ("" when
// the command was typed out).
type typedStart struct {
	launch  host.Launcher
	created *host.Created
	line    string
	path    string
	// script is the exact agent-start-*.sh content written at path, retained so a failed start can preserve it after
	// the shell's first line and done() delete the file (#21297).
	script []byte
}

// done removes the start file, if the shell has not read it yet.
func (t *typedStart) done() {
	if t.path != "" {
		_ = os.Remove(t.path)
	}
}

// preserveScript returns the script content, reading a still-on-disk file when the in-memory copy is absent.
func (t *typedStart) preserveScript() (name string, content []byte) {
	if t == nil || t.path == "" {
		return "", nil
	}
	name = t.path
	if len(t.script) > 0 {
		return name, t.script
	}
	if b, err := os.ReadFile(t.path); err == nil {
		return name, b
	}
	return name, nil
}

// again types the same line once more, for a shell that did not take it (startLineRejected): its start file is still
// there, so nothing of it ran. A file the shell has read (and removed) is not typed again.
func (t *typedStart) again(ctx context.Context) error {
	if herdrCoreProgramIn(ctx) != nil {
		return errors.New("a native terminal start cannot be replayed")
	}
	if t.path != "" {
		if _, err := os.Stat(t.path); err != nil {
			return fmt.Errorf("the start file is gone (the shell ran it): %w", err)
		}
	}
	if err := t.launch.Run(ctx, t.created.Pane, t.line); err != nil {
		return startRunError(err)
	}
	return nil
}

// typeStart types cmd, built with agentCommand for shells, into the new pane created: through a start file in the
// node's directory, for a pane whose shell can source it (typesStartFile), with anchor on the typed
// line (startLine); else as it is. When the pane does not take it, the tab is closed (closeNewTab) and
// pane_send_failed comes back as terminalNotReady.
func (n *Node) typeStart(ctx context.Context, launch host.Launcher, created *host.Created, ws, anchor, cmd string, shells ...string) (*typedStart, error) {
	return n.typeStartMode(ctx, launch, created, ws, anchor, cmd, true, shells...)
}

// typeStartMode is typeStart with closeOnError controlling only its own failure cleanup. Work agents keep the terminal
// on every error because launch.Run cannot prove an accepted command did not run; other starts retain closeNewTab.
func (n *Node) typeStartMode(ctx context.Context, launch host.Launcher, created *host.Created, ws, anchor, cmd string, closeOnError bool, shells ...string) (*typedStart, error) {
	if herdrCoreProgramIn(ctx) != nil {
		// terminal.run already started PowerShell with its private script; no typed input.
		p := herdrCoreProgramIn(ctx)
		return &typedStart{launch: launch, created: created, path: p.StartFile(), script: p.Script()}, nil
	}
	if err := windowsPaneShellError(shells...); err != nil {
		if closeOnError {
			n.closeNewTab(ctx, launch, created, ws)
		}
		return nil, err
	}
	backend := localws.LaunchFrom(ctx)
	if backend != nil {
		cmd = cdThen(backend.Root(), cmd, shells...)
	}
	useStartFile := n.typesStartFile(launch, shells...)
	t := &typedStart{launch: launch, created: created, line: cmd}
	bash := ""
	if useStartFile && powerShellPane(shells...) {
		var err error
		bash, err = powerShellStartShell()
		if err != nil {
			if closeOnError {
				n.closeNewTab(ctx, launch, created, ws)
			}
			return nil, err
		}
	}
	if useStartFile {
		// The Agent's own systemd scope, where the computer has one to give (agentscope.go, #18675).
		prelude := startPrelude(launch, shells...) + agentScopeLines(agentScopeUnit(anchor, strconv.FormatInt(time.Now().UnixNano(), 36)), shells...)
		path, content, err := writeStartScriptContent(n.dir, cmd, prelude, shells...)
		if err != nil {
			if closeOnError {
				n.closeNewTab(ctx, launch, created, ws)
			}
			return nil, err
		}
		t.path = path
		t.script = content
	}
	t.line = startLineChoice(cmd, t.path, anchor, bash, useStartFile, shells...)
	if backend != nil {
		if err := backend.BeforeDispatch(anchor); err != nil {
			t.done()
			if closeOnError {
				n.closeNewTab(ctx, launch, created, ws)
			}
			return nil, err
		}
	}
	if err := launch.Run(ctx, created.Pane, t.line); err != nil {
		t.done()
		if closeOnError {
			n.closeFailedStartTab(ctx, launch, created, ws, anchor)
			return nil, startRunError(err)
		}
		return t, startRunError(err)
	}
	return t, nil
}

// typesStartFile keeps full commands in native script files and types a short invocation.
func (n *Node) typesStartFile(launch host.Launcher, shells ...string) bool {
	return n.dir != "" && (powerShellPane(shells...) ||
		startsFromFile(launch) && takesAssign(shells...))
}

// startsFromFile: the launcher's panes get a start file (herdr, herdr-core, Orca) rather than the command typed out.
func startsFromFile(launch host.Launcher) bool {
	switch launch.(type) {
	case *herdrHost, *herdrCoreHost, *orcaHost:
		return true
	}
	return false
}

// startRunError is the error of a start whose command the pane did not take: terminalNotReady for herdr's
// pane_send_failed, retryable with nothing delivered.
func startRunError(err error) error {
	var he *herdr.Error
	if (errors.As(err, &he) && he.Code == "pane_send_failed") || strings.Contains(err.Error(), "pane_send_failed") {
		return refusal(terminalNotReady, "the computer's terminal did not take the start command: "+err.Error(),
			map[string]any{"retryable": true})
	}
	return fmt.Errorf("run launcher: %w", err)
}

// closeNewTab closes the tab a start made (newTab) once the start has failed: left open it is an empty shell, and a
// retry opens another. A pane the user picked ("Run Agent Here") stays.
func (n *Node) closeNewTab(ctx context.Context, launch host.Launcher, created *host.Created, ws string) bool {
	org, ok := launch.(host.Organizer)
	if !ok || adoptedPane(ctx) != nil {
		return false
	}
	space := created.SpaceID
	if space == "" {
		space = ws
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return org.Close(cctx, created.Pane, space, created.SlotID) == nil
}
