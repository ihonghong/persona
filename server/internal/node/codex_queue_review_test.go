package node

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// queuedEntryFixture is one app-server queue entry as the fake Codex wire sends it.
func queuedEntryFixture(id, text string) map[string]any {
	return map[string]any{"id": id, "input": []map[string]any{{"type": "text", "text": text}}}
}

// Review blocker #1: uniqueness must hold over the WHOLE paged queue. A same-text entry on
// page two makes the first page's candidate ambiguous; the node must refuse before steering
// or deleting anything. Reproduces the deployment review's paged failure.
func TestCodexSendNowScansEveryQueuePageBeforeUnique(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, _ := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.registerCodex(home, remoteRaw, "")
	if err := n.send(t.Context(), id, "seed turn", nil, sendOpts{}); err != nil {
		t.Fatal(err)
	}
	c := n.codices.remotes["one"]
	c.mu.Lock()
	th := c.threads[remoteRaw]
	th.status, th.turn = proto.StatusWorking, "review-turn"
	c.threads[remoteRaw] = th
	c.mu.Unlock()

	deleted := false
	f.mu.Lock()
	f.response = func(method string, p map[string]any) (any, bool) {
		switch method {
		case "thread/queue/list":
			if p["cursor"] == "page2" {
				return map[string]any{"data": []any{queuedEntryFixture("duplicate", "same queued text")}}, true
			}
			data := []any{}
			if !deleted {
				data = append(data, queuedEntryFixture("first", "same queued text"))
			}
			return map[string]any{"data": data, "nextCursor": "page2"}, true
		case "thread/queue/delete":
			deleted = true
			return map[string]any{}, true
		case "turn/steer":
			return map[string]any{"turnId": "review-turn"}, true
		}
		return nil, false
	}
	f.mu.Unlock()

	err := n.sendCodexQueuedNow(t.Context(), id)
	if steer, del := f.count("turn/steer"), f.count("thread/queue/delete"); err == nil || steer != 0 || del != 0 {
		t.Fatalf("cross-page duplicate must refuse without steer/delete: err=%v steer=%d delete=%d list=%d", err, steer, del, f.count("thread/queue/list"))
	}
}

// Once every page is scanned and exactly one entry matches, Send now steers that entry and
// deletes it. Guards the happy path behind the full pagination.
func TestCodexSendNowPaginatesThenSteersAndDeletesUnique(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, _ := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.registerCodex(home, remoteRaw, "")
	if err := n.send(t.Context(), id, "seed turn", nil, sendOpts{}); err != nil {
		t.Fatal(err)
	}
	c := n.codices.remotes["one"]
	c.mu.Lock()
	th := c.threads[remoteRaw]
	th.status, th.turn = proto.StatusWorking, "review-turn"
	c.threads[remoteRaw] = th
	c.mu.Unlock()

	deleted := false
	f.mu.Lock()
	f.response = func(method string, p map[string]any) (any, bool) {
		switch method {
		case "thread/queue/list":
			if p["cursor"] == "page2" {
				return map[string]any{"data": []any{queuedEntryFixture("q2", "second page unrelated")}}, true
			}
			data := []any{}
			if !deleted {
				data = append(data, queuedEntryFixture("q1", "only wanted text"))
			}
			return map[string]any{"data": data, "nextCursor": "page2"}, true
		case "thread/queue/delete":
			deleted = true
			return map[string]any{"deleted": true}, true
		case "turn/steer":
			return map[string]any{"turnId": "review-turn"}, true
		}
		return nil, false
	}
	f.mu.Unlock()

	if err := n.sendCodexQueuedNow(t.Context(), id); err != nil {
		t.Fatalf("unique paged entry must send: %v", err)
	}
	if f.count("turn/steer") != 1 || f.count("thread/queue/delete") != 1 {
		t.Fatalf("want one steer and one delete, got steer=%d delete=%d", f.count("turn/steer"), f.count("thread/queue/delete"))
	}
}

// Review blocker #2: when the turn ended between rendering and the click there is no active
// turn to steer. Send now must refuse while holding the SAME owner wire, and must never fall
// through to turn/start (which would open a brand-new turn and could double-deliver once Codex
// drains the queue itself).
func TestCodexSendNowRefusesWhenTurnJustEndedWithoutStartingOne(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, _ := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.registerCodex(home, remoteRaw, "")
	if err := n.send(t.Context(), id, "seed turn", nil, sendOpts{}); err != nil {
		t.Fatal(err)
	}
	c := n.codices.remotes["one"]
	c.mu.Lock()
	th := c.threads[remoteRaw]
	th.status, th.turn, th.ended = proto.StatusDone, "", "ended-turn"
	c.threads[remoteRaw] = th
	c.mu.Unlock()

	f.mu.Lock()
	f.response = func(method string, _ map[string]any) (any, bool) {
		switch method {
		case "thread/queue/list":
			return map[string]any{"data": []any{queuedEntryFixture("q1", "queued while it worked")}}, true
		case "thread/read":
			return map[string]any{"thread": map[string]any{"id": remoteRaw, "turns": []any{
				map[string]any{"id": "ended-turn", "status": "completed"},
			}}}, true
		case "turn/steer", "turn/start", "thread/queue/delete":
			// If the implementation reaches any of these the test fails via the counts below.
			return map[string]any{}, true
		}
		return nil, false
	}
	f.mu.Unlock()

	// Ignore calls made while seeding the thread above; only the Send now reconcile is under test.
	f.mu.Lock()
	f.got = nil
	f.mu.Unlock()

	err := n.sendCodexQueuedNow(t.Context(), id)
	if err == nil {
		t.Fatal("a queue Send now with no active turn must refuse")
	}
	if got := f.count("turn/steer") + f.count("turn/start") + f.count("thread/queue/delete"); got != 0 {
		t.Fatalf("ended turn must not steer/start/delete, calls=%d steer=%d start=%d delete=%d",
			got, f.count("turn/steer"), f.count("turn/start"), f.count("thread/queue/delete"))
	}
}

// Review blocker #3: a submission carrying non-text input (an image/skill/context item) must
// not be matched by its text, steered as text-only and then deleted whole. Refuse and leave it.
func TestCodexSendNowRefusesEntryWithNonTextInput(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, _ := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.registerCodex(home, remoteRaw, "")
	if err := n.send(t.Context(), id, "seed turn", nil, sendOpts{}); err != nil {
		t.Fatal(err)
	}
	c := n.codices.remotes["one"]
	c.mu.Lock()
	th := c.threads[remoteRaw]
	th.status, th.turn = proto.StatusWorking, "review-turn"
	c.threads[remoteRaw] = th
	c.mu.Unlock()

	mixed := map[string]any{"id": "media1", "input": []any{
		map[string]any{"type": "text", "text": "look at this"},
		map[string]any{"type": "localImage", "path": "/tmp/x.png"},
	}}
	f.mu.Lock()
	f.response = func(method string, _ map[string]any) (any, bool) {
		switch method {
		case "thread/queue/list":
			return map[string]any{"data": []any{mixed}}, true
		case "turn/steer", "thread/queue/delete":
			return map[string]any{}, true
		}
		return nil, false
	}
	f.mu.Unlock()

	err := n.sendCodexQueuedNow(t.Context(), id)
	if err == nil {
		t.Fatal("an entry with non-text input must be refused, not text-steered and deleted whole")
	}
	if f.count("turn/steer") != 0 || f.count("thread/queue/delete") != 0 {
		t.Fatalf("mixed entry must not steer/delete, steer=%d delete=%d", f.count("turn/steer"), f.count("thread/queue/delete"))
	}
}

func TestCodexSendNowWithoutAppServerOwnerIsUnsupported(t *testing.T) {
	// A pane Codex with no registered codex registry/owner must be refused honestly by the
	// sendQueuedNow codex branch rather than falling into the Claude key path.
	n := &Node{
		hosts:  host.NewRegistry(&bareHost{kind: host.Orca}),
		agents: map[string]host.Agent{"cx1": {Agent: "codex", PaneID: "orca:t9:l1"}},
	}
	err := n.sendQueuedNow(context.Background(), "cx1")
	if err == nil || rpcCode(err) != "send_now_unsupported" {
		t.Fatalf("expected send_now_unsupported, got %v", err)
	}
	// It must be the Codex reconcile refusal (no app-server route), not the legacy
	// "only Claude Code and Antigravity" pane-key refusal: proves the codex dispatch exists.
	if !strings.Contains(err.Error(), "app-server route") {
		t.Fatalf("expected the Codex app-server refusal, got %v", err)
	}

	// Unknown agents stay on the original hard refusal.
	n2 := &Node{agents: map[string]host.Agent{"x1": {Agent: "some-other-cli"}}}
	if err := n2.sendQueuedNow(context.Background(), "x1"); err == nil || rpcCode(err) != "send_now_unsupported" {
		t.Fatalf("unknown agent must stay unsupported, got %v", err)
	}
}

func TestCodexSendNowStartsPausedQueueAfterInterrupt(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, _ := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.registerCodex(home, remoteRaw, "")
	if err := n.send(t.Context(), id, "seed turn", nil, sendOpts{}); err != nil {
		t.Fatal(err)
	}
	c := n.codices.remotes["one"]
	c.message(codexMessage{Method: "turn/completed", Params: mustJSON(map[string]any{"threadId": remoteRaw, "turn": map[string]any{"id": "turn-1", "status": "interrupted"}})})
	sendNowCap := func() bool {
		for _, row := range n.codexSessions(map[string]bool{}) {
			if row.SourceThreadID == remoteRaw && row.Capabilities != nil && row.Capabilities.QueueSendNow != nil {
				return *row.Capabilities.QueueSendNow
			}
		}
		return false
	}
	if !sendNowCap() {
		t.Fatal("interrupted app-server thread must advertise QueueSendNow")
	}
	started := false
	mixed := map[string]any{"id": "q-media", "input": []any{map[string]any{"type": "text", "text": "resume"}, map[string]any{"type": "localImage", "path": "/tmp/a.png"}}}
	f.mu.Lock()
	f.got = nil
	f.response = func(method string, _ map[string]any) (any, bool) {
		switch method {
		case "thread/read":
			return map[string]any{"thread": map[string]any{"id": remoteRaw, "turns": []any{map[string]any{"id": "turn-1", "status": "interrupted"}}}}, true
		case "thread/queue/list":
			if started {
				return map[string]any{"data": []any{}}, true
			}
			return map[string]any{"data": []any{mixed}}, true
		case "thread/queue/start":
			started = true
			return map[string]any{"turn": map[string]any{"id": "t-next"}}, true
		}
		return nil, false
	}
	f.mu.Unlock()
	if err := n.sendCodexQueuedNow(t.Context(), id); err != nil {
		t.Fatalf("sendCodexQueuedNow after interrupt failed: %v", err)
	}
	if f.count("thread/queue/start") != 1 || f.count("turn/steer") != 0 || f.count("thread/queue/delete") != 0 {
		t.Fatalf("want queue/start only, got start=%d steer=%d del=%d", f.count("thread/queue/start"), f.count("turn/steer"), f.count("thread/queue/delete"))
	}
	c.mu.Lock()
	th := c.threads[remoteRaw]
	c.mu.Unlock()
	if th.interrupted || th.status != proto.StatusWorking || th.turn != "t-next" || sendNowCap() {
		t.Fatalf("thread state after queue/start = %+v", th)
	}
}
