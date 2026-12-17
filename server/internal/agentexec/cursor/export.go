package cursor

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/agentjson"
	"github.com/nwverse/persona/server/internal/proto"
)

type (
	ACPBridge   = cursorACPBridge
	Chat        = cursorChat
	Snapshot    = cursorSnapshot
	PaneReport  = cursorPaneReport
	Launch      = cursorLaunch
	Guess       = cursorGuess
	ProcProbe   = cursorProcProbe
	Tail        = cursorTail
	TitleEntry  = cursorTitleEntry
	ItemsParams = cursorItemsParams
)

var ACPPermissionModes = cursorACPPermissionModes
var WatchEvery = cursorWatchEvery

const (
	ACPRuntimeID   = cursorACPRuntimeID
	ApprovalPrefix = cursorApprovalPrefix
	Label          = cursorLabel
	RecentDays     = cursorRecentDays
	RecentMax      = cursorRecentMax
	SnapshotsMax   = cursorSnapshotsMax
	IDPrefix       = cursorIDPrefix
)

func HooksState(path string, want map[string]json.RawMessage) (string, error) {
	return cursorHooksState(path, want)
}
func EditHooks(path string, want map[string]json.RawMessage) (bool, error) {
	return editCursorHooks(path, want)
}
func HooksWanted(bin, dir, home string) map[string]json.RawMessage {
	return cursorHooksWanted(bin, dir, home)
}

func Root(home string) string { return cursorRoot(home) }

func Scan(root string, titles map[string]TitleEntry) ([]Chat, map[string]TitleEntry) {
	return scanCursor(root, titles)
}
func ReadSnapshot(id, path string, prev *Snapshot) (*Snapshot, error) {
	return readCursorSnapshot(id, path, prev)
}
func ItemsOf(s *Snapshot, raw json.RawMessage) agentjson.Object { return cursorItemsOf(s, raw) }
func Row(ch Chat) proto.Session                                 { return cursorRow(ch) }

func (s *Snapshot) Items() []proto.Item { return s.items }
func (s *Snapshot) ToSeq() int          { return s.toSeq }
func (s *Snapshot) History() string     { return s.history }

func (b *ACPBridge) SetNodeInfo(f func() (bin, dir string)) { b.nodeInfo = f }
func (b *ACPBridge) SetDefaultMode(m string)                { b.setDefaultMode(m) }
func (b *ACPBridge) InstanceID() string                     { return b.instance }
func (b *ACPBridge) RunContext(ctx context.Context, version string) error {
	return b.run(ctx, version)
}

func (l Launch) Cwd() string   { return l.cwd }
func (l Launch) At() time.Time { return l.at }
func NewLaunch(cwd string, at time.Time) Launch {
	return cursorLaunch{cwd: cwd, at: at}
}

func (r PaneReport) Conversation() string { return r.conversation }
func (r PaneReport) Path() string         { return r.path }
func (r PaneReport) Event() string        { return r.event }
func (r PaneReport) At() time.Time        { return r.at }
func (r PaneReport) TurnAt() time.Time    { return r.turnAt }
func (r PaneReport) Command() string      { return r.command }
func (r PaneReport) CommandAt() time.Time { return r.commandAt }
func NewPaneReport(conversation string) PaneReport {
	return cursorPaneReport{conversation: conversation}
}
func (r *PaneReport) SetConversation(v string) { r.conversation = v }
func (r *PaneReport) SetPath(v string)         { r.path = v }
func (r *PaneReport) SetEvent(v string)        { r.event = v }
func (r *PaneReport) SetAt(v time.Time)        { r.at = v }
func (r *PaneReport) SetTurnAt(v time.Time)    { r.turnAt = v }
func (r *PaneReport) SetCommand(v string)      { r.command = v }
func (r *PaneReport) SetCommandAt(v time.Time) { r.commandAt = v }

func (g Guess) Native() string     { return g.native }
func (g Guess) Checked() time.Time { return g.checked }

func (p ProcProbe) PID() int           { return p.pid }
func (p ProcProbe) Native() string     { return p.native }
func (p ProcProbe) Checked() time.Time { return p.checked }
func NewProcProbe(pid int, native string, checked time.Time) ProcProbe {
	return cursorProcProbe{pid: pid, native: native, checked: checked}
}

func (t Tail) Size() int64      { return t.size }
func (t Tail) Mtime() time.Time { return t.mtime }
func (t Tail) Ended() bool      { return t.ended }

func NewTail(size int64, mtime time.Time, ended bool) Tail {
	return cursorTail{size: size, mtime: mtime, ended: ended}
}

func (s *Snapshot) Size() int64      { return s.size }
func (s *Snapshot) Mtime() time.Time { return s.mtime }
func NewGuess(native string, checked time.Time) Guess {
	return cursorGuess{native: native, checked: checked}
}
