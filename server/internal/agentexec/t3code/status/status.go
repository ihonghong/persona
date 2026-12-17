// Package t3codestatus is the status the node lists a T3 Code thread with: its latest run's status, what the thread
// waits on, and whether its owner read it in T3 Code since that run ended.
//
// # Read in T3 Code
//
// A runtime lists a session `done` while its last turn's result is unread and `idle` once it was read
// (docs/integrations/runtimes.md, `seen`; docs/protocol/agent-states.md "Seen"): that is how a session looked at on its
// computer stops being Unread in Persona, as a herdr tab that was focused does, and how a finished turn its owner has
// already read is not pushed to the phone. The node's T3 Code bridge listed every finished thread as done, so a thread
// read in T3 Code (its desktop, web or phone client) stayed Unread in Persona until it was opened there as well.
//
// T3 Code keeps a read watermark for each thread (lastVisitedAt on the thread, its thread.visit command), and marks a
// thread Done while its latest run ended after the watermark. Its desktop and web clients move the watermark while the
// thread is on screen in a window that is visible and has the focus (its phone client: on the screen in front, the app
// in use), the same strength as herdr's focused tab; a thread left open in a window behind another is not read. Its
// MCP tools and its command line do not list the watermark, so Visits reads it from the server's state database,
// read-only, as the bridge reads which Claude session a thread runs: for the run t3_thread_list names as each thread's
// latest, when it ended and the thread's watermark. A thread visited at or after that is listed idle where it was
// listed done; one that is working, waiting on its user or interrupted is listed as that either way (Of).
//
// The run is the one the list names, not the thread's last in the database: T3 Code compacts an idle thread in a run of
// its own, which ends after the watermark of a thread that was read, and does not count it as the thread's latest. A
// client that has the thread in view when a run ends moves the watermark to that very time, so equal is read.
//
// Everything else is listed as before, so Persona's own record of what was seen decides, and seen in either app is
// seen: a thread never visited in T3 Code (T3 Code does not mark one Done either, but its owner may never have seen
// it), a run that has not ended or is not in the database, and a watermark or an end that is not a time. While the
// database cannot be read (no sqlite3, another schema, a server that keeps none) nothing new is read: the runs an
// earlier read found read stay read, every other run is listed as before.
//
// A visit changes nothing t3_thread_list answers. So the database is read again whenever a listed thread's latest run
// or status changed, and otherwise every 10 seconds. What was read stands for the runs it named: a run that ended
// since is never taken as read from an older watermark, also while a read fails.
//
//persona:layer library
package t3codestatus

import "github.com/nwverse/persona/server/internal/proto"

// Of is the Persona status of a thread's status (idle, or its latest run's), the approvals and questions it waits on
// (nil: not known) and whether it was read in T3 Code since its latest run ended. A run that asks keeps running in
// T3 Code, so only the count says it waits on the user; "waiting" is background work the run still holds (T3 Code's
// threadStatus). From a server that does not count, the count is nil and "waiting" stays the only sign of one. A
// finished thread is done, a turn nobody read, until it was read: then it is idle.
func Of(status string, items int, pending *int, read bool) string {
	if pending != nil && *pending > 0 {
		return proto.StatusBlocked
	}
	switch status {
	case "preparing", "queued", "starting", "running":
		return proto.StatusWorking
	case "waiting":
		if pending != nil {
			return proto.StatusWorking
		}
		return proto.StatusBlocked
	case "interrupted", "cancelled":
		return proto.StatusInterrupted
	case "completed", "failed", "rolled_back":
	default:
		if items <= 0 {
			return proto.StatusIdle
		}
	}
	if read {
		return proto.StatusIdle
	}
	return proto.StatusDone
}
