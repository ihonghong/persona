package orcahost

import (
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// orcaPreamble is the first prompt Orca's orchestration gives a worker, naming coordinator's Orca session.
func orcaPreamble(coordinator string) string {
	return orcaWorkerPreamble + "\nYour coordinator's Orca session ID is: orca_session_id:" + coordinator +
		"\nYour task ID is: task_000000000001\nYour Orca session ID is: orca_session_id:00000000-0000-4000-8000-0000000000ff\n\nPolish the draft."
}

// The preamble says a session is a worker, and which Orca session coordinates it; anything else, a quote of it
// included, is no worker.
func TestOrcaDispatchOf(t *testing.T) {
	const coordinator = "4f000000-0000-4000-8000-000000000001"
	for _, c := range []struct {
		first, coordinator string
		ok                 bool
	}{
		{orcaPreamble(coordinator), coordinator, true},
		{"\n  " + orcaPreamble(coordinator), coordinator, true},
		{"<USER_REQUEST>\n" + orcaPreamble(coordinator) + "\n</USER_REQUEST>", coordinator, true}, // as Antigravity stores it (#25337)
		{"Quote: <USER_REQUEST>\n" + orcaPreamble(coordinator), "", false},
		{orcaWorkerPreamble, "", true},                                      // names no coordinator
		{orcaWorkerPreamble + "\n" + orcaCoordinatorLine + "a b", "", true}, // not an id Orca takes
		{"Quote: " + orcaPreamble(coordinator), "", false},
		{"Polish the draft.", "", false},
		{"", "", false},
	} {
		got, ok := DispatchOf(c.first)
		if got != c.coordinator || ok != c.ok {
			t.Errorf("DispatchOf(%.40q) = %q, %v; want %q, %v", c.first, got, ok, c.coordinator, c.ok)
		}
	}
}

// linkOrcaWorkers lists every worker as its coordinator's child: under the nearest listed pane above it, or the Orca
// chat that dispatched it (by the pane Orca names, or by the preamble when Orca names none), and as an orphan when its
// coordinator is not listed. A worker waiting for the user stays a row and names its coordinator as the asking parent.
// Rows another link placed, assistant conversations and anything that is no worker are left alone.
func TestLinkOrcaWorkers(t *testing.T) {
	orca := func(id string) string { return host.PaneRef{Kind: host.Orca, ID: id}.String() }
	herdr := func(id string) string { return host.PaneRef{Kind: host.HerdrCore, ID: id}.String() }
	chatPane := func(orcaID string) string { return orca("structured-agent-session-" + orcaID + ":0001") }
	list := []proto.Session{
		{SessionID: "lead", PaneID: orca("t1"), Status: proto.StatusWorking},
		{SessionID: "worker", PaneID: orca("t2"), Status: proto.StatusDone},
		{SessionID: "worker-worker", PaneID: orca("t3"), Status: proto.StatusWorking},
		{SessionID: "behind-shell", PaneID: orca("t4"), Status: proto.StatusDone}, // its parent pane is a shell under t1
		{SessionID: "asks", PaneID: orca("t6"), Status: proto.StatusBlocked},
		{SessionID: "card", PaneID: orca("t7"), Status: proto.StatusDone, PendingInteractions: 1},
		{SessionID: "orphan", PaneID: orca("t8"), Status: proto.StatusDone},
		{SessionID: "orphan-asks", PaneID: orca("t9"), Status: proto.StatusBlocked},
		{SessionID: "chat", Status: proto.StatusWorking}, // an Orca chat the bridge lists
		{SessionID: "chat-worker", PaneID: orca("t10"), Status: proto.StatusDone},
		{SessionID: "closed-worker", Status: proto.StatusOffline}, // its transcript names the chat
		{SessionID: "gone-coordinator", Status: proto.StatusDone}, // names a chat nobody lists
		{SessionID: "runtime-worker", Status: proto.StatusDone},   // a runtime listed it is_subagent
		{SessionID: "placed", PaneID: orca("t11"), Status: proto.StatusDone},
		{SessionID: "native", Status: proto.StatusDone, IsSubagent: true, ParentSessionID: "lead"},
		{SessionID: "assistant", PaneID: orca("t12"), Status: proto.StatusDone, Assistant: true},
		{SessionID: "loop-a", PaneID: orca("t13"), Status: proto.StatusDone},
		{SessionID: "loop-b", PaneID: orca("t14"), Status: proto.StatusDone},
		{SessionID: "herdr-child", PaneID: herdr("t15"), Status: proto.StatusDone},
		{SessionID: "own", PaneID: orca("t16"), Status: proto.StatusDone},
	}
	list[13].SetParentAgentID("lead")
	agents := map[string]host.Agent{
		"lead":          {PaneID: orca("t1")},
		"worker":        {PaneID: orca("t2"), ParentPaneID: orca("t1")},
		"worker-worker": {PaneID: orca("t3"), ParentPaneID: orca("t2")},
		"shell":         {PaneID: orca("t5"), ParentPaneID: orca("t1")},
		"behind-shell":  {PaneID: orca("t4"), ParentPaneID: orca("t5")},
		"asks":          {PaneID: orca("t6"), ParentPaneID: orca("t1")},
		"card":          {PaneID: orca("t7"), ParentPaneID: orca("t1")},
		"orphan":        {PaneID: orca("t8"), ParentPaneID: orca("t99")},
		"orphan-asks":   {PaneID: orca("t9"), ParentPaneID: orca("t99")},
		"chat-worker":   {PaneID: orca("t10"), ParentPaneID: chatPane("orca-chat-1")},
		"placed":        {PaneID: orca("t11"), ParentPaneID: orca("t1")},
		"assistant":     {PaneID: orca("t12"), ParentPaneID: orca("t1")},
		"loop-a":        {PaneID: orca("t13"), ParentPaneID: orca("t14")},
		"loop-b":        {PaneID: orca("t14"), ParentPaneID: orca("t13")},
		"herdr-child":   {PaneID: herdr("t15"), ParentPaneID: herdr("t1")},
	}
	heads := map[string]string{"closed-worker": "orca-chat-1", "gone-coordinator": "orca-chat-2"}
	LinkWorkers(list, agents, map[string]string{"orca-chat-1": "chat", "orca-chat-2": "unlisted"}, func(s *proto.Session) (string, bool) {
		if s.SessionID == "runtime-worker" {
			return "", true
		}
		c, ok := heads[s.SessionID]
		return c, ok
	})
	type place struct {
		subagent       bool
		parent, asking string
		introduced     bool
	}
	want := map[string]place{
		"lead":             {},
		"worker":           {true, "lead", "", true},
		"worker-worker":    {true, "worker", "", true},
		"behind-shell":     {true, "lead", "", true},
		"asks":             {false, "", "lead", true},
		"card":             {false, "", "lead", true},
		"orphan":           {true, "", "", true},
		"orphan-asks":      {false, "", "", true},
		"chat":             {},
		"chat-worker":      {true, "chat", "", true},
		"closed-worker":    {true, "chat", "", true},
		"gone-coordinator": {true, "", "", true},
		"runtime-worker":   {true, "", "", true},
		"placed":           {},
		"native":           {true, "lead", "", false},
		"assistant":        {},
		"loop-a":           {},
		"loop-b":           {},
		"herdr-child":      {},
		"own":              {},
	}
	for i := range list {
		s := &list[i]
		got := place{s.IsSubagent, s.ParentSessionID, s.AskingParentSessionID(), s.AgentIntroduced()}
		if w := want[s.SessionID]; got != w {
			t.Errorf("%s = %+v, want %+v", s.SessionID, got, w)
		}
	}
	if list[13].ParentAgentID() != "lead" {
		t.Errorf("placed lost its side link: %q", list[13].ParentAgentID())
	}
}
