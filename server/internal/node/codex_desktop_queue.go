package node

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A message for a Codex App chat that is running a turn waits on the node and is delivered once, when the turn ends.
//
// The App's bus has only one way in for a follower: thread-follower-start-turn. The owning window passes it on as a
// turn/start, which Codex steers into the running turn (start_or_steer_turn), and the App then runs the same message
// again as a new turn when the running one ends: the agent got it twice (a reply mid-turn, then the whole question
// again). So nothing is started in a running turn here. The message waits until the turn ends and then goes in as a turn
// of its own, all that waited for the thread together, in the order sent. The send answers `queued`, as a runtime's
// steer behind a running turn does (#8097).
//
// A turn the node started counts as running from the request until the App writes it down (codexDesktopStartGrace),
// so a second message right after the first waits too, rather than being steered into the turn the first started.
// What waits lives in this process: a node that stops before the turn ends drops it (logged).

var (
	// codexDesktopHoldPoll: how often a waiting message looks whether its thread's turn ended.
	codexDesktopHoldPoll = time.Second
	// codexDesktopHoldMax: how long a message waits for a turn to end before it is dropped (logged).
	codexDesktopHoldMax = 12 * time.Hour
	// codexDesktopStartGrace: how long a turn the node started counts as running while the App has written nothing of it.
	codexDesktopStartGrace = 20 * time.Second
)

const codexDesktopDeliveryUnknownKey = "apierr-apierr.computer_delivery_unknown_here"

type codexDesktopMessage struct {
	text     string
	paths    []string // the pictures, saved on this computer
	clientID string   // stable clientUserMessageId carried across held/native-queue fallback
	lang     i18n.Lang
}

// codexDesktopThread is the node's side of one App thread: what waits for its turn to end, and the last turn it started.
type codexDesktopThread struct {
	send      sync.Mutex // one decision and start at a time for the thread
	src       codexSource
	held      []codexDesktopMessage
	waiting   bool      // a goroutine delivers held once the turn ends
	startedAt time.Time // the last turn the node started here
	startMark string    // the thread's turn state when it did
}

type codexDesktopThreads struct {
	mu sync.Mutex
	m  map[string]*codexDesktopThread
}

var codexDesktopQueue codexDesktopThreads

func (q *codexDesktopThreads) thread(src codexSource) *codexDesktopThread {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.m == nil {
		q.m = map[string]*codexDesktopThread{}
	}
	key := src.home + "\x00" + src.thread
	t := q.m[key]
	if t == nil {
		t = &codexDesktopThread{src: src}
		q.m[key] = t
	}
	return t
}

type sendQueuedKey struct{}

// withSendQueued lets a send say the message only waits behind the running turn (the session.send answer's `queued`).
func withSendQueued(ctx context.Context) (context.Context, *bool) {
	q := new(bool)
	return context.WithValue(ctx, sendQueuedKey{}, q), q
}

func markSendQueued(ctx context.Context) {
	if q, ok := ctx.Value(sendQueuedKey{}).(*bool); ok {
		*q = true
	}
}

// sendOrHoldCodexDesktop starts a turn with m in src's thread, enqueues it through the native thread queue when the
// legacy follower bus is absent, or holds m until the turn running on the legacy bus ends.
func (n *Node) sendOrHoldCodexDesktop(ctx context.Context, src codexSource, m codexDesktopMessage) error {
	t := codexDesktopQueue.thread(src)
	t.send.Lock()
	defer t.send.Unlock()
	t.src = src
	if m.clientID == "" {
		if id, _ := ctx.Value(sendTraceKey{}).(string); id != "" {
			m.clientID = id
		} else {
			m.clientID = newUUID()
		}
	}
	if len(t.held) == 0 {
		// The probe sends no request, so any failure here is safe to route to the native queue.
		// This includes homes whose control socket path is too long for the platform.
		probeCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
		conn, dialErr := dialCodexDesktopBus(probeCtx, src.home)
		cancel()
		if dialErr == nil {
			conn.Close()
		} else {
			n.logf("codex app %s: follower bus unavailable: %v", src.thread, dialErr)
			if cli := codexDesktopQueueCLI(src.home); cli != "" {
				enqueueCtx := context.WithValue(ctx, sendTraceKey{}, m.clientID)
				return n.enqueueCodexDesktop(enqueueCtx, cli, src, codexDesktopInput([]codexDesktopMessage{m}))
			}
			return codexDesktopUnavailable(ctx)
		}
	}
	working, mark := n.codexDesktopTurnState(ctx, src)
	if len(t.held) > 0 || working || t.recentlyStarted(mark) {
		m.lang = i18n.From(ctx)
		t.held = append(t.held, m)
		if !t.waiting {
			t.waiting = true
			go n.deliverHeldCodexDesktop(t)
		}
		markSendQueued(ctx)
		return nil
	}
	return t.start(context.WithValue(ctx, sendTraceKey{}, m.clientID), n, []codexDesktopMessage{m}, mark)
}

// recentlyStarted: the node started a turn here a moment ago and the App has written nothing since.
func (t *codexDesktopThread) recentlyStarted(mark string) bool {
	return !t.startedAt.IsZero() && time.Since(t.startedAt) < codexDesktopStartGrace && mark == t.startMark
}

// start runs one turn with msgs; t.send is held.
func (t *codexDesktopThread) start(ctx context.Context, n *Node, msgs []codexDesktopMessage, mark string) error {
	err := n.startCodexDesktopTurn(ctx, t.src, codexDesktopInput(msgs))
	var re *rpc.Error
	if err == nil || !errors.As(err, &re) || deliveredOf(re) != deliveredNone { // it may have started
		t.startedAt, t.startMark = time.Now(), mark
	}
	return err
}

func codexDesktopInput(msgs []codexDesktopMessage) []map[string]any {
	var texts []string
	var paths []string
	for _, m := range msgs {
		if m.text != "" {
			texts = append(texts, m.text)
		}
		paths = append(paths, m.paths...)
	}
	input := []map[string]any{}
	if len(texts) > 0 {
		input = append(input, map[string]any{"type": "text", "text": strings.Join(texts, "\n\n"), "text_elements": []any{}})
	}
	for _, p := range paths {
		input = append(input, map[string]any{"type": "localImage", "path": p})
	}
	return input
}

// deliverHeldCodexDesktop waits for the turn to end and records failures on the original sends.
func (n *Node) deliverHeldCodexDesktop(t *codexDesktopThread) error {
	deadline := time.Now().Add(codexDesktopHoldMax)
	tick := time.NewTicker(codexDesktopHoldPoll)
	defer tick.Stop()
	for range tick.C {
		t.send.Lock()
		working, mark := n.codexDesktopTurnState(context.Background(), t.src)
		if working || t.recentlyStarted(mark) {
			if time.Now().Before(deadline) {
				t.send.Unlock()
				continue
			}
			err := refusal("codex_read_only", fmt.Sprintf("Codex queued messages were not delivered: the conversation stayed busy past %v", codexDesktopHoldMax), nil)
			n.recordCodexHeldFailure(t, t.held, err)
			t.held, t.waiting = nil, false
			t.send.Unlock()
			return err
		}
		msgs := t.held
		t.held, t.waiting = nil, false
		if len(msgs) > 0 {
			deliverCtx := context.WithValue(i18n.With(context.Background(), msgs[0].lang), sendTraceKey{}, msgs[0].clientID)
			if err := t.start(deliverCtx, n, msgs, mark); err != nil {
				err = uncertain(err)
				n.recordCodexHeldFailure(t, msgs, err)
				t.send.Unlock()
				return err
			}
		}
		t.send.Unlock()
		return nil
	}
	return nil
}

// t.send is held. Replace immutable cached receipts instead of mutating a completed sendRecord's error.
func (n *Node) recordCodexHeldFailure(t *codexDesktopThread, msgs []codexDesktopMessage, err error) {
	id := n.codexPublicID(t.src.home, t.src.thread)
	for _, m := range msgs {
		n.logf("codex app %s: held message %s delivery failed: %v", id, m.clientID, err)
		if m.clientID == "" {
			continue
		}
		ctx := i18n.With(context.Background(), m.lang)
		n.execution().Deliveries().Replace(m.clientID, codexDesktopDeliveryError(ctx, err))
		if !maybeDelivered(err) {
			if _, ok := n.echoes.record(id, m.clientID); ok {
				n.echoes.forget(id, m.clientID)
			}
		}
	}
	n.notifyCodex()
}

func codexDesktopDeliveryError(ctx context.Context, err error) error {
	if maybeDelivered(err) {
		return uncertain(errors.New(i18n.T(i18n.From(ctx), codexDesktopDeliveryUnknownKey)))
	}
	if errors.Is(err, errCodexDesktopQueuePaused) {
		return codexDesktopQueuePausedError(ctx)
	}
	return codexDesktopUnavailable(ctx)
}

var (
	codexHistoryLastTurnsCache = codexdesktop.NewLastTurnCache()
	codexHistoryLastTurnsQuery = querySQLite
)

func codexHistoryLastTurnsIn(home string, pass *codexListPass) map[string]string {
	var names []string
	var hasNames bool
	if pass != nil {
		if dir, err := pass.dirNames(home); err == nil {
			names, hasNames = dir, true
		}
	}
	return codexHistoryLastTurnsCache.ReadHome(home, names, hasNames, codexNumberedDBGlob, codexSQLiteStamp(), codexAppDBRefresh, codexHistoryLastTurnsQuery)
}

func codexHistoryTurnKey(src codexSource, pass *codexListPass) string {
	if pass != nil {
		if app, ok := pass.appThreads(src.home)[src.thread]; ok {
			return codexdesktop.HistoryThreadKey(src.thread, app.RolloutPath)
		}
	} else if app, ok := codexAppThreadOf(src); ok {
		return codexdesktop.HistoryThreadKey(src.thread, app.RolloutPath)
	}
	return src.thread
}

// codexDesktopQueuePausedIn reports whether src's latest turn ended as interrupted, which causes
// Codex's native queue dispatcher to pause automatic draining until a new turn starts in the App.
func (n *Node) codexDesktopQueuePausedIn(src codexSource, pass *codexListPass) bool {
	if t, ok := pass.paginatedThreadOf(src); ok {
		if status := pass.historyLastTurns(src.home)[codexdesktop.HistoryThreadKey(src.thread, t.RolloutPath)]; status != "" {
			return status == "interrupted"
		}
	}
	if s := withoutGoneRollout(src, pass); s.path != "" {
		_, interrupted := n.codexDesktopTurnInfo(s.path)
		return interrupted
	}
	return pass.historyLastTurns(src.home)[codexHistoryTurnKey(src, pass)] == "interrupted"
}

func (n *Node) codexDesktopQueuePaused(ctx context.Context, src codexSource) bool {
	if t, ok := codexPaginatedThreadOf(src); ok {
		key := codexdesktop.HistoryThreadKey(src.thread, t.RolloutPath)
		if _, status, found := codexHistoryLastTurn(ctx, codexSource{home: src.home, thread: key}); found {
			return status == "interrupted"
		}
		if status := codexHistoryLastTurnsIn(src.home, nil)[key]; status != "" {
			return status == "interrupted"
		}
	}
	if s := withoutGoneRollout(src, nil); s.path != "" {
		_, interrupted := n.codexDesktopTurnInfo(s.path)
		return interrupted
	}
	key := codexHistoryTurnKey(src, nil)
	if _, status, ok := codexHistoryLastTurn(ctx, codexSource{home: src.home, thread: key}); ok {
		return status == "interrupted"
	}
	return codexHistoryLastTurnsIn(src.home, nil)[key] == "interrupted"
}

// codexDesktopTurnState: whether the App runs a turn in src's thread now, and a mark that changes whenever the App
// writes to its turns (the rollout's size, or the history database's last turn). Not working when neither can be read.
func (n *Node) codexDesktopTurnState(ctx context.Context, src codexSource) (bool, string) {
	if s := withoutGoneRollout(src, nil); s.path != "" {
		status := n.codexDesktopTurn(s.path)
		if status == proto.StatusUnknown {
			return false, ""
		}
		size := int64(-1)
		if v, ok := codexTurnMarks.Load(s.path); ok {
			size = v.(codexTurnMark).size
		}
		return status == proto.StatusWorking, fmt.Sprintf("rollout:%d", size)
	}
	id, status, ok := codexHistoryLastTurn(ctx, src)
	if !ok {
		return false, ""
	}
	return status == "inProgress", "history:" + id + ":" + status
}

// codexHistoryLastTurn reads the last turn of src's thread in the App's history database (chats whose rollout the App
// deleted, codex_apphistory.go): its id and status ("inProgress" while it runs).
var codexHistoryLastTurn = func(ctx context.Context, src codexSource) (id, status string, ok bool) {
	db := codexHistoryDBPath(src.home)
	sqlite, err := exec.LookPath("sqlite3")
	if db == "" || err != nil || !validID(src.thread) {
		return "", "", false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	q := fmt.Sprintf("SELECT turn_id, status FROM thread_turns WHERE thread_id = '%s' ORDER BY rollout_ordinal DESC LIMIT 1", src.thread)
	out, err := exec.CommandContext(ctx, sqlite, "-readonly", "-bail", "-noheader", "-list", "-separator", "\x1f", "-cmd", ".timeout 2000", codexDBTarget(db), q).Output()
	if err != nil {
		return "", "", false
	}
	parts := strings.SplitN(strings.TrimSpace(string(out)), "\x1f", 2)
	if len(parts) != 2 {
		return "", "", false
	}
	return parts[0], parts[1], true
}
