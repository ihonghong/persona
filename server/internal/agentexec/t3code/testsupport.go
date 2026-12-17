package t3code

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/agentjson"
	"github.com/nwverse/persona/server/internal/proto"
)

// Test-support accessors for the node-package harness/integration tests that drive
// the bridge over the real RPC stack but also assert on a few internals. They are
// internal-package test seams, not part of the public adapter contract.

func (m *MCP) InitializeForTest(ctx context.Context) error { return m.initialize(ctx) }

func (m *MCP) CallForTest(ctx context.Context, tool string, args agentjson.Object, out any) error {
	return m.call(ctx, tool, args, out)
}

func (m *MCP) CloseForTest() { m.close() }

func (m *MCP) ToolTakesForTest(ctx context.Context, tool, param string) bool {
	return m.toolTakes(ctx, tool, param)
}

func (b *Bridge) RequestForTest(ctx context.Context, method string, params json.RawMessage) (any, error) {
	return b.request(ctx, method, params)
}

func (b *Bridge) ClaudeSessionsForTest(ctx context.Context, threads []ThreadListed) map[string]ClaudeRead {
	return b.claudeSessions(ctx, threads)
}

func (b *Bridge) KeepWaitingForTest() { b.keepWaiting() }

func (b *Bridge) OpenedLockedForTest() map[string]string { return b.openedLocked() }

func (b *Bridge) LoadWaitingForTest() { b.loadWaiting() }

func (b *Bridge) ListProjectsForTest(ctx context.Context) (map[string]Project, error) {
	return b.listProjects(ctx)
}

// NewBridgeForTest builds a bridge with the given state database and logger.
func NewBridgeForTest(stateDB string, logf func(string, ...any)) *Bridge {
	b := newT3CodeBridge(nil, nil, logf)
	b.stateDB = stateDB
	return b
}

// ThreadListed / ClaudeRead expose the types used by the transcript test seam.
type ThreadListed = t3codeThreadListed
type ClaudeRead = t3codeClaude
type Project = t3codeProject
type Waiting = t3codeWaiting

// NewWaitingForTest builds a kept-waiting entry for white-box tests.
func NewWaitingForTest(thread ThreadListed) *Waiting { return &t3codeWaiting{thread: thread} }

// ThreadForTest exposes the waiting entry's thread.
func (w *Waiting) ThreadForTest() ThreadListed { return w.thread }

// ListedForTest reports whether the waiting entry was listed.
func (w *Waiting) ListedForTest() bool { return w.listed }

func (b *Bridge) WaitingForTest() map[string]*Waiting { return b.waiting }
func (b *Bridge) ThreadOfForTest() map[string]string  { return b.threadOf }
func (b *Bridge) ProjectsForTest() map[string]Project { return b.projects }
func (b *Bridge) SetProjectsForTest(p map[string]Project) {
	b.mu.Lock()
	b.projects = p
	b.mu.Unlock()
}
func (b *Bridge) KeptForTest() string               { return b.kept }
func (b *Bridge) WaitFileForTest() string           { return b.waitFile }
func (b *Bridge) SetWaitFileForTest(p string)       { b.waitFile = p }
func (b *Bridge) SettingsForTest() string           { return b.settings }
func (b *Bridge) SetSettingsForTest(s string)       { b.settings = s }
func (b *Bridge) SetNamesAtLaunchForTest(v bool)    { b.namesAtLaunch = v }
func (b *Bridge) LogfForTest() func(string, ...any) { return b.logf }
func (b *Bridge) MuLockForTest()                    { b.mu.Lock() }
func (b *Bridge) MuUnlockForTest()                  { b.mu.Unlock() }

func (b *Bridge) SessionItemsForTest(ctx context.Context, threadID string, limit int, beforeSeq, afterSeq *int) (any, error) {
	return b.sessionItems(ctx, threadID, limit, beforeSeq, afterSeq)
}

// Batch test seams for the node harness tests that assert on pure mapping helpers.
const AttachmentOnly = t3codeAttachmentOnly

func AgentForTest(instance string) string { return t3codeAgent(instance) }
func AnswersForTest(questions []Question, answers map[string]string) agentjson.Object {
	return t3codeAnswers(questions, answers)
}
func AskIDForTest(threadID, requestID string) string { return t3codeAskID(threadID, requestID) }
func InteractionForTest(sessionID string, questions []Question) *proto.Interaction {
	return t3codeInteraction(sessionID, questions)
}
func ItemForTest(it TimelineItem) (proto.Item, bool) { return t3codeItem(it) }
func LaunchTitleForTest(text string) string          { return t3codeLaunchTitle(text) }
func LiveForTest(status string) bool                 { return t3codeLive(status) }
func MCPEndpointForTest(origin string) (string, bool) {
	return t3codeMCPEndpoint(origin)
}
func ModeForTest(runtimeMode, interactionMode string) string {
	return t3codeMode(runtimeMode, interactionMode)
}
func SessionIDForTest(threadID string) string { return t3codeSessionID(threadID) }

type TimelineItem = t3codeTimelineItem

var RuntimeModes = t3codeRuntimeModes

const MCPProtocol = t3codeMCPProtocol

type Claude = t3codeClaude
type ToolError = t3codeToolError

// NewBridgeForTest is the package-level test constructor used by node tests.
func NewBridgeForTestState(stateDB string, logf func(string, ...any)) *Bridge {
	return NewBridgeForTest(stateDB, logf)
}
func (b *Bridge) NamesAtLaunchForTest() bool { return b.namesAtLaunch }

const WaitingPrefix = t3codeWaitingPrefix

// NewClaudeForTest builds a Claude session record for white-box node tests.
func NewClaudeForTest(session string, earlier []string, codex string) Claude {
	return t3codeClaude{session: session, earlier: earlier, codex: codex}
}
