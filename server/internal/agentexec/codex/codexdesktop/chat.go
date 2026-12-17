package codexdesktop

import "strings"

// ChatFacts are the already-resolved facts the desktop-chat eligibility
// decision needs. The node package reads the rollout origin, sidebar state and
// active state-DB row; this package only applies the classification. Fields
// are unexported; NewChatFacts constructs the bundle.
type ChatFacts struct {
	pathGone bool // the rollout path no longer exists

	goneFound bool // a state-DB thread row exists for the gone path
	goneSub   bool // that row's origin is a subagent

	exec      bool
	sub       bool
	parentSet bool

	persona      bool
	userChat     bool
	desktop      bool
	sharedStamp  bool // shared app-server stamped with the assistant client
	originVSCode bool // the rollout origin source is the string "vscode"

	listed bool // the sidebar lists the thread

	dbFound      bool // an active state-DB row corroborates the thread
	dbSub        bool
	dbExec       bool
	dbSource     string
	dbOriginator string
}

// NewChatFacts builds the classification facts.
func NewChatFacts(
	pathGone, goneFound, goneSub bool,
	exec, sub, parentSet bool,
	persona, userChat, desktop, sharedStamp, originVSCode, listed bool,
	dbFound, dbSub, dbExec bool, dbSource, dbOriginator string,
) ChatFacts {
	return ChatFacts{
		pathGone: pathGone, goneFound: goneFound, goneSub: goneSub,
		exec: exec, sub: sub, parentSet: parentSet,
		persona: persona, userChat: userChat, desktop: desktop, sharedStamp: sharedStamp, originVSCode: originVSCode, listed: listed,
		dbFound: dbFound, dbSub: dbSub, dbExec: dbExec, dbSource: dbSource, dbOriginator: dbOriginator,
	}
}

// Eligible reports whether a source is a user-facing Codex App chat rather
// than an exec/SDK run, subagent, guardian review or unattributed record.
func (f ChatFacts) Eligible() bool {
	if f.pathGone {
		// Its rollout is gone: only a sidebar-listed database thread, not a subagent.
		return f.goneFound && !f.goneSub
	}
	if f.exec || f.sub || f.parentSet {
		return false
	}
	if f.persona || f.userChat {
		return true
	}
	if (f.desktop || f.sharedStamp) && f.listed {
		return true
	}
	// An unarchived Desktop thread in state_<n>.sqlite (paginated, projectless)
	// can still have its rollout on disk without thread_source and without an
	// assignment. Corroborate it with the active state-DB row.
	if f.desktop && f.originVSCode {
		return f.dbFound && !f.dbSub && !f.dbExec && strings.TrimSpace(f.dbSource) == "vscode" &&
			(f.dbOriginator == "" || f.dbOriginator == "Codex Desktop" || f.dbOriginator == "codex_work_desktop")
	}
	return false
}
