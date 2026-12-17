package schedule

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
)

func TestGoldenDefaultRoutines(t *testing.T) {
	for _, r := range DefaultRoutines("") {
		goldenTaskPrompt(t, "routine."+r.ID, r.Prompt)
	}
}

// The facts a routine with facts is given, and the task prompt they sit in (above the routine's own prompt).
func TestGoldenBriefFacts(t *testing.T) {
	facts := prompts.RenderBriefFacts(prompts.BriefFacts{Card: true, Hours: 12, WaitingTotal: 2, DoneTotal: 3, FailedTotal: 3, AcceptTotal: 1,
		Waiting: []string{"1. 先发预发还是直接上线？ · 已等 1 小时 20 分 · 来自 Agent「登录修复」", "2. 需要你批准 · 已等 5 分钟 · 来自 Persona"},
		Done:    []string{"整理周报", "迁移旧日志", "补测试"},
		Failed: []prompts.BriefFailed{{Title: "修登录崩溃", Why: "machine offline"}, {Title: "巡检", Why: "API Error: 503", Run: true},
			{Title: "值守", Why: "Persona was down", Run: true, Skipped: true}},
		Accept:        []prompts.BriefAccept{{Line: "1. 请验收：改设置页 · 已等 2 小时 · 来自某个 Agent", Changed: "设置页多了一个开关"}},
		ProgressTotal: 2, Progress: []prompts.BriefProgress{{Title: "重构设置页", Stage: "develop"}, {Title: "整理文档"}}})
	goldenTaskPrompt(t, "routine_facts", facts)
	goldenTaskPrompt(t, "routine_facts.unknown", prompts.RenderBriefFacts(prompts.BriefFacts{Hours: 12, WaitingUnknown: true, AcceptTotal: 1,
		Accept: []prompts.BriefAccept{{Line: "1. 请验收：改设置页 · 已等 2 小时 · 来自某个 Agent"}}}))
	// Questions that can wait: only how many, whether or not a card lists the rest (never the rows).
	goldenTaskPrompt(t, "routine_facts.later", prompts.RenderBriefFacts(prompts.BriefFacts{Hours: 12, LaterTotal: 2}))
	loc, _ := time.LoadLocation("Asia/Shanghai")
	due := time.Date(2026, 10, 31, 1, 0, 0, 0, time.UTC)
	goldenTaskPrompt(t, "task_prompt.daily_facts", TaskPrompt(Task{Title: "早报", Prompt: prompts.RenderMorningRoutine(), Repeat: RepeatDaily, Facts: true, FactsText: facts},
		due, due, loc, false, false, false))
}

// The evening routine's facts with today's all-day recording (#4741, briefing_day.go): the coverage, each part's recap
// or state, the timeline's titles and the to-dos not confirmed, said to the model even when the card lists the rest;
// what the section's bound left out is counted.
func TestGoldenBriefFactsDay(t *testing.T) {
	goldenTaskPrompt(t, "routine_facts.day", prompts.RenderBriefFacts(prompts.BriefFacts{Card: true, Hours: 12, DoneTotal: 1, Done: []string{"整理周报"},
		Day: &prompts.BriefDay{Date: "2026-11-11", From: "08:02", To: "21:00", Transcribed: "20:58", GapReasonsLeft: 2, GapsLeft: 3, GapMinutesLeft: 7, PartsLeft: 1,
			Gaps: []prompts.BriefDayGap{{Reason: "interrupted", Count: 2, Minutes: 25, Ranges: []string{"10:20–10:35", "15:00–15:10"}},
				{Reason: "paused", Count: 7, Minutes: 95, Ranges: []string{"12:00–12:40", "18:10–18:30"}, More: true}, {Reason: "erased", Count: 1, Minutes: 10,
					Ranges: []string{"16:05–16:15"}}, {Reason: "watch_reboot", Count: 1, Minutes: 3, Ranges: []string{"19:00–19:03"}}},
			Parts: []prompts.BriefDayPart{{Part: 1, Made: "21:00", Upto: "20:58", Final: false, State: "pending", Summary: "上午主要在评审导出功能，下午和平台组吃饭时定了上传测试的事。"},
				{Part: 3, State: "none", Recorded: 12}},
			Timeline: []prompts.BriefDayEntry{{From: "09:00", To: "09:55", Meeting: true, Title: "导出功能评审"}, {From: "12:10", To: "12:50", Title: "和平台组吃午饭"},
				{From: "20:00", To: "20:30", Title: "整理明天的发布清单"}},
			Left:        4,
			Actions:     []prompts.BriefDayAction{{Who: "Bo", What: "看一下不稳定的上传测试"}, {What: "发周报"}},
			ActionsLeft: 1}}))
}
