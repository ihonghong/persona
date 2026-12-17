package t3code

import (
	"context"
	"os"
	"slices"
	"strings"
)

// A T3 thread on a Claude provider runs Claude Code through its SDK: its conversation is an ordinary Claude transcript on
// this machine, which T3 Code writes as the thread runs (entrypoint "t3-code"). The node lists each Claude transcript
// here that no agent runs as a session not running, so the thread was listed twice: as the thread, and as that
// transcript, "Not running". A message to the second was a Claude session for the machine's engine to take over, which
// the bridge cannot (no caps.resume), and it was refused. A thread's row now names its transcript (runtime.sessions'
// transcript, runtimetranscript.go), as Paseo's rows do: the node lists the conversation once, as the thread, and serves
// its content from the transcript as for an agent in a terminal; a message to the transcript goes to the thread
// (takeOverInRuntime).
//
// T3 Code's MCP tools and its command line do not say which Claude session a thread runs. T3 Code keeps it in its state
// database (statev2.sqlite, beside server-runtime.json): each provider thread of an app thread, with its driver, the
// native session it runs (nativeThreadRef.nativeId: the Claude session id, for the claudeAgent driver) and the last run
// ordinal it ran. The bridge reads it read-only with the system sqlite3, as the node reads the Codex App's and Cindy's
// databases. A thread's conversation is its provider thread with the latest run; a thread whose latest one is not
// Claude's (its provider changed since) names none. A database the bridge cannot read (no sqlite3, another schema, a
// server that keeps none) names none: the thread is listed as before. Only ids Claude itself uses are named (validID).
//
// T3 Code replaces a thread's provider thread when it starts the thread's Claude anew: its first message edited and
// sent again (the first run rolled back), its provider session started again. The conversation goes on in a new
// Claude session, and the earlier one's transcript stays on this machine, which the node listed as a session not
// running beside the thread, and archived on its own once it idled out (#26214). So a Claude thread's row also names
// the Claude sessions of its earlier Claude provider threads, newest first (earlier_transcripts, runtimetranscript.go),
// which the node takes as the row's aliases.
//
// A T3 thread on a Codex provider runs Codex through its app-server: its conversation is a Codex thread with a rollout
// on this machine, which the node finds on its own and listed again beside the thread as Codex history, read-only and
// not running, archived on its own once it idled out. The state database names that thread as well (the codex driver's
// nativeThreadRef.nativeId), and a thread's row whose latest provider thread is Codex's names it (runtime.sessions'
// codex_thread, runtimecodex.go), as Paseo's rows do (#4495, #31322): the node lists the conversation once, as the
// thread, and the Codex thread's own sub-Agents hang off it. Its content, sending and Resume stay the bridge's, through
// T3 Code's timeline and t3 thread send: nothing about the thread moves to the rollout. The history row only ever
// offered reading, so nothing was sent to its id that would need to go to the thread now. Only the latest Codex thread
// is named: one of an earlier Codex provider thread, replaced since, stays a history row.
//
// The database is read again only when a thread's latest run or status changed since the last read: a thread's provider
// thread changes only as a run starts (its provider may change with it), and its native session is known once that run
// is under way.

// StateDB is the server's state database, beside its runtime state.
const StateDB = "statev2.sqlite"

// t3codeClaudeDriver is T3 Code's driver of Claude Code: its provider instances of Claude, default and custom, run it.
const t3codeClaudeDriver = "claudeAgent"

// t3codeCodexDriver is T3 Code's driver of Codex: its provider instances of Codex, default and custom, run it.
const t3codeCodexDriver = "codex"

// t3codeClaudeQuery is every provider thread of the app threads, latest first within each: its driver, the native
// session it runs and the last run it ran.
const t3codeClaudeQuery = `SELECT thread_id AS threadId, driver, ` +
	`COALESCE(json_extract(payload_json, '$.nativeThreadRef.nativeId'), '') AS nativeId, ` +
	`COALESCE(last_run_ordinal, 0) AS lastRun ` +
	`FROM orchestration_v2_projection_provider_threads WHERE thread_id IS NOT NULL ` +
	`ORDER BY thread_id, COALESCE(last_run_ordinal, 0) DESC`

// t3codeClaude is the native conversation of a thread, from its latest provider thread: on Claude, the session it runs
// and the sessions of its earlier Claude provider threads, newest first; on Codex, the Codex thread it runs (codex).
type t3codeClaude struct {
	session string
	earlier []string
	codex   string
}

// t3codeClaudeRead is what the bridge read from the state database last: thread → its Claude conversation, the latest
// runs and statuses of the threads it was read for (key: a list where none changed uses it again), and the last read's
// failure, logged once.
type t3codeClaudeRead struct {
	key      string
	sessions map[string]t3codeClaude
	failed   string
}

// claudeSessions is the Claude conversation of each of threads, by thread id; nil when none is known. Read from the
// state database only when a thread's latest run or status changed since the last read; which threads are Claude's is
// the database's to say (their driver), not the provider instance's name. A failed read keeps what was read before,
// and is tried again on the next change.
func (b *t3codeBridge) claudeSessions(ctx context.Context, threads []t3codeThreadListed) map[string]t3codeClaude {
	if b.stateDB == "" {
		return nil
	}
	if len(threads) == 0 {
		return nil
	}
	var key strings.Builder
	for _, th := range threads {
		key.WriteString(th.ThreadID + "\x1f" + th.LatestRunID + "\x1f" + th.Status + "\n")
	}
	k := key.String()
	if k == b.claude.key {
		return b.claude.sessions
	}
	b.claude.key = k
	m, err := t3codeClaudeSessions(ctx, b.stateDB)
	if err != nil {
		if msg := err.Error(); msg != b.claude.failed {
			b.claude.failed = msg
			b.logf("t3code bridge: reading which Claude session each thread runs: %v", err)
		}
		return b.claude.sessions
	}
	b.claude.sessions, b.claude.failed = m, ""
	return m
}

// t3codeClaudeSessions reads the native conversation of each app thread from T3 Code's state database db: for the
// threads whose latest provider thread is Claude's and names a session Claude uses, that session, and the sessions of
// their earlier Claude provider threads, newest first (each once, never the session it runs now); for those whose latest
// provider thread is Codex's and names a Codex thread, that thread.
func t3codeClaudeSessions(ctx context.Context, db string) (map[string]t3codeClaude, error) {
	if _, err := os.Stat(db); err != nil {
		return nil, err
	}
	var rows []struct {
		ThreadID string `json:"threadId"`
		Driver   string `json:"driver"`
		NativeID string `json:"nativeId"`
	}
	if err := querySQLite(ctx, db, t3codeClaudeQuery, &rows); err != nil {
		return nil, err
	}
	out := map[string]t3codeClaude{}
	latest := ""  // the thread whose rows are being read: its first row is its latest provider thread
	runs := false // …and that one runs a Claude session
	for _, r := range rows {
		if r.ThreadID == "" {
			continue
		}
		if r.ThreadID != latest {
			latest = r.ThreadID
			runs = r.Driver == t3codeClaudeDriver && validID(r.NativeID)
			if runs {
				out[r.ThreadID] = t3codeClaude{session: r.NativeID}
			} else if r.Driver == t3codeCodexDriver && rolloutUUID(r.NativeID) {
				out[r.ThreadID] = t3codeClaude{codex: r.NativeID}
			}
			continue
		}
		if !runs || r.Driver != t3codeClaudeDriver || !validID(r.NativeID) {
			continue
		}
		c := out[r.ThreadID]
		if r.NativeID != c.session && !slices.Contains(c.earlier, r.NativeID) {
			c.earlier = append(c.earlier, r.NativeID)
			out[r.ThreadID] = c
		}
	}
	return out, nil
}

// Background work T3 Code ended (#31310). The node reads a Claude thread's background commands and Monitors from its
// transcript (runtimetranscript.go), where one runs until its <task-notification>. Stop (T3 Code's thread.stop) ends
// the thread's Claude session and the background work it ran, and no notification is written until the thread's next
// session begins: the transcript keeps the command running, the thread showed as working in the background, and its
// held queue as waiting on that command, timed from its start. T3 Code lists the background work it still holds for
// each thread (t3_thread_list's pendingBackgroundTasks, by the provider's task ids, which are Claude's). Once no run of
// the thread is live, the row names them (background_held, docs/integrations/runtimes.md), and the node ends the
// transcript's background commands and Monitors that are not among them. While a run is live the transcript alone
// says, as before: T3 Code learns of a task a moment after Claude writes it. A server that does not list the field
// changes nothing.

// t3codePendingTask is one of the background tasks T3 Code holds for a thread, as t3_thread_list lists it.
type t3codePendingTask struct {
	TaskID string `json:"taskId"`
}

// t3codeBackgroundHeld is the task ids of the background work T3 Code still holds for th, for its row's
// background_held: ok is false while a run of th is live, and from a server that does not list it. Never nil when ok,
// so the row says [] rather than nothing.
func t3codeBackgroundHeld(th t3codeThreadListed) (held []string, ok bool) {
	if th.PendingBackgroundTasks == nil || t3codeLive(th.Status) {
		return nil, false
	}
	held = []string{}
	for _, t := range *th.PendingBackgroundTasks {
		if id := strings.TrimSpace(t.TaskID); id != "" && !slices.Contains(held, id) {
			held = append(held, id)
		}
	}
	return held, true
}
