package node

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// CodexHookCommand is the nodecmd subcommand Codex hooks invoke; the value lives
// in the codexhooks leaf.
const CodexHookCommand = codexhooks.Command

// codexHookReport forwards identity and lifecycle only. Prompts and tool contents stay in Codex.
type codexHookReport = codexhooks.Report

// RunCodexHook is invoked by an async hook. Its deadline covers stdin and the socket, and it produces no output.
func RunCodexHook(ctx context.Context, args []string, stdin io.Reader, getenv func(string) string) {
	if len(args) == 2 && args[0] == nodeclient.HomeFlag {
		_ = os.Setenv("PERSONA_HOME", args[1])
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	at, pid := time.Now(), os.Getppid()
	read := make(chan codexHookReport, 1)
	go func() {
		defer close(read)
		var report codexHookReport
		if json.NewDecoder(io.LimitReader(stdin, 1<<20)).Decode(&report) == nil {
			read <- report
		}
	}()
	var report codexHookReport
	select {
	case report = <-read:
	case <-ctx.Done():
		return
	}
	if !rolloutUUID(report.SessionID) {
		return
	}
	report.Home, report.Terminal = getenv("CODEX_HOME"), getenv("TERM_SESSION_ID")
	report.OrcaHandle = getenv(orcaTerminalHandleEnv)
	report.ParentPID, report.At = pid, at
	report.ShellParentPID = codexhooks.ShellParentPID(pid)
	pane := nodeclient.HookPane(getenv)
	if pane == "" {
		if id := getenv("ORCA_PANE_ID"); id != "" {
			pane = host.PaneRef{Kind: host.Orca, ID: id}.String()
		} else {
			pane = tmuxPaneOf(getenv(tmuxPaneEnv), tmuxSocket(getenv(tmuxEnv)))
		}
	}
	if body, err := json.Marshal(report); err == nil {
		_, _ = nodeclient.Dial(ctx, nodeclient.Request{Kind: nodeclient.CodexHookKind, Input: body, Pane: pane, ReportOnly: true})
	}
}
