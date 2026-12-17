package gates

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestUntouchedDispatchItemsToolResultImages(t *testing.T) {
	prompt := "Investigate the failing screenshot."
	dispatch := proto.Item{ID: "u1", Role: "user", Kind: proto.KindText, ClientMsgID: "in-1", Text: prompt + "\n\nTask instructions."}

	t.Run("allows user-role tool-result image from Read call", func(t *testing.T) {
		items := []proto.Item{
			dispatch,
			{ID: "t1", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Read", ToolUseID: "read-1"},
			{ID: "r1", Role: "user", Kind: proto.KindToolResult, ToolUseID: "read-1", Text: "image loaded"},
			{ID: "img1", Role: "user", Kind: proto.KindImage, ToolUseID: "read-1"},
		}
		if !UntouchedDispatchItems(items, prompt, "in-1", nil) {
			t.Fatal("UntouchedDispatchItems rejected a Read tool-result image (role=user)")
		}
	})

	t.Run("allows assistant-role tool-result image from Read call", func(t *testing.T) {
		items := []proto.Item{
			dispatch,
			{ID: "t1", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Read", ToolUseID: "call_1_0"},
			{ID: "r1", Role: "user", Kind: proto.KindToolResult, ToolUseID: "call_1_0", Text: "image loaded"},
			{ID: "img1", Role: "assistant", Kind: proto.KindImage, ToolUseID: "call_1_0"},
		}
		if !UntouchedDispatchItems(items, prompt, "in-1", nil) {
			t.Fatal("UntouchedDispatchItems rejected a Read tool-result image (role=assistant)")
		}
	})

	t.Run("rejects tool-result image for unknown or non-read tool", func(t *testing.T) {
		for _, role := range []string{"user", "assistant"} {
			items := []proto.Item{
				dispatch,
				{ID: "t1", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Read", ToolUseID: "read-1"},
				{ID: "img1", Role: role, Kind: proto.KindImage, ToolUseID: "other-tool"},
			}
			if UntouchedDispatchItems(items, prompt, "in-1", nil) {
				t.Fatalf("UntouchedDispatchItems accepted unmapped tool-result image (role=%s)", role)
			}
		}
	})

	t.Run("rejects standalone user or assistant images without ToolUseID", func(t *testing.T) {
		for _, role := range []string{"user", "assistant"} {
			items := []proto.Item{
				dispatch,
				{ID: "img1", Role: role, Kind: proto.KindImage},
			}
			if UntouchedDispatchItems(items, prompt, "in-1", nil) {
				t.Fatalf("UntouchedDispatchItems accepted standalone %s image", role)
			}
		}
	})

	t.Run("rejects narration carrying delivered task file paths", func(t *testing.T) {
		items := []proto.Item{
			dispatch,
			{ID: "a1", Role: "assistant", Kind: proto.KindText, Narration: true, Text: "file: /tmp/out.txt"},
		}
		if UntouchedDispatchItems(items, prompt, "in-1", func(s string) bool { return s != "" }) {
			t.Fatal("UntouchedDispatchItems accepted narration with task file paths")
		}
	})
}
