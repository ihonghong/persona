package schedule

import "testing"

func TestFinishTaskStateChecksSessionAndRevision(t *testing.T) {
	c, _, _ := newTransientHarness(t, "test", t.Context())
	task := Task{ID: "test", Repeat: RepeatInterval, LastSessionID: "scheduled"}
	c.sched.Tasks = []Task{task}
	stage := func(machine, session, text string) {
		task.StateRunKey = c.OpenTaskStateDraft()
		c.sched.Mu.Lock()
		c.sched.StateDrafts[task.StateRunKey] = TaskStateDraft{Machine: machine, Session: session, Text: text}
		c.sched.Mu.Unlock()
	}
	current := func() *TaskStateNote {
		c.sched.Mu.Lock()
		defer c.sched.Mu.Unlock()
		return c.sched.Tasks[0].StateNote
	}
	run := ScheduleRun{MachineID: "mac", SessionID: "scheduled"}
	stage("mac", "another", "wrong session")
	if err := c.FinishTaskState(t.Context(), task, run); err == nil {
		t.Fatal("another conversation's draft was accepted")
	}
	if note := current(); note != nil {
		t.Fatal("another conversation changed the task state")
	}
	stage("mac", "scheduled", "last issue #12")
	if err := c.FinishTaskState(t.Context(), task, run); err != nil {
		t.Fatalf("current draft did not commit: %v", err)
	}
	if note := current(); note == nil || note.Text != "last issue #12" || note.Revision != 1 {
		t.Fatalf("missing state: %+v", note)
	}
	stage("mac", "scheduled", "stale update")
	if err := c.FinishTaskState(t.Context(), task, run); err == nil {
		t.Fatal("stale run revision was accepted")
	}
	if note := current(); note.Text != "last issue #12" || note.Revision != 1 {
		t.Fatalf("stale run overwrote state: %+v", note)
	}
}
