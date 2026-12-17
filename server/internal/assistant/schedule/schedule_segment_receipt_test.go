package schedule

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestScheduledReceiptInLogicalHistory(t *testing.T) {
	first := logwire.Segment{ID: "first", Ordinal: 1}
	later := logwire.Segment{ID: "later", Ordinal: 2, Offset: 100}
	next := logwire.Segment{ID: "next", Ordinal: 3, Offset: 200}
	for _, source := range []string{"agy_turn_end", "claude_turn_duration", "codex_task_complete"} {
		t.Run(source, func(t *testing.T) {
			r, a := priorRunFixture(time.Now().UTC().Add(-time.Hour * 3))
			a[1].ID = "reply#0"
			d := a[2].TurnDuration
			d.Source = source
			switch source {
			case "agy_turn_end":
				d.ParentUUID = "reply"
				d.TurnID = ""
				a[2].ID = "reply#turn_duration"
				a[2].Seq, a[2].TS = a[1].Seq, a[1].TS
			case "claude_turn_duration":
				d.ParentUUID = "reply"
				d.TurnID, d.UserItemID = "", ""
			}
			project := func(seg logwire.Segment, i int) proto.Item {
				t.Helper()
				x, ok, err := logread.Project(seg, a[i], "mac", r.SessionID, "history")
				if err != nil || !ok {
					t.Fatalf("projection failed: %v", err)
				}
				return x
			}
			for _, seg := range []logwire.Segment{first, later} {
				t.Run(seg.ID, func(t *testing.T) {
					items := []proto.Item{project(seg, 0), project(seg, 1), project(seg, 2), project(next, 3)}
					got, current := receiptTurn(items, r)
					if current || len(got) != 3 || got[1].ID != seg.ItemID(a[1].ID) || got[2].TurnDuration.ParentUUID != d.ParentUUID {
						t.Fatal("lost or rewrote the completed turn in the projected history")
					}
					ctx := t.Context()
					c, h, _ := newTransientHarness(t, "job", ctx, proto.Session{SessionID: r.SessionID, Assistant: true, Status: proto.StatusWorking, State: proto.StateWorking})
					c.sched.Runs = []ScheduleRun{r}
					h.setItems(items...)
					c.ReconcileRun(ctx, r.MachineID, r.SessionID)
					if c.sched.Runs[0].Phase != assistantwire.ScheduleSucceeded || len(h.sendTimes) != 0 || len(h.pushList()) != 0 {
						t.Fatal("prior receipt failed or replayed work")
					}
				})
			}
			// Matching physical IDs are insufficient when an item is from a different segment.
			for _, tc := range []string{"input", "reply", "end", "unscoped reply", "unscoped end", "bad prefix", "wrong parent", "wrong input"} {
				t.Run(tc, func(t *testing.T) {
					items := []proto.Item{project(later, 0), project(later, 1), project(later, 2), project(next, 3)}
					close := *items[2].TurnDuration
					items[2].TurnDuration = &close
					switch tc {
					case "input":
						items[0] = project(first, 0)
					case "reply":
						items[1] = project(next, 1)
					case "end":
						items[2].ID = next.ItemID(a[2].ID)
					case "unscoped reply":
						items[1] = a[1]
					case "unscoped end":
						items[2].ID = a[2].ID
					case "bad prefix":
						items[1].ID = "segment::reply#0"
					case "wrong parent":
						close.ParentUUID = "other"
					case "wrong input":
						close.UserItemID = a[0].ID
					}
					if got, _ := receiptTurn(items, r); len(got) != 0 {
						t.Fatal("attributed a conflicting turn")
					}
				})
			}
		})
	}
}
