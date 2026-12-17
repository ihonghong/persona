package prompts

import (
	"strings"
	"testing"
	"time"
)

func TestTaskSpaceTargetWorkdirRemainsInInjectedDetail(t *testing.T) {
	const target = "/state/tracks/notes/work/research"
	text := RenderTaskRun(TaskRun{
		Label: "整理资料", Prompt: "汇总来源", Due: time.Date(2026, 12, 17, 4, 0, 0, 0, time.UTC),
		SpaceTargetWorkdir: target,
	})
	injected := ParseInjected(text)
	if injected == nil || !strings.Contains(injected.Detail, target) || !strings.Contains(injected.Detail, "汇总来源") {
		t.Fatalf("injected prompt = %+v, want target %q and the task body", injected, target)
	}
}
