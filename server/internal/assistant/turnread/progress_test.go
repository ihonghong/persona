package turnread

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// What the progress card is drawn from (the lark module draws it): the open calls and their age, the counters, the
// subagents' tasks, each as noted from the items as they come (Record) and within its bounds.
func TestRunProgressViewsTheLiveNotes(t *testing.T) {
	t0 := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	use := func(id, name, in string, ts time.Time) proto.Item {
		return proto.Item{Kind: proto.KindToolUse, ToolUseID: id, ToolName: name, ToolInput: json.RawMessage(in), TS: ts}
	}
	res := func(id string) proto.Item { return proto.Item{Kind: proto.KindToolResult, ToolUseID: id} }
	p := &Progress{}
	for _, it := range []proto.Item{
		use("1", "Bash", `{"command":"a"}`, t0.Add(-time.Minute)), use("2", "Bash", `{"command":"b"}`, t0.Add(-time.Minute)),
		use("3", "Read", `{"file_path":"/x/c.go"}`, t0.Add(-5*time.Second)), res("2"), use("4", "Read", `{"file_path":"/x/c.go"}`, t0), res("4"),
		use("5", "Edit", `{"file_path":"/a.go"}`, t0), res("5"), use("6", "Task", `{"description":"查 *日志*","subagent_type":"Explore"}`, t0),
		use("7", "Agent", `{"description":"写测试"}`, t0), res("6"),
		use("8", "Bash", `{"command":"ls"}`, time.Time{}),
	} {
		p.Record("", it, t0)
	}
	v := p.Snapshot(t0)
	if v.Now != t0 || v.Calls != 8 || v.Read != 1 || v.Edited != 1 || v.SubsMore != 0 {
		t.Fatalf("view %+v", v)
	}
	if n := len(v.Open); n != 4 || v.Open[0].Step != "运行 `a`" || !v.Open[0].Since.Equal(t0.Add(-time.Minute)) || v.Open[1].Step != "读 `c.go`" ||
		!v.Open[1].Since.Equal(t0.Add(-5*time.Second)) || v.Open[3].Step != "运行 `ls`" || !v.Open[3].Since.Equal(t0) {
		t.Fatalf("open %+v", v.Open)
	}
	if len(v.Subs) != 2 || v.Subs[0] != (assistantwire.RunSubtask{Desc: "查 *日志*", Kind: "Explore", Done: true}) || v.Subs[1].Desc != "写测试" || v.Subs[1].Done {
		t.Fatalf("subs %+v", v.Subs)
	}
	if empty := (*Progress)(nil).Snapshot(t0); empty.Calls != 0 || len(empty.Open) != 0 || empty.Now != t0 {
		t.Fatalf("a run with no notes: %+v", empty)
	}
	for i := range 60 {
		p.Record("", proto.Item{Kind: proto.KindToolUse, ToolUseID: fmt.Sprint("t", i), ToolName: "Task", ToolInput: json.RawMessage(fmt.Sprintf(`{"description":"t%d"}`, i))}, t0)
	}
	if v := p.Snapshot(t0); len(v.Subs) != liveSubsMost || v.SubsMore != 12 || len(v.Open) != liveOpenMost || v.Subs[len(v.Subs)-1].Desc != "t59" {
		t.Fatalf("bounds: %d subs, %d more, %d open", len(v.Subs), v.SubsMore, len(v.Open))
	}
}
