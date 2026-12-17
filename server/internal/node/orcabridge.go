package node

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Orca's structured sessions (docs/integrations/orca.md "Structured sessions"): Orca's own chats around Claude
// Code, Codex and its other providers, with no terminal, so not the Orca host's (orcahost lists terminals). While
// the machine's engine is Orca the node runs a bridge for them in its own process: a runtime (runtimes.go) on one end
// of a pipe into the runtime host, Orca's agentSession.* on the other. The bridge lists every local chat (worktree.ps,
// and the chat tabs for a chat with no turn yet), a Claude chat's content being its Claude transcript here
// (runtimetranscript.go), a Codex chat a Codex thread (runtimecodex.go) and every other chat's content Orca's journal
// (orcahost/bridge_items.go); it sends, interrupts, closes, sets modes, puts Orca's pending approvals and questions on the
// phone as cards, and keeps listing the chats closed in Orca from its book (orcabridge_book.go).

// orcaRuntimeID is the bridge's runtime id: its sessions' space kind, the Orca host's too, so a worktree's chats and
// terminals share one space.
const orcaRuntimeID = proto.EngineOrca

var (
	// orcaBridgePoll is how often the bridge reads worktree.ps (unchanged answers are a few bytes) and, for sessions
	// waiting for an answer, their pending requests.
	orcaBridgePoll = 1500 * time.Millisecond
	// orcaBridgeRestart is the wait before the bridge runs again after its connection ended.
	orcaBridgeRestart = 2 * time.Second
	// orcaTabsPoll: how often the bridge reads the chat tabs, for chats with no turn yet (worktree.ps lists the rest).
	orcaTabsPoll = 5 * time.Second
)

// orcaBridgeState is the bridge the runtime host runs (setOrcaBridge).
type orcaBridgeState struct {
	// lifecycleMu serializes start/stop transitions across unlocked waits (<-done); always acquired before mu.
	lifecycleMu sync.Mutex
	mu          sync.Mutex
	cancel      context.CancelFunc
	done        chan struct{}
	// instance is the runtime.hello instance of the bridge's current connection ("" between connections): the update
	// inventory tells the built-in bridge from any other runtime by it (orcaBridgeInstance).
	instance string
}

// orcaBridgeInstance is the hello instance of the built-in Orca bridge's current connection, "" when none runs.
func (rh *RuntimeHost) orcaBridgeInstance() string {
	if rh == nil {
		return ""
	}
	rh.orca.mu.Lock()
	defer rh.orca.mu.Unlock()
	return rh.orca.instance
}

// setOrcaBridge runs the bridge (on) or stops it (off). Called whenever a hub connection says which engine the
// machine uses.
func (rh *RuntimeHost) setOrcaBridge(on bool) {
	if !on {
		rh.stopOrcaBridge("the engine is not Orca any more")
		return
	}
	b := &rh.orca
	b.lifecycleMu.Lock()
	defer b.lifecycleMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cancel != nil {
		return
	}
	base := rh.ctx
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithCancel(base)
	done := make(chan struct{})
	b.cancel, b.done = cancel, done
	go rh.orcaBridgeLoop(ctx, done)
}

func (rh *RuntimeHost) stopOrcaBridge(reason string) {
	b := &rh.orca
	b.lifecycleMu.Lock()
	defer b.lifecycleMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cancel == nil {
		return
	}
	b.cancel()
	b.cancel = nil
	done := b.done
	b.mu.Unlock()
	<-done
	b.mu.Lock()
	if reason != "" {
		rh.logger.Printf("orca bridge: stopped (%s)", reason)
	}
}

// orcaBridgeLoop runs the bridge until ctx ends, again after its connection ends.
func (rh *RuntimeHost) orcaBridgeLoop(ctx context.Context, done chan struct{}) {
	defer close(done)
	c := orcaClient()
	for ctx.Err() == nil {
		err := rh.runOrcaBridge(ctx, c)
		if ctx.Err() != nil {
			return
		}
		rh.logger.Printf("orca bridge: %v (again in %s)", err, orcaBridgeRestart)
		select {
		case <-ctx.Done():
		case <-time.After(orcaBridgeRestart):
		}
	}
}

// runOrcaBridge connects one bridge to the runtime host through a pipe and runs it until either end goes.
func (rh *RuntimeHost) runOrcaBridge(ctx context.Context, c *orcahost.Runtime) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	hostEnd, bridgeEnd := net.Pipe()
	go func() {
		rh.serveConn(ctx, hostEnd, "")
		cancel()
	}()
	instance := newUUID()
	local := orcaBridgeLocal{loadOrcaBook(orcaBookPath()), rh}
	defer rh.setOrcaBotHomes(nil) // the bridge's connection ended: nothing folds until it reads the bots again
	defer rh.setOrcaChats(nil)    // and no worker folds under a chat until it lists them again
	rh.orca.mu.Lock()
	rh.orca.instance = instance
	rh.orca.mu.Unlock()
	defer func() {
		rh.orca.mu.Lock()
		if rh.orca.instance == instance {
			rh.orca.instance = ""
		}
		rh.orca.mu.Unlock()
	}()
	bridge := orcahost.NewBridge(c, bridgeEnd, local, rh.logger.Printf)
	return bridge.Run(ctx, rh.version, instance, orcaBridgePoll, orcaTabsPoll, orcaBotsPoll)
}

type orcaBridgeLocal struct {
	*orcaBook
	runtime *RuntimeHost
}

func (local orcaBridgeLocal) NoteChat(orca, agent, provider, title string, tree orcahost.Worktree, updated int64, now time.Time) (string, string, int64) {
	entry := local.note(orcaBookEntry{Orca: orca, Agent: agent, Provider: provider, Title: title, Cwd: tree.Path, Space: tree.WorktreeID,
		Branch: tree.Branch, Parent: orcaParent(tree.WorktreeID, tree.ParentWorktreeID), Updated: updated}, now)
	return entry.Persona, entry.Title, entry.Updated
}

func (local orcaBridgeLocal) AppendClosed(rows []*orcawire.SessionRow, open map[string]bool, taken map[string]string, closed map[string]bool, now time.Time) []*orcawire.SessionRow {
	for _, entry := range local.closed(open, taken, now) {
		rows = append(rows, orcaClosedRow(entry))
		taken[entry.Persona] = entry.Orca
		closed[entry.Persona] = true
	}
	local.flush(now, false)
	return rows
}

func (local orcaBridgeLocal) ChatAgent(orca string) string {
	if entry, ok := local.entry(orca); ok {
		return entry.Agent
	}
	return "claude"
}

func (local orcaBridgeLocal) Flush()                               { local.flush(time.Now(), true) }
func (local orcaBridgeLocal) ForgetChat(orca string)               { local.forget(orca) }
func (local orcaBridgeLocal) PublishChats(chats map[string]string) { local.runtime.setOrcaChats(chats) }
func (local orcaBridgeLocal) PublishBotHomes(homes *orcahost.BotHomes) {
	local.runtime.setOrcaBotHomes(homes)
}
func (orcaBridgeLocal) Preview(text string) string                    { return bridgePreview(text) }
func (orcaBridgeLocal) Images(images []proto.Image) ([]string, error) { return orcaImages(images) }
func (orcaBridgeLocal) ToolSummary(name string, input json.RawMessage) string {
	return toolSummary(name, input)
}
func (orcaBridgeLocal) ReadonlyStartUnsupported() error { return readonlyStartUnsupported() }
func (orcaBridgeLocal) RealPath(path string) string     { return realPath(path) }
func (orcaBridgeLocal) LauncherModelLimit() int         { return maxLauncherModels }
func (orcaBridgeLocal) StartPrefix() string             { return orcaStartPrefix }
func (orcaBridgeLocal) StartID(requested string) string {
	if !runtimeIDRe.MatchString(requested) || !orcahost.ValidChatID(orcaStartPrefix+requested) {
		return strings.ReplaceAll(newUUID(), "-", "")
	}
	return requested
}

// orcaClosedRow is the row of a chat closed in Orca, from the book; the typed builder lives in the orca package.
func orcaClosedRow(e orcaBookEntry) *orcawire.SessionRow { return orca.ClosedRow(e) }

// orcaImageKeep is how long an image written for Orca stays.
const orcaImageKeep = orca.ImageKeep

// orcaImages writes the phone's images out as files for Orca; the implementation lives in the orca package.
func orcaImages(images []proto.Image) ([]string, error) { return orca.Images(images) }

func (n *Node) handleAgentBot(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	return orcahost.HandleAgentBot(ctx, method, raw, orcaClient)
}

type orcaBotHomes = orcahost.BotHomes

func linkOrcaBotRuns(list []proto.Session, homes *orcaBotHomes) { orcahost.LinkBotRuns(list, homes) }

// orcaBotsPoll is how often the bridge reads the bots: an item is answered by a person, so seconds do not matter.
var orcaBotsPoll = 20 * time.Second

// setOrcaBotHomes keeps what folds under the bots' Home Chats and has the session list pushed again.
func (rh *RuntimeHost) setOrcaBotHomes(homes *orcaBotHomes) {
	if old := rh.orcaBots.Swap(homes); old.Same(homes) {
		return
	}
	if n := rh.current(); n != nil {
		n.notifySessionsSoon()
	}
}

// orcaBotHomes is what folds under the bots' Home Chats on this computer now; nil without an Orca bridge.
func (n *Node) orcaBotHomes() *orcaBotHomes {
	if n.runtimeHost == nil {
		return nil
	}
	return n.runtimeHost.orcaBots.Load()
}
