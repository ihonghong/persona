package orcaisotest

import (
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

const (
	ChatID   = "claude_0b0e9c8e_6f1a_4c3e_9d2b_4a5f6e7d8c9b"
	ChatUUID = "0b0e9c8e-6f1a-4c69-8d7e-0a1b2c3d4e5f"
	// A Codex chat: Orca's session id and its Codex thread.
	CodexID     = "codex_1234abcd"
	CodexThread = "0199c5a2-1b2c-7d3e-8f40-5a6b7c8d9e0f"
)

// Chats is a fake Orca with one Claude chat and one Codex chat (and a terminal's agent, which the bridge leaves
// alone), their history, options and pending requests as the test sets them, and the chat tabs.
type Chats struct {
	Fake           *orcarttest.Fake
	mu             sync.Mutex
	state          string
	Main           string // the main agent's own state when it differs from the row's ("": the row's)
	requests       string // the pending requests' JSON
	Claude         bool   // the Claude chat is listed in worktree.ps (it has had a turn)
	codex          bool   // so is the Codex chat
	Title, Preview string
	Provider       string // the Claude chat's Claude session ("" before its first message)
	Tabs           []any  // chat tabs beyond the listed chats' (session.tabs.listAll)
	Journal        []any  // the Codex chat's journal rows
}

// fakeCursor is the history page's liveCursor.
type fakeCursor struct {
	Epoch    string `json:"epoch"`
	Sequence int64  `json:"sequence"`
}

// fakeHistoryPage is agentSession.history's page. Items stays []any because tests inject raw journal rows.
type fakeHistoryPage struct {
	Fence      int         `json:"fence"`
	Working    bool        `json:"working"`
	Epoch      string      `json:"epoch"`
	Items      []any       `json:"items"`
	LiveCursor *fakeCursor `json:"liveCursor"`
}

// fakeProviderSession is the providerSession object history answers.
type fakeProviderSession struct {
	Key string `json:"key"`
	ID  string `json:"id"`
}

// fakeHistoryReply is agentSession.history's result envelope.
type fakeHistoryReply struct {
	OK              bool                 `json:"ok"`
	Page            fakeHistoryPage      `json:"page"`
	ProviderSession *fakeProviderSession `json:"providerSession,omitempty"`
}

// fakeMarker is currentRequests' marker.
type fakeMarker struct {
	Version string `json:"version"`
}

// fakeRequestsReply is agentSession.currentRequests' result.
type fakeRequestsReply struct {
	Marker     fakeMarker `json:"marker"`
	JSON       string     `json:"json"`
	NextCursor any        `json:"nextCursor"`
	Restart    bool       `json:"restart,omitempty"`
}

// fakeOptionsCurrent is the default agentSession.options current value.
type fakeOptionsCurrent struct {
	PermissionMode string `json:"permissionMode"`
	Effort         string `json:"effort"`
	Model          string `json:"model"`
}

// fakeOptionsReply is agentSession.options' default result.
type fakeOptionsReply struct {
	Current fakeOptionsCurrent `json:"current"`
}

// fakeTabsSnapshot is one session.tabs.listAll snapshot.
type fakeTabsSnapshot struct {
	Worktree string `json:"worktree"`
	Tabs     []any  `json:"tabs"`
}

// fakeTabsReply is session.tabs.listAll's result.
type fakeTabsReply struct {
	Snapshots []fakeTabsSnapshot `json:"snapshots"`
}

// fakeOKValue is the {"ok":true,"value":{}} answer the write methods return.
type fakeOKValue struct {
	OK    bool     `json:"ok"`
	Value struct{} `json:"value"`
}

// fakeRevealReply is agentSession.reveal's result.
type fakeRevealReply struct {
	OK          bool   `json:"ok"`
	SessionID   string `json:"sessionId"`
	WorkspaceID string `json:"workspaceId"`
	Agent       string `json:"agent"`
	Readable    bool   `json:"readable"`
}

func NewChats(t *testing.T) *Chats {
	t.Helper()
	o := &Chats{Fake: orcarttest.New(t), state: "done", Title: "Refactor the parser", Preview: "Done: tests pass.", requests: "[]", Claude: true, codex: true, Provider: ChatUUID}
	o.trees()
	o.Fake.Handle("agentSession.history", func(p orcarttest.Params) any {
		o.mu.Lock()
		defer o.mu.Unlock()
		page := fakeHistoryPage{Fence: 3, Working: false, Epoch: "ep-1", Items: []any{},
			LiveCursor: &fakeCursor{Epoch: "ep-1", Sequence: 0}}
		switch p["sessionId"] {
		case ChatID:
			if o.Provider == "" {
				return fakeHistoryReply{OK: true, Page: page}
			}
			return fakeHistoryReply{OK: true, Page: page, ProviderSession: &fakeProviderSession{Key: "session_id", ID: o.Provider}}
		case CodexID:
			page.Items = o.Journal
			page.LiveCursor = &fakeCursor{Epoch: "ep-1", Sequence: int64(len(o.Journal) * 2)}
			return fakeHistoryReply{OK: true, Page: page, ProviderSession: &fakeProviderSession{Key: "session_id", ID: CodexThread}}
		}
		return orcarttest.Fail{Code: "agent_session_identity_required"}
	})
	o.Fake.Handle("agentSession.options", func(orcarttest.Params) any {
		return fakeOptionsReply{Current: fakeOptionsCurrent{PermissionMode: "accept-edits", Effort: "high", Model: "opus"}}
	})
	o.Fake.Handle("agentSession.currentRequests", func(p orcarttest.Params) any {
		o.mu.Lock()
		defer o.mu.Unlock()
		marker := fakeMarker{Version: "v1"}
		if p["version"] != "v1" {
			return fakeRequestsReply{Marker: marker, JSON: "", NextCursor: 0, Restart: true}
		}
		return fakeRequestsReply{Marker: marker, JSON: o.requests, NextCursor: nil}
	})
	o.Fake.Handle("session.tabs.listAll", func(orcarttest.Params) any {
		o.mu.Lock()
		defer o.mu.Unlock()
		return fakeTabsReply{Snapshots: []fakeTabsSnapshot{{Worktree: "repo::/w/app", Tabs: o.Tabs}}}
	})
	for _, m := range []string{"agentSession.send", "agentSession.cancel", "agentSession.setOption",
		"agentSession.respondToApproval", "agentSession.respondToQuestion"} {
		o.Fake.Handle(m, func(orcarttest.Params) any { return fakeOKValue{OK: true} })
	}
	o.Fake.Handle("agentSession.reveal", func(p orcarttest.Params) any {
		return fakeRevealReply{OK: true, SessionID: p["sessionId"].(string), WorkspaceID: "repo::/w/app", Agent: "claude", Readable: true}
	})
	return o
}

func (o *Chats) trees() {
	o.mu.Lock()
	state, main, claude, codex, preview, title := o.state, o.Main, o.Claude, o.codex, o.Preview, o.Title
	o.mu.Unlock()
	if main == "" {
		main = state
	}
	agents := []any{}
	if claude {
		agents = append(agents, orcarttest.Params{"paneKey": "structured-agent-session-" + ChatID + ":aa", "agentType": "claude",
			"state": state, "mainAgent": orcarttest.Params{"state": main}, "conversationName": title,
			"lastAssistantMessage": preview, "updatedAt": 1793850000000})
	}
	if codex {
		agents = append(agents, orcarttest.Params{"paneKey": "structured-agent-session-" + CodexID + ":bb", "agentType": "codex",
			"state": "done", "conversationName": "Fix the build", "updatedAt": 1793850001000})
	}
	agents = append(agents, orcarttest.Params{"paneKey": "tab-1:leaf-1", "agentType": "claude", "state": "done"})
	o.Fake.SetWorktrees(orcarttest.Params{"worktreeId": "repo::/w/app", "path": "/w/app", "branch": "refs/heads/feat",
		"hostId": "local", "parentWorktreeId": "repo::/w/main", "agents": agents})
}

func (o *Chats) Set(state, requests string) {
	o.mu.Lock()
	o.state, o.requests = state, requests
	o.mu.Unlock()
	o.trees()
}

// With changes the fake's chats under its lock, then lists them again.
func (o *Chats) With(change func(o *Chats)) {
	o.mu.Lock()
	change(o)
	o.mu.Unlock()
	o.trees()
}

// ControlsCaps are the status.get capabilities of an Orca whose chats take every control (1.4.277).
var ControlsCaps = []string{"terminal.prompt-delivery.v1", orcart.CapChatRename, orcart.CapChatRewind, orcart.CapAttentionAck}

// fakeControlsModels is one model in the options reply.
type fakeControlsModel struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Efforts []any  `json:"efforts"`
}

// fakeControlsOptionsReply is the options answer Controls installs, with rewind and models.
type fakeControlsOptionsReply struct {
	Current orcarttest.Params   `json:"current"`
	Rewind  fakeRewindSupported `json:"rewind"`
	Models  []fakeControlsModel `json:"models"`
}

// fakeRewindSupported is the options rewind object.
type fakeRewindSupported struct {
	Supported bool `json:"supported"`
}

func (o *Chats) Controls(current orcarttest.Params) {
	o.Fake.SetStatus(orcarttest.Params{"capabilities": ControlsCaps})
	o.Fake.Handle("agentSession.options", func(orcarttest.Params) any {
		o.mu.Lock()
		defer o.mu.Unlock()
		cur := orcarttest.Params{}
		for k, v := range current {
			cur[k] = v
		}
		return fakeControlsOptionsReply{Current: cur, Rewind: fakeRewindSupported{Supported: true},
			Models: []fakeControlsModel{
				{ID: "opus", Label: "Opus", Efforts: []any{"low", "high", "max"}},
				{ID: "gpt-6.2-sol", Label: "Sol", Efforts: []any{orcarttest.Params{"value": "low"},
					orcarttest.Params{"value": "xhigh"}, orcarttest.Params{"value": "ultra"}}},
			}}
	})
	o.Fake.Handle("agentSession.setOption", func(p orcarttest.Params) any { // Orca keeps what it was set to
		o.mu.Lock()
		defer o.mu.Unlock()
		if k, _ := p["key"].(string); k != "" {
			current[k] = p["value"]
		}
		return fakeOKValue{OK: true}
	})
}
