package node

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/t3code"
	visit "github.com/nwverse/persona/server/internal/agentexec/t3code/visit"
	"github.com/nwverse/persona/server/internal/proto"
)

// Thin RuntimeHost wiring for the in-process T3 Code bridge. The bridge protocol
// and adapter logic live in server/internal/agentexec/t3code; this file owns the
// RuntimeHost lifecycle state, the Node engine probe and the overridable test knobs.

const t3codeRuntimeID = t3code.RuntimeID

// Test/lifecycle knobs. Tests override these node-owned copies and call
// syncT3Knobs once in setup/teardown. Production hot paths must not rewrite the
// adapter globals (the unsynchronized writes raced with bridge reads).
var (
	t3codeBridgePoll    = t3code.PollInterval
	t3codeBridgeRestart = t3code.RestartInterval
	t3codeSessionTTL    = t3code.SessionTTL
	t3codeListMost      = t3code.ListMost
	t3codeReadPages     = t3code.ReadPages
	t3codeBin           = t3code.Bin
	t3codeRun           = t3code.Run
	t3codeAlive         = t3code.Alive
)

// syncT3Knobs pushes test-overridden node knobs into the adapter package.
// Test setup/teardown only; never call from a running bridge/engine hot path.
func syncT3Knobs() {
	t3code.PollInterval = t3codeBridgePoll
	t3code.RestartInterval = t3codeBridgeRestart
	t3code.SessionTTL = t3codeSessionTTL
	t3code.ListMost = t3codeListMost
	t3code.ReadPages = t3codeReadPages
	t3code.Bin = t3codeBin
	t3code.Run = t3codeRun
	t3code.Alive = t3codeAlive
}

// Compatibility aliases for the node white-box tests that predate the T3 Code
// extraction. The implementation and its test seams live in
// server/internal/agentexec/t3code.
type t3codeBridge = t3code.Bridge
type t3codeQuestion = t3code.Question
type t3codeWaitingFileBody = t3code.WaitingFileBody
type t3codeWaiting = t3code.Waiting
type t3codeThreadListed = t3code.ThreadListed

var t3codeModes = t3code.Modes

func newT3CodeMCP(endpoint, token string) *t3code.MCP { return t3code.NewMCP(endpoint, token) }

func newT3CodeBridge(mcp *t3code.MCP, conn net.Conn, logf func(string, ...any)) *t3code.Bridge {
	return t3code.NewBasicBridge(mcp, conn, logf)
}

const (
	t3codeStateDB     = t3code.StateDB
	t3codeWaitingFile = t3code.WaitingFile
)

func newT3CodeWaitingForTest(thread t3codeThreadListed) *t3codeWaiting {
	return t3code.NewWaitingForTest(thread)
}
func t3codeWithinCeiling(m string) bool { return t3code.WithinCeiling(m) }

const t3codeAttachmentOnly = t3code.AttachmentOnly

var (
	t3codeAgent       = t3code.AgentForTest
	t3codeAnswers     = t3code.AnswersForTest
	t3codeAskID       = t3code.AskIDForTest
	t3codeInteraction = t3code.InteractionForTest
	t3codeItem        = t3code.ItemForTest
	t3codeLaunchTitle = t3code.LaunchTitleForTest
	t3codeLive        = t3code.LiveForTest
	t3codeMCPEndpoint = t3code.MCPEndpointForTest
	t3codeMode        = t3code.ModeForTest
	t3codeSessionID   = t3code.SessionIDForTest
)
var t3codeRuntimeModes = t3code.RuntimeModes

const t3codeMCPProtocol = t3code.MCPProtocol

type (
	t3codeClaude    = t3code.Claude
	t3codeToolError = t3code.ToolError
)

func newT3CodeBridgeForTest(stateDB string, logf func(string, ...any)) *t3code.Bridge {
	return t3code.NewBridgeForTestState(stateDB, logf)
}

type t3codeProject = t3code.Project
type t3codeTimelineItem = t3code.TimelineItem

const t3codeWaitingPrefix = t3code.WaitingPrefix

func newT3CodeClaude(session string, earlier []string, codex string) t3codeClaude {
	return t3code.NewClaudeForTest(session, earlier, codex)
}

// t3codeBridgeState is the RuntimeHost-owned lifecycle wrapper for the T3 Code bridge.
type t3codeBridgeState struct {
	lifecycleMu sync.Mutex
	mu          sync.Mutex
	cancel      context.CancelFunc
	done        chan struct{}
	status      string
}

func (rh *RuntimeHost) setT3CodeBridge(on bool) {
	if !on {
		rh.stopT3CodeBridge("the engine is not T3 Code any more")
		return
	}
	b := &rh.t3code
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
	b.cancel, b.done, b.status = cancel, done, ""
	go rh.t3codeBridgeLoop(ctx, done)
}

func (rh *RuntimeHost) stopT3CodeBridge(reason string) {
	b := &rh.t3code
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
		rh.logger.Printf("t3code bridge: stopped (%s)", reason)
	}
}

func (rh *RuntimeHost) t3codeBridgeStatus() string {
	rh.t3code.mu.Lock()
	defer rh.t3code.mu.Unlock()
	if rh.t3code.cancel == nil {
		return ""
	}
	return rh.t3code.status
}

func (rh *RuntimeHost) setT3CodeStatus(s string) {
	rh.t3code.mu.Lock()
	rh.t3code.status = s
	rh.t3code.mu.Unlock()
}

func (rh *RuntimeHost) t3codeBridgeLoop(ctx context.Context, done chan struct{}) {
	defer close(done)
	for ctx.Err() == nil {
		if st, ok := t3code.ServerOf(t3code.Home()); ok {
			err := rh.runT3CodeBridge(ctx, st)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				rh.setT3CodeStatus(err.Error())
				rh.logger.Printf("t3code bridge: %v (again in %s)", err, t3codeBridgeRestart)
			}
		} else {
			rh.setT3CodeStatus("")
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(t3codeBridgeRestart):
		}
	}
}

func (rh *RuntimeHost) runT3CodeBridge(ctx context.Context, st t3code.ServerState) error {
	// If an external runtime connection already owns "t3code", yield until it leaves.
	if rh.reg != nil {
		rh.reg.mu.Lock()
		existing := rh.reg.byRuntime(t3codeRuntimeID)
		rh.reg.mu.Unlock()
		if existing != nil {
			return nil
		}
	}
	sid, token, err := issueT3CodeSession(ctx)
	if err != nil {
		return err
	}
	// Revoked however the bridge ends, on a context of its own (ctx may be over already), as is the session the bridge
	// tells T3 Code what was seen in Persona with.
	defer visit.Revoke(t3code.Run, sid, rh.logger.Printf)
	visitor := visit.New(st.MCPEndpoint(), t3code.Run, rh.logger.Printf)
	defer visitor.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	hostEnd, bridgeEnd := net.Pipe()
	go func() {
		rh.serveConn(ctx, hostEnd, "")
		cancel()
	}()
	b := t3code.NewBridge(t3code.NewMCP(st.MCPEndpoint(), token), bridgeEnd, rh.logger.Printf,
		visitor, st.Settings(), st.StateDB(), rh.dataDir)
	rh.setT3CodeStatus("")
	ver := firstOf(st.ServerVersion, rh.version)
	return b.Run(ctx, ver)
}

// issueT3CodeSession issues the bridge's MCP client session.
func issueT3CodeSession(ctx context.Context) (id, token string, err error) {
	id, token, err = visit.Issue(ctx, t3code.Run, "mcp-client", "Persona", t3code.SessionTTL)
	if errors.Is(err, visit.ErrNoSession) {
		err = errors.New("t3 auth session issue 没有给出会话")
	}
	return id, token, err
}

// t3codeEngine is T3 Code as found on this machine.
func (n *Node) t3codeEngine(ctx context.Context) proto.Engine {
	e := proto.Engine{ID: proto.EngineT3Code, Name: proto.EngineNames[proto.EngineT3Code]}
	if n.runtimes != nil {
		n.runtimes.mu.Lock()
		h := n.runtimes.byRuntime(t3codeRuntimeID)
		n.runtimes.mu.Unlock()
		if h != nil {
			h.mu.Lock()
			e.Version = h.hello.Version
			h.mu.Unlock()
			e.Available = true
			return e
		}
	}
	st, running := t3code.ServerOf(t3code.Home())
	bin := t3codeBin()
	e.Available = running || bin != ""
	if running {
		e.Version = st.ServerVersion
		switch {
		case bin == "":
			e.Note = "T3 Code 在运行，但这台电脑上找不到 t3 命令行"
		case n.runtimeHost != nil:
			if s := n.runtimeHost.t3codeBridgeStatus(); s != "" {
				e.Note = "T3 Code 在运行，但 Persona 连不上它：" + s
			}
		}
	}
	return e
}

// t3codeHome / t3codeServerOf are node-root wrappers used by the transcript and usage
// adapters. The adapter globals keep their defaults in production; tests propagate
// their overrides once via syncT3Knobs in setup.
func t3codeHome() string { return t3code.Home() }

func t3codeServerOf(home string) (t3code.ServerState, bool) {
	return t3code.ServerOf(home)
}
