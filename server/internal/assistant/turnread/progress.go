package turnread

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Progress collects the bounded tool and subtask history of one channel turn.
// Its zero value is ready to use. The caller serializes updates and snapshots.
type Progress struct {
	open         []openCall
	calls        int
	read, edited map[string]bool
	subs         []subtask
	subsMore     int // subtasks dropped from subs (it keeps the latest)
}

// openCall is a tool call with no result yet.
type openCall struct {
	id, step string
	since    time.Time
}

// subtask is a Task / Agent call of the turn.
type subtask struct {
	id, desc, kind string
	done           bool
}

// Bounds of progress notes: a turn of thousands of calls stays small.
const (
	liveOpenMost  = 50
	liveFilesMost = assistantwire.RunFilesMost
	liveSubsMost  = 50
)

// Record notes a new item for the progress card; now is when it was seen (for an item with no time).
func (p *Progress) Record(l i18n.Lang, it proto.Item, now time.Time) {
	switch it.Kind {
	case proto.KindToolUse:
		p.calls++
		since := it.TS
		if since.IsZero() {
			since = now
		}
		if it.ToolUseID != "" && !slices.ContainsFunc(p.open, func(o openCall) bool { return o.id == it.ToolUseID }) {
			p.open = append(p.open, openCall{id: it.ToolUseID, step: BotStep(l, it), since: since})
			if len(p.open) > liveOpenMost {
				p.open = p.open[len(p.open)-liveOpenMost:]
			}
		}
		var in struct {
			FilePath     string `json:"file_path"`
			NotebookPath string `json:"notebook_path"`
			Description  string `json:"description"`
			SubagentType string `json:"subagent_type"`
		}
		_ = json.Unmarshal(it.ToolInput, &in)
		file := in.FilePath
		if file == "" {
			file = in.NotebookPath
		}
		switch it.ToolName {
		case "Read":
			p.read = noteFile(p.read, file)
		case "Edit", "MultiEdit", "Write", "NotebookEdit":
			p.edited = noteFile(p.edited, file)
		case "Task", "Agent":
			p.subs = append(p.subs, subtask{id: it.ToolUseID, desc: textfmt.Clip(textfmt.OneLine(in.Description), 60), kind: textfmt.Clip(textfmt.OneLine(in.SubagentType), 30)})
			if len(p.subs) > liveSubsMost {
				p.subsMore += len(p.subs) - liveSubsMost
				p.subs = p.subs[len(p.subs)-liveSubsMost:]
			}
		}
	case proto.KindToolResult:
		p.open = slices.DeleteFunc(p.open, func(o openCall) bool { return o.id == it.ToolUseID })
		for i := range p.subs {
			if p.subs[i].id == it.ToolUseID {
				p.subs[i].done = true
			}
		}
	}
}

func noteFile(m map[string]bool, file string) map[string]bool {
	if file == "" || len(m) >= liveFilesMost {
		return m
	}
	if m == nil {
		m = map[string]bool{}
	}
	m[file] = true
	return m
}

// HasCalls distinguishes a turn that started running tools from a projected input.
func (p *Progress) HasCalls() bool { return p.calls != 0 }

// Snapshot is p's notes as the progress card shows them (a copy) at time now; p may be nil: a run with no live state.
func (p *Progress) Snapshot(now time.Time) assistantwire.RunProgress {
	v := assistantwire.RunProgress{Now: now}
	if p == nil {
		return v
	}
	for _, o := range p.open {
		v.Open = append(v.Open, assistantwire.RunOpenCall{Step: o.step, Since: o.since})
	}
	for _, st := range p.subs {
		v.Subs = append(v.Subs, assistantwire.RunSubtask{Desc: st.desc, Kind: st.kind, Done: st.done})
	}
	v.Calls, v.Read, v.Edited, v.SubsMore = p.calls, len(p.read), len(p.edited), p.subsMore
	return v
}
