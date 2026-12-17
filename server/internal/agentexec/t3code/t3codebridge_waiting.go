package t3code

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/agentexec/agentutil"
	"github.com/nwverse/persona/server/internal/agentjson"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A start with no first message on T3 Code (docs/integrations/engines.md "T3 Code"). The apps' New Agent starts a
// Claude Code session with no message and sends what was typed as an ordinary message once the session is there, but
// T3 Code starts a thread only with its first message (`t3 thread start` takes one; nothing makes an empty thread).
// So such a start opens a waiting session of the bridge's own: idle, empty, in the project that holds the folder. Its
// first message starts the thread, which then goes on under the waiting session's id, so the page that opened it, the
// messages after it and the list keep one session. The started ones are kept on disk (keepWaiting), so the thread goes on
// under that id after the bridge or the node restarts too.

// t3codeWaiting is a session opened with no first message.
type t3codeWaiting struct {
	project t3codeProject
	asked   t3codeAsked // what its start asked the thread to run with (t3codebridge_models.go)
	planned t3codeStart // what the thread would start with when the session opened, shown on its row until then
	since   time.Time
	thread  t3codeThreadListed // the thread its first message started; ThreadID "" until then
	listed  bool               // T3 Code has listed that thread
}

// t3codeWaitingPrefix starts a waiting session's id: "t3code-" as every session of the bridge, then "new-" and a
// UUID, which no T3 thread id takes.
const t3codeWaitingPrefix = "t3code-new-"

// openWaiting opens a waiting session in the T3 project that holds cwd; a folder outside every project is refused as
// a start with a message is, and so are a launcher T3 Code has no usable provider for and a permission mode it would
// run only broader (startFor), which would refuse the first message. Its row shows the agent, model, effort and mode
// the thread would start with now; they are picked again when that message comes, as T3 Code's may change meanwhile.
func (b *t3codeBridge) openWaiting(ctx context.Context, cwd string, asked t3codeAsked) (any, error) {
	p, found := b.projectFor(cwd)
	if !found {
		return nil, errT3CodeOutsideProjects()
	}
	planned, err := b.startFor(ctx, p, asked)
	if err != nil && isT3CodeRefusal(err) {
		return nil, err
	}
	sid := t3codeWaitingPrefix + agentutil.NewUUID()
	w := &t3codeWaiting{project: p, asked: asked, planned: planned, since: time.Now().UTC()}
	b.mu.Lock()
	b.waiting[sid] = w
	row := w.rowLocked(sid)
	b.mu.Unlock()
	row["started_by_persona"] = true
	b.wakeSoon()
	return agentjson.Object{"session": row}, nil
}

// waitingRequest answers a request to a waiting session whose thread has not started: it has nothing to read or stop,
// its first message (text, pictures or both) starts the thread, and closing it forgets it.
func (b *t3codeBridge) waitingRequest(ctx context.Context, method, sid, text string, pics []t3codePicture, steer bool) (any, error) {
	ok := agentjson.Object{"ok": true}
	switch method {
	case "session.items":
		return agentjson.Object{"items": []proto.Item{}, "to_seq": 0, "has_more": false}, nil
	case "session.send":
		if strings.TrimSpace(text) == "" && len(pics) == 0 {
			return ok, nil
		}
		queued, err := b.firstMessage(ctx, sid, text, pics, steer)
		if err != nil {
			return nil, err
		}
		if queued {
			return agentjson.Object{"ok": true, "queued": true}, nil
		}
		return ok, nil
	case "session.interrupt":
		return ok, nil // nothing runs yet
	case "session.close":
		b.mu.Lock()
		delete(b.waiting, sid)
		b.mu.Unlock()
		b.wakeSoon()
		return ok, nil
	}
	return nil, &rpc.Error{Code: "unsupported", Message: "unsupported: " + method}
}

// firstMessage starts the waiting session sid's thread with text and pics. One at a time: a message sent while the
// first one starts the thread waits for it, then goes to that thread as an ordinary (or steered) message.
func (b *t3codeBridge) firstMessage(ctx context.Context, sid, text string, pics []t3codePicture, steer bool) (bool, error) {
	b.firstMu.Lock()
	defer b.firstMu.Unlock()
	b.mu.Lock()
	w := b.waiting[sid]
	var project t3codeProject
	var asked t3codeAsked
	threadID := ""
	if w != nil {
		project, asked, threadID = w.project, w.asked, w.thread.ThreadID
	}
	b.mu.Unlock()
	switch {
	case w == nil:
		return false, &rpc.Error{Code: "session_gone", Message: "这个会话已经不在 T3 Code 里了"}
	case threadID != "":
		return b.send(ctx, threadID, text, pics, steer)
	}
	th, err := b.launch(ctx, project, text, pics, asked)
	if err != nil {
		return false, err
	}
	b.mu.Lock()
	if cur := b.waiting[sid]; cur == w { // not closed meanwhile; if it was, the thread is listed as any other
		w.thread = th
		b.threadOf[sid] = th.ThreadID
		b.threads[th.ThreadID] = th
	}
	b.rememberEffortLocked(th)
	b.mu.Unlock()
	b.keepWaiting()
	b.wakeSoon()
	return false, nil
}

// openedLocked is the waiting session each started thread goes on under, by T3 thread id. b.mu held.
func (b *t3codeBridge) openedLocked() map[string]string {
	out := make(map[string]string, len(b.waiting))
	for sid, w := range b.waiting {
		if w.thread.ThreadID != "" {
			out[w.thread.ThreadID] = sid
		}
	}
	return out
}

// waitingRowsLocked are the rows of the waiting sessions T3 Code does not list (yet), in id order, adding the started
// ones to threadOf and byID (refresh's, holding the threads it listed). A started thread that T3 Code listed and no
// longer does (archived, deleted) takes its session with it, but only when the list is complete: one cut short at
// ListMost leaves out older threads that are still there, and such a thread keeps its session, unlisted as the
// other threads past the cap are, until it is listed again. b.mu held.
func (b *t3codeBridge) waitingRowsLocked(threadOf map[string]string, byID map[string]t3codeThreadListed, complete bool) []agentjson.Object {
	var out []agentjson.Object
	for _, sid := range slices.Sorted(maps.Keys(b.waiting)) {
		w := b.waiting[sid]
		tid := w.thread.ThreadID
		switch _, listed := byID[tid]; {
		case tid == "":
			out = append(out, w.rowLocked(sid))
		case listed:
			w.listed = true
		case w.listed && complete:
			delete(b.waiting, sid)
		case w.listed: // past the cap: messages to it still go to its thread
			threadOf[sid] = tid
		default: // started, not listed yet
			out = append(out, w.rowLocked(sid))
			threadOf[sid] = tid
			byID[tid] = w.thread
		}
	}
	return out
}

// rowLocked is the waiting session's row: its thread's once started, else an idle one in its project with the agent,
// model, effort and mode its thread would start with (planned; the agent of the launcher's kind when that could not be
// told). b.mu held.
func (w *t3codeWaiting) rowLocked(sid string) agentjson.Object {
	th := w.thread
	if th.ThreadID == "" {
		pl := w.planned
		th = t3codeThreadListed{ThreadID: "waiting", ProjectID: w.project.ID, UpdatedAt: w.since.Format(time.RFC3339Nano),
			ProviderInstanceID: pl.instance, Model: pl.model, RuntimeMode: pl.runtimeMode, InteractionMode: pl.interactionMode,
			effort: pl.effort}
		if th.ProviderInstanceID == "" && (w.asked.kind != "" || w.asked.launcher != "") {
			th.ProviderInstanceID = t3codeDrivers[agentutil.FirstNonEmpty(w.asked.kind, launcherAgentType(w.asked.launcher))]
		}
	}
	row, _ := mapT3CodeThread(th, w.project)
	row["session_id"] = sid
	return row
}

// sessionOf is the Persona session id of a T3 thread: the waiting session its first message went to, else its own.
func (b *t3codeBridge) sessionOf(threadID string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	for sid, w := range b.waiting {
		if w.thread.ThreadID == threadID {
			return sid
		}
	}
	return t3codeSessionID(threadID)
}

// The link of a started thread to its waiting session outlives the bridge. The node restarts on every update and the
// bridge again whenever T3 Code's server does; a new bridge that knew only the threads listed such a thread under its own
// id, and whatever pointed at the waiting session's (a task's linked Agent, an open page, a pin) found nothing. So the
// started waiting sessions are kept in t3code-waiting.json beside the runtime socket and read back when the bridge starts.

// WaitingFile is the name of that file.
const WaitingFile = "t3code-waiting.json"

// t3codeWaitingKept is a started waiting session as the file keeps it.
type t3codeWaitingKept struct {
	SessionID string    `json:"session_id"`
	ThreadID  string    `json:"thread_id"`
	ProjectID string    `json:"project_id,omitempty"`
	Since     time.Time `json:"since"`
}

// t3codeWaitingFileBody is the file: the started waiting sessions in id order.
type t3codeWaitingFileBody struct {
	Sessions []t3codeWaitingKept `json:"sessions"`
}

// keptWaitingLocked is the file's body for the waiting sessions that started a thread. b.mu held.
func (b *t3codeBridge) keptWaitingLocked() []byte {
	body := t3codeWaitingFileBody{Sessions: []t3codeWaitingKept{}}
	for _, sid := range slices.Sorted(maps.Keys(b.waiting)) {
		w := b.waiting[sid]
		if w.thread.ThreadID == "" {
			continue
		}
		body.Sessions = append(body.Sessions, t3codeWaitingKept{SessionID: sid, ThreadID: w.thread.ThreadID,
			ProjectID: agentutil.FirstNonEmpty(w.thread.ProjectID, w.project.ID), Since: w.since})
	}
	raw, _ := json.Marshal(body)
	return raw
}

// keepWaiting writes the started waiting sessions to the file when they changed since it was last written or read. A
// failed write is tried again at the next change or refresh, and logged once until a write goes through again.
func (b *t3codeBridge) keepWaiting() {
	if b.waitFile == "" {
		return
	}
	b.keepMu.Lock()
	defer b.keepMu.Unlock()
	b.mu.Lock()
	raw := b.keptWaitingLocked()
	b.mu.Unlock()
	if string(raw) == b.kept {
		return
	}
	if err := writeFileAtomic(b.waitFile, raw); err != nil {
		if !b.keepFailing {
			b.logf("t3code bridge: keeping the started waiting sessions: %v", err)
		}
		b.keepFailing = true
		return
	}
	b.kept, b.keepFailing = string(raw), false
}

// loadWaiting reads back the started waiting sessions an earlier bridge kept, before the bridge runs. Each is taken as
// listed before, so a thread T3 Code no longer lists (archived, deleted) takes its session with it there
// (waitingRowsLocked), as it would have in the bridge that started it. A file that is there but cannot be read is left
// as it is: this bridge keeps nothing rather than write over it. One that reads but does not parse is replaced at the
// next change.
func (b *t3codeBridge) loadWaiting() {
	if b.waitFile == "" {
		return
	}
	var body t3codeWaitingFileBody
	switch raw, err := os.ReadFile(b.waitFile); {
	case errors.Is(err, fs.ErrNotExist): // none kept yet
	case err != nil:
		b.logf("t3code bridge: reading the started waiting sessions: %v; keeping none until the bridge restarts", err)
		b.waitFile = ""
		return
	default:
		if err := json.Unmarshal(raw, &body); err != nil {
			b.logf("t3code bridge: reading the started waiting sessions: %v", err)
			body = t3codeWaitingFileBody{}
		}
	}
	b.keepMu.Lock()
	defer b.keepMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	taken := map[string]bool{} // one session per thread: the first the file names
	for _, w := range b.waiting {
		taken[w.thread.ThreadID] = true
	}
	for _, k := range body.Sessions {
		tid := strings.TrimSpace(k.ThreadID)
		if !strings.HasPrefix(k.SessionID, t3codeWaitingPrefix) || !runtimeIDRe.MatchString(k.SessionID) || tid == "" ||
			b.waiting[k.SessionID] != nil || taken[tid] {
			continue
		}
		taken[tid] = true
		b.waiting[k.SessionID] = &t3codeWaiting{project: t3codeProject{ID: k.ProjectID}, since: k.Since,
			thread: t3codeThreadListed{ThreadID: tid, ProjectID: k.ProjectID}, listed: true}
		b.threadOf[k.SessionID] = tid // a message before the first refresh goes to the thread too
	}
	// What the file now says, as this bridge would write it: unchanged, it is not written again, and with none kept no
	// file is made.
	b.kept = string(b.keptWaitingLocked())
}
