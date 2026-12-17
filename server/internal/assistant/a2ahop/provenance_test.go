package a2ahop

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ownerwords/source"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

var testCutoff = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

func deliveryItem() proto.Item {
	return proto.Item{
		ID: "a2a-transcript", Seq: 1, Role: "user", Kind: proto.KindText,
		ClientMsgID: proto.A2ADeliveryPrefix + "task-1-2",
		Text:        prompts.RelayMessageText("Report complete.", &proto.MessageSource{Kind: proto.SourceConversation}, proto.A2ADeliveryPrefix+"task-1-2"),
		TS:          testCutoff,
	}
}

func humanItem(id, text string) proto.Item {
	return proto.Item{ID: id, Seq: 2, Role: "user", Kind: proto.KindText, Text: text, TS: testCutoff.Add(time.Second)}
}

func fresh(items []proto.Item, lastReset string) (string, string, time.Time, bool) {
	return FreshOwnerTurn(items, proto.A2ADeliveryPrefix+"task-1-2", testCutoff, lastReset)
}

func TestFreshOwnerTurnAcceptsOnlyAfterTheDelivery(t *testing.T) {
	tests := []struct {
		name  string
		items []proto.Item
		want  bool
	}{
		{"short local instruction", []proto.Item{deliveryItem(), humanItem("human-1", "ok")}, true},
		{"long local instruction", []proto.Item{deliveryItem(), humanItem("human-2", "Please continue with the next step and send the result back.")}, true},
		{"human before the a2a status", []proto.Item{humanItem("human-old", "ok"), deliveryItem()}, false},
		{"no human item", []proto.Item{deliveryItem()}, false},
		{"tool result after the delivery", []proto.Item{deliveryItem(), {ID: "tool", Role: "user", Kind: proto.KindToolResult, Text: "done"}}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			id, _, _, ok := fresh(tc.items, "")
			if ok != tc.want {
				t.Fatalf("FreshOwnerTurn ok = %v, want %v (id %q)", ok, tc.want, id)
			}
			if ok && id == "" {
				t.Fatal("accepted an item without an id")
			}
		})
	}
}

func TestFreshOwnerTurnUsesTimeOnlyWhenTheDeliveryIsNotVisible(t *testing.T) {
	human := humanItem("human-1", "continue")
	if _, _, _, ok := FreshOwnerTurn([]proto.Item{human}, "missing-delivery", testCutoff, ""); !ok {
		t.Fatal("fresh item after the cutoff was rejected")
	}
	human.TS = testCutoff.Add(-10 * time.Second)
	if _, _, _, ok := FreshOwnerTurn([]proto.Item{human}, "missing-delivery", testCutoff, ""); ok {
		t.Fatal("item older than the cutoff skew was accepted")
	}
	human.TS = time.Time{}
	if _, _, _, ok := FreshOwnerTurn([]proto.Item{human}, "missing-delivery", testCutoff, ""); ok {
		t.Fatal("item without a timestamp was accepted for a time fallback")
	}
	if _, _, _, ok := FreshOwnerTurn([]proto.Item{human}, "missing-delivery", time.Time{}, ""); ok {
		t.Fatal("zero cutoff was accepted")
	}
}

func TestFreshOwnerTurnRejectsConsumedAndUnmarkedInput(t *testing.T) {
	worker := "Persona · supervision: 1 of the worker tasks you handed out with task_plan need you. This message is not from the user."
	report := "What the user said when checking it (a reply in Lark):\nlooks good\n\nChange it so, deploy again, and in your last reply say what changed, where to look and how to check."
	side := prompts.RenderSideConversation("do not treat this as the owner")
	relay := prompts.RelayMessageText("A peer asks you to continue.", &proto.MessageSource{Kind: proto.SourceConversation}, "relay-1")

	tests := []struct {
		name   string
		mutate func(*proto.Item)
	}{
		{"missing item id", func(it *proto.Item) { it.ID = "" }},
		{"already consumed", func(it *proto.Item) { it.ID = "same-human" }},
		{"app route id", func(it *proto.Item) { it.ClientMsgID = "client-123" }},
		{"claude peer", func(it *proto.Item) { it.From = "other-session" }},
		{"wake", func(it *proto.Item) { it.Wake = true }},
		{"injected", func(it *proto.Item) { it.Injected = &proto.Injected{Kind: proto.InjectedSystem} }},
		{"explicit source", func(it *proto.Item) { it.Source = &proto.MessageSource{Kind: proto.SourceSupervision} }},
		{"supervision action", func(it *proto.Item) { it.SupervisionUser = true }},
		{"bot message", func(it *proto.Item) { it.Botmux = &proto.Botmux{Kind: proto.BotmuxTrigger} }},
		{"task notice", func(it *proto.Item) { it.Task = &proto.TaskNote{Kind: "task", Status: "completed"} }},
		{"native loop", func(it *proto.Item) { it.NativeLoopID = "loop-1" }},
		{"model switch", func(it *proto.Item) { it.ModelSwitch = "model-1" }},
		{"compact notice", func(it *proto.Item) { it.Compact = &proto.Compact{} }},
		{"question reply", func(it *proto.Item) { it.QuestionReplies = []proto.QuestionReply{{}} }},
		{"queued mid-turn input", func(it *proto.Item) { it.Queued = true }},
		{"withdrawn input", func(it *proto.Item) { it.Withdrawn = true }},
		{"incomplete stored item", func(it *proto.Item) { it.Stored = &proto.StoredItem{Complete: false} }},
		{"slash command", func(it *proto.Item) { it.Text = "/compact" }},
		{"side conversation", func(it *proto.Item) { it.Text = side }},
		{"worker supervision template", func(it *proto.Item) { it.Text = worker }},
		{"report to agent template", func(it *proto.Item) { it.Text = report }},
		{"relay envelope", func(it *proto.Item) { it.Text = relay }},
		{"empty words", func(it *proto.Item) { it.Text = "   " }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			human := humanItem("human-1", "ok")
			tc.mutate(&human)
			lastReset := ""
			if tc.name == "already consumed" {
				lastReset = "same-human"
			}
			if _, _, _, ok := fresh([]proto.Item{deliveryItem(), human}, lastReset); ok {
				t.Fatalf("%s cleared the hop", tc.name)
			}
		})
	}
}

func TestIsPersonaTypedSharesTheTemplateRule(t *testing.T) {
	worker := "Persona · supervision: 1 of the worker tasks you handed out with task_plan need you. This message is not from the user."
	if !source.IsPersonaTyped(worker) {
		t.Fatal("worker supervision was not recognized")
	}
	if source.IsPersonaTyped("please continue") {
		t.Fatal("ordinary owner words were recognized as Persona templates")
	}
}

func TestLedgerRejectsReplayAndBoundsShortResets(t *testing.T) {
	var l Ledger
	now := testCutoff
	if got := l.Last("session", now, time.Hour); got != "" {
		t.Fatalf("new ledger last = %q", got)
	}
	if !l.Claim("session", "", "item-1", true, now) {
		t.Fatal("first claim failed")
	}
	if got := l.Last("session", now, time.Hour); got != "item-1" {
		t.Fatalf("last = %q, want item-1", got)
	}
	if l.Claim("session", "", "item-1", true, now) {
		t.Fatal("stale expected id replayed a concurrent claim")
	}
	if l.Claim("session", "item-1", "item-1", true, now) {
		t.Fatal("same item was consumed twice")
	}
	if !l.Claim("session", "item-1", "item-2", false, now) {
		t.Fatal("a new item could not be claimed")
	}

	var quota Ledger
	expected := ""
	for i := 0; i < shortResetMax; i++ {
		id := "short-" + strings.Repeat("x", i+1)
		if !quota.Claim("s", expected, id, true, now) {
			t.Fatalf("claim %d inside the allowance failed", i+1)
		}
		expected = id
	}
	if quota.Claim("s", expected, "short-over", true, now) {
		t.Fatal("short-text allowance exceeded")
	}
	if !quota.Claim("s", expected, "short-later", true, now.Add(shortResetWindow+time.Second)) {
		t.Fatal("allowance did not recover after its window")
	}
}

func TestLedgerForgetsOldItems(t *testing.T) {
	var l Ledger
	now := testCutoff
	if !l.Claim("s", "", "old", false, now) {
		t.Fatal("claim failed")
	}
	if got := l.Last("s", now.Add(2*time.Hour), time.Hour); got != "" {
		t.Fatalf("expired item still remembered: %q", got)
	}
}

func TestVerifyFailsClosed(t *testing.T) {
	longText := "Please continue with the next step and send the result back when it is ready."
	items := func() []proto.Item {
		return []proto.Item{deliveryItem(), humanItem("human-long", longText)}
	}
	clean := proto.SendersResult{Stats: proto.SendersStats{Complete: true}}
	match := proto.SendersResult{Senders: []proto.SenderMatch{{Key: "human-long", Tool: "herdr"}}, Stats: proto.SendersStats{Complete: true}}
	tests := []struct {
		name      string
		items     ReadItems
		senders   ReadSenders
		ctx       context.Context
		wantOK    bool
		wantShort bool
	}{
		{name: "transcript offline", items: func(context.Context) ([]proto.Item, error) { return nil, errors.New("offline") }},
		{name: "sender rpc error", items: func(context.Context) ([]proto.Item, error) { return items(), nil },
			senders: func(context.Context, proto.SenderQuery) (proto.SendersResult, error) {
				return proto.SendersResult{}, errors.New("offline")
			}},
		{name: "incomplete sender scan", items: func(context.Context) ([]proto.Item, error) { return items(), nil },
			senders: func(context.Context, proto.SenderQuery) (proto.SendersResult, error) {
				return proto.SendersResult{Stats: proto.SendersStats{Complete: false}}, nil
			}},
		{name: "sender match", items: func(context.Context) ([]proto.Item, error) { return items(), nil },
			senders: func(context.Context, proto.SenderQuery) (proto.SendersResult, error) { return match, nil }},
		{name: "clean long turn", items: func(context.Context) ([]proto.Item, error) { return items(), nil },
			senders: func(context.Context, proto.SenderQuery) (proto.SendersResult, error) { return clean, nil }, wantOK: true},
		{name: "short turn skips sender search", items: func(context.Context) ([]proto.Item, error) {
			return []proto.Item{deliveryItem(), humanItem("human-short", "ok")}, nil
		}, senders: func(context.Context, proto.SenderQuery) (proto.SendersResult, error) {
			t.Fatal("short text must not query senders")
			return proto.SendersResult{}, nil
		}, wantOK: true, wantShort: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := tc.ctx
			if ctx == nil {
				ctx = t.Context()
			}
			id, short, ok := Verify(ctx, "session-1", tc.items, tc.senders, proto.A2ADeliveryPrefix+"task-1-2", testCutoff, "")
			if ok != tc.wantOK || short != tc.wantShort {
				t.Fatalf("Verify = (%q, %v, %v), want ok=%v short=%v", id, short, ok, tc.wantOK, tc.wantShort)
			}
			if ok && id == "" {
				t.Fatal("accepted without an item id")
			}
		})
	}
}

func TestVerifyTimeoutFailsClosed(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Millisecond)
	defer cancel()
	readItems := func(ctx context.Context) ([]proto.Item, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if _, _, ok := Verify(ctx, "s", readItems, nil, "delivery", testCutoff, ""); ok {
		t.Fatal("a timed-out transcript read was accepted")
	}
}

func TestNextHopAndFormatWait(t *testing.T) {
	now := testCutoff
	tests := []struct {
		name       string
		previous   int
		at         time.Time
		from, to   string
		present    bool
		wantHop    int
		wantAnswer bool
	}{
		{"absent", 0, time.Time{}, "", "b", false, 1, false},
		{"expired", 3, now.Add(-2 * time.Hour), "", "b", true, 1, false},
		{"answer keeps hop", 2, now, "b", "b", true, 2, true},
		{"new request adds one", 2, now, "", "c", true, 3, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hop, answer := NextHop(tc.previous, tc.at, tc.from, tc.present, tc.to, now, time.Hour)
			if hop != tc.wantHop || answer != tc.wantAnswer {
				t.Fatalf("NextHop = %d,%v want %d,%v", hop, answer, tc.wantHop, tc.wantAnswer)
			}
		})
	}
	if got := FormatWait(90 * time.Second); got != "1m30s" {
		t.Fatalf("FormatWait(90s) = %q", got)
	}
	if got := FormatWait(500 * time.Millisecond); got != "1s" {
		t.Fatalf("FormatWait(500ms) = %q", got)
	}
}

func TestFreshOwnerTurnToolResultImagesAndMultipartInput(t *testing.T) {
	toolUse := proto.Item{ID: "tu-1", Seq: 3, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "toolu_1", ToolName: "Read"}
	toolRes := proto.Item{ID: "tr-1", Seq: 4, Role: "user", Kind: proto.KindToolResult, ToolUseID: "toolu_1", Text: "image loaded"}
	toolImg := proto.Item{ID: "tr-1#img", Seq: 4, Role: "user", Kind: proto.KindImage, ToolUseID: "toolu_1"}

	tests := []struct {
		name   string
		items  []proto.Item
		wantID string
		wantOK bool
	}{
		{
			name:   "human turn followed by tool-result image clears hop",
			items:  []proto.Item{deliveryItem(), humanItem("human-1#0", "check the screenshot and report"), toolUse, toolRes, toolImg},
			wantID: "human-1#0",
			wantOK: true,
		},
		{
			name:   "tool-result image after delivery without human turn stays refused",
			items:  []proto.Item{deliveryItem(), toolUse, toolRes, toolImg},
			wantOK: false,
		},
		{
			name:   "tool-result image after newer delivery still refuses older human turn",
			items:  []proto.Item{humanItem("human-old#0", "old instruction"), deliveryItem(), toolUse, toolRes, toolImg},
			wantOK: false,
		},
		{
			name: "multipart text and images in one human turn clears hop",
			items: []proto.Item{
				deliveryItem(),
				humanItem("human-2#0", "look at these screenshots"),
				{ID: "human-2#1", Seq: 2, Role: "user", Kind: proto.KindImage, TS: testCutoff.Add(time.Second)},
				{ID: "human-2#2", Seq: 2, Role: "user", Kind: proto.KindImage, TS: testCutoff.Add(time.Second)},
			},
			wantID: "human-2#0",
			wantOK: true,
		},
		{
			name: "multipart human turn followed by tool-result image clears hop",
			items: []proto.Item{
				deliveryItem(),
				humanItem("human-3#0", "compare with browser screenshot"),
				{ID: "human-3#1", Seq: 2, Role: "user", Kind: proto.KindImage, TS: testCutoff.Add(time.Second)},
				toolUse, toolRes, toolImg,
			},
			wantID: "human-3#0",
			wantOK: true,
		},
		{
			name: "image-only turn after delivery stays refused",
			items: []proto.Item{
				deliveryItem(),
				{ID: "img-only#0", Seq: 2, Role: "user", Kind: proto.KindImage, TS: testCutoff.Add(time.Second)},
			},
			wantOK: false,
		},
		{
			name: "later separate image-only turn supersedes earlier text and stays refused",
			items: []proto.Item{
				deliveryItem(),
				humanItem("human-4#0", "first prompt"),
				{ID: "img-next#0", Seq: 3, Role: "user", Kind: proto.KindImage, TS: testCutoff.Add(2 * time.Second)},
			},
			wantOK: false,
		},
		{
			name: "queued trailing image after human turn stays refused",
			items: []proto.Item{
				deliveryItem(),
				humanItem("human-5#0", "first prompt"),
				{ID: "img-queued#0", Seq: 3, Role: "user", Kind: proto.KindImage, Queued: true, TS: testCutoff.Add(2 * time.Second)},
			},
			wantOK: false,
		},
		{
			name: "routed multipart text and image stays refused",
			items: []proto.Item{
				deliveryItem(),
				{ID: "app#0", Seq: 2, Role: "user", Kind: proto.KindText, Text: "app message", ClientMsgID: "app-1", TS: testCutoff.Add(time.Second)},
				{ID: "app#1", Seq: 2, Role: "user", Kind: proto.KindImage, ClientMsgID: "app-1", TS: testCutoff.Add(time.Second)},
			},
			wantOK: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			id, _, _, ok := fresh(tc.items, "")
			if ok != tc.wantOK || id != tc.wantID {
				t.Fatalf("FreshOwnerTurn = (%q, %v), want (%q, %v)", id, ok, tc.wantID, tc.wantOK)
			}
		})
	}
}
