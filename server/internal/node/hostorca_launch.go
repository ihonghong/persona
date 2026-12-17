package node

import (
	"context"
	"path/filepath"
	"runtime"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/host"
	localws "github.com/nwverse/persona/server/internal/taskworkspace/local"
)

func (h orcaLocal) TaskWorkspace(ctx context.Context) string {
	if task := taskSpaceIn(ctx, h.orcaHost); task != nil {
		return task.id
	}
	return ""
}

func (orcaLocal) TypingPane(ctx context.Context) string  { return startTypingOf(ctx) }
func (orcaLocal) BackendLaunch(ctx context.Context) bool { return localws.LaunchFrom(ctx) != nil }

func (orcaLocal) WindowsShell() (string, error) { return windowsLoginShell() }
func (orcaLocal) DirectoryCommand(dir, command string) string {
	return localDirectoryCommand(dir, command)
}
func (orcaLocal) Quote(value string) string { return shellQuote(value) }
func (orcaLocal) NewID() string             { return newUUID() }

func (h *orcaHost) launchable(pane host.PaneRef) bool { return h.Launchable(pane) }

func orcaLaunchPath(path string) string    { return orcahost.LaunchPath(path) }
func orcaCanAutoRegister(path string) bool { return orcahost.CanAutoRegister(path, realPath) }

// backendAgentCwd is the working directory to attest for a backend launch.
// Keep Agent.Cwd as the Orca worktree path for terminal and workspace placement.
func (n *Node) backendAgentCwd(ctx context.Context, a host.Agent, fresh bool) string {
	pane := host.ParsePane(a.PaneID)
	if pane.Kind != host.Orca {
		return a.Cwd
	}
	if a.ForegroundCwd == "" && runtime.GOOS == "darwin" {
		// macOS ps finds the foreground process but does not report its directory.
		if h, ok := n.hosts.Get(host.Orca).(*orcaHost); ok {
			a.ForegroundCwd = h.ForegroundProcessCwd(ctx, pane.ID, a.Agent, fresh)
		}
	}
	if cwd := paneDir(a); cwd != "" {
		return filepath.Clean(cwd)
	}
	return ""
}

func (n *Node) reportedAgentCwd(ctx context.Context, id string, a host.Agent) string {
	if host.ParsePane(a.PaneID).Kind == host.Orca {
		if st, ok := n.state.get(id); ok && st.OrcaBackendWorkspace {
			return n.backendAgentCwd(ctx, a, false)
		}
	}
	return a.Cwd
}
