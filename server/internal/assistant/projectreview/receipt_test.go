package projectreview

import (
	"context"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	testModel      = "gpt-6.2-sol"
	testStopNotice = "Interrupted by user"
)

func TestScanReceiptToolResultsAndSharedSeq(t *testing.T) {
	ctx := context.Background()
	delivery := NewDelivery("rev-1", 1, 0, false, false)
	noItem := func(context.Context, string) (proto.Item, error) {
		return proto.Item{}, fmt.Errorf("unexpected fetchItem call")
	}

	t.Run("tool results and tool-result images stay inside open review turn", func(t *testing.T) {
		items := []proto.Item{
			{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, ClientMsgID: "rev-1"},
			{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindThinking, Text: "checking project state"},
			{ID: "a1#1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "Read"},
			{ID: "tr1#0", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: "file contents"},
			{ID: "tr1#1", Seq: 3, Role: "user", Kind: proto.KindImage, ToolUseID: "t1"},
		}
		fetch := func(context.Context, int) ([]proto.Item, bool, error) { return items, false, nil }

		scan, err := ScanReceipt(ctx, delivery, testModel, testStopNotice, fetch, noItem)
		if err != nil {
			t.Fatalf("ScanReceipt while running: %v", err)
		}
		if !scan.Seen() || scan.Closed() || scan.Outcome() != "" {
			t.Fatalf("running turn with tool results = %+v, want seen=true closed=false outcome=\"\"", scan)
		}

		items = append(items,
			proto.Item{ID: "a2#0", Seq: 4, Role: "assistant", Kind: proto.KindThinking, Text: "ready to emit receipt"},
			proto.Item{ID: "a2#1", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "All checked.\nPROJECT_REVIEW_RECEIPT rev-1 no_change", Model: testModel},
			proto.Item{ID: "td1#0", Seq: 5, Kind: "turn_duration"},
		)
		scan, err = ScanReceipt(ctx, delivery, testModel, testStopNotice, fetch, noItem)
		if err != nil {
			t.Fatalf("ScanReceipt after completion: %v", err)
		}
		if !scan.Seen() || !scan.Closed() || scan.ClosedAt() != 5 || scan.Outcome() != "no_change" {
			t.Fatalf("completed turn with tool results and shared seq = %+v, want seen=true closed=true closedAt=5 outcome=no_change", scan)
		}
	})

	t.Run("same-seq receipt and turn_duration are both observed", func(t *testing.T) {
		items := []proto.Item{
			{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, ClientMsgID: "rev-1"},
			{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "PROJECT_REVIEW_RECEIPT rev-1 facts_recorded", Model: testModel},
			{ID: "a1#1", Seq: 2, Kind: "turn_duration"},
		}
		fetch := func(context.Context, int) ([]proto.Item, bool, error) { return items, false, nil }

		scan, err := ScanReceipt(ctx, delivery, testModel, testStopNotice, fetch, noItem)
		if err != nil {
			t.Fatalf("ScanReceipt: %v", err)
		}
		if !scan.Seen() || !scan.Closed() || scan.ClosedAt() != 2 || scan.Outcome() != "facts_recorded" {
			t.Fatalf("same-seq receipt + turn_duration = %+v, want seen=true closed=true closedAt=2 outcome=facts_recorded", scan)
		}
	})

	t.Run("real user text or photo still closes review turn without receipt", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			next proto.Item
		}{
			{name: "user text", next: proto.Item{ID: "u2#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "stop and check this"}},
			{name: "user photo", next: proto.Item{ID: "u2#0", Seq: 3, Role: "user", Kind: proto.KindImage}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				items := []proto.Item{
					{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, ClientMsgID: "rev-1"},
					{ID: "tr1#0", Seq: 2, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: "ok"},
					tc.next,
					{ID: "a2#0", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "PROJECT_REVIEW_RECEIPT rev-1 no_change", Model: testModel},
					{ID: "td#0", Seq: 5, Kind: "turn_duration"},
				}
				fetch := func(context.Context, int) ([]proto.Item, bool, error) { return items, false, nil }

				scan, err := ScanReceipt(ctx, delivery, testModel, testStopNotice, fetch, noItem)
				if err != nil {
					t.Fatalf("ScanReceipt: %v", err)
				}
				if !scan.Seen() || !scan.Closed() || scan.ClosedAt() != 3 || scan.Outcome() != "" {
					t.Fatalf("interrupted turn = %+v, want seen=true closed=true closedAt=3 outcome=\"\"", scan)
				}
			})
		}
	})

	t.Run("multi-page scan skips duplicate seqs at page start and advances", func(t *testing.T) {
		calls := 0
		fetch := func(_ context.Context, afterSeq int) ([]proto.Item, bool, error) {
			calls++
			switch afterSeq {
			case 0:
				return []proto.Item{
					{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, ClientMsgID: "rev-1"},
					{ID: "tr1#0", Seq: 2, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: "ok"},
					{ID: "tr1#1", Seq: 2, Role: "user", Kind: proto.KindImage, ToolUseID: "t1"},
				}, true, nil
			case 2:
				return []proto.Item{
					{ID: "dup#0", Seq: 2, Role: "user", Kind: proto.KindText, Text: "stale overlap"},
					{ID: "a2#0", Seq: 3, Role: "assistant", Kind: proto.KindThinking, Text: "done"},
					{ID: "a2#1", Seq: 3, Role: "assistant", Kind: proto.KindText, Text: "PROJECT_REVIEW_RECEIPT rev-1 no_change", Model: testModel},
					{ID: "td#0", Seq: 4, Kind: "turn_duration"},
				}, false, nil
			default:
				return nil, false, fmt.Errorf("unexpected after_seq %d", afterSeq)
			}
		}

		scan, err := ScanReceipt(ctx, delivery, testModel, testStopNotice, fetch, noItem)
		if err != nil {
			t.Fatalf("ScanReceipt paged: %v", err)
		}
		if calls != 2 || !scan.Seen() || !scan.Closed() || scan.ClosedAt() != 4 || scan.Outcome() != "no_change" {
			t.Fatalf("paged scan = %+v (calls=%d), want calls=2 seen=true closed=true closedAt=4 outcome=no_change", scan, calls)
		}
	})

	t.Run("stalled page returns error", func(t *testing.T) {
		fetch := func(context.Context, int) ([]proto.Item, bool, error) {
			return []proto.Item{{ID: "old#0", Seq: 0, Role: "user", Kind: proto.KindText}}, true, nil
		}
		if _, err := ScanReceipt(ctx, delivery, testModel, testStopNotice, fetch, noItem); err == nil {
			t.Fatal("expected stalled-page error, got nil")
		}
	})

	t.Run("clipped receipt reply fetches full item", func(t *testing.T) {
		items := []proto.Item{
			{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, ClientMsgID: "rev-1"},
			{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "truncated...", FullSize: 4096, Model: testModel},
			{ID: "td#0", Seq: 3, Kind: "turn_duration"},
		}
		fetch := func(context.Context, int) ([]proto.Item, bool, error) { return items, false, nil }
		fetchItem := func(_ context.Context, itemID string) (proto.Item, error) {
			if itemID != "a1#0" {
				return proto.Item{}, fmt.Errorf("unexpected itemID %q", itemID)
			}
			return proto.Item{ID: itemID, Text: "Full text.\nPROJECT_REVIEW_RECEIPT rev-1 needs_evidence", Model: testModel}, nil
		}

		scan, err := ScanReceipt(ctx, delivery, testModel, testStopNotice, fetch, fetchItem)
		if err != nil {
			t.Fatalf("ScanReceipt clipped: %v", err)
		}
		if !scan.Seen() || !scan.Closed() || scan.ClosedAt() != 3 || scan.Outcome() != "needs_evidence" {
			t.Fatalf("clipped scan = %+v, want seen=true closed=true closedAt=3 outcome=needs_evidence", scan)
		}
	})
}
