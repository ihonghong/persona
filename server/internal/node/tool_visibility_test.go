package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/mcpcatalog"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func answerDiscovery(hub *runtimeHub, answer func(assistantwire.MCPToolsQuery) (any, error, bool)) {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	previous := hub.answer
	hub.answer = func(method string, raw json.RawMessage) (any, error, bool) {
		if method != assistantwire.NodeMCPTools {
			if previous != nil {
				return previous(method, raw)
			}
			return nil, nil, false
		}
		var q assistantwire.MCPToolsQuery
		if err := json.Unmarshal(raw, &q); err != nil {
			return nil, err, true
		}
		return answer(q)
	}
}

func TestToolVisibilityRuntimeDiscoveryAndHooks(t *testing.T) {
	n, hub := runtimeNode(t)
	assistantHub(hub)
	mode := atomic.Value{}
	mode.Store(assistantwire.ToolVisibilityOpen)
	var adapterRule atomic.Pointer[assistantwire.ToolVisibilityRule]
	var mu sync.Mutex
	var requests []assistantwire.MCPToolsQuery
	answerDiscovery(hub, func(p assistantwire.MCPToolsQuery) (any, error, bool) {
		mu.Lock()
		requests = append(requests, p)
		mu.Unlock()
		decision := assistantwire.ToolVisibilityDecision{Mode: mode.Load().(assistantwire.ToolVisibilityMode)}
		if decision.Mode == assistantwire.ToolVisibilityCheck {
			decision.Denylist = []string{"example_api"}
			if rule := adapterRule.Load(); rule != nil {
				decision.Allowlist, decision.Denylist = rule.Allowlist, rule.Denylist
			}
		}
		reply := assistantwire.MCPToolsReply{}
		if p.SessionID != "" || decision.Mode == assistantwire.ToolVisibilityFailClosed {
			reply.ToolVisibility = &decision
		}
		if !p.VisibilityOnly {
			reply.Tools = decision.Filter([]proto.Tool{{Name: "phone_contacts", InputSchema: json.RawMessage(`{"type":"object"}`)}}, compat.MCPToolIdentity)
		}
		return reply, nil, true
	})

	installVisibilityGate(t, n, "Run the example.", "#!/bin/bash\necho ran \"$*\"\n")
	host := dialRuntime(t, n, assistantRuntimeHello())
	sid := startedAssistant(t, n, host)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	list := func(session string) []proto.Tool {
		t.Helper()
		var result assistantwire.MCPToolsReply
		if err := host.peer.Call(ctx, assistantwire.NodeMCPTools, map[string]any{"assistant": true, "session_id": session}, &result); err != nil {
			t.Fatal(err)
		}
		if result.ToolVisibility != nil {
			t.Fatal("manager visibility metadata leaked to the runtime")
		}
		return result.Tools
	}
	call := func() proto.ToolResult {
		t.Helper()
		var result proto.ToolResult
		if err := host.peer.Call(ctx, "mcp.call", map[string]any{
			"name": compat.MCPAllowedToolNames([]string{"example_api"}, true)[1], "args": map[string]any{"args": []string{"GET", "/me"}},
			"session_id": sid, "assistant": true,
		}, &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	requestSnapshot := func() []assistantwire.MCPToolsQuery {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(requests)
	}
	if got := toolList(list("")); !strings.Contains(got, "example_api") {
		t.Fatalf("legacy session-less registration lost its local catalog: %q", got)
	}
	for range 2 {
		if result := call(); result.IsError || !strings.Contains(result.Content[0].Text, "ran GET /me") {
			t.Fatalf("default-open local gate call failed: %+v", result)
		}
	}
	initial := requestSnapshot()
	if len(initial) != 2 || initial[0].SessionID != "" || initial[0].VisibilityOnly ||
		initial[1].SessionID.String() != sid || !initial[1].VisibilityOnly {
		t.Fatalf("expected only the initial attributed local check: %+v", initial)
	}
	list(sid)
	if result := call(); result.IsError || len(requestSnapshot()) != 3 {
		t.Fatalf("an ordinary attributed discovery added a per-call RPC: %+v / %+v", result, requestSnapshot())
	}

	mode.Store(assistantwire.ToolVisibilityFailClosed)
	invalidateDiscovery(t, ctx, hub)
	if result := call(); !result.IsError || result.Content[0].Text != toolVisibilityDenied().Content[0].Text {
		t.Fatalf("a fail-closed decision admitted the gate: %+v", result)
	}
	mode.Store(assistantwire.ToolVisibilityOpen)
	if result := call(); result.IsError {
		t.Fatalf("the node did not recover its cached FailClosed decision: %+v", result)
	}
	mode.Store(assistantwire.ToolVisibilityCheck)
	invalidateDiscovery(t, ctx, hub)
	if got := toolList(list(sid)); strings.Contains(got, "example_api") {
		t.Fatalf("denied local gate advertised by runtime: %q", got)
	}
	if result := call(); !result.IsError {
		t.Fatalf("denied runtime gate ran: %+v", result)
	}
	input, _ := json.Marshal(map[string]string{"session_id": sid, "hook_event_name": "PreToolUse", "tool_name": compat.MCPAllowedToolNames([]string{"example_api"}, true)[1]})
	out, err := n.handleHook(ctx, sockRequest{Kind: "hook", Input: input})
	raw, _ := json.Marshal(out)
	if err != nil || !strings.Contains(string(raw), `"permissionDecision":"deny"`) {
		t.Fatalf("the MCP hook allowed a denied alias: %s (%v)", raw, err)
	}
	for _, tc := range []struct {
		rule assistantwire.ToolVisibilityRule
		deny bool
	}{
		{rule: assistantwire.ToolVisibilityRule{Allowlist: []string{"task_plan"}}},
		{rule: assistantwire.ToolVisibilityRule{Allowlist: []string{"task_dispatch"}}, deny: true},
		{rule: assistantwire.ToolVisibilityRule{Allowlist: []string{"task_plan"}, Denylist: []string{"task_dispatch"}}, deny: true},
	} {
		adapterRule.Store(&tc.rule)
		input, _ := json.Marshal(map[string]string{"session_id": sid, "hook_event_name": "PreToolUse", "tool_name": "mcp__persona__task_dispatch"})
		out, err := n.handleHook(ctx, sockRequest{Kind: "hook", Input: input})
		raw, _ := json.Marshal(out)
		if err != nil || strings.Contains(string(raw), `"permissionDecision":"deny"`) != tc.deny {
			t.Fatalf("task_dispatch hook with %+v: %s (%v)", tc.rule, raw, err)
		}
	}
	for _, tc := range []struct {
		session, role, routine, want string
		known                        bool
	}{
		{session: sid, role: "routine", routine: "rt_node_attested", want: "rt_node_attested", known: true},
		{session: sid, role: "task_agent", routine: "rt_not_a_page_routine"},
		{session: "unknown"},
		{session: sid},
	} {
		n.state.updateOrCreate(tc.session, sessionState{}, func(st *sessionState) bool {
			st.ModelSource = modelhttp.Source{Role: tc.role, Routine: tc.routine}
			return true
		})
		got := n.normalizeMCPQuery(assistantwire.MCPToolsQuery{SessionID: wireids.SessionID(tc.session), ModelSourceKnown: true, ModelSourceRoutine: "rt_from_model_arguments"})
		if got.ModelSourceKnown != tc.known || got.ModelSourceRoutine != tc.want {
			t.Fatalf("node-owned attestation for %+v = %+v", tc, got)
		}
	}
}

func TestToolVisibilityInvalidationRejectsInFlightDiscovery(t *testing.T) {
	n, hub := runtimeNode(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	started, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	answerDiscovery(hub, func(query assistantwire.MCPToolsQuery) (any, error, bool) {
		if query.Revision == "old" {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
			}
			return assistantwire.MCPToolsReply{ToolVisibility: &assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen}}, nil, true
		}
		return assistantwire.MCPToolsReply{ToolVisibility: &assistantwire.ToolVisibilityDecision{
			Mode: assistantwire.ToolVisibilityCheck, Denylist: []string{"example_api"},
		}}, nil, true
	})
	old := make(chan error, 1)
	go func() {
		_, err := n.discoverMCP(ctx, assistantwire.MCPToolsQuery{SessionID: "session", Revision: "old", WithVisibility: true})
		old <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("discovery did not start")
	}
	if err := hub.nodePeer.Call(ctx, assistantwire.NodeMCPVisibilityInvalidate, nil, nil); err != nil {
		t.Fatal(err)
	}
	if n.localToolVisible(ctx, "session", "example_api") {
		t.Fatal("missing decision allowed a call after invalidation")
	}
	releaseOnce.Do(func() { close(release) })
	if err := <-old; err == nil {
		t.Fatal("accepted an earlier discovery response")
	}
	if n.localToolVisible(ctx, "session", "example_api") {
		t.Fatal("stale discovery restored an already revoked grant")
	}
}

func TestToolVisibilityResumeDiscardsOpenDecisions(t *testing.T) {
	var requests atomic.Int32
	var restrict atomic.Bool
	r := startResidentAttachWithRequests(t, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != assistantwire.NodeMCPTools {
			return struct{}{}, nil
		}
		requests.Add(1)
		mode := assistantwire.ToolVisibilityOpen
		if restrict.Load() {
			mode = assistantwire.ToolVisibilityFailClosed
		}
		return assistantwire.MCPToolsReply{ToolVisibility: &assistantwire.ToolVisibilityDecision{Mode: mode}}, nil
	})
	defer r.end()
	ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
	defer cancel()
	n := r.node.Load()
	for range 2 {
		if !n.localToolVisible(ctx, "session", "example_api") {
			t.Fatal("initial local tool was blocked")
		}
	}
	if count := requests.Load(); count != 1 {
		t.Fatalf("initial local calls sent %d visibility requests", count)
	}
	resumeVisibilityTransport(t, ctx, r, func() { restrict.Store(true) })
	if n.localToolVisible(ctx, "session", "example_api") || requests.Load() != 2 || r.made.Load() != 1 {
		t.Fatalf("resume reused old authorization, requests=%d nodes=%d", requests.Load(), r.made.Load())
	}
}

func TestDiscoverMCPSnapshotCacheHitIsolationAndGateClone(t *testing.T) {
	n, hub := runtimeNode(t)
	assistantHub(hub)
	var calls atomic.Int32
	answerDiscovery(hub, func(q assistantwire.MCPToolsQuery) (any, error, bool) {
		calls.Add(1)
		toolName := fmt.Sprintf("tool_%s_%t_%s_%s", q.SessionID, q.Assistant, q.ToolSet, q.CallerCwd)
		return assistantwire.MCPToolsReply{
			Revision: "rev-1",
			Tools: []proto.Tool{{
				Name:        toolName,
				Description: "base",
				InputSchema: json.RawMessage(`{"type":"object"}`),
				Shell:       []string{"cmd"},
			}},
			ToolVisibility: &assistantwire.ToolVisibilityDecision{
				Mode:     assistantwire.ToolVisibilityCheck,
				Denylist: []string{"blocked_tool"},
			},
		}, nil, true
	})

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	base := assistantwire.MCPToolsQuery{
		SessionID:      "sess-1",
		Assistant:      true,
		CallerCwd:      "/work/a",
		WithVisibility: true,
	}
	r1, err := n.discoverMCP(ctx, base)
	if err != nil {
		t.Fatalf("first discoverMCP: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls after first miss = %d, want 1", calls.Load())
	}

	// Mutate every slice and pointer returned by the first read to verify deep-clone isolation.
	r1.Tools[0].Name = "mutated"
	r1.Tools[0].InputSchema[0] = 'X'
	r1.Tools[0].Shell[0] = "mutated-cmd"
	r1.Tools = append(r1.Tools, proto.Tool{Name: "extra_gate"})
	r1.ToolVisibility.Mode = assistantwire.ToolVisibilityFailClosed
	r1.ToolVisibility.Denylist[0] = "mutated_deny"

	r2, err := n.discoverMCP(ctx, base)
	if err != nil {
		t.Fatalf("second discoverMCP: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("second discoverMCP missed cache: calls = %d", calls.Load())
	}
	if len(r2.Tools) != 1 || r2.Tools[0].Name != "tool_sess-1_true__/work/a" || string(r2.Tools[0].InputSchema) != `{"type":"object"}` || r2.Tools[0].Shell[0] != "cmd" {
		t.Fatalf("cached snapshot was mutated by prior caller: %+v", r2.Tools)
	}
	if r2.ToolVisibility == nil || r2.ToolVisibility.Mode != assistantwire.ToolVisibilityCheck || r2.ToolVisibility.Denylist[0] != "blocked_tool" {
		t.Fatalf("cached ToolVisibility was mutated: %+v", r2.ToolVisibility)
	}

	// Distinct key dimensions (session, assistant, toolSet, callerCwd) must miss independently.
	variants := []assistantwire.MCPToolsQuery{
		{SessionID: "sess-2", Assistant: true, CallerCwd: "/work/a", WithVisibility: true},
		{SessionID: "sess-1", Assistant: false, CallerCwd: "/work/a", WithVisibility: true},
		{SessionID: "sess-1", Assistant: true, ToolSet: "narrow", CallerCwd: "/work/a", WithVisibility: true},
		{SessionID: "sess-1", Assistant: true, CallerCwd: "/work/b", WithVisibility: true},
	}
	for i, q := range variants {
		if _, err := n.discoverMCP(ctx, q); err != nil {
			t.Fatalf("variant %d: %v", i, err)
		}
	}
	if got := calls.Load(); got != 1+int32(len(variants)) {
		t.Fatalf("distinct key variants calls = %d, want %d", got, 1+len(variants))
	}

	// Repeated runtime mcp.tools calls appending gateTools must never accumulate duplicate gate tools.
	installVisibilityGate(t, n, "Run example.", "#!/bin/bash\necho ok\n")
	host := dialRuntime(t, n, assistantRuntimeHello())
	sid := startedAssistant(t, n, host)

	beforeRuntime := calls.Load()
	for round := range 3 {
		var result struct{ Tools []proto.Tool }
		if err := host.peer.Call(ctx, assistantwire.NodeMCPTools, map[string]any{"assistant": true, "session_id": sid}, &result); err != nil {
			t.Fatalf("runtime mcp.tools round %d: %v", round, err)
		}
		gateCount := 0
		for _, tool := range result.Tools {
			if tool.Name == "example_api" {
				gateCount++
			}
		}
		if gateCount != 1 {
			t.Fatalf("round %d: expected 1 gate tool, got %d (%+v)", round, gateCount, result.Tools)
		}
	}
	if got := calls.Load() - beforeRuntime; got != 1 {
		t.Fatalf("3 runtime mcp.tools calls triggered %d hub RPCs, want 1", got)
	}
}

func TestDiscoverMCPSingleflightDedupAndDetachedRetry(t *testing.T) {
	n, hub := runtimeNode(t)
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	var calls atomic.Int32
	answerDiscovery(hub, func(_ assistantwire.MCPToolsQuery) (any, error, bool) {
		calls.Add(1)
		started <- struct{}{}
		<-release
		return assistantwire.MCPToolsReply{
			Revision: "rev-sf",
			Tools:    []proto.Tool{{Name: "phone_contacts", InputSchema: json.RawMessage(`{"type":"object"}`)}},
			ToolVisibility: &assistantwire.ToolVisibilityDecision{
				Mode: assistantwire.ToolVisibilityOpen,
			},
		}, nil, true
	})

	q := assistantwire.MCPToolsQuery{SessionID: "sf-session", Assistant: true, WithVisibility: true}

	// Caller 1 starts the flight and cancels before completion (modeling agy killing mcp-proxy at 5s).
	c1Ctx, c1Cancel := context.WithCancel(t.Context())
	c1Err := make(chan error, 1)
	go func() {
		_, err := n.discoverMCP(c1Ctx, q)
		c1Err <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("singleflight RPC did not start")
	}

	// Concurrent callers 2 & 3 join the same in-flight RPC; caller 1 cancels and unblocks immediately.
	c1Cancel()
	select {
	case err := <-c1Err:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled caller err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled caller did not unblock promptly")
	}

	var wg sync.WaitGroup
	replies := make([]assistantwire.MCPToolsReply, 2)
	errs := make([]error, 2)
	for i := range 2 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			replies[idx], errs[idx] = n.discoverMCP(t.Context(), q)
		}(i)
	}
	// Release the single hub RPC after giving waiters time to join.
	time.Sleep(30 * time.Millisecond) // sleep-ok: let both singleflight waiters park before the hub RPC is released
	releaseOnce.Do(func() { close(release) })
	wg.Wait()

	if calls.Load() != 1 {
		t.Fatalf("singleflight triggered %d hub RPCs, want 1", calls.Load())
	}
	for i := range 2 {
		if errs[i] != nil || len(replies[i].Tools) != 1 || replies[i].Tools[0].Name != "phone_contacts" {
			t.Fatalf("waiter %d got (%+v, %v)", i, replies[i], errs[i])
		}
	}
	// Verify waiters received independent slices.
	replies[0].Tools[0].Name = "mutated"
	if replies[1].Tools[0].Name != "phone_contacts" {
		t.Fatalf("concurrent singleflight waiters shared backing slice: %+v", replies[1].Tools)
	}
}

func TestDiscoverMCPSnapshotBypassAndNonCacheableReplies(t *testing.T) {
	n, hub := runtimeNode(t)
	var calls atomic.Int32
	var mode atomic.Value
	mode.Store("normal")
	answerDiscovery(hub, func(_ assistantwire.MCPToolsQuery) (any, error, bool) {
		calls.Add(1)
		reply := assistantwire.MCPToolsReply{Revision: "r-ok", Tools: []proto.Tool{{Name: "a"}}, ToolVisibility: &assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen}}
		switch mode.Load().(string) {
		case "rpc_err":
			return nil, errors.New("transient hub error"), true
		case "reply_err":
			reply.Error = "unavailable"
		case "empty_rev":
			reply.Revision = ""
		case "empty_catalog":
			reply.Tools = []proto.Tool{}
		case "fail_closed":
			reply.ToolVisibility.Mode = assistantwire.ToolVisibilityFailClosed
		}
		return reply, nil, true
	})

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	// Non-cacheable query shapes must always bypass the cache.
	bypassQueries := []struct {
		name string
		q    assistantwire.MCPToolsQuery
	}{
		{"empty_session", assistantwire.MCPToolsQuery{Assistant: true, WithVisibility: true}},
		{"revision_watch", assistantwire.MCPToolsQuery{SessionID: "s1", Revision: "r-ok", WithVisibility: true}},
		{"catalog_only", assistantwire.MCPToolsQuery{SessionID: "s1", CatalogOnly: true, WithVisibility: true}},
		{"visibility_only", assistantwire.MCPToolsQuery{SessionID: "s1", VisibilityOnly: true, WithVisibility: true}},
		{"leader_only", assistantwire.MCPToolsQuery{SessionID: "s1", LeaderOnly: true, WithVisibility: true}},
		{"guest", assistantwire.MCPToolsQuery{SessionID: "s1", Guest: true, WithVisibility: true}},
	}
	for _, tc := range bypassQueries {
		before := calls.Load()
		for range 2 {
			if _, err := n.discoverMCP(ctx, tc.q); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
		}
		if got := calls.Load() - before; got != 2 {
			t.Fatalf("%s: calls = %d, want 2 (must bypass cache)", tc.name, got)
		}
	}

	// Non-cacheable replies must never be stored in the cache.
	q := assistantwire.MCPToolsQuery{SessionID: "s-bad", Assistant: true, WithVisibility: true}
	for _, m := range []string{"rpc_err", "reply_err", "empty_rev", "fail_closed", "empty_catalog"} {
		mode.Store(m)
		before := calls.Load()
		for range 2 {
			_, _ = n.discoverMCP(ctx, q)
		}
		if got := calls.Load() - before; got != 2 {
			t.Fatalf("reply mode %s was cached: calls = %d, want 2", m, got)
		}
	}
}

func TestDiscoverMCPSnapshotInvalidationWatchAndBounds(t *testing.T) {
	n, hub := runtimeNode(t)
	now := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	n.toolVisibility.Now = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		now = now.Add(d)
		nowMu.Unlock()
	}

	var calls atomic.Int32
	var rev atomic.Value
	rev.Store("r1")
	var watchReply atomic.Value
	answerDiscovery(hub, func(q assistantwire.MCPToolsQuery) (any, error, bool) {
		calls.Add(1)
		if q.Revision != "" {
			if custom, ok := watchReply.Load().(assistantwire.MCPToolsReply); ok {
				return custom, nil, true
			}
		}
		r := rev.Load().(string)
		return assistantwire.MCPToolsReply{
			Revision:       r,
			Tools:          []proto.Tool{{Name: "tool_" + r}},
			ToolVisibility: &assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen},
		}, nil, true
	})

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	q := assistantwire.MCPToolsQuery{SessionID: "s1", Assistant: true, WithVisibility: true}
	check := func(query assistantwire.MCPToolsQuery, want string, delta int32) assistantwire.MCPToolsReply {
		t.Helper()
		before := calls.Load()
		got, err := n.discoverMCP(ctx, query)
		if err != nil || got.Revision != want || calls.Load()-before != delta {
			t.Fatalf("query %+v: got %+v (%v), calls +%d, want %s +%d", query, got, err, calls.Load()-before, want, delta)
		}
		return got
	}
	check(q, "r1", 1)
	rev.Store("r2")
	invalidateDiscovery(t, ctx, hub)
	check(q, "r2", 1)
	watch := q
	watch.Revision = "r2"
	open := &assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen}
	watchReply.Store(assistantwire.MCPToolsReply{Revision: "r2", Unchanged: true, ToolVisibility: open})
	check(watch, "r2", 1)
	check(q, "r2", 0)
	// A new list refreshes its variant and evicts sibling variants.
	sibling := q
	sibling.Assistant = false
	check(sibling, "r2", 1)
	watchReply.Store(assistantwire.MCPToolsReply{Revision: "r3", Tools: []proto.Tool{{Name: "tool_r3"}}, ToolVisibility: open})
	check(watch, "r3", 1)
	if got := check(q, "r3", 0); len(got.Tools) != 1 || got.Tools[0].Name != "tool_r3" {
		t.Fatalf("stale tools: %+v", got)
	}
	rev.Store("r3")
	check(sibling, "r3", 1)
	// A failed decision evicts without caching the failure.
	watch.Revision = "r3"
	watchReply.Store(assistantwire.MCPToolsReply{Revision: "r4", ToolVisibility: &assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityFailClosed}})
	check(watch, "r4", 1)
	check(q, "r3", 1)
	advance(mcpcatalog.TTL + time.Second)
	check(q, "r3", 1)
	invalidateDiscovery(t, ctx, hub)
	for i := range mcpcatalog.MaxEntries + 5 {
		advance(time.Millisecond)
		q.SessionID = wireids.SessionID(fmt.Sprintf("cap-%d", i))
		check(q, "r3", 1)
	}
	n.toolVisibility.Mu.Lock()
	size := n.toolVisibility.Snapshots.Len()
	n.toolVisibility.Mu.Unlock()
	if size != mcpcatalog.MaxEntries {
		t.Fatalf("cache size = %d", size)
	}
	check(q, "r3", 0)
	q.SessionID = "cap-0"
	check(q, "r3", 1)
}

func TestDiscoverMCPCacheableInFlightInvalidationRejected(t *testing.T) {
	n, hub := runtimeNode(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	started, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	var calls atomic.Int32
	answerDiscovery(hub, func(_ assistantwire.MCPToolsQuery) (any, error, bool) {
		if calls.Add(1) == 1 {
			close(started)
			<-release
			return assistantwire.MCPToolsReply{
				Revision:       "stale-rev",
				Tools:          []proto.Tool{{Name: "stale_tool"}},
				ToolVisibility: &assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen},
			}, nil, true
		}
		return assistantwire.MCPToolsReply{
			Revision:       "fresh-rev",
			Tools:          []proto.Tool{{Name: "fresh_tool"}},
			ToolVisibility: &assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityCheck, Denylist: []string{"example_api"}},
		}, nil, true
	})

	q := assistantwire.MCPToolsQuery{SessionID: "inflight-sess", Assistant: true, WithVisibility: true}
	oldErr := make(chan error, 1)
	go func() {
		_, err := n.discoverMCP(ctx, q)
		oldErr <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("initial flight did not start")
	}

	invalidateDiscovery(t, ctx, hub)

	// Post-invalidation caller must not join the stale flight and must fetch fresh tools.
	fresh, err := n.discoverMCP(ctx, q)
	if err != nil || fresh.Revision != "fresh-rev" {
		t.Fatalf("post-invalidation discoverMCP = (%+v, %v), want fresh-rev", fresh, err)
	}

	// Unblocking the old flight must reject its response and must not overwrite the fresh cache entry.
	releaseOnce.Do(func() { close(release) })
	if err := <-oldErr; err == nil {
		t.Fatal("stale in-flight cacheable discovery was accepted after invalidation")
	}
	again, err := n.discoverMCP(ctx, q)
	if err != nil || again.Revision != "fresh-rev" || calls.Load() != 2 {
		t.Fatalf("stale flight overwrote cache: (%+v, %v, calls=%d)", again, err, calls.Load())
	}
}

func TestDiscoverMCPCompactSceneNegotiationCachesSeparateReplies(t *testing.T) {
	n, hub := runtimeNode(t)
	var calls atomic.Int32
	answerDiscovery(hub, func(q assistantwire.MCPToolsQuery) (any, error, bool) {
		calls.Add(1)
		res := assistantwire.MCPToolsReply{Revision: "ready", Tools: []proto.Tool{{Name: "leader_progress"}},
			ToolVisibility: &assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen}}
		if q.WithSOTASurface && q.WithSOTASurfaceScene {
			res.SOTASurface, res.Folding, res.SOTAScene = true, true, "leader"
		}
		return res, nil, true
	})
	q := assistantwire.MCPToolsQuery{SessionID: "s1", Assistant: true, WithSOTASurface: true}
	for _, supportsScene := range []bool{false, true, false, true} {
		q.WithSOTASurfaceScene = supportsScene
		res, err := n.discoverMCP(t.Context(), q)
		if err != nil || res.SOTASurface != supportsScene || (res.SOTAScene == "leader") != supportsScene {
			t.Fatalf("scene-aware = %v: %+v (%v)", supportsScene, res, err)
		}
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("each capability must cache its own reply, got %d requests", got)
	}
}

func TestDiscoverMCPCompactWatchRetiresAnOlderCatalogFlight(t *testing.T) {
	n, hub := runtimeNode(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	started, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	var calls atomic.Int32
	answerDiscovery(hub, func(_ assistantwire.MCPToolsQuery) (any, error, bool) {
		res := assistantwire.MCPToolsReply{Revision: "disabled", Tools: []proto.Tool{{Name: "legacy_tool"}},
			ToolVisibility: &assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen}}
		if calls.Add(1) == 1 {
			close(started)
			<-release
			res.Revision, res.SOTASurface, res.Folding = "enabled", true, true
		}
		return res, nil, true
	})
	q := assistantwire.MCPToolsQuery{SessionID: "s1", Assistant: true, WithVisibility: true, WithSOTASurface: true,
		SOTAClient: &assistantwire.SOTAClientBudget{Client: assistantwire.CapabilityBudgetAntigravity, BudgetBytes: 26_000}}
	oldResult := make(chan assistantwire.MCPToolsReply, 1)
	go func() {
		res, _ := n.discoverMCP(ctx, q)
		oldResult <- res
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("initial short discovery did not start")
	}
	watch := q
	watch.Revision = "enabled"
	if res, err := n.discoverMCP(ctx, watch); err != nil || res.Revision != "disabled" {
		t.Fatalf("revision-aware watch did not receive the rollback: %v, %v", res.Revision, err)
	}
	releaseOnce.Do(func() { close(release) })
	if res := <-oldResult; res.Revision != "disabled" || res.SOTASurface {
		t.Fatalf("an older flight returned the retired directory: %+v", res)
	}
	if res, err := n.discoverMCP(ctx, q); err != nil || res.Revision != "disabled" || res.SOTASurface || calls.Load() != 2 {
		t.Fatalf("the retired flight overwrote the watch cache: %+v, %v, calls=%d", res, err, calls.Load())
	}
}

func TestDiscoverMCPSnapshotClearedOnTransportResume(t *testing.T) {
	var requests atomic.Int32
	var rev atomic.Value
	rev.Store("before-resume")
	r := startResidentAttachWithRequests(t, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != assistantwire.NodeMCPTools {
			return struct{}{}, nil
		}
		requests.Add(1)
		cur := rev.Load().(string)
		return assistantwire.MCPToolsReply{
			Revision:       cur,
			Tools:          []proto.Tool{{Name: "tool_" + cur}},
			ToolVisibility: &assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen},
		}, nil
	})
	defer r.end()
	ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
	defer cancel()
	n := r.node.Load()
	q := assistantwire.MCPToolsQuery{SessionID: "resume-sess", Assistant: true, WithVisibility: true}

	for range 2 {
		got, err := n.discoverMCP(ctx, q)
		if err != nil || got.Revision != "before-resume" {
			t.Fatalf("pre-resume discoverMCP = (%+v, %v)", got, err)
		}
	}
	if requests.Load() != 1 {
		t.Fatalf("pre-resume requests = %d, want 1", requests.Load())
	}

	resumeVisibilityTransport(t, ctx, r, func() { rev.Store("after-resume") })
	got, err := n.discoverMCP(ctx, q)
	if err != nil || got.Revision != "after-resume" || requests.Load() != 2 {
		t.Fatalf("post-resume discoverMCP reused stale snapshot: (%+v, %v, requests=%d)", got, err, requests.Load())
	}
}

func TestAgyAssistantDispatchPrewarmsMCPDiscovery(t *testing.T) {
	n, hub := runtimeNode(t)
	assistantHub(hub)
	var mcpCalls atomic.Int32
	prewarmDone := make(chan struct{}, 1)
	hub.mu.Lock()
	answer := hub.answer
	hub.answer = func(method string, raw json.RawMessage) (any, error, bool) {
		if method != assistantwire.NodeMCPTools {
			return answer(method, raw)
		}
		mcpCalls.Add(1)
		defer func() {
			select {
			case prewarmDone <- struct{}{}:
			default:
			}
		}()
		return assistantwire.MCPToolsReply{
			Revision:       "prewarm-rev",
			Tools:          []proto.Tool{{Name: "ask_user", InputSchema: json.RawMessage(`{"type":"object"}`)}},
			ToolVisibility: &assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen},
		}, nil, true
	}
	hub.mu.Unlock()

	hello := assistantRuntimeHello()
	hello["runtime"], hello["launcher"], hello["agent"] = agyAgent, agyAgent, agyAgent
	host := dialRuntime(t, n, hello)
	const sid = "agy-11111111-2222-3333-4444-555555555555"
	cwd := filepath.Join(n.home, ".persona", "assistant")
	host.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": proto.Session{SessionID: sid, Cwd: cwd, Status: proto.StatusIdle}}, nil
		}
		return map[string]bool{"ok": true}, nil
	}

	if _, err := nodeCall(t, n, "assistant.send", map[string]any{"launcher": agyAgent, "cwd": cwd, "text": "hello"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-prewarmDone:
	case <-time.After(5 * time.Second):
		t.Fatal("antigravity assistant dispatch did not trigger MCP prewarm")
	}

	// Wait until the snapshot lands in cache, then confirm discoverMCP serves it without a second hub RPC.
	waitFor(t, "prewarmed snapshot cached", func() bool {
		n.toolVisibility.Mu.Lock()
		defer n.toolVisibility.Mu.Unlock()
		return n.toolVisibility.Snapshots.Len() > 0
	})
	got, err := n.discoverMCP(t.Context(), assistantwire.MCPToolsQuery{
		SessionID: sid, Assistant: true, WithVisibility: true,
	})
	if err != nil || got.Revision != "prewarm-rev" || mcpCalls.Load() != 1 {
		t.Fatalf("discoverMCP after prewarm = (%+v, %v, calls=%d), want cached prewarm-rev with 1 hub RPC", got, err, mcpCalls.Load())
	}
}

func installVisibilityGate(t *testing.T, n *Node, description, scriptBody string) {
	t.Helper()
	skills := filepath.Join(n.home, ".persona", "skills")
	t.Setenv("PERSONA_SKILLS_DIR", skills)
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	n.dir = filepath.Join(n.home, ".persona")
	script := filepath.Join(skills, "example", "scripts", "ex.sh")
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skills, "example", "SKILL.md"), []byte("---\nname: example\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte(scriptBody), 0o755); err != nil {
		t.Fatal(err)
	}
	prepareAssistantForTest(t, n, ".persona/assistant", nil, nil)
	gate := exampleGate("")
	gate.Tool = &proto.GateTool{Name: "example_api", Description: description}
	n.setPolicy(proto.AssistantLark{Gates: []proto.CommandGate{gate}}, time.Now().Add(time.Hour))
}

func resumeVisibilityTransport(t *testing.T, ctx context.Context, r *residentAttach, change func()) {
	t.Helper()
	r.first.Close()
	select {
	case <-r.lost:
	case <-ctx.Done():
		t.Fatal("transport loss not observed")
	}
	change()
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close() })
	r.extra <- b
	if err := r.hub.Resume(ctx, a, a); err != nil {
		t.Fatal(err)
	}
	if err := r.hub.Call(ctx, "ping", struct{}{}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestMCPOutdatedEvictsSession(t *testing.T) {
	n, hub := runtimeNode(t)
	ask, cached := mcpRelayChecked(t, n, hub)
	hub.mu.Lock()
	relay := hub.answer
	hub.answer = func(method string, raw json.RawMessage) (any, error, bool) {
		result, err, ok := relay(method, raw)
		switch method {
		case "mcp.tools":
			result = assistantwire.MCPToolsReply{Revision: "r1", Tools: []proto.Tool{{Name: "kb_search"}}}
		case "mcp.call":
			result = proto.ErrorResult("schema_outdated", "refresh", 0)
		}
		return result, err, ok
	}
	hub.mu.Unlock()
	ask(mcpTools(false, "chat"))
	ask(mcpTools(false, "other"))
	cached(mcpTools(false, "chat"))
	ask(mcpCall(false, "chat"))
	cached(mcpTools(false, "other"))
	ask(mcpTools(false, "chat"))
}

func invalidateDiscovery(t *testing.T, ctx context.Context, hub *runtimeHub) {
	t.Helper()
	if err := hub.nodePeer.Call(ctx, assistantwire.NodeMCPVisibilityInvalidate, struct{}{}, nil); err != nil {
		t.Fatal(err)
	}
}
