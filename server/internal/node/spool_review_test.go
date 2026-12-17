package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hooks"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The hold counts from the last connection that held, not from each standby start: a flapping manager does not keep
// every permission hook waiting.
func TestStandbyHoldDoesNotRenewOnFlaps(t *testing.T) {
	sb := newStandby(nil, t.Logf)
	now := sb.healthy
	sb.now = func() time.Time { return now }
	if !sb.holding() {
		t.Fatal("a resident node starting holds")
	}
	now = now.Add(standbyHold)
	if sb.holding() {
		t.Fatal("the hold did not expire without a sustained manager session")
	}
	sb.managerSeen(now)
	if !sb.holding() {
		t.Fatal("a connection that held did not renew the hold")
	}
}

// A notification the manager could not take stays (with what follows), and is dropped after hooks.SpoolTriesMost tries.
func TestReplayKeepsWhatCouldNotBeHandedOver(t *testing.T) {
	n, _ := testNode(t)
	n.logger = log.New(io.Discard, "", 0)
	n.panes = map[string]string{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n2hR, n2hW := io.Pipe()
	h2nR, h2nW := io.Pipe()
	n.peer = rpc.New("n", n2hW)
	hub := rpc.New("h", h2nW)
	refuse := true // read by the hub's handler goroutine only after the writes below are done (rpc round trips)
	var mu sync.Mutex
	var events []string
	count := func() int { mu.Lock(); defer mu.Unlock(); return len(events) }
	busy := false
	hub.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "notify" && busy {
			return nil, &rpc.Error{Code: nodeproto.ErrSpoolBusy, Message: "still being sent"}
		}
		if method == "notify" && refuse {
			return nil, &rpc.Error{Code: "busy", Message: "try later"}
		}
		return map[string]any{"sent": true}, nil
	}
	hub.OnEvent = func(event string, params json.RawMessage) {
		var p struct {
			Event string `json:"event"`
		}
		_ = json.Unmarshal(params, &p)
		mu.Lock()
		events = append(events, p.Event)
		mu.Unlock()
	}
	go func() { _ = hub.Serve(ctx, n2hR) }()
	go func() { _ = n.peer.Serve(ctx, h2nR) }()
	t.Cleanup(func() { _ = n2hW.Close(); _ = h2nW.Close() })

	sp := hooks.OpenSpool(filepath.Join(t.TempDir(), hooks.SpoolFile))
	_, _ = sp.Add(hooks.NewEntry("n1", time.Now(), "notify", sockRequest{Kind: "notify", Input: json.RawMessage(`{"title":"t"}`)}))
	_, _ = sp.Add(hooks.NewEntry("h1", time.Now(), "hook", hookReq("Stop", "", nil)))
	replay := func() bool {
		n.replayed, n.stateReady = make(chan struct{}), make(chan struct{})
		close(n.stateReady)
		return n.replaySpool(ctx, sp)
	}
	busy = true // the manager still has an earlier try: kept, not counted
	if !replay() {
		t.Fatal("a busy notification left nothing to retry")
	}
	if got := sp.Load(); len(got) != 1 || got[0].ID != "n1" || got[0].Tries != 0 {
		t.Fatalf("after a busy answer: %+v, want the notify kept untried (the Stop after it went on)", got)
	}
	busy = false
	if !replay() {
		t.Fatal("a refused notification left nothing to retry")
	}
	if got := sp.Load(); len(got) != 1 || got[0].ID != "n1" || got[0].Tries != 1 {
		t.Fatalf("after a refused notify: %+v, want it kept, tried once", got)
	}
	waitFor(t, "the Stop after it to go on (hook events keep their order)", func() bool { return count() == 1 })
	for range hooks.SpoolTriesMost - 2 {
		replay()
	}
	if replay() { // the last refusal drops it
		t.Fatal("a dropped notification is retried")
	}
	if got := sp.Load(); len(got) != 0 {
		t.Fatalf("left: %+v", got)
	}
	refuse = false
	_, _ = sp.Add(hooks.NewEntry("n2", time.Now(), "notify", sockRequest{Kind: "notify", Input: json.RawMessage(`{"title":"t"}`)}))
	cancel() // the connection is gone: nothing is counted against it
	n.replayed, n.stateReady = make(chan struct{}), make(chan struct{})
	close(n.stateReady)
	n.replaySpool(ctx, sp)
	if got := sp.Load(); len(got) != 1 || got[0].Tries != 0 {
		t.Fatalf("a replay on a gone connection: %+v", got)
	}
}

// Replay waits for the session state (takesReport needs it), and only a resident node's connection replays at all.
func TestReplayWaitsForTheSessionState(t *testing.T) {
	n, _ := testNode(t)
	n.logger = log.New(io.Discard, "", 0)
	rec := newReplayHub(t, n)
	sp := hooks.OpenSpool(filepath.Join(t.TempDir(), hooks.SpoolFile))
	_, _ = sp.Add(hooks.NewEntry("h1", time.Now(), "hook", hookReq("Stop", "", func(r *sockRequest) { r.ReportOnly = true })))
	n.replayed, n.stateReady = make(chan struct{}), make(chan struct{})
	n.state.Sessions[reportSession] = sessionState{} // Persona's own session: its report-only events are not taken
	go n.replaySpool(context.Background(), sp)
	time.Sleep(100 * time.Millisecond) // nothing but the state (or the connection ending) lets it go on
	select {
	case <-n.replayed:
		t.Fatal("replayed before the state came")
	default:
	}
	if got := sp.Load(); len(got) != 1 {
		t.Fatalf("kept %+v before the state came", got)
	}
	close(n.stateReady)
	<-n.replayed
	if got := sp.Load(); len(got) != 0 {
		t.Fatalf("left %+v: the state came, so the replay went through", got)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.got) != 0 {
		t.Fatalf("a report-only event of Persona's own session was reported: %v", rec.got)
	}
}

// A first try of the state that failed holds the replay: the gate for new hooks opens at once, everything stays
// untried, and the replay runs when a later try brings the state. Then it drops the kept events of a session that had a
// new hook meanwhile, and binds no pane a new hook bound back to an older session.
func TestReplayHoldsUntilTheStateComes(t *testing.T) {
	n, _ := testNode(t)
	n.logger = log.New(io.Discard, "", 0)
	n.panes = map[string]string{}
	rec := newReplayHub(t, n)
	sp := hooks.OpenSpool(filepath.Join(t.TempDir(), hooks.SpoolFile))
	const moved, quiet, fresh = "aaaaaaaa-0000-4000-8000-000000000001", "aaaaaaaa-0000-4000-8000-000000000002", "aaaaaaaa-0000-4000-8000-000000000003"
	kept := func(id, session, event, pane string) {
		b, _ := json.Marshal(hookInput{HookEventName: event, SessionID: wireids.SessionID(session), Cwd: "/work/project"})
		_, _ = sp.Add(hooks.NewEntry(id, time.Now(), "hook", sockRequest{Kind: "hook", Input: b, Pane: pane}))
	}
	kept("h1", moved, "Stop", "w1:p1")
	kept("h2", quiet, "Stop", "w1:p2")
	_, _ = sp.Add(hooks.NewEntry("n1", time.Now(), "notify", sockRequest{Kind: "notify", Input: json.RawMessage(`{"title":"t"}`)}))
	n.replayed, n.stateReady, n.stateMissed = make(chan struct{}), make(chan struct{}), make(chan struct{})
	close(n.stateMissed) // the first state.load failed
	done := make(chan bool)
	go func() { done <- n.replaySpool(context.Background(), sp) }()
	select {
	case <-n.replayed:
	case <-time.After(time.Second):
		t.Fatal("the gate for new hooks waits for a held replay")
	}
	if got := sp.Load(); len(got) != 3 || got[2].Tries != 0 {
		t.Fatalf("held: kept %+v, want all three, untried", got)
	}
	// New hooks go ahead: one of the session that has kept events, on its pane, and one of another session that
	// took the second kept event's pane.
	live := func(session, pane string) sockRequest {
		b, _ := json.Marshal(hookInput{HookEventName: "UserPromptSubmit", SessionID: wireids.SessionID(session)})
		return sockRequest{Kind: "hook", Input: b, Pane: pane}
	}
	n.ahead.Note(live(moved, "w1:p1"))
	n.ahead.Note(live(fresh, "w1:p2"))
	n.bindPane("w1:p2", fresh)
	reportOnly := live(fresh, "w1:p9")
	reportOnly.ReportOnly = true
	if n.ahead.Note(reportOnly); n.ahead.PaneTaken("w1:p9") {
		t.Fatal("a report-only hook binds no pane, so it takes none")
	}
	close(n.stateReady) // a later try brought it
	if retry := <-done; retry {
		t.Fatal("nothing was left to retry")
	}
	waitFor(t, "the replay", func() bool { rec.mu.Lock(); defer rec.mu.Unlock(); return len(rec.got) == 2 })
	rec.mu.Lock()
	got := strings.Join(rec.got, " ")
	rec.mu.Unlock()
	if got != "event:Stop notify:t" {
		t.Fatalf("replayed %q, want the quiet session's Stop and the notification (not the Stop of the session that moved on)", got)
	}
	n.mu.Lock()
	pane := n.panes["w1:p2"]
	n.mu.Unlock()
	if pane != fresh {
		t.Fatalf("pane w1:p2 is %s, want it left to the session a new hook bound", pane)
	}
	if left := sp.Load(); len(left) != 0 {
		t.Fatalf("left %+v", left)
	}
	n.ahead.Note(live(quiet, "w1:p3")) // after the replay: nothing is ahead any more
	if n.ahead.Behind(hooks.NewEntry("", time.Time{}, "hook", live(quiet, ""))) {
		t.Fatal("a hook after the replay counted as ahead of it")
	}

	// The connection ending while the replay is held keeps everything.
	kept("h3", quiet, "Stop", "")
	n.replayed, n.stateReady, n.stateMissed = make(chan struct{}), make(chan struct{}), make(chan struct{})
	n.ahead = hooks.ReplayAhead{}
	close(n.stateMissed)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { done <- n.replaySpool(ctx, sp) }()
	<-n.replayed
	cancel()
	<-done
	if got := sp.Load(); len(got) != 1 || got[0].ID != "h3" {
		t.Fatalf("kept %+v after the connection ended", got)
	}
}

// What Serve runs (startState, with serveSock answering node.sock) against a manager whose state.load fails once:
//   - live hooks do not wait for the held replay, and the spool stays as it was;
//   - once the state loads on a later try, the replay goes through: the kept event of a session that had a live hook
//     meanwhile is dropped (serveSock noted it), while the kept permission whose own hook asked again (resumed, after
//     standby told it to retry) is handed over, since a resumed hook reports nothing itself;
//   - a notification the manager refuses once arrives on a retry on the same connection.
func TestStateRetriedOnTheConnectionReleasesTheReplay(t *testing.T) {
	defer func(d []time.Duration) { hooks.ReplayRetryAfter = d }(hooks.ReplayRetryAfter)
	hooks.ReplayRetryAfter = []time.Duration{10 * time.Millisecond}
	shortHome(t)
	n, home := testNode(t)
	n.dir = home
	n.logger = log.New(io.Discard, "", 0)
	n.panes = map[string]string{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n2hR, n2hW := io.Pipe()
	h2nR, h2nW := io.Pipe()
	n.peer = rpc.New("n", n2hW)
	hub := rpc.New("h", h2nW)
	var mu sync.Mutex
	var events, notes []string
	loads, notifies := 0, 0
	release := make(chan struct{})
	hub.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		switch method {
		case "state.load":
			loads++
			if loads == 1 {
				return nil, errors.New("database is restarting")
			}
			mu.Unlock()
			select { // the second try answers when the test says
			case <-release:
			case <-ctx.Done():
			}
			mu.Lock()
			return map[string]any{"sessions": map[string]any{}}, ctx.Err()
		case "notify":
			notifies++
			if notifies == 1 {
				return nil, &rpc.Error{Message: "try later"}
			}
			var p struct {
				Title string `json:"title"`
			}
			_ = json.Unmarshal(params, &p)
			notes = append(notes, p.Title)
			return map[string]any{"sent": true}, nil
		case "interaction.create": // the phone allows at once
			return proto.Resolution{Allow: boolp(true)}, nil
		}
		return map[string]any{}, nil
	}
	hub.OnEvent = func(event string, params json.RawMessage) {
		if event != "hook.event" {
			return
		}
		var p struct {
			Event     string `json:"event"`
			SessionID string `json:"session_id"`
			SpoolID   string `json:"spool_id"`
		}
		_ = json.Unmarshal(params, &p)
		mu.Lock()
		events = append(events, p.Event+"/"+p.SessionID[:1]+"/"+map[bool]string{true: "kept", false: "live"}[p.SpoolID != ""])
		mu.Unlock()
	}
	go func() { _ = hub.Serve(ctx, n2hR) }()
	go func() { _ = n.peer.Serve(ctx, h2nR) }()
	t.Cleanup(func() { _ = n2hW.Close(); _ = h2nW.Close() })

	const moved, asked = "a0000000-0000-4000-8000-000000000001", "b0000000-0000-4000-8000-000000000002"
	hook := func(session, event, tool string, mod func(*sockRequest)) sockRequest {
		b, _ := json.Marshal(hookInput{HookEventName: event, SessionID: wireids.SessionID(session), ToolName: tool, ToolInput: hookFixturePayload(map[string]string{"command": "make deploy"}), Cwd: "/work/project"})
		r := sockRequest{Kind: "hook", Input: b, Pane: "w1:p" + session[:1]}
		if mod != nil {
			mod(&r)
		}
		return r
	}
	n.spool = hooks.OpenSpool(hooks.SpoolPath())
	_, _ = n.spool.Add(hooks.NewEntry("h1", time.Now(), "hook", hook(moved, "Stop", "", nil)))
	permission := func(r *sockRequest) { r.Attempt = "att-perm" }
	_, _ = n.spool.Add(hooks.NewEntry("h2", time.Now(), "hook", hook(asked, "PermissionRequest", "Bash", permission)))
	_, _ = n.spool.Add(hooks.NewEntry("n1", time.Now(), "notify", sockRequest{Kind: "notify", Input: json.RawMessage(`{"title":"built"}`)}))
	sock, err := os.MkdirTemp("/tmp", "ss")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sock) })
	ln, err := net.Listen("unix", filepath.Join(sock, "s"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go n.serveSock(ctx, c)
		}
	}()
	live := func(req sockRequest) {
		t.Helper()
		start := time.Now()
		if _, err := nodeclient.DialAt(ctx, filepath.Join(sock, "s"), req); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(start); took > time.Second {
			t.Fatalf("a live hook waited %s for a held replay", took)
		}
	}

	n.startState(ctx, nil)
	waitFor(t, "the state to be tried again", func() bool { mu.Lock(); defer mu.Unlock(); return loads >= 2 })
	live(hook(moved, "UserPromptSubmit", "", nil))                                                          // a new turn of a session with a kept event
	live(hook(asked, "PermissionRequest", "Bash", func(r *sockRequest) { permission(r); r.Resume = true })) // the kept permission asks again
	if got := n.spool.Load(); len(got) != 3 || got[0].Tries != 0 || got[2].Tries != 0 {
		t.Fatalf("held: kept %+v", got)
	}
	close(release)
	waitFor(t, "the replay and the retried notification", func() bool { return len(n.spool.Load()) == 0 })
	mu.Lock()
	defer mu.Unlock()
	if got := strings.Join(events, " "); got != "UserPromptSubmit/a/live PermissionRequest/b/kept" {
		t.Fatalf("events %q: want the live prompt, then the kept permission (not the moved session's kept Stop)", got)
	}
	if strings.Join(notes, " ") != "built" || notifies != 2 {
		t.Fatalf("notified %v in %d tries, want it once, on the second", notes, notifies)
	}
}

// A notification the manager refused, or still had, is tried again on the same connection with backoff (not at the
// next reconnect), after the gate for new hooks opened, until it is taken; one refused every time is dropped after
// hooks.SpoolTriesMost tries.
func TestReplayRetriesNotificationsOnTheSameConnection(t *testing.T) {
	defer func(d []time.Duration) { hooks.ReplayRetryAfter = d }(hooks.ReplayRetryAfter)
	hooks.ReplayRetryAfter = []time.Duration{20 * time.Millisecond, 40 * time.Millisecond}
	n, _ := testNode(t)
	n.logger = log.New(io.Discard, "", 0)
	n.panes = map[string]string{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n2hR, n2hW := io.Pipe()
	h2nR, h2nW := io.Pipe()
	n.peer = rpc.New("n", n2hW)
	hub := rpc.New("h", h2nW)
	var mu sync.Mutex
	answers := map[string][]string{} // title → what the manager answers each try, in turn ("" accepts)
	tries := map[string]int{}
	sent := map[string]int{}
	hub.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		var p struct {
			Title string `json:"title"`
		}
		_ = json.Unmarshal(params, &p)
		mu.Lock()
		defer mu.Unlock()
		i := tries[p.Title]
		tries[p.Title]++
		a := ""
		if plan := answers[p.Title]; i < len(plan) {
			a = plan[i]
		} else if p.Title == "never" {
			a = "refuse"
		}
		switch a {
		case "busy":
			return nil, &rpc.Error{Code: nodeproto.ErrSpoolBusy, Message: "still being sent"}
		case "away":
			return nil, &rpc.Error{Code: nodeproto.ErrHubAway, Message: "the manager cannot reach the hub now"}
		case "refuse": // what the hub refuses with (hub/notify_api.go): no code
			return nil, &rpc.Error{Message: "notification is too large"}
		}
		sent[p.Title]++
		return map[string]any{"sent": true}, nil
	}
	go func() { _ = hub.Serve(ctx, n2hR) }()
	go func() { _ = n.peer.Serve(ctx, h2nR) }()
	t.Cleanup(func() { _ = n2hW.Close(); _ = h2nW.Close() })
	answers["refused once"] = []string{"refuse"}
	answers["busy twice"] = []string{"busy", "busy"}
	answers["never"] = nil                         // refuses every time
	away := make([]string, hooks.SpoolTriesMost+3) // the hub away for longer than a refused one would last: never counted
	for i := range away {
		away[i] = "away"
	}
	answers["hub away"] = away
	sp := hooks.OpenSpool(filepath.Join(t.TempDir(), hooks.SpoolFile))
	for _, title := range []string{"refused once", "busy twice", "never", "hub away", ""} { // "": never sendable
		b, _ := json.Marshal(map[string]string{"title": title})
		_, _ = sp.Add(hooks.NewEntry(newUUID(), time.Now(), "notify", sockRequest{Kind: "notify", Input: b}))
	}
	n.replayed, n.stateReady = make(chan struct{}), make(chan struct{})
	close(n.stateReady)
	done := make(chan struct{})
	go func() { // what Serve does with them
		defer close(done)
		if n.replaySpool(ctx, sp) {
			n.replay().RetryNotifications(ctx, sp)
		}
	}()
	select {
	case <-n.replayed: // before any retry
	case <-time.After(5 * time.Second):
		t.Fatal("the gate waited for the retries")
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("the retries did not end; left %+v", sp.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if sent["refused once"] != 1 || sent["busy twice"] != 1 || sent["hub away"] != 1 || sent["never"] != 0 || tries[""] != 0 {
		t.Fatalf("sent %v (tries %v), want the refused, busy and hub-away ones once each, the others never", sent, tries)
	}
	if tries["never"] != hooks.SpoolTriesMost {
		t.Fatalf("an always-refused notification was tried %d times, want %d", tries["never"], hooks.SpoolTriesMost)
	}
	if left := sp.Load(); len(left) != 0 {
		t.Fatalf("left in the spool: %+v", left)
	}
}

// A notification that times out just as its connection drops counts no try: the connection took it, not the manager.
func TestReplayTimeoutAtTheDropCountsNoTry(t *testing.T) {
	defer func(d, g time.Duration) { hooks.ReplayNotifyTimeout, hooks.ReplayGoneGrace = d, g }(hooks.ReplayNotifyTimeout, hooks.ReplayGoneGrace)
	hooks.ReplayNotifyTimeout, hooks.ReplayGoneGrace = 20*time.Millisecond, 3*time.Second // the drop comes well inside the grace
	n, _ := testNode(t)
	n.logger = log.New(io.Discard, "", 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n2hR, n2hW := io.Pipe()
	h2nR, h2nW := io.Pipe()
	n.peer = rpc.New("n", n2hW)
	hub := rpc.New("h", h2nW)
	hub.OnRequest = func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
		<-ctx.Done() // never answers
		return nil, ctx.Err()
	}
	go func() { _ = hub.Serve(ctx, n2hR) }()
	go func() { _ = n.peer.Serve(ctx, h2nR) }()
	sp := hooks.OpenSpool(filepath.Join(t.TempDir(), hooks.SpoolFile))
	e := hooks.NewEntry("n1", time.Now(), "notify", sockRequest{Kind: "notify", Input: json.RawMessage(`{"title":"t"}`)})
	_, _ = sp.Add(e)
	time.AfterFunc(300*time.Millisecond, func() { _ = h2nW.Close(); _ = n2hW.Close() }) // after the timeout, inside the grace
	if r := n.replay().ReplayNotify(ctx, sp, e); r != hooks.NotifyGone {
		t.Fatalf("outcome %d, want hooks.NotifyGone", r)
	}
	if got := sp.Load(); len(got) != 1 || got[0].Tries != 0 {
		t.Fatalf("kept %+v, want it untried", got)
	}
}

// "The hub is away" (nodeproto.ErrHubAway) ends a replay's pass and a retry round at the first notification that gets
// it: the others are not asked (they would get the same), and no try is counted for any.
func TestHubAwayWaitsForTheNextRound(t *testing.T) {
	n, _ := testNode(t)
	n.logger = log.New(io.Discard, "", 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n2hR, n2hW := io.Pipe()
	h2nR, h2nW := io.Pipe()
	n.peer = rpc.New("n", n2hW)
	hub := rpc.New("h", h2nW)
	var mu sync.Mutex
	var asked []string
	hub.OnRequest = func(_ context.Context, _ string, params json.RawMessage) (any, error) {
		var p struct {
			Title string `json:"title"`
		}
		_ = json.Unmarshal(params, &p)
		mu.Lock()
		asked = append(asked, p.Title)
		mu.Unlock()
		return nil, &rpc.Error{Code: nodeproto.ErrHubAway, Message: "the manager cannot reach the hub now"}
	}
	go func() { _ = hub.Serve(ctx, n2hR) }()
	go func() { _ = n.peer.Serve(ctx, h2nR) }()
	t.Cleanup(func() { _ = n2hW.Close(); _ = h2nW.Close() })
	sp := hooks.OpenSpool(filepath.Join(t.TempDir(), hooks.SpoolFile))
	for _, title := range []string{"first", "second"} {
		b, _ := json.Marshal(map[string]string{"title": title})
		_, _ = sp.Add(hooks.NewEntry(title, time.Now(), "notify", sockRequest{Kind: "notify", Input: b}))
	}
	check := func(what string, want string) {
		t.Helper()
		mu.Lock()
		got := strings.Join(asked, " ")
		asked = nil
		mu.Unlock()
		if got != want {
			t.Fatalf("%s asked %q, want %q", what, got, want)
		}
		if left := sp.Load(); len(left) != 2 || left[0].Tries != 0 || left[1].Tries != 0 {
			t.Fatalf("%s: kept %+v, want both, untried", what, left)
		}
	}
	n.replayed, n.stateReady = make(chan struct{}), make(chan struct{})
	close(n.stateReady)
	if !n.replaySpool(ctx, sp) {
		t.Fatal("the replay left nothing to retry")
	}
	check("the replay", "first")
	if !n.replay().RetryNotificationsOnce(ctx, sp) {
		t.Fatal("the round left nothing to retry")
	}
	check("a retry round", "first")
}

// A manager that does not answer a notification in time: that one counts a try, the other notifications wait (untried)
// for the retries, and the hook events go on in order. A connection that drops counts no try.
func TestReplayTimeoutsAndDrops(t *testing.T) {
	defer func(d time.Duration) { hooks.ReplayNotifyTimeout = d }(hooks.ReplayNotifyTimeout)
	hooks.ReplayNotifyTimeout = 50 * time.Millisecond
	n, _ := testNode(t)
	n.logger = log.New(io.Discard, "", 0)
	n.panes = map[string]string{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n2hR, n2hW := io.Pipe()
	h2nR, h2nW := io.Pipe()
	n.peer = rpc.New("n", n2hW)
	hub := rpc.New("h", h2nW)
	var mu sync.Mutex
	var events []string
	hub.OnRequest = func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
		<-ctx.Done() // never answers
		return nil, ctx.Err()
	}
	hub.OnEvent = func(event string, _ json.RawMessage) {
		mu.Lock()
		events = append(events, event)
		mu.Unlock()
	}
	go func() { _ = hub.Serve(ctx, n2hR) }()
	go func() { _ = n.peer.Serve(ctx, h2nR) }()
	sp := hooks.OpenSpool(filepath.Join(t.TempDir(), hooks.SpoolFile))
	for _, id := range []string{"n1", "n2"} {
		_, _ = sp.Add(hooks.NewEntry(id, time.Now(), "notify", sockRequest{Kind: "notify", Input: json.RawMessage(`{"title":"t"}`)}))
	}
	_, _ = sp.Add(hooks.NewEntry("h1", time.Now(), "hook", hookReq("Stop", "", nil)))
	n.replayed, n.stateReady = make(chan struct{}), make(chan struct{})
	close(n.stateReady)
	start := time.Now()
	if !n.replaySpool(ctx, sp) {
		t.Fatal("notifications not answered left nothing to retry")
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("the replay took %s: one timeout should be all it waits", took)
	}
	got := sp.Load()
	if len(got) != 2 || got[0].ID != "n1" || got[0].Tries != 1 || got[1].ID != "n2" || got[1].Tries != 0 {
		t.Fatalf("kept %+v: n1 tried once, n2 untried", got)
	}
	waitFor(t, "the Stop to go on", func() bool { mu.Lock(); defer mu.Unlock(); return len(events) == 1 })

	_ = h2nW.Close() // the connection drops: a call fails without ctx ending
	_ = n2hW.Close()
	n.replayed = make(chan struct{})
	n.replaySpool(ctx, sp)
	if got := sp.Load(); len(got) != 2 || got[0].Tries != 1 || got[1].Tries != 0 {
		t.Fatalf("a dropped connection counted a try: %+v", got)
	}
}

// The retries end with the connection, in a wait or in a call the manager does not answer, and count no try.
func TestRetryNotificationsEndsWithTheConnection(t *testing.T) {
	defer func(d []time.Duration, to time.Duration) { hooks.ReplayRetryAfter, hooks.ReplayNotifyTimeout = d, to }(hooks.ReplayRetryAfter, hooks.ReplayNotifyTimeout)
	n, _ := testNode(t)
	n.logger = log.New(io.Discard, "", 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n2hR, n2hW := io.Pipe()
	h2nR, h2nW := io.Pipe()
	n.peer = rpc.New("n", n2hW)
	hub := rpc.New("h", h2nW)
	asked := make(chan struct{}, 4)
	hub.OnRequest = func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
		asked <- struct{}{}
		<-ctx.Done() // never answers
		return nil, ctx.Err()
	}
	go func() { _ = hub.Serve(context.Background(), n2hR) }()
	go func() { _ = n.peer.Serve(context.Background(), h2nR) }()
	t.Cleanup(func() { _ = n2hW.Close(); _ = h2nW.Close() })
	sp := hooks.OpenSpool(filepath.Join(t.TempDir(), hooks.SpoolFile))
	_, _ = sp.Add(hooks.NewEntry("n1", time.Now(), "notify", sockRequest{Kind: "notify", Input: json.RawMessage(`{"title":"t"}`)}))
	run := func(ctx context.Context) chan struct{} {
		done := make(chan struct{})
		go func() { defer close(done); n.replay().RetryNotifications(ctx, sp) }()
		return done
	}

	hooks.ReplayRetryAfter = []time.Duration{time.Hour} // ends in the wait
	wctx, wcancel := context.WithCancel(ctx)
	done := run(wctx)
	wcancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the retries outlived their connection (in the wait)")
	}

	hooks.ReplayRetryAfter, hooks.ReplayNotifyTimeout = []time.Duration{time.Millisecond}, time.Hour // ends in the call
	cctx, ccancel := context.WithCancel(ctx)
	done = run(cctx)
	<-asked
	ccancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the retries outlived their connection (in a call)")
	}
	if got := sp.Load(); len(got) != 1 || got[0].Tries != 0 {
		t.Fatalf("kept %+v, want it untried", got)
	}
}

// One round of retries: an entry past the age limit goes unsent, and a notification the manager does not answer
// ends the round (the rest untried) with one try counted against it.
func TestRetryRoundTimeoutAndAge(t *testing.T) {
	defer func(d time.Duration) { hooks.ReplayNotifyTimeout = d }(hooks.ReplayNotifyTimeout)
	hooks.ReplayNotifyTimeout = 50 * time.Millisecond
	n, _ := testNode(t)
	n.logger = log.New(io.Discard, "", 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n2hR, n2hW := io.Pipe()
	h2nR, h2nW := io.Pipe()
	n.peer = rpc.New("n", n2hW)
	hub := rpc.New("h", h2nW)
	var mu sync.Mutex
	var asked []string
	hub.OnRequest = func(ctx context.Context, _ string, params json.RawMessage) (any, error) {
		var p struct {
			Title string `json:"title"`
		}
		_ = json.Unmarshal(params, &p)
		mu.Lock()
		asked = append(asked, p.Title)
		mu.Unlock()
		<-ctx.Done() // never answers
		return nil, ctx.Err()
	}
	go func() { _ = hub.Serve(ctx, n2hR) }()
	go func() { _ = n.peer.Serve(ctx, h2nR) }()
	t.Cleanup(func() { _ = n2hW.Close(); _ = h2nW.Close() })
	sp := hooks.OpenSpool(filepath.Join(t.TempDir(), hooks.SpoolFile))
	note := func(id, title string, at time.Time) {
		b, _ := json.Marshal(map[string]string{"title": title})
		_, _ = sp.Add(hooks.NewEntry(id, at, "notify", sockRequest{Kind: "notify", Input: b}))
	}
	note("old", "old", time.Now().Add(-hooks.SpoolMaxAge-time.Minute))
	note("n1", "first", time.Now())
	note("n2", "second", time.Now())
	if !n.replay().RetryNotificationsOnce(ctx, sp) {
		t.Fatal("a round that timed out says nothing is left")
	}
	got := sp.Load()
	if len(got) != 2 || got[0].ID != "n1" || got[0].Tries != 1 || got[1].ID != "n2" || got[1].Tries != 0 {
		t.Fatalf("kept %+v: the old one gone, n1 tried once, n2 untried", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(asked, " ") != "first" {
		t.Fatalf("asked the manager %v, want only the first (the old one is not sent, the round stops at the timeout)", asked)
	}
}
