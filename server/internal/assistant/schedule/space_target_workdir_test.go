package schedule

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
)

type spaceCwdCheckHost struct {
	Host
	denied  bool
	err     error
	machine string
	space   string
	cwd     string
	checks  int
}

func (h *spaceCwdCheckHost) CrossSpaceDenied(context.Context, string, string) bool { return h.denied }

func (h *spaceCwdCheckHost) CheckSpaceTaskCwd(_ context.Context, machine, space, cwd string) error {
	h.checks++
	h.machine, h.space, h.cwd = machine, space, cwd
	return h.err
}

func TestCheckTaskExecutionSpaceLayers(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		name     string
		task     Task
		denied   bool
		checkErr error
		key      string
		checks   int
	}{
		{name: "no space", task: Task{Cwd: "/code"}, checks: 0},
		{name: "no target cwd", task: Task{Space: "notes"}, checks: 0},
		{name: "health", task: Task{Space: identity.SpaceHealth, Cwd: "/code"}, key: "assistant-schedule.execution_health_directory"},
		{name: "sensitive", task: Task{Space: "money", Cwd: "/code"}, denied: true, key: "assistant-schedule.execution_space_directory"},
		{name: "ordinary", task: Task{Space: "notes", Cwd: "/code"}, checks: 1},
		{name: "invalid target", task: Task{Space: "notes", Cwd: "/space/root"}, checkErr: errors.New("bad workdir"), checks: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &spaceCwdCheckHost{denied: tc.denied, err: tc.checkErr}
			c := &Component{host: h}
			err := c.checkTaskExecutionSpace(ctx, tc.task, "remote")
			if tc.key != "" {
				var msg *i18n.Message
				if !errors.As(err, &msg) || msg.Key != tc.key {
					t.Fatalf("error = %v, want %s", err, tc.key)
				}
			} else if !errors.Is(err, tc.checkErr) {
				t.Fatalf("error = %v, want %v", err, tc.checkErr)
			}
			if h.checks != tc.checks {
				t.Fatalf("CheckSpaceTaskCwd calls = %d, want %d", h.checks, tc.checks)
			}
			if tc.checks == 1 && (h.machine != "remote" || h.space != tc.task.Space || h.cwd != tc.task.Cwd) {
				t.Fatalf("check args = %q %q %q", h.machine, h.space, h.cwd)
			}
		})
	}
}

func TestSpaceTargetWorkdirPromptAndExecutionIdentity(t *testing.T) {
	due := time.Date(2026, 12, 17, 4, 0, 0, 0, time.UTC)
	const spaceDir = "/state/tracks/notes"
	const target = "/state/tracks/notes/work/research"
	task := Task{Title: "Research", Prompt: "Collect sources", Space: "notes", SpaceTargetWorkdir: target}
	for _, continued := range []bool{false, true} {
		prompt := TaskPrompt(task, due, due, time.UTC, false, false, continued)
		if !strings.Contains(prompt, target) || !strings.Contains(prompt, "工作目录") {
			t.Fatalf("continued=%v prompt lacks validated target: %s", continued, prompt)
		}
	}
	old := TaskExecution{Cwd: spaceDir, SpaceTargetWorkdir: target}
	changed := old
	changed.SpaceTargetWorkdir = target + "/other"
	if compatibleTaskExecution(old, changed) {
		t.Fatal("a changed Space target working directory stayed compatible with the old conversation")
	}
	params := TaskResumeParamsFor(Task{RunSessionID: "run"}, "continue", old, false)
	if params["cwd"] != spaceDir {
		t.Fatalf("resume cwd = %v, want the Space directory %s", params["cwd"], spaceDir)
	}
}
