package channel

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestReadReceiptIsBoundToTheOriginalInput(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name, marker                                      string
		later, working, waiting, failed, expired, deliver bool
	}{
		{name: "idle", deliver: true},
		{name: "idle at deadline", expired: true, deliver: true},
		{name: "working at deadline", working: true, expired: true},
		{name: "waiting at deadline", waiting: true, expired: true},
		{name: "failed at deadline", failed: true, expired: true},
		{name: "superseded at deadline", later: true, expired: true},
		{name: "inconsistent at deadline", marker: "another", expired: true},
		{name: "late answer", marker: "ours", failed: true, deliver: true},
		{name: "next turn working", marker: "ours", later: true, working: true, deliver: true},
		{name: "waiting on someone else", marker: "ours", later: true, waiting: true, deliver: true},
		{name: "last read", marker: "ours", later: true, working: true, expired: true, deliver: true},
		{name: "still working", working: true},
		{name: "stale error without proof", failed: true},
		{name: "different marker", marker: "another"},
		{name: "later idle", later: true},
		{name: "partial at deadline", later: true, working: true, expired: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Run{MsgIDs: []string{"original"}, Probe: "same question", Started: now.Add(-16 * time.Minute), ReceiptPending: true, FollowContinuations: true, Base: 11, BaseHistory: "live"}
			if tc.expired {
				r.Started = now.Add(-RunMost - time.Second)
			}
			look := Look{Exists: true, Online: true, Working: tc.working, Waiting: tc.waiting, Failed: tc.failed, Background: 1, Now: now}
			src := &pagedSource{page: 1, history: "export", items: []proto.Item{
				{Seq: 1, Role: "user", Kind: proto.KindText, Text: r.Probe, ClientMsgID: "someone-else"},
				{Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "earlier private answer"},
				{Seq: 3, ID: "ours", Role: "user", Kind: proto.KindText, Text: r.Probe, ClientMsgID: "original"},
				{Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "our words"},
			}}
			if tc.marker != "" {
				src.items = append(src.items, proto.Item{Seq: 5, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{UserItemID: tc.marker, DurationMS: 150}})
			}
			if tc.later {
				src.items = append(src.items,
					proto.Item{Seq: 6, ID: "other", Role: "user", Kind: proto.KindText, ClientMsgID: "other", Text: r.Probe},
					proto.Item{Seq: 7, Role: "assistant", Kind: proto.KindText, Text: "private later answer"},
					proto.Item{Seq: 8, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{UserItemID: "other", DurationMS: 250}})
			}
			got, err := ReadReceipt(t.Context(), src, r, look, r.Check(look))
			if err != nil || !slices.Contains(src.after, 0) {
				t.Fatalf("expected history rescan: %v %v", src.after, err)
			}
			switch {
			case tc.deliver:
				if got == nil || got.Answer != "our words" || got.Held || got.End != EndDone {
					t.Fatalf("attributed reply: %+v", got)
				}
			case tc.expired:
				if got == nil || got.Note != i18n.T("", "assistant-channels_runs.not_delivered") || got.Answer != "" || got.End != EndGaveUp {
					t.Fatalf("unproven answer at deadline: %+v", got)
				}
			case got != nil:
				t.Fatalf("premature close: %+v", got)
			}
		})
	}
}

func TestReadReceiptMissingSourceAndStop(t *testing.T) {
	now := time.Now()
	look := Look{Now: now, Exists: true, Online: true}
	r := Run{MsgIDs: []string{"original"}, Probe: "same question", Started: now.Add(-16 * time.Minute), ReceiptPending: true}
	source := &pagedSource{page: 1, items: []proto.Item{
		{Seq: 1, Role: "user", Kind: proto.KindText, Text: r.Probe},
		{Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "unrelated"},
	}}
	if got, err := ReadReceipt(t.Context(), source, r, look, r.Check(look)); got != nil || err != nil {
		t.Fatalf("matched a repeated question: %+v %v", got, err)
	}
	source.items[0].ClientMsgID = "original"
	source.items[1] = proto.Item{Seq: 2, Role: "system", Kind: proto.KindNotice, Text: transcript.APIErrorPrefix + " service unavailable"}
	if got, err := ReadReceipt(t.Context(), source, r, look, r.Check(look)); err != nil || got == nil || got.End != EndError || got.Answer != "" {
		t.Fatalf("lost confirmed failure: %+v %v", got, err)
	}
	source.fail = errors.New("offline")
	if got, err := ReadReceipt(t.Context(), source, r, look, r.Check(look)); got != nil || err == nil {
		t.Fatalf("transient read failure closed watch: %+v %v", got, err)
	}
	look.Now = now.Add(RunMost)
	if got, err := ReadReceipt(t.Context(), source, r, look, r.Check(look)); got == nil || got.End != EndGaveUp || err == nil {
		t.Fatalf("unbounded wait at deadline: %+v %v", got, err)
	}
}

func TestReceiptApprovalRouting(t *testing.T) {
	live := Run{MachineID: "box", SessionID: "s", ReplyTo: "live"}
	watch := Run{MachineID: "box", SessionID: "s", ReplyTo: "old", ReceiptPending: true}
	for _, session := range []string{"s", ""} {
		if watch.Drives("box", session) || !live.Drives("box", session) || live.Drives("elsewhere", session) {
			t.Errorf("wrong approval route for session %q", session)
		}
	}
	if got := ApprovalReplyTo([]Run{live, watch}, "box", "s"); got != "live" {
		t.Errorf("approval reply to %q", got)
	}
	for _, runs := range [][]Run{{watch}, {live, watch}} {
		if got := ApprovalReplyTo(runs, "box", ""); got != "" {
			t.Errorf("sessionless approval used reply %q", got)
		}
	}
	if got := ApprovalReplyTo([]Run{watch}, "box", "s"); got != "" {
		t.Errorf("subscription inherited old reply %q", got)
	}
}

func TestReceiptOnlyOwnsItsOriginalTurn(t *testing.T) {
	watch := Run{MachineID: "box", SessionID: "s", MsgIDs: []string{"request"}, ReceiptPending: true}
	items := []proto.Item{
		{Seq: 1, ID: "u", Role: "user", Kind: proto.KindText, Text: "same question", ClientMsgID: "request"},
		{Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "original answer"},
		{Seq: 3, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{UserItemID: "u", DurationMS: 180}},
		{Seq: 4, Role: "user", Kind: proto.KindText, Text: "same question", ClientMsgID: "different"},
		{Seq: 5, Role: "assistant", Kind: proto.KindText, Text: "later answer"},
	}
	if !WatchedInput(items[:3], []Run{watch}, "box", "s") || WatchedInput(items, []Run{watch}, "box", "s") ||
		WatchedInput(items[:3], []Run{watch}, "other", "s") || WatchedInput(items[:3], []Run{watch}, "box", "other") {
		t.Fatal("pending receipt must match the current input and conversation")
	}
	now := time.Now()
	watch.Started = now.Add(-RunMost - time.Second)
	look := Look{Now: now, Exists: true, Online: true}
	for _, tc := range []struct {
		name    string
		items   []proto.Item
		earlier bool
		answer  string
	}{
		{"current", items[:3], false, "original answer"},
		{"bounded", items, true, "original answer"},
		{"not found", items[3:], true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ReadReceipt(t.Context(), &pagedSource{page: 1, items: tc.items}, watch, look, watch.Check(look))
			if err != nil || got == nil || got.ReceiptOnly != tc.earlier || got.Answer != tc.answer {
				t.Fatalf("wrong receipt ownership: %+v, %v", got, err)
			}
		})
	}
}

func TestReceiptDoesNotDriveTypingOrWaitingCounts(t *testing.T) {
	watch := &Run{Channel: "chat", ReceiptPending: true}
	live := &Run{Channel: "chat"}
	other := &Run{Channel: "another"}
	if n := ActiveAnswers([]*Run{watch, live, other}, "chat"); n != 1 {
		t.Fatalf("a passive status must not stop a live typing indicator: %d", n)
	}
	if n := ActiveAnswers([]*Run{watch, other}, "chat"); n != 0 {
		t.Fatalf("typing must stop with the last live answer: %d", n)
	}
}

func TestFoldedReceiptStopsAtAnUntaggedRequest(t *testing.T) {
	for _, kind := range []string{proto.KindText, proto.KindImage} {
		for _, marked := range []bool{false, true} {
			name := kind
			if marked {
				name += "/completed"
			}
			t.Run(name, func(t *testing.T) {
				now := time.Now()
				r := Run{MachineID: "machine", SessionID: "chat", MsgIDs: []string{"a", "b"}, ReceiptPending: true, Started: now.Add(-20 * time.Minute)}
				look := Look{Now: now, Exists: true, Online: true}
				items := []proto.Item{
					{ID: "a-user", Seq: 1, Role: "user", Kind: proto.KindText, Text: "one", ClientMsgID: "a"},
					{Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "first reply"},
					{ID: "b-user", Seq: 3, Role: "user", Kind: proto.KindText, Text: "two", ClientMsgID: "b"},
					{Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "second reply"},
				}
				if marked {
					items = append(items, proto.Item{Seq: 5, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{UserItemID: "b-user", DurationMS: 150}})
				}
				items = append(items,
					proto.Item{ID: "owner", Seq: 6, Role: "user", Kind: kind, Text: "another"},
					proto.Item{Seq: 7, Role: "assistant", Kind: proto.KindText, Text: "other app reply"},
					proto.Item{Seq: 8, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{UserItemID: "owner", DurationMS: 150}},
				)
				got, err := ReadReceipt(t.Context(), &pagedSource{page: 1, items: items}, r, look, r.Check(look))
				if err != nil {
					t.Fatal(err)
				}
				if !marked {
					if got != nil {
						t.Fatalf("used later evidence: %+v", got)
					}
				} else if got == nil || got.Answer != "first reply\n\nsecond reply" || !got.ReceiptOnly {
					t.Fatalf("wrong folded result: %+v", got)
				}
				if WatchedInput(items, []Run{r}, "machine", "chat") {
					t.Fatal("a watch masked the app turn")
				}
			})
		}
	}
}

func TestWatchedInputFollowsOnlyAnchoredContinuations(t *testing.T) {
	watch := Run{MachineID: "machine", SessionID: "chat", ReceiptPending: true, MsgIDs: []string{"a", "b"}}
	input := proto.Item{Seq: 1, ID: "open", Role: "user", Kind: proto.KindText, ClientMsgID: "b", Text: "check"}
	answer := proto.Item{Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "progress"}
	retry := proto.Item{Seq: 3, Role: "user", Kind: proto.KindText, Source: &proto.MessageSource{Kind: proto.SourceAutoContinue}, Text: "continue"}
	wake := proto.Item{Seq: 5, Role: "user", Kind: proto.KindText, ClientMsgID: "work-wake:next", Text: "wake"}
	own := proto.Item{Seq: 4, Role: "user", Kind: proto.KindText, Text: "ordinary app turn"}
	supervised := proto.Item{Seq: 4, Role: "user", Kind: proto.KindText, Text: "supervised", Source: &proto.MessageSource{Kind: proto.SourceSupervision}}
	for _, tc := range []struct {
		name  string
		items []proto.Item
		owned bool
	}{
		{"automatic", []proto.Item{input, answer, retry, answer}, true},
		{"wake", []proto.Item{input, answer, wake, answer}, true},
		{"chain", []proto.Item{input, answer, retry, answer, wake, answer}, true},
		{"ordinary", []proto.Item{input, answer, retry, own, answer}, false},
		{"other wake", []proto.Item{input, answer, own, answer, wake, answer}, false},
		{"supervisor", []proto.Item{input, answer, supervised, wake, answer}, false},
		{"unknown parent", []proto.Item{retry, answer, wake, answer}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := WatchedInput(tc.items, []Run{watch}, "machine", "chat"); got != tc.owned {
				t.Fatalf("owned=%v, want %v", got, tc.owned)
			}
		})
	}
}

func TestWatchRequiresTheSameTailBeyondAWakePage(t *testing.T) {
	original := proto.Item{ID: "request", Role: "user", Seq: 1, Kind: proto.KindText, Text: "run", ClientMsgID: "id"}
	wake := proto.Item{ID: "wake", Role: "user", Seq: 3, Kind: proto.KindText, Text: "continue", ClientMsgID: "work-wake:2"}
	answer := proto.Item{ID: "answer", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "late"}
	page := []proto.Item{wake, answer}
	watch := Run{MachineID: "box", SessionID: "task", MsgIDs: []string{"id"}, ReceiptPending: true}
	for _, tc := range []string{"match", "changed history", "different input", "newer reply", "not pending", "unreadable", "different machine", "different session", "visible anchor"} {
		t.Run(tc, func(t *testing.T) {
			run := watch
			src := &pagedSource{page: 1, items: []proto.Item{original, wake, answer}}
			shown := page
			switch tc {
			case "changed history":
				src.items[2].ID = "renumbered"
			case "different input":
				src.items = []proto.Item{original, {ID: "new", Seq: 2, Role: "user", Kind: proto.KindText, Text: "different"}, wake, answer}
			case "newer reply":
				src.items[2].Seq++
			case "not pending":
				run.ReceiptPending = false
			case "unreadable":
				src.fail = errors.New("temporary")
			case "different machine":
				run.MachineID = "elsewhere"
			case "different session":
				run.SessionID = "another"
			case "visible anchor":
				shown = src.items
			}
			got := WatchedMirror(t.Context(), src, shown, []Run{run}, "box", "task")
			if got != (tc == "match" || tc == "visible anchor") {
				t.Fatalf("watched=%v", got)
			}
			switch tc {
			case "visible anchor", "not pending", "different machine", "different session":
				if len(src.after) > 0 {
					t.Errorf("unnecessary transcript reads: %v", src.after)
				}
			}
		})
	}
}

func TestRecalledReceiptDoesNotRefreshTheAnsweredMarker(t *testing.T) {
	r := Run{ReceiptPending: true}
	if r.MarksAnswered(&Result{Quiet: true, End: EndRecalled}) || r.MarksAnswered(&Result{ReceiptOnly: true, End: EndDone}) ||
		!r.MarksAnswered(&Result{End: EndDone, Answer: "current result"}) {
		t.Fatal("passive receipt accounted for the wrong turn")
	}
	r.ReceiptPending = false
	if !r.MarksAnswered(&Result{End: EndRecalled}) || r.MarksAnswered(&Result{End: EndUnrelated}) {
		t.Fatal("active run lost its normal completion rules")
	}
}
