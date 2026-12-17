package schedule

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func goldenTaskPrompt(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("..", "testdata", "prompts", name+".golden")
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if got != string(want) {
		t.Errorf("%s differs from %s", name, path)
	}
}

func TestGoldenTaskPrompt(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai") // passed in: the output doesn't depend on the machine's zone
	due := time.Date(2026, 10, 31, 1, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name      string
		task      Task
		late      time.Duration
		manual    bool
		kb        bool
		continued bool
	}{
		{"once_late", Task{Title: "看 CI", Prompt: "看看 CI 跑完没有", Repeat: RepeatOnce}, 25 * time.Minute, false, true, false},
		{"once_untitled", Task{Prompt: "提醒我喝水", Repeat: RepeatOnce}, time.Minute, false, true, false},
		{"interval_late", Task{Prompt: "巡检各台电脑上的 Agent，有卡住的告诉我", Repeat: RepeatInterval, EveryMinutes: 120}, 3 * time.Hour, false, false, false},
		{"interval_manual", Task{Title: "巡检", Prompt: "巡检", Repeat: RepeatInterval, EveryMinutes: 30}, 3 * time.Hour, true, true, false},
		{"daily_kb", Task{Title: "早报", Prompt: "给我今天的早报", Repeat: RepeatDaily}, 2 * time.Hour, false, true, false},
		{"daily_nokb", Task{Title: "早报", Prompt: "给我今天的早报", Repeat: RepeatDaily}, 0, false, false, false},
		// Later runs in the task's own conversation: no knowledge-base hint or "don't reschedule" again.
		{"daily_continued", Task{Title: "早报", Prompt: "给我今天的早报", Repeat: RepeatDaily}, 0, false, true, true},
		{"interval_continued_late", Task{Title: "巡检", Prompt: "巡检", Repeat: RepeatInterval, EveryMinutes: 30}, 3 * time.Hour, false, true, true},
		// A task that pushes only what the run sends (#2396): the run is told so above its prompt.
		{"interval_push_asked", Task{Title: "新邮件", Prompt: "看看邮箱有没有新邮件，有就告诉我", Repeat: RepeatInterval, EveryMinutes: 5, Push: PushAsked}, 0, false, false, false},
		{"interval_inbox_worthy", Task{Title: "价格监控", Prompt: "看看我关注的商品有没有降价", Repeat: RepeatInterval, EveryMinutes: 30, Push: PushAsked, Inbox: InboxWorthy}, 0, false, false, false},
		{"daily_inbox_every", Task{Title: "早报", Prompt: "给我今天的早报", Repeat: RepeatDaily, Time: "09:00", Inbox: InboxEvery}, 0, false, false, false},
		{"daily_continued_push_asked", Task{Title: "日报", Prompt: "有要紧的事才告诉我", Repeat: RepeatDaily, Push: PushAsked}, 0, false, true, true},
		// A run that may end as nothing to report (#20495): told when, and for an asked task instead of "say a short line".
		{"interval_quiet", Task{Title: "看 CI", Prompt: "看看 main 的 CI，只在失败时告诉我", Repeat: RepeatInterval, EveryMinutes: 30, QuietOK: true}, 0, false, false, true},
		{"interval_push_asked_quiet", Task{Title: "新邮件", Prompt: "看看邮箱有没有新邮件，有就告诉我", Repeat: RepeatInterval, EveryMinutes: 5, Push: PushAsked, QuietOK: true}, 0, false, false, false},
		{"space_target_first", Task{Title: "整理资料", Prompt: "汇总来源", Repeat: RepeatDaily, Space: "notes", SpaceTargetWorkdir: "/state/tracks/notes/work/research"}, 0, false, false, false},
		{"space_target_continued", Task{Title: "整理资料", Prompt: "汇总来源", Repeat: RepeatDaily, Space: "notes", SpaceTargetWorkdir: "/state/tracks/notes/work/research"}, 0, false, false, true},
	} {
		goldenTaskPrompt(t, "task_prompt."+c.name, TaskPrompt(c.task, due, due.Add(c.late), loc, c.manual, c.kb, c.continued))
	}
}
