package node

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
)

// The Codex desktop App keeps a local message bus — <CODEX_HOME>/ipc/ipc.sock, on Windows the named pipe
// \\.\pipe\codex-ipc (codex_desktop_unix.go, codex_desktop_windows.go): its windows ask each other to run a turn in a
// thread one of them owns. Persona joins that bus as one more client, so a message from the phone runs in the App
// window that owns the thread — it shows in the App, and no second writer opens the rollout.
//
// Frames are a 4-byte little-endian length and a JSON object. Every request carries the version the App expects for
// its method; without it no client claims the request and the bus answers "no-client-found".

const codexDesktopTimeout = 60 * time.Second

const (
	codexDesktopUnavailableKey  = "codex-desktop.control_unavailable"
	codexDesktopQueuePausedKey  = "codex-desktop.queue_paused_after_interrupt"
	codexDesktopRecoverableKey  = "codex-desktop.recoverable_resume_or_continue"
	codexDesktopContinueOnlyKey = "codex-desktop.recoverable_continue_only"
)

var errCodexDesktopQueuePaused = errors.New("codex desktop queue paused after interrupt")

// This refusal is safe to retry: no turn or settings request reached the App. Keep transport diagnostics out of
// the user-facing message, including the stale socket's path after an App update removes the bus.
func codexDesktopUnavailable(ctx context.Context) error {
	return refusal("codex_read_only", i18n.T(i18n.From(ctx), codexDesktopUnavailableKey), nil)
}

func codexDesktopQueuePausedError(ctx context.Context) error {
	return refusal("codex_read_only", i18n.T(i18n.From(ctx), codexDesktopQueuePausedKey), nil)
}

// codexDesktopLoadWait: how long a thread the App has not loaded (one a thread just created, one not opened since the
// App started) is given to load after the App is asked to open it.
var codexDesktopLoadWait = 30 * time.Second

var codexDesktopVersions = map[string]int{
	"thread-owner-discovery":                 1,
	"thread-follower-start-turn":             2,
	"thread-follower-interrupt-turn":         4,
	"thread-follower-update-thread-settings": 2, // codex_desktop_effort.go
	"thread-follower-read-model-settings":    1,
}

var errCodexDesktopNotLoaded = errors.New("Codex App 没能打开这个对话：在电脑的 Codex App 里打开它一次再发")

type codexDesktopFrame struct {
	Type            string          `json:"type"`
	RequestID       string          `json:"requestId,omitempty"`
	Method          string          `json:"method,omitempty"`
	ResultType      string          `json:"resultType,omitempty"`
	Error           string          `json:"error,omitempty"`
	HandledByClient string          `json:"handledByClientId,omitempty"`
	Result          json.RawMessage `json:"result,omitempty"`
	Params          any             `json:"params,omitempty"`
	Version         int             `json:"version,omitempty"`
	TargetClientID  string          `json:"targetClientId,omitempty"`
	Response        any             `json:"response,omitempty"`
}

type codexDesktop struct{ conn net.Conn }

func dialCodexDesktop(ctx context.Context, home string) (*codexDesktop, error) {
	conn, err := dialCodexDesktopBus(ctx, home)
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	c := &codexDesktop{conn: conn}
	if _, err := c.request("initialize", map[string]any{"clientType": "persona"}, ""); err != nil {
		conn.Close()
		return nil, err
	}
	return c, nil
}

func (c *codexDesktop) close() { c.conn.Close() }

func (c *codexDesktop) write(f codexDesktopFrame) error {
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	buf := make([]byte, 4+len(b))
	binary.LittleEndian.PutUint32(buf, uint32(len(b)))
	copy(buf[4:], b)
	_, err = c.conn.Write(buf)
	return err
}

func (c *codexDesktop) read() (codexDesktopFrame, error) {
	var f codexDesktopFrame
	var head [4]byte
	if _, err := io.ReadFull(c.conn, head[:]); err != nil {
		return f, err
	}
	n := binary.LittleEndian.Uint32(head[:])
	if n == 0 || n > 64<<20 {
		return f, fmt.Errorf("codex app ipc: bad frame length %d", n)
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(c.conn, b); err != nil {
		return f, err
	}
	return f, json.Unmarshal(b, &f)
}

// request sends one request and waits for its response; broadcasts are skipped, and the bus asking whether Persona
// handles someone else's request is told no at once (it would otherwise wait out its timeout for every request).
func (c *codexDesktop) request(method string, params any, target string) (codexDesktopFrame, error) {
	id := newUUID()
	if err := c.write(codexDesktopFrame{Type: "request", RequestID: id, Method: method, Params: params, Version: codexDesktopVersions[method], TargetClientID: target}); err != nil {
		return codexDesktopFrame{}, err
	}
	for {
		f, err := c.read()
		if err != nil {
			return f, err
		}
		switch f.Type {
		case "client-discovery-request":
			if err := c.write(codexDesktopFrame{Type: "client-discovery-response", RequestID: f.RequestID, Response: map[string]any{"canHandle": false}}); err != nil {
				return f, err
			}
		case "response":
			if f.RequestID != id {
				continue
			}
			if f.ResultType != "success" {
				return f, fmt.Errorf("codex app ipc %s: %s", method, f.Error)
			}
			return f, nil
		}
	}
}

// A desktop follower can only start a turn. Starting over a live turn can
// deliver twice, so wait for the App's own turn record after its interrupt.
func (n *Node) sendCodexDesktopFollowup(ctx context.Context, id string, src codexSource, text string, images []proto.Image, steer bool) error {
	if steer && !n.steerBlocked(id) {
		if working, _ := n.codexDesktopTurnState(ctx, src); working {
			err := interruptForSteer(ctx, func(ctx context.Context) (bool, error) {
				return false, n.interruptCodexDesktop(ctx, src)
			}, func(ctx context.Context) bool {
				busy, mark := n.codexDesktopTurnState(ctx, src)
				return !busy && mark != ""
			})
			if err != nil {
				return err
			}
		}
	}
	return n.sendCodexDesktop(ctx, src, text, images)
}

// sendCodexDesktop runs a turn in a thread the Codex App has loaded.
func (n *Node) sendCodexDesktop(ctx context.Context, src codexSource, text string, images []proto.Image) error {
	// Refuse before saving attachments or holding a message behind a running turn on an unavailable App.
	if !codexDesktopAvailable(src.home) {
		return codexDesktopUnavailable(ctx)
	}
	paths, err := n.saveImages(images)
	if err != nil {
		return refusal("bad_image", err.Error(), nil)
	}
	clientID, _ := ctx.Value(sendTraceKey{}).(string)
	if clientID == "" {
		clientID = newUUID()
		ctx = context.WithValue(ctx, sendTraceKey{}, clientID)
	}
	msg := codexDesktopMessage{text: text, paths: paths, clientID: clientID}
	// Serialize both native-queue and legacy-bus delivery per thread (codex_desktop_queue.go), and while the App runs a
	// turn on the legacy bus hold the message until the turn ends so it is never steered into the running turn.
	return n.sendOrHoldCodexDesktop(ctx, src, msg)
}

// startCodexDesktopTurn asks the window owning src's thread to run a turn with input, as the App's own composer does.
func (n *Node) startCodexDesktopTurn(ctx context.Context, src codexSource, input []map[string]any) error {
	ctx, cancel := context.WithTimeout(ctx, codexDesktopTimeout)
	defer cancel()
	c, err := dialCodexDesktop(ctx, src.home)
	if err != nil {
		// The App may have restarted between the routing decision and delivery of a held message.
		if missingCodexDesktopBus(err) {
			if cli := codexDesktopQueueCLI(src.home); cli != "" {
				return n.enqueueCodexDesktop(ctx, cli, src, input)
			}
		}
		return codexDesktopUnavailable(ctx)
	}
	defer c.close()
	owner, err := c.loadedOwner(ctx, src.thread)
	if err != nil {
		return err
	}
	clientID, _ := ctx.Value(sendTraceKey{}).(string)
	if clientID == "" {
		clientID = newUUID()
	}
	turn := map[string]any{
		"conversationId": src.thread,
		"turnStart": map[string]any{
			"request": map[string]any{"threadId": src.thread, "clientUserMessageId": clientID, "input": input},
			"context": map[string]any{},
		},
	}
	if _, err := c.request("thread-follower-start-turn", turn, owner.HandledByClient); err != nil {
		// The owner took the request: whether the turn started is not known.
		return uncertain(err)
	}
	n.notifyCodex()
	return nil
}

// interruptCodexDesktop stops the turn running in a thread the Codex App owns, as the App's own stop button does
// (thread-follower-interrupt-turn, mode "user-stop": the turn and the subagents it started). A thread no App window has
// loaded runs no turn there, and it is not opened to be stopped.
func (n *Node) interruptCodexDesktop(ctx context.Context, src codexSource) error {
	ctx, cancel := context.WithTimeout(ctx, codexDesktopTimeout)
	defer cancel()
	c, err := dialCodexDesktop(ctx, src.home)
	if err != nil {
		return codexDesktopUnavailable(ctx)
	}
	defer c.close()
	owner, err := c.owner(src.thread)
	if err != nil {
		return refusal("codex_read_only", "没有可停止的已观察轮次", nil)
	}
	stop := map[string]any{"conversationId": src.thread, "mode": "user-stop"}
	if _, err := c.request("thread-follower-interrupt-turn", stop, owner.HandledByClient); err != nil {
		return err
	}
	n.notifyCodex()
	return nil
}

// The Codex App's threads are listed like its sidebar: grouped by its projects, newest first, and those of the last
// few days with a state like herdr's — working while a turn runs; after it, done ("Unread") while the App's sidebar
// still marks the thread unread, idle once it was looked at in the App (or, as for any agent, in Persona).
// A process holding the rollout open only ever said "unknown", which the phone folds away with the quiet ones.
const codexDesktopRecent = 72 * time.Hour

// codexAppState joins the App's legacy sidebar state with its native project catalog and thread assignments.
// Projects and memberships migrate independently, so both sources remain readable until that migration finishes.
type codexAppState struct {
	unread      map[string]bool
	projectless map[string]bool
	assigned    map[string]string // thread → project id
	projects    map[string]codexAppProject
	sidebar     []string // the threads of both lists that are valid ids, sorted: what codexAppThreads looks up

	order []string // the App's projects in its sidebar's order (project-order)

	namesOnce sync.Once
	names     map[string]string // a project's folder (real path) → the App's name for it; see folderName
	places    map[string]int    // a project's folder (real path) → its place in order, from 1; see folderPlace
}

type codexAppProject struct {
	Name      string   `json:"name"`
	RootPaths []string `json:"rootPaths"`
}

type codexAppStateCache struct {
	stamp    string
	revision uint64
	state    *codexAppState
}

var codexAppStates sync.Map // home → codexAppStateCache

func loadCodexAppState(home string) *codexAppState {
	snapshot, snapshotErr := codexDesktopProjectSnapshot(home)
	if v, ok := codexAppStates.Load(home); ok {
		c := v.(codexAppStateCache)
		if snapshotErr != nil || c.stamp == snapshot.Stamp && c.revision == snapshot.Revision {
			return c.state
		}
	}
	if snapshot.Projects == nil {
		return nil
	}
	s := &codexAppState{unread: map[string]bool{}, projectless: map[string]bool{}, assigned: map[string]string{}, projects: snapshot.Projects, order: snapshot.Order}
	for _, id := range snapshot.Unread {
		s.unread[id] = true
	}
	for _, id := range snapshot.Projectless {
		s.projectless[id] = true
	}
	for id, pid := range snapshot.LegacyAssignments {
		if canonical := snapshot.NativeProjectIDs[pid]; canonical != "" {
			pid = canonical
		}
		s.assigned[id] = pid
	}
	for id, pid := range snapshot.ThreadProjects {
		if pid == "" {
			delete(s.assigned, id)
			s.projectless[id] = true
			continue
		}
		s.assigned[id] = pid
		delete(s.projectless, id)
	}
	add := func(id string) {
		if validID(id) && len(s.sidebar) < codexAppSidebarMax {
			s.sidebar = append(s.sidebar, id)
		}
	}
	for id := range s.projectless {
		add(id)
	}
	for id := range s.assigned {
		add(id)
	}
	slices.Sort(s.sidebar)
	s.sidebar = slices.Compact(s.sidebar)
	codexAppStates.Store(home, codexAppStateCache{stamp: snapshot.Stamp, revision: snapshot.Revision, state: s})
	return s
}

// project: the App project a thread is listed under — the one it was put in, else the one whose root holds its cwd.
func (a *codexAppState) project(thread, cwd string) (id, name string) {
	if a == nil {
		return "", ""
	}
	if pid := a.assigned[thread]; pid != "" {
		if p, ok := a.projects[pid]; ok && p.Name != "" {
			return pid, p.Name
		}
	}
	best := ""
	for pid, p := range a.projects {
		for _, root := range p.RootPaths {
			root = filepath.Clean(stripWinExtendedPath(root))
			if pathWithin(cwd, root) && len(root) > len(best) {
				best, id, name = root, pid, p.Name
			}
		}
	}
	return id, name
}

func pathWithin(dir, root string) bool { return localpath.Within(dir, root) }

// folderName: the App's name for the project whose folder is root (a real path, as codexProjectRoot gives a
// repository's root); "" when no project of the App has that folder. The App's sidebar shows a project by the name it
// keeps, which need not be the folder's: a project the user renamed, a ChatGPT project the App keeps in
// <CODEX_HOME>/.chatgpt-projects/g-p-<id>. A folder has one name whichever chat asks: of two projects with the same
// folder, the name that sorts first.
func (a *codexAppState) folderName(root string) string {
	if a == nil || root == "" {
		return ""
	}
	a.folders()
	return a.names[folderKey(root)]
}

// folderPlace: where the App's sidebar lists the project whose folder is root (as for folderName), from 1 down its
// project-order; 0 when no project with that folder is in the order (the order lists the projects the App's own
// sidebar shows; a ChatGPT project is not among them). Of two projects with the same folder, the first in the order.
func (a *codexAppState) folderPlace(root string) int {
	if a == nil || root == "" {
		return 0
	}
	a.folders()
	return a.places[folderKey(root)]
}

// folders reads the projects' folders once: real paths, as codexProjectRoot gives a repository's root.
func (a *codexAppState) folders() {
	a.namesOnce.Do(func() {
		a.names, a.places = map[string]string{}, map[string]int{}
		place := map[string]int{}
		for i, id := range a.order {
			if _, ok := place[id]; !ok {
				place[id] = i + 1
			}
		}
		for id, p := range a.projects {
			name := strings.TrimSpace(p.Name)
			for _, r := range p.RootPaths {
				r = stripWinExtendedPath(r)
				if !filepath.IsAbs(r) {
					continue
				}
				k := folderKey(realPath(filepath.Clean(r)))
				if old, ok := a.names[k]; name != "" && (!ok || name < old) {
					a.names[k] = name
				}
				if i := place[id]; i > 0 && (a.places[k] == 0 || i < a.places[k]) {
					a.places[k] = i
				}
			}
		}
	})
}

// folderKey: Windows paths do not tell case apart (see pathWithin).
func folderKey(p string) string {
	p = stripWinExtendedPath(p)
	if runtime.GOOS == "windows" {
		return strings.ToLower(p)
	}
	return p
}

// inNoProject: the App keeps chat thread in no project (its sidebar's chats outside every project).
func (a *codexAppState) inNoProject(thread string) bool { return a != nil && a.projectless[thread] }

// listed: the thread is one of the App's sidebar chats (put in a project, or a chat without one). Other tools that
// run the App's own codex binary write "Codex Desktop" rollouts too; the App does not list those.
func (a *codexAppState) listed(thread string) bool {
	return a != nil && (a.assigned[thread] != "" || a.projectless[thread])
}

// placeCodexDesktop puts an App thread in its sidebar project — a subagent in its parent's (`group`) — and, for recent
// ones, gives it its state. A subagent's finished turn is not something to read on its own: it is idle.
func (n *Node) placeCodexDesktop(s *proto.Session, src codexSource, group string, subagent bool) {
	n.placeCodexDesktopIn(s, src, group, subagent, nil)
}

// placeCodexDesktopIn is placeCodexDesktop with the App's state looked up once per home in a list pass (codexListPass).
func (n *Node) placeCodexDesktopIn(s *proto.Session, src codexSource, group string, subagent bool, pass *codexListPass) {
	app := pass.appState(src.home)
	s.SpaceKind = "codex_app"
	if pid, name := app.project(group, s.Cwd); pid != "" && name != "" && (app == nil || !app.projectless[group]) {
		s.SpaceID, s.SpaceName = "codex-app:"+pid, name
	} else {
		s.SpaceID, s.SpaceName = "codex-app:chats", "Codex 对话"
	}
	if src.path == "" || s.UpdatedAt.IsZero() || time.Since(s.UpdatedAt) >= codexDesktopRecent {
		return
	}
	s.Status = n.codexDesktopTurn(src.path)
	if s.Status == proto.StatusDone && (subagent || app == nil || !app.unread[src.thread] || n.codexSourceArchived(s.SessionID, src, pass)) {
		s.Status = proto.StatusIdle // looked at or archived in the App
	}
	if s.Status == proto.StatusWorking && !subagent && s.Capabilities != nil && s.Capabilities.Send {
		// Stopped from the phone as with the App's stop button (interruptCodexDesktop); a subagent stops with its chat.
		s.Capabilities.Interrupt = true
	}
}

// slotCodexDesktop numbers each project's threads newest first (thread ids are time-ordered), as the App lists them.
func slotCodexDesktop(list []proto.Session) {
	next := map[string]int{}
	for i := len(list) - 1; i >= 0; i-- { // list is sorted by session id, oldest first
		s := &list[i]
		if s.SpaceKind != "codex_app" {
			continue
		}
		s.SlotIndex = int32(next[s.SpaceID])
		next[s.SpaceID]++
	}
}

type codexTurnMark struct {
	size        int64
	status      string
	interrupted bool
	offset      int64
	mtime       time.Time
}

const codexDesktopTurnLineMax = 1 << 20

// codexDesktopTurnZstMax caps total decompressed bytes scanned from a .jsonl.zst rollout (var so tests can shorten it).
var codexDesktopTurnZstMax int64 = 64 << 20

func (n *Node) codexDesktopTurn(path string) string {
	s, _ := n.codexDesktopTurnInfo(path)
	return s
}

// codexDesktopTurnInfo follows turn boundaries across the rollout and reports whether the latest
// completed turn ended as interrupted (`turn_aborted`).
func (n *Node) codexDesktopTurnInfo(path string) (string, bool) {
	var c codexTurnMark
	v, ok := codexTurnMarks.Load(path)
	if ok {
		c = v.(codexTurnMark)
	}
	status, interrupted, off, size, mtime, store := codexdesktop.ScanRolloutTurn(
		path, ok, c.size, c.mtime, c.status, c.interrupted, c.offset,
		proto.StatusWorking, proto.StatusDone, proto.StatusUnknown,
		codexDesktopTurnLineMax, codexDesktopTurnZstMax, eachLineBack, codexRolloutReader,
	)
	if store {
		codexTurnMarks.Store(path, codexTurnMark{size: size, status: status, interrupted: interrupted, offset: off, mtime: mtime})
	}
	return status, interrupted
}

type codexTurnCache struct {
	mu  sync.Mutex
	lru *lru[string, codexTurnMark]
}

func (c *codexTurnCache) Load(path string) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lru == nil {
		return nil, false
	}
	v, ok := c.lru.get(path)
	if !ok {
		return nil, false
	}
	return v, true
}

func (c *codexTurnCache) Store(path string, mark codexTurnMark) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lru == nil {
		c.lru = newLRU[string, codexTurnMark](1024)
	}
	c.lru.put(path, mark)
}

func (c *codexTurnCache) Delete(path string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lru != nil {
		c.lru.delete(path)
	}
}

var codexTurnMarks codexTurnCache

// codexOrigin is where a rollout's thread came from, from its first line (session_meta): the Codex App writes
// originator "Codex Desktop" or "codex_work_desktop" (source "vscode" for its chats, "exec" for its background runs, a thread_spawn object for
// subagents), the Codex CLI "codex-tui" / "cli", `codex exec` and the SDKs over it "codex_exec" / "codex_sdk_*" with
// source "exec" (their subagents keep the originator). Only the App's threads go through its IPC bus.
type codexOrigin struct {
	desktop  bool
	userChat bool // a desktop UI thread explicitly classified as user-created
	// persona: a chat Persona started in the App (originator codexAppClient, codexapp_new.go), which the App lists
	// without a record in its state; desktop too, so its subagents are the App's as well.
	persona bool
	cli     bool
	// exec: a one-shot run a program started (`codex exec`, an SDK, the App's background runs) or a subagent of one:
	// nobody's conversation, not listed in Agents (programRun).
	exec         bool
	sub          bool
	agentCreated bool // thread_source == "agent_created_thread" (#19545)
	// guardian: an approval review, a subagent of source {"subagent": {"other": "guardian"}} that Codex runs on a tool
	// call before the call runs. Its rollout holds only the review's request and assessment: not listed (#5486).
	guardian   bool
	originator string // session_meta.payload.originator
	source     string // string form of session_meta.payload.source ("" when an object)
	root       string // session_id identifies the shared root on newer Codex versions
	parent     string // the thread that spawned this subagent
	// started holds when the thread began, the session_meta line's time (Session.StartedAt), made once for every row
	// of the thread: a hierarchy is never written once set, so the rows share it. Nil when the line has no time.
	started *proto.SessionHierarchy
}

// interactive reports whether a rollout represents a user-facing interactive thread rather than an automated
// one-shot run (exec/SDK), subagent, guardian review, or unattributed non-interactive record.
func (o codexOrigin) interactive() bool {
	if o.exec || o.sub || o.guardian || o.parent != "" {
		return false
	}
	return o.cli || o.desktop || o.originator != "" || o.source == "cli" || o.source == "vscode"
}

const codexOriginsMax = 32768

type codexOriginEntry struct {
	origin codexOrigin
	valid  bool // true once session_meta parsed; the first line never changes
	size   int64
	mtime  time.Time
}

var codexOrigins = struct {
	sync.Mutex
	m *lru[string, codexOriginEntry]
}{m: newLRU[string, codexOriginEntry](codexOriginsMax)}

// codexOriginOpen is how readCodexOrigin opens a rollout (tests wrap it to count opens).
var codexOriginOpen = os.Open

func readCodexOrigin(path string) codexOrigin {
	return readCodexOriginIn(path, nil)
}

func readCodexOriginIn(path string, pass *codexListPass) codexOrigin {
	return readCodexOriginHeader(path, pass, true)
}

func readCodexOriginHeader(path string, pass *codexListPass, useCache bool) codexOrigin {
	if path == "" {
		return codexOrigin{}
	}
	var entry codexOriginEntry
	var ok bool
	if useCache {
		codexOrigins.Lock()
		entry, ok = codexOrigins.m.get(path)
		codexOrigins.Unlock()
		if ok && entry.valid {
			return entry.origin
		}
	}
	var st os.FileInfo
	if ok {
		var err error
		st, err = pass.stat(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				codexOrigins.Lock()
				if cur, exists := codexOrigins.m.peek(path); exists && !cur.valid {
					codexOrigins.m.delete(path)
				}
				codexOrigins.Unlock()
			}
			return codexOrigin{}
		}
		if st.Size() == entry.size && st.ModTime().Equal(entry.mtime) {
			return codexOrigin{}
		}
	}
	f, err := codexOriginOpen(path)
	if err != nil {
		return codexOrigin{}
	}
	defer f.Close()
	// Stat before reading so a write that lands after a partial/empty read cannot be negative-cached.
	if info, statErr := f.Stat(); statErr == nil {
		st = info
	}
	storeNegative := func() codexOrigin {
		if useCache && st != nil {
			codexOrigins.Lock()
			if cur, exists := codexOrigins.m.peek(path); !exists || !cur.valid {
				codexOrigins.m.put(path, codexOriginEntry{size: st.Size(), mtime: st.ModTime()})
			}
			codexOrigins.Unlock()
		}
		return codexOrigin{}
	}
	reader, closeReader, err := codexRolloutReader(f)
	if err != nil {
		return storeNegative()
	}
	defer closeReader()
	br := codexLineReaders.Get().(*bufio.Reader)
	br.Reset(io.LimitReader(reader, codexHeaderLineMax))
	line, readErr := br.ReadBytes('\n')
	br.Reset(nil)
	codexLineReaders.Put(br)
	if readErr != nil && len(line) == 0 {
		return storeNegative()
	}
	var m struct {
		Timestamp string `json:"timestamp"`
		Type      string `json:"type"`
		Payload   struct {
			Originator   string          `json:"originator"`
			Parent       string          `json:"parent_thread_id"`
			SessionID    string          `json:"session_id"`
			ThreadSource string          `json:"thread_source"`
			Source       json.RawMessage `json:"source"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &m) != nil || m.Type != "session_meta" {
		return storeNegative()
	}
	o := codexOrigin{desktop: m.Payload.Originator == "Codex Desktop" || m.Payload.Originator == "codex_work_desktop" || m.Payload.Originator == codexAppClient,
		persona: m.Payload.Originator == codexAppClient, cli: m.Payload.Originator == "codex-tui" || m.Payload.Originator == "codex_cli_rs",
		originator: m.Payload.Originator}
	if at, err := time.Parse(time.RFC3339Nano, m.Timestamp); err == nil && !at.IsZero() {
		o.started = &proto.SessionHierarchy{StartedAt: at.UTC()}
	}
	var source string
	if json.Unmarshal(m.Payload.Source, &source) != nil {
		source = "" // an object: a subagent
	}
	o.source = source
	o.exec = source == "exec" || m.Payload.Originator == "codex_exec" || strings.HasPrefix(m.Payload.Originator, "codex_sdk")
	o.userChat = o.desktop && source == "vscode" && m.Payload.ThreadSource == "user"
	o.agentCreated = m.Payload.ThreadSource == "agent_created_thread"
	var spawned string
	spawned, o.guardian, o.sub = codexSourceObject(m.Payload.Source)
	o.parent = firstNonEmpty(m.Payload.Parent, spawned)
	o.sub = o.sub || o.parent != "" || source == "subagent" || m.Payload.ThreadSource == "subagent"
	if o.sub {
		o.root = m.Payload.SessionID
	}
	if o.sub || o.agentCreated || o.exec {
		if o.started != nil {
			o.started.AgentIntroduced = true
		} else {
			o.started = &proto.SessionHierarchy{AgentIntroduced: true}
		}
	}
	if useCache {
		codexOrigins.Lock()
		codexOrigins.m.put(path, codexOriginEntry{origin: o, valid: true})
		codexOrigins.Unlock()
	}
	return o
}

// codexSourceObject reads a thread's source when it is an object, a subagent's ({"subagent": …}): the thread that
// spawned it (thread_spawn's parent_thread_id), or an approval review ({"other": "guardian"}). A rollout's session_meta
// and the App's database row hold the same object.
func codexSourceObject(raw json.RawMessage) (parent string, guardian, sub bool) {
	return nodekit.ParseCodexSourceObject(raw)
}

// codexThreadOrigin is where src's thread came from: its rollout's first line, or, once the App moved the rollout into
// its database and deleted it, the database row (codexAppThread.origin, #8191). Without either it says nothing.
func codexThreadOrigin(src codexSource) codexOrigin {
	return codexThreadOriginIn(src, nil)
}

func codexThreadOriginIn(src codexSource, pass *codexListPass) codexOrigin {
	if t, ok := codexAppThreadOfIn(src, pass); ok {
		return t.origin()
	}
	return readCodexOriginIn(src.path, pass)
}

// codexAppOrigin reports whether src is a user-facing Codex App thread (not exec, subagent, or guardian review).
func codexAppOrigin(src codexSource) bool {
	return codexAppOriginIn(src, nil)
}

func (o codexOrigin) isAppOrigin() bool {
	return o.desktop && !o.exec && !o.sub && o.parent == "" && !o.guardian
}

func codexAppOriginIn(src codexSource, pass *codexListPass) bool {
	return codexThreadOriginIn(src, pass).isAppOrigin()
}

// A shared app-server can stamp the node's initialize name on an App-created chat (#10438).
func (o codexOrigin) sharedAppStamp() bool {
	return o.originator == codexAssistantClient && o.source == "vscode" && !o.sub
}

// Use the usual desktop safeguards for a desktop origin or an ambiguous stamp
// corroborated by the same home's sidebar.
func (o codexOrigin) desktopThread(src codexSource, pass *codexListPass) bool {
	return o.desktop || o.sharedAppStamp() && pass.appState(src.home).listed(src.thread)
}

// codexAppRunningNow reports whether the Codex desktop App is currently running for home (either via its live IPC bus
// or as a desktop App / bundled stdio app-server process), and whether process inspection completed cleanly.
func (n *Node) codexAppRunningNow(home string) (running, complete bool) {
	if home != "" && codexDesktopAvailable(home) {
		return true, true
	}
	return n.codexDesktopProcessRunning(home)
}

func (n *Node) codexDesktopProcessRunning(home string) (running, complete bool) {
	if n.codices == nil {
		return false, true
	}
	n.codices.mu.Lock()
	scan, checked := n.codices.scan, n.codices.checked
	n.codices.mu.Unlock()
	var procs []codexProcess
	listed := true
	switch {
	case checked != nil:
		procs, listed = checked()
	case scan != nil:
		procs = scan()
	default:
		return false, true
	}
	target := canonicalCodexHome(home, n.home)
	for _, p := range procs {
		if !p.desktop {
			continue
		}
		pHome := canonicalCodexHome(firstNonEmpty(p.home, n.codexHome()), n.home)
		if target == "" || pHome == "" || pHome == target {
			return true, listed
		}
	}
	return false, listed
}

// codexTurnRunning reports whether src's rollout currently shows an unfinished turn.
func (n *Node) codexTurnRunning(src codexSource, m quickMeta) bool {
	if m.turnOpen && !m.turnClosed {
		return true
	}
	if src.path == "" {
		return false
	}
	st, err := os.Stat(src.path)
	if err != nil || time.Since(st.ModTime()) >= codexDesktopRecent {
		return false
	}
	return n.codexDesktopTurn(src.path) == proto.StatusWorking
}

// codexDesktopChat identifies an App chat independently of whether the App still exposes its control bus.
// An unavailable bus must not turn an App chat into a CLI session or invite a second writer.
func codexDesktopChat(src codexSource) bool { return codexDesktopChatIn(src, nil) }

// codexDesktopChatIn is codexDesktopChat with sidebar state read once per home in a list pass (codexListPass).
func codexDesktopChatIn(src codexSource, pass *codexListPass) bool {
	if src.path == "" { // its rollout is gone: one the App's sidebar lists and its database has (codex_appdb.go), not a subagent
		t, ok := codexAppThreadOfIn(src, pass)
		return ok && !t.origin().sub
	}
	o := readCodexOriginIn(src.path, pass)
	if o.exec || o.sub || o.parent != "" {
		return false
	}
	if o.persona || o.userChat {
		return true
	}
	if (o.desktop || o.sharedAppStamp()) && pass.appState(src.home).listed(src.thread) {
		return true
	}
	// An unarchived Codex Desktop thread in state_<n>.sqlite (history_mode=paginated, project_id=NULL) can still
	// have its rollout on disk without thread_source and without an entry in thread-project-assignments or
	// projectless-thread-ids. Corroborate it with the active state-DB row, just as the rollout-deleted branch does.
	if o.desktop && o.source == "vscode" {
		t, ok := pass.appThreads(src.home)[src.thread]
		return ok && !t.origin().sub && !t.origin().exec && strings.TrimSpace(t.Source) == "vscode" &&
			(t.Originator == "" || t.Originator == "Codex Desktop" || t.Originator == "codex_work_desktop")
	}
	return false
}

// loadedOwner is the App window that owns the thread, the App asked to open it when none does: it loads a thread it is
// asked to open (codex://threads/<id>, in front — opened in the background it does not), then its window owns it. An
// opener that cannot ask (no codex:// handler) skips the wait. Refused (codex_desktop_not_loaded) when no window does.
func (c *codexDesktop) loadedOwner(ctx context.Context, thread string) (codexDesktopFrame, error) {
	owner, err := c.owner(thread)
	if err != nil && openCodexThread(thread) == nil {
		deadline := time.Now().Add(codexDesktopLoadWait)
		for err != nil && time.Now().Before(deadline) && ctx.Err() == nil {
			time.Sleep(time.Second)
			owner, err = c.owner(thread)
		}
	}
	if err != nil {
		return owner, refusal("codex_desktop_not_loaded", errCodexDesktopNotLoaded.Error(), nil)
	}
	return owner, nil
}

// owner: the App window that owns the thread.
func (c *codexDesktop) owner(thread string) (codexDesktopFrame, error) {
	f, err := c.request("thread-owner-discovery", map[string]any{"hostId": "local", "conversationId": thread}, "")
	if err == nil && f.HandledByClient == "" {
		err = errCodexDesktopNotLoaded
	}
	return f, err
}
