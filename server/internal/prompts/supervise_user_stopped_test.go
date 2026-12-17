package prompts

import (
	"strings"
	"testing"
)

func TestUserStoppedSupervisionAndNoticeDoNotBlameModelService(t *testing.T) {
	blamePhrases := []string{"被模型服务出错打断了", "模型服务回的错", "model service cut its turn off", "model service error"}

	sup := RenderSupervise(Supervise{
		Entries: []SuperviseEntry{{
			ID:          "todo_1",
			Title:       "Fix bug",
			Kind:        "interrupted",
			UserStopped: true,
			Machine:     "Box",
			Session:     "01a27900",
		}},
	})
	if !strings.Contains(sup, "stopped in the agent") {
		t.Fatalf("RenderSupervise missing user_stopped wording:\n%s", sup)
	}
	for _, p := range blamePhrases {
		if strings.Contains(sup, p) {
			t.Fatalf("RenderSupervise blamed model service (%q):\n%s", p, sup)
		}
	}

	worker := RenderWorkerSupervise([]SuperviseEntry{{
		ID:          "todo_1",
		Title:       "Fix bug",
		Kind:        "interrupted",
		UserStopped: true,
		Machine:     "Box",
	}})
	if !strings.Contains(worker, "stopped in the agent") {
		t.Fatalf("RenderWorkerSupervise missing user_stopped wording:\n%s", worker)
	}
	for _, p := range blamePhrases {
		if strings.Contains(worker, p) {
			t.Fatalf("RenderWorkerSupervise blamed model service (%q):\n%s", p, worker)
		}
	}

	notice := RenderTaskNotice(TaskNotice{
		Title:   "Fix bug",
		Machine: "Box",
		State:   "user_stopped",
	})
	if !strings.Contains(notice, "stopped in the agent") {
		t.Fatalf("RenderTaskNotice missing user_stopped wording:\n%s", notice)
	}
	for _, p := range blamePhrases {
		if strings.Contains(notice, p) {
			t.Fatalf("RenderTaskNotice blamed model service (%q):\n%s", p, notice)
		}
	}
	if in := ParseInjected(notice); in == nil || in.State != "interrupted" {
		t.Fatalf("ParseInjected(user_stopped TaskNotice) = %+v, want non-nil interrupted notice", in)
	}
}
