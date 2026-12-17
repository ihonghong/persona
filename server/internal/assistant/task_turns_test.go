//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

var oneEach = turnCounts{1, 1, 1}

// itemReadsCounted counts the session.items reads from here on.
func itemReadsCounted(f *fakeHub) *atomic.Int32 {
	var n atomic.Int32
	f.hookReads(receiptHooks{before: func(int) { n.Add(1) }})
	return &n
}

func TestTaskJudgmentReplayChecksSavedRun(t *testing.T) {
	for _, restartRun := range []bool{false, true} {
		t.Run(fmt.Sprintf("changed run=%t", restartRun), func(t *testing.T) {
			ctx := t.Context()
			database := taskRecoveryDatabase(t)
			s, _, todo := newSupervisedServiceOn(t, database)
			first, err := database.ReadTodoRun(ctx, todo.ID)
			if err != nil {
				t.Fatal(err)
			}
			row := turnRow(proto.StatusDone, 3, "The work is complete.")
			s.takeTurn(ctx, todo, row, nil, turnClose{}, false, todo.CreatedAt, turnDone)
			s.turnJudged(ctx, todo.ID, taskDoneCheck{run: &first, Verdict: verdictDone, Reason: "The work is complete."}, nil, "")
			if restartRun {
				if _, err := database.QueueTodoRun(ctx, todo.ID, true, &first); err != nil {
					t.Fatal(err)
				}
			}
			again, hub := restartedOn(t, database)
			hub.setSessions(row.MachineID, row)
			if err := again.ensureTodosLoaded(ctx); err != nil {
				t.Fatal(err)
			}
			saved, ok := again.turnOf(ctx, todo.ID)
			if !ok || saved.Judged == nil || saved.Judged.Run == nil || *saved.Judged.Run != first {
				t.Fatalf("judgment lost its run across restart: %+v", saved.Judged)
			}
			again.turnAgain(ctx, todoNow(again, todo.ID), saved, row, row.LastText, row.UpdatedAt, saved.Judged.At.Add(time.Millisecond), true)
			if got := todoNow(again, todo.ID); (got.Check == nil) != restartRun {
				t.Fatalf("restored check = %+v after changed run=%t", got.Check, restartRun)
			}
		})
	}
}

// A supervised task whose agent's turn opens and completes while its node never lists it as working (a Codex
// inventory that says idle, done or unknown throughout, #5718) still gets its receipt, its judgment and the
// supervision message, once each: the sweep finds the turn the runtime closed.
func TestCompletionWithoutWorking(t *testing.T) {
	for _, status := range []string{proto.StatusIdle, proto.StatusDone, proto.StatusUnknown} {
		runTurnBubble(t, status, func(t *testing.T, s *Service, f *fakeHub, todo Todo) {
			ctx := context.Background()
			nodeListed(s, f, turnRow(status, 1, ""))
			// The turn opens: the transcript grows, the status does not say so.
			f.setItems(turnPage("turn-1", "", false)...)
			nodeListed(s, f, turnRow(status, 2, ""))
			s.superviseWatch(ctx, time.Now())
			stillTurns(t, "while the turn is open", turnCounts{}, s, todo.ID, f)
			// The runtime closes it.
			f.setItems(turnPage("turn-1", "修好了，PR https://github.com/o/r/pull/901 已合并", true)...)
			row := turnRow(status, 3, "修好了，PR https://github.com/o/r/pull/901 已合并")
			nodeListed(s, f, row)
			s.superviseWatch(ctx, time.Now())
			wantTurns(t, "the turn completed with no working seen", oneEach, s, todo.ID, f)
			if now := todoNow(s, todo.ID); now.DoneAt != nil || now.Supervision.State != reviewPending {
				t.Fatalf("not waiting for review: %+v %+v", now, now.Supervision)
			}
			// The same list and later sweeps are no second completion.
			for range 3 {
				nodeListed(s, f, row)
				s.superviseWatch(ctx, time.Now())
			}
			stillTurns(t, "after later sweeps", oneEach, s, todo.ID, f)
		})
	}
}

// The usual path (working, then stopped) and the sweep both see the same completed turn: whichever comes first
// handles it, and the other adds nothing.
func TestCompletionSeenByBothTriggers(t *testing.T) {
	for _, first := range []string{"the list's edge", "the sweep"} {
		runTurnBubble(t, first, func(t *testing.T, s *Service, f *fakeHub, todo Todo) {
			ctx := context.Background()
			nodeListed(s, f, turnRow(proto.StatusIdle, 1, ""))
			s.superviseWatch(ctx, time.Now()) // the manager's sweep has run: the turns' ledger is kept from here on
			f.setItems(turnPage("turn-1", "", false)...)
			before := workMark(s, todo.ID)
			nodeListed(s, f, turnRow(proto.StatusWorking, 2, ""))
			startTaken(t, s, todo.ID, before) // a list's start is taken after setSessions returns; the turn ends after that
			f.setItems(turnPage("turn-1", "修好了", true)...)
			done := turnRow(proto.StatusDone, 3, "修好了")
			if first == "the sweep" {
				f.setSessions("box", done) // the node lists it stopped; that list has not reached the manager yet
				s.superviseWatch(ctx, time.Now())
				wantTurns(t, "the sweep", oneEach, s, todo.ID, f)
				s.setSessions("box", []proto.Session{done}) // and now it has: working → done
			} else {
				nodeListed(s, f, done)
				wantTurns(t, "the list's edge", oneEach, s, todo.ID, f)
				s.superviseWatch(ctx, time.Now())
			}
			s.superviseWatch(ctx, time.Now())
			stillTurns(t, "after both", oneEach, s, todo.ID, f)
			if now := todoNow(s, todo.ID); now.DoneAt != nil || now.Supervision.State != reviewPending || now.Check == nil || now.Check.Verdict != verdictDone {
				t.Fatalf("not waiting for review with its check: %+v %+v %+v", now, now.Supervision, now.Check)
			}
		})
	}
}

// A completion told again changes nothing: the hub's turn end twice, the settled look again, the same list again, and
// a stale working row that comes after the turn's end and goes back to done (reordered lists). The task still waits
// for the one review, with the judgment on it.
func TestCompletionDuplicateEvents(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	ctx := context.Background()
	ref := SessionRef{MachineID: "box", SessionID: "s1"}
	nodeListed(s, f, turnRow(proto.StatusIdle, 1, ""))
	nodeListed(s, f, turnRow(proto.StatusWorking, 2, ""))
	f.setItems(turnPage("turn-1", "修好了", true)...)
	done := turnRow(proto.StatusDone, 3, "修好了")
	nodeListed(s, f, done)
	wantTurns(t, "the turn", oneEach, s, todo.ID, f)

	s.TurnEnded(ctx, ref)
	s.TurnEnded(ctx, ref)
	s.taskTurnEnded(ctx, "box", "s1")
	nodeListed(s, f, done)
	s.superviseWatch(ctx, time.Now())
	stillTurns(t, "after the same end again", oneEach, s, todo.ID, f)

	// A list from before the end arrives late, then the current one again: the transcript has no turn past turn-1.
	stale := turnRow(proto.StatusWorking, 3, "")
	nodeListed(s, f, stale)
	nodeListed(s, f, done)
	s.superviseWatch(ctx, time.Now())
	stillTurns(t, "after a stale working row", oneEach, s, todo.ID, f)
	waitFor(t, "the review to wait again", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })
	if now := todoNow(s, todo.ID); now.DoneAt != nil || now.Check == nil || now.Check.Verdict != verdictDone {
		t.Fatalf("the judgment was lost: %+v %+v", now, now.Check)
	}
	stillTurns(t, "after the review waits again", oneEach, s, todo.ID, f)
}

// A second turn in the same session is its own completion: here it ran while the manager heard nothing from the
// node (disconnected), and the list it hears afterwards says done, as the one before did.
func TestCompletionWhileDisconnected(t *testing.T) { turnBubble(t, completionWhileDisconnected) }
func completionWhileDisconnected(t *testing.T, s *Service, f *fakeHub, todo Todo) {
	ctx := context.Background()
	f.judge = `{"verdict":"not_done","reason":"测试还没补"}`
	nodeListed(s, f, turnRow(proto.StatusIdle, 1, ""))
	nodeListed(s, f, turnRow(proto.StatusWorking, 2, ""))
	f.setItems(turnPage("turn-1", "修了崩溃，测试还没补", true)...)
	nodeListed(s, f, turnRow(proto.StatusDone, 3, "修了崩溃，测试还没补"))
	wantTurns(t, "the first turn", oneEach, s, todo.ID, f)

	// Disconnected: the agent was sent more, worked and stopped. The manager heard none of it.
	f.judge = `{"verdict":"done","reason":"测试补上了"}`
	f.setItems(turnPage("turn-2", "测试补上了，PR https://github.com/o/r/pull/901 已合并", true)...)
	nodeListed(s, f, turnRow(proto.StatusDone, 5, "测试补上了，PR https://github.com/o/r/pull/901 已合并")) // connected again: done, as before
	s.superviseWatch(ctx, time.Now())
	wantTurns(t, "the turn that ran unheard", turnCounts{2, 2, 2}, s, todo.ID, f)
	if now := todoNow(s, todo.ID); now.DoneAt != nil || now.Supervision.State != reviewPending {
		t.Fatalf("not waiting for review: %+v %+v", now, now.Supervision)
	}
	s.superviseWatch(ctx, time.Now())
	stillTurns(t, "after later sweeps", turnCounts{2, 2, 2}, s, todo.ID, f)
}

// The manager is started again on the same database at each point of a completion: before it heard of it at all,
// after the receipt, after the judgment, and after the supervision message. Each time the turn ends up with one
// receipt, one judgment applied and one message, whichever manager wrote them.
func TestCompletionAcrossRestart(t *testing.T) {
	for _, at := range []string{"before the receipt", "before the judgment", "before the message", "after the message"} {
		t.Run(at, func(t *testing.T) {
			database := taskRecoveryDatabase(t)
			s, f, todo := newSupervisedServiceOn(t, database)
			ctx := context.Background()
			nodeListed(s, f, turnRow(proto.StatusIdle, 1, ""))
			// The first manager's sweep has run, its looks too: the turns' ledger is kept from here on. A look of it still
			// going when the turn below ends could take that end up as a start nobody heard, ahead of the list's start
			// and end (#13701).
			sweeps(t, s, todo.ID, 1)
			done := turnRow(proto.StatusDone, 3, "修好了")
			page := turnPage("turn-1", "修好了", true)
			switch at {
			case "before the receipt":
				nodeListed(s, f, turnRow(proto.StatusWorking, 2, "")) // heard to start; it stops while the manager is down
			case "before the judgment":
				f.hookReads(receiptHooks{receipt: func(FeedItem) {
					f.mu.Lock()
					f.sessionsFail["box"] = 1000 // the receipt is out; this manager never gets to judge (its link is gone, then it is)
					f.mu.Unlock()
				}})
				nodeListed(s, f, turnRow(proto.StatusWorking, 2, ""))
				f.setItems(page...)
				nodeListed(s, f, done)
				wantTurns(t, "the first manager's receipt", turnCounts{receipts: 1}, s, todo.ID, f)
			case "before the message":
				s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour} // judged; the message never leaves
				nodeListed(s, f, turnRow(proto.StatusWorking, 2, ""))
				f.setItems(page...)
				nodeListed(s, f, done)
				wantTurns(t, "the first manager's judgment", turnCounts{receipts: 1, judgments: 1}, s, todo.ID, f)
				waitFor(t, "the review to wait", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })
			default:
				nodeListed(s, f, turnRow(proto.StatusWorking, 2, ""))
				f.setItems(page...)
				nodeListed(s, f, done)
				wantTurns(t, "the first manager", oneEach, s, todo.ID, f)
			}

			turnsQuiet(t, s, todo.ID)
			again, f2 := restartedOn(t, database) // the manager after a restart: memory gone, the database kept
			f2.judge = `{"verdict":"done","reason":"PR 已合并"}`
			f2.setItems(page...)
			if err := again.ensureTodosLoaded(ctx); err != nil {
				t.Fatal(err)
			}
			nodeListed(again, f2, done) // its first list: nothing to compare it with
			again.superviseWatch(ctx, time.Now())
			wantTurns(t, "after the restart", oneEach, again, todo.ID, f, f2)
			// What a restarted manager may hear again: the hub's turn end, the list, the sweep.
			again.TurnEnded(ctx, SessionRef{MachineID: "box", SessionID: "s1"})
			nodeListed(again, f2, done)
			again.superviseWatch(ctx, time.Now())
			stillTurns(t, "after the restart, told again", oneEach, again, todo.ID, f, f2)
			if now := todoNow(again, todo.ID); now.DoneAt != nil || now.Supervision.State != reviewPending {
				t.Fatalf("not waiting for review: %+v %+v", now, now.Supervision)
			}
		})
	}
}

// The manager loses its pending digest after recording an unsure judgment. A new transcript revision on
// reconnect can still end on that same native turn. Only its outstanding message should be delivered.
func TestCompletionDeliveryAfterTranscriptRevision(t *testing.T) { turnBubble(t, transcriptRevised) }
func transcriptRevised(t *testing.T, s *Service, f *fakeHub, todo Todo) {
	ctx := context.Background()
	f.judge = `{"verdict":"unsure","reason":"The example needs review."}`
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	nodeListed(s, f, turnRow(proto.StatusWorking, 1, ""))
	page := turnPage("native-a", "The example result is available.", true)
	f.setItems(page...)
	done := turnRow(proto.StatusDone, 2, "The example result is available.")
	nodeListed(s, f, done)
	wantTurns(t, "receipt and judgment before delivery", turnCounts{1, 1, 0}, s, todo.ID, f)
	turnsQuiet(t, s, todo.ID)

	entry, ok := s.turnOf(ctx, todo.ID)
	if !ok || entry.Signal == nil || entry.Signal.Kind != sigUnjudged || entry.Signal.Told != nil {
		t.Fatalf("outstanding signal before reconnect: %+v", entry.Signal)
	}

	// Keep the receipt and the judgment. Only the in-memory digest is lost.
	s.supervise.mu.Lock()
	if s.supervise.timer != nil {
		s.supervise.timer.Stop()
	}
	s.supervise.timer, s.supervise.timerAt = nil, time.Time{}
	clear(s.supervise.pending)
	s.supervise.mu.Unlock()
	s.superviseTimes = shortSuperviseTimings

	// An older inventory arrives first. Its turn predates this task and must not consume the signal.
	old := turnPage("older", "Earlier result.", true)
	for i := range old {
		old[i].TS = todo.CreatedAt.Add(-time.Hour)
	}
	f.setItems(old...)
	nodeListed(s, f, turnRow(proto.StatusDone, 1, "Earlier result."))
	sweeps(t, s, todo.ID, 2)
	stillTurns(t, "after the older turn", turnCounts{1, 1, 0}, s, todo.ID, f)

	page = append(page, proto.Item{ID: "bookkeeping", Kind: proto.KindNotice, Role: "system"})
	f.setItems(page...)
	done.Rev++
	nodeListed(s, f, done)
	sweeps(t, s, todo.ID, 1)
	wantTurns(t, "one delivery of the already judged turn", oneEach, s, todo.ID, f)
	f.setItems(append(page, proto.Item{ID: "bookkeeping-2", Kind: proto.KindNotice, Role: "system"})...)
	done.Rev++
	nodeListed(s, f, done)
	s.TurnEnded(ctx, SessionRef{MachineID: done.MachineID, SessionID: done.SessionID})
	sweeps(t, s, todo.ID, 2)
	stillTurns(t, "after duplicate end events", oneEach, s, todo.ID, f)
	if entry, _ = s.turnOf(ctx, todo.ID); entry.Key != "native-a" || entry.Signal == nil || entry.Signal.Told == nil {
		t.Fatalf("delivered turn: %+v", entry)
	}
	if now := todoNow(s, todo.ID); now.DoneAt != nil || now.Check == nil || now.Check.Verdict != verdictUnsure {
		t.Fatalf("delivery changed the task's review: %+v", now.Check)
	}
}

// A changed revision after an actual manager reconstruction must still deliver the persisted unsure judgment.
func TestCompletionDeliveryAfterTranscriptRevisionAcrossRestart(t *testing.T) {
	database := taskRecoveryDatabase(t)
	s, f, todo := newSupervisedServiceOn(t, database)
	ctx := context.Background()
	f.judge = `{"verdict":"unsure","reason":"The example needs review."}`
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	nodeListed(s, f, turnRow(proto.StatusWorking, 1, ""))
	page := turnPage("native-restart", "The example result is available.", true)
	f.setItems(page...)
	done := turnRow(proto.StatusDone, 2, "The example result is available.")
	nodeListed(s, f, done)
	wantTurns(t, "persisted judgment before restart", turnCounts{1, 1, 0}, s, todo.ID, f)
	turnsQuiet(t, s, todo.ID)
	s.supervise.mu.Lock()
	if s.supervise.timer != nil {
		s.supervise.timer.Stop()
	}
	s.supervise.timer, s.supervise.timerAt = nil, time.Time{}
	clear(s.supervise.pending)
	s.supervise.mu.Unlock()

	again, f2 := restartedOn(t, database)
	if err := again.ensureTodosLoaded(ctx); err != nil {
		t.Fatal(err)
	}
	page = append(page, proto.Item{ID: "bookkeeping", Kind: proto.KindNotice, Role: "system"})
	f2.setItems(page...)
	done.Rev++
	nodeListed(again, f2, done)
	sweeps(t, again, todo.ID, 1)
	wantTurns(t, "persisted signal after restart", oneEach, again, todo.ID, f, f2)
	again.TurnEnded(ctx, SessionRef{MachineID: done.MachineID, SessionID: done.SessionID})
	sweeps(t, again, todo.ID, 2)
	stillTurns(t, "no duplicate after restart", oneEach, again, todo.ID, f, f2)
	if entry, ok := again.turnOf(ctx, todo.ID); !ok || entry.Signal == nil || entry.Signal.Told == nil {
		t.Fatalf("signal delivery was not persisted: %+v", entry)
	}
	if now := todoNow(again, todo.ID); now.DoneAt != nil || now.Check == nil || now.Check.Verdict != verdictUnsure {
		t.Fatalf("recovery changed the review: %+v", now.Check)
	}
}

// A snapshot taken before Inbox I/O is not permission to rewrite or queue a newer turn's signal.
func TestCompletionReplayRejectsStaleLedger(t *testing.T) {
	for _, change := range []string{"machine", "session", "native turn", "judgment", "told", "missing", "unchanged"} {
		t.Run(change, func(t *testing.T) {
			s, _ := newQuietService(t)
			s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
			old := taskTurn{Machine: "box", Session: "session", Key: "turn-a", Seen: time.Now(),
				Signal: &turnSignal{Kind: sigUnjudged, Key: "signal-a", Machine: "box", Detail: "Needs review"}}
			current := old
			sig := *old.Signal
			current.Signal = &sig
			switch change {
			case "machine":
				current.Machine = "other-box"
			case "session":
				current.Session = "other-session"
			case "native turn":
				current.Key = "turn-b"
			case "judgment":
				current.Signal.Key = "signal-b"
			case "told":
				now := time.Now()
				current.Signal.Told = &now
			}
			b := &s.tasks.turns
			b.mu.Lock()
			if !s.turnsLocked(context.Background()) {
				t.Fatal("load ledger")
			}
			if change != "missing" {
				b.doc.Turns["task"] = current
			}
			b.mu.Unlock()
			s.replayTurnSignal("task", old)
			b.mu.Lock()
			got, exists := b.doc.Turns["task"]
			b.mu.Unlock()
			if change == "missing" {
				if exists {
					t.Fatal("replay created a ledger entry")
				}
			} else if got.Key != current.Key || got.Machine != current.Machine || got.Session != current.Session || *got.Signal != *current.Signal {
				t.Fatalf("replay changed the ledger: %+v", got)
			}
			s.supervise.mu.Lock()
			n := len(s.supervise.pending)
			s.supervise.mu.Unlock()
			want := 0
			if change == "unchanged" {
				want = 1
			}
			if n != want {
				t.Fatalf("queued %d signals, want %d", n, want)
			}
		})
	}
}

// Nothing is recovered for a task nobody supervises, nor for a closed one: a turn that completes unseen there gets no
// receipt, no judgment and no message, and a closed task stays closed.
func TestCompletionUnseenNotSupervisedOrClosed(t *testing.T) {
	t.Run("not supervised", func(t *testing.T) {
		s, f := newTaskService(t) // no main conversation: the task it starts has no ledger
		shortSupervise(t, s)
		f.judge = `{"verdict":"done","reason":"修好了"}`
		todo := startedTask(t, s, f)
		if todo.Supervision != nil {
			t.Fatalf("supervised: %+v", todo.Supervision)
		}
		ctx := context.Background()
		nodeListed(s, f, turnRow(proto.StatusIdle, 1, ""))
		f.setItems(turnPage("turn-1", "修好了", true)...)
		nodeListed(s, f, turnRow(proto.StatusIdle, 3, "修好了"))
		s.superviseWatch(ctx, time.Now())
		stillTurns(t, "a task nobody supervises", turnCounts{}, s, todo.ID, f)
		if now := todoNow(s, todo.ID); now.DoneAt != nil {
			t.Fatalf("closed: %+v", now)
		}
	})
	runTurnBubble(t, "closed", func(t *testing.T, s *Service, f *fakeHub, todo Todo) {
		ctx := context.Background()
		nodeListed(s, f, turnRow(proto.StatusIdle, 1, ""))
		nodeListed(s, f, turnRow(proto.StatusWorking, 2, ""))
		f.setItems(turnPage("turn-1", "修好了", true)...)
		nodeListed(s, f, turnRow(proto.StatusDone, 3, "修好了"))
		wantTurns(t, "the turn", oneEach, s, todo.ID, f)
		raw, _ := json.Marshal(map[string]any{"todo_id": todo.ID, "verdict": "accepted", "note": "看过了", "checks": completeReviewChecks(todoNow(s, todo.ID))})
		if _, err := s.runTool(ctx, "server", "conv1", "task_review", raw); err != nil {
			t.Fatal(err)
		}
		closed := todoNow(s, todo.ID)
		if closed.DoneAt == nil {
			t.Fatalf("not closed: %+v", closed)
		}
		// Its agent is sent something by hand afterwards and answers; no list says it worked.
		f.setItems(turnPage("turn-2", "不客气", true)...)
		nodeListed(s, f, turnRow(proto.StatusDone, 5, "不客气"))
		s.superviseWatch(ctx, time.Now())
		stillTurns(t, "a closed task", oneEach, s, todo.ID, f)
		if now := todoNow(s, todo.ID); now.DoneAt == nil || !now.DoneAt.Equal(*closed.DoneAt) {
			t.Fatalf("reopened: %+v", now)
		}
		// Opened again by hand: it is judged by what its agent does after that, not by the turn that ended before.
		if err := s.reopenTodo(ctx, todo.ID); err != nil {
			t.Fatal(err)
		}
		before := todoNow(s, todo.ID).Supervision.State
		s.superviseWatch(ctx, time.Now())
		s.superviseWatch(ctx, time.Now())
		stillTurns(t, "a task opened again", oneEach, s, todo.ID, f)
		if now := todoNow(s, todo.ID); now.DoneAt != nil || now.Supervision.State != before {
			t.Fatalf("after the reopen: %+v %+v (was %q)", now, now.Supervision, before)
		}
	})
}

// What the sweep's look costs: a transcript read only for a supervised task whose agents look stopped, at most
// turnRecoverMost going at a time, one for each task until its row moves again, and none for a task whose agent
// works. So many stopped sessions cost nothing by themselves: only open supervised tasks are looked at, once each.
func TestTurnSweepReadsAreBounded(t *testing.T) {
	s, f := newQuietService(t)
	ctx := context.Background()
	tasks := 2*turnRecoverMost + 1
	var rows []proto.Session
	for i := range tasks + 1 {
		sid := fmt.Sprintf("agent%02d", i)
		todo, err := s.createTodo(ctx, "任务 "+sid, "做 "+sid, "conv1", "")
		if err != nil {
			t.Fatal(err)
		}
		s.superviseTodo(ctx, todo.ID, "conv1", nil, 0)
		if err := s.linkTodoAgent(ctx, todo.ID, "box", sid, "任务", "/code/app", "codex"); err != nil {
			t.Fatal(err)
		}
		row := proto.Session{SessionID: sid, MachineID: "box", Cwd: "/code/app", Agent: "codex", Status: proto.StatusIdle,
			State: proto.StateIdle, Rev: 7, UpdatedAt: time.Now()}
		if i == tasks { // one more whose agent is listed as working: never read
			row.Status, row.State = proto.StatusWorking, proto.StateWorking
		}
		rows = append(rows, row)
	}
	for i := range 20 { // and stopped sessions of no task at all
		rows = append(rows, proto.Session{SessionID: fmt.Sprintf("other%02d", i), MachineID: "box", Cwd: "/code/app", Agent: "codex",
			Status: proto.StatusDone, State: proto.StateUnread, Rev: 3, UpdatedAt: time.Now()})
	}
	f.setSessions("box", rows...)
	f.setItems(turnPage("turn-1", "", false)...) // every transcript: a turn still open
	var reads, going, most atomic.Int32
	release := make(chan struct{})
	f.hookReads(receiptHooks{before: func(int) {
		reads.Add(1)
		if n := going.Add(1); n > most.Load() {
			most.Store(n)
		}
		<-release
	}, after: func(int) { going.Add(-1) }})
	s.superviseWatch(ctx, time.Now())
	waitFor(t, "the first reads", func() bool { return int(going.Load()) == turnRecoverMost })
	s.superviseWatch(ctx, time.Now()) // a tick while they are still going starts no more
	quiet := time.NewTicker(50 * time.Millisecond)
	defer quiet.Stop()
	<-quiet.C // a tick this soon starts no further reads while the first batch is held
	if got := int(reads.Load()); got != turnRecoverMost {
		t.Fatalf("%d reads going at a time, want at most %d", got, turnRecoverMost)
	}
	close(release)
	waitFor(t, "a read for each task", func() bool {
		s.superviseWatch(ctx, time.Now())
		return int(reads.Load()) == tasks && going.Load() == 0
	})
	for range 3 {
		s.superviseWatch(ctx, time.Now())
	}
	<-quiet.C // rows that did not move schedule no further reads
	if got := int(reads.Load()); got != tasks || int(most.Load()) > turnRecoverMost {
		t.Fatalf("%d reads for %d tasks whose rows did not move (at most %d at a time, want %d)", got, tasks, most.Load(), turnRecoverMost)
	}
	rows[0].Rev, rows[0].UpdatedAt = 8, time.Now() // one transcript grew
	f.setSessions("box", rows...)
	waitFor(t, "the read of the row that moved", func() bool {
		s.superviseWatch(ctx, time.Now())
		return int(reads.Load()) == tasks+1
	})
	s.superviseWatch(ctx, time.Now())
	<-quiet.C // the row that did not move again schedules nothing
	if got := int(reads.Load()); got != tasks+1 {
		t.Fatalf("%d reads after one row moved, want %d", got, tasks+1)
	}
}

// The stretch's receipt is reserved before the agents are asked once more whether they stopped. A node that does not
// answer that one time (a dropped link) must not leave the reservation behind: the turn still gets its receipt and
// its judgment once the node answers again, when its end is told again and, when nothing tells of it again, by the
// look the manager takes by itself a little later.
func TestTaskReceiptReservationIsReleased(t *testing.T) {
	for _, how := range []string{"told again", "by itself"} {
		t.Run(how, func(t *testing.T) {
			reachA, reachB, reachM, retry := agentReachAttempts, agentReachBackoff, agentReachMax, receiptRetryAfter
			agentReachAttempts, agentReachBackoff, agentReachMax, receiptRetryAfter = 2, time.Millisecond, 200*time.Millisecond, time.Hour
			if how == "by itself" {
				receiptRetryAfter = 30 * time.Millisecond
			}
			t.Cleanup(func() {
				agentReachAttempts, agentReachBackoff, agentReachMax, receiptRetryAfter = reachA, reachB, reachM, retry
			})
			s, f := newTaskService(t) // no main conversation: the task is not supervised, so no sweep looks at it
			f.judge = `{"verdict":"done","reason":"修好了"}`
			todo := startedTask(t, s, f)
			if todo.Supervision != nil {
				t.Fatalf("supervised: %+v", todo.Supervision)
			}
			ctx := context.Background()
			agentTurn(s, f, proto.StatusWorking, "", 0)
			f.setSessions("box", proto.Session{SessionID: "s1", MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusDone,
				State: proto.StateUnread, LastText: "修好了", UpdatedAt: time.Now()})
			// Drop this turn's second look after it reserved the receipt. The parallel todo-token sync also
			// lists box's sessions and must not consume the failures meant for this turn.
			var failures atomic.Int32
			offline := func(machine string) bool {
				if machine != "box" {
					return false
				}
				s.tasks.mu.Lock()
				_, reserved := s.tasks.receipted[todo.ID]
				s.tasks.mu.Unlock()
				if reserved {
					failures.Add(1)
				}
				return reserved
			}
			s.taskTurnEnded(context.WithValue(ctx, sessionListOfflineForTest{}, offline), "box", "s1")
			if got := failures.Load(); int(got) != agentReachAttempts {
				t.Fatalf("the reserved turn met %d offline reads, want %d", got, agentReachAttempts)
			}
			if how == "told again" {
				if got := len(recoveryReceipts(t, s, todo.ID)); got != 0 {
					t.Fatalf("%d receipts while the node did not answer", got)
				}
				s.taskTurnEnded(ctx, "box", "s1") // the node answers again, and the same turn end is told again
			}
			waitFor(t, "the receipt", func() bool { return len(recoveryReceipts(t, s, todo.ID)) == 1 })
			waitFor(t, "judge-done delivery to stay open", func() bool {
				current := todoNow(s, todo.ID)
				return current.DoneAt == nil && current.Check != nil && current.Check.Verdict == verdictDone
			})
			quiet := time.NewTicker(100 * time.Millisecond)
			defer quiet.Stop()
			<-quiet.C // a second receipt or judgment would show by now
			f.mu.Lock()
			judged := f.judged
			f.mu.Unlock()
			if got := len(recoveryReceipts(t, s, todo.ID)); got != 1 || judged != 1 {
				t.Fatalf("%d receipts, judged %d times", got, judged)
			}
		})
	}
}

func TestTaskTurnReceiptID(t *testing.T) {
	if a, b := receiptID("todo1", taskTurn{Machine: "box", Session: "s1", Key: "turn-7"}), receiptID("todo1", taskTurn{Machine: "box", Session: "s1", Key: "turn-8"}); a == b ||
		a != receiptID("todo1", taskTurn{Machine: "box", Session: "s1", Key: "turn-7", Rev: 9}) || receiptID("todo1", taskTurn{Machine: "box", Session: "s1"}) != "" {
		t.Errorf("receipt ids: %q %q", a, b)
	}
}

// A cancelled task that is still open is left as it is when its agent ends a turn unheard: no receipt, judgment or
// message, no start taken for it (its stage and its supervision stay), and its transcript is read once, not on every
// tick. (Todo.Cancelled: the cancellation mark. No path sets it on an open todo today; the end's refusal is there.)
func TestCompletionUnheardOnACancelledOpenTask(t *testing.T) { turnBubble(t, cancelledOpenTask) }
func cancelledOpenTask(t *testing.T, s *Service, f *fakeHub, todo Todo) {
	nodeListed(s, f, turnRow(proto.StatusIdle, 1, ""))
	sweeps(t, s, todo.ID, 1)
	at := time.Now()
	changeTodo(s, todo.ID, func(x *Todo) { x.CancelledAt = &at })
	before := todoNow(s, todo.ID)
	if !before.Cancelled() || before.DoneAt != nil {
		t.Fatalf("not cancelled and open: %+v", before)
	}
	mark := workMark(s, todo.ID)
	f.setItems(turnPage("turn-1", "修好了", true)...)
	reads := itemReadsCounted(f)
	nodeListed(s, f, turnRow(proto.StatusDone, 3, "修好了"))
	sweeps(t, s, todo.ID, 5)
	stillTurns(t, "a cancelled open task", turnCounts{}, s, todo.ID, f)
	now := todoNow(s, todo.ID)
	if got := reads.Load(); got != 1 {
		t.Fatalf("%d transcript reads over 5 ticks for a row that did not move, want 1", got)
	}
	if !workMark(s, todo.ID).Equal(mark) || now.Stage != before.Stage || now.Supervision.State != before.Supervision.State || !now.Cancelled() || now.DoneAt != nil {
		t.Fatalf("the task was changed for a turn whose end is refused: start %v → %v, stage %q → %q, %+v", mark, workMark(s, todo.ID), before.Stage, now.Stage, now.Supervision)
	}
	if e, ok := s.turnOf(context.Background(), todo.ID); !ok || e.State != turnBefore || e.Key != "turn-1" {
		t.Fatalf("the ledger's turn = %+v, want turn-1 kept as seen", e)
	}
	// The row moves with the same turn (its node lists it again): it is known as seen, nothing more is made of it.
	nodeListed(s, f, turnRow(proto.StatusDone, 4, "修好了"))
	sweeps(t, s, todo.ID, 3)
	stillTurns(t, "a cancelled open task, its row moved", turnCounts{}, s, todo.ID, f)
	if got := reads.Load(); got != 2 {
		t.Fatalf("%d transcript reads after the row moved once, want 2", got)
	}
}

// A task its review cancelled that is open again (the user reopened it, its agent was sent more) is no cancelled
// task (Supervision.state): a turn that ends unheard there is taken up once, like any other, and its row is not read
// tick after tick.
func TestCompletionUnheardOnATaskCancelledByReviewAndOpenAgain(t *testing.T) { turnBubble(t, reopened) }
func reopened(t *testing.T, s *Service, f *fakeHub, todo Todo) {
	nodeListed(s, f, turnRow(proto.StatusIdle, 1, ""))
	sweeps(t, s, todo.ID, 1)
	s.todos.mu.Lock()
	s.todos.todos[todo.ID].Supervision.State = reviewCancelled
	s.todos.mu.Unlock()
	if now := todoNow(s, todo.ID); now.Cancelled() || now.DoneAt != nil {
		t.Fatalf("an open task whose ledger says cancelled reads as cancelled: %+v", now.Supervision)
	}
	f.setItems(turnPage("turn-1", "修好了", true)...)
	reads := itemReadsCounted(f)
	nodeListed(s, f, turnRow(proto.StatusDone, 3, "修好了"))
	sweeps(t, s, todo.ID, 1)
	waitFor(t, "the turn's receipt and judgment", func() bool {
		n := countTurns(t, s, todo.ID, f)
		return n.receipts == 1 && n.judgments == 1
	})
	wantTurns(t, "cancelled by its review, open again", oneEach, s, todo.ID, f) // done: it waits for review again (#5892)
	settledDigests(t, s)
	turnsQuiet(t, s, todo.ID)
	handled := reads.Load()
	sweeps(t, s, todo.ID, 5)
	stillTurns(t, "cancelled by its review, open again: later ticks", oneEach, s, todo.ID, f)
	if got := reads.Load(); got != handled {
		t.Fatalf("%d transcript reads over 5 more ticks of a row that did not move, want none (%d handled the turn)", got-handled, handled)
	}
}

// While a usage limit is waited out (the CLI goes on after the reset) the turn has not ended: the sweep reads nothing
// and takes no start, tick after tick. Once the wait is over with nothing gone on, the turn is taken up once.
func TestCompletionUnheardWhileAUsageLimitIsWaitedOut(t *testing.T) { turnBubble(t, usageLimitWaited) }
func usageLimitWaited(t *testing.T, s *Service, f *fakeHub, todo Todo) {
	nodeListed(s, f, turnRow(proto.StatusIdle, 1, ""))
	sweeps(t, s, todo.ID, 1)
	before, mark := todoNow(s, todo.ID), workMark(s, todo.ID)
	limited := func(reset time.Time) proto.Session {
		row := turnRow(proto.StatusDone, 3, limitText)
		row.TurnError, row.TurnErrorKind, row.TurnErrorResetsAt, row.TurnErrorResumes = limitText, proto.TurnErrorUsageLimit, &reset, true
		return row
	}
	f.setItems(turnPage("turn-1", limitText, true)...)
	reads := itemReadsCounted(f)
	nodeListed(s, f, limited(time.Now().Add(time.Hour)))
	sweeps(t, s, todo.ID, 5)
	stillTurns(t, "a usage limit waited out", turnCounts{}, s, todo.ID, f)
	now := todoNow(s, todo.ID)
	if got := reads.Load(); got != 0 {
		t.Fatalf("%d transcript reads while the limit is waited out, want none", got)
	}
	if !workMark(s, todo.ID).Equal(mark) || now.Stage != before.Stage || now.Supervision.State != before.Supervision.State {
		t.Fatalf("the task was changed while its turn waits for the reset: start %v → %v, stage %q → %q, %+v", mark, workMark(s, todo.ID), before.Stage, now.Stage, now.Supervision)
	}
	// The reset passed long ago and nothing went on: the same row is now a turn that ended, cut off by the limit.
	boxReadsBefore := countDeviceCalls(f, "box", DeviceSessionItems)
	f.setSessions("box", limited(time.Now().Add(-limitResumeGrace-time.Minute)))
	sweeps(t, s, todo.ID, 4)
	waitFor(t, "the interrupted receipt", func() bool { return len(recoveryReceipts(t, s, todo.ID)) == 1 })
	sweeps(t, s, todo.ID, 3)
	time.Sleep(4 * shortSuperviseTimings.every) // sleep-ok: on the bubble's clock; late ticks add no second receipt or judgment
	receipts := recoveryReceipts(t, s, todo.ID)
	if len(receipts) != 1 || receipts[0].State != "interrupted" || f.judged != 0 {
		t.Fatalf("after the wait: %d receipts %+v, %d judgments, want one interrupted receipt and no judgment", len(receipts), receipts, f.judged)
	}
	// Count the worker agent's own transcript reads on box; direct supervision confirmation reads conv1 on server (#12567).
	if got := countDeviceCalls(f, "box", DeviceSessionItems) - boxReadsBefore; got < 1 || got > 2 {
		t.Fatalf("%d transcript reads to take the turn up, want the sweep's and the end's own", got)
	}
}

// A node that lists the session but does not answer the transcript read is not asked on every tick: the next tick,
// then ever later while the row stays as it is. A row that moves is looked at on the next tick again.
func TestTurnSweepSpacesLooksThatCannotFinish(t *testing.T) {
	shortTurnRetries(t, time.Hour) // on the test's own t: set before the Service starts, put back after it stops
	turnBubble(t, looksThatCannotFinish)
}
func looksThatCannotFinish(t *testing.T, s *Service, f *fakeHub, todo Todo) {
	nodeListed(s, f, turnRow(proto.StatusIdle, 1, ""))
	sweeps(t, s, todo.ID, 1)
	f.setItems(turnPage("turn-1", "修好了", true)...)
	reads, mark := itemReadsCounted(f), workMark(s, todo.ID)
	f.mu.Lock()
	f.itemsFail = 1000
	f.mu.Unlock()
	nodeListed(s, f, turnRow(proto.StatusDone, 3, "修好了"))
	sweeps(t, s, todo.ID, 8)
	if got := reads.Load(); got != 2 {
		t.Fatalf("%d reads over 8 ticks of a node that does not answer, want 2 (the first, the next tick, then an hour's wait)", got)
	}
	nodeListed(s, f, turnRow(proto.StatusDone, 4, "修好了")) // the row moved
	sweeps(t, s, todo.ID, 4)
	if got := reads.Load(); got != 4 {
		t.Fatalf("%d reads after the row moved, want 4 (two more: at once, the next tick)", got)
	}
	stillTurns(t, "a node that does not answer", turnCounts{}, s, todo.ID, f)
	if now := workMark(s, todo.ID); !now.Equal(mark) {
		t.Fatalf("a start was taken for a turn that could not be read: %v → %v", mark, now)
	}
	f.mu.Lock()
	f.itemsFail = 0
	f.mu.Unlock()
	nodeListed(s, f, turnRow(proto.StatusDone, 5, "修好了")) // it answers again, and its row moved
	sweeps(t, s, todo.ID, 1)
	wantTurns(t, "once the node answers", oneEach, s, todo.ID, f)
}

// A turn the edge handled before its transcript named it — the runtime had not written its end yet, or the read
// failed — is that same turn when it is found named later, by the sweep (its row moved with the end record) or by
// the end being told again at the same row after a stale start: no second receipt, judgment or message, and its
// judgment and review wait stand.
func TestCompletionUnnamedThenNamed(t *testing.T) {
	const laterRecord, readFailed, sameRow = "the end record came later", "the read failed", "the read failed, told again at the same row"
	for _, how := range []string{laterRecord, readFailed, sameRow} {
		runTurnBubble(t, how, func(t *testing.T, s *Service, f *fakeHub, todo Todo) {
			ctx := context.Background()
			nodeListed(s, f, turnRow(proto.StatusIdle, 1, ""))
			sweeps(t, s, todo.ID, 1)
			closed := turnPage("turn-1", "修好了", true)
			f.setItems(closed[:len(closed)-1]...) // the prompt and the reply; the runtime's end record is not written yet
			if how != laterRecord {
				f.mu.Lock()
				f.itemsFailPlain = 1 // the completion read, not the independent next-step suggestion read
				f.mu.Unlock()
			}
			before := workMark(s, todo.ID)
			nodeListed(s, f, turnRow(proto.StatusWorking, 2, ""))
			startTaken(t, s, todo.ID, before)
			done := turnRow(proto.StatusDone, 3, "修好了")
			nodeListed(s, f, done)
			wantTurns(t, "the turn, with no name yet", oneEach, s, todo.ID, f)
			waitFor(t, "the review to wait", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })
			turnsQuiet(t, s, todo.ID)
			if e, ok := s.turnOf(ctx, todo.ID); !ok || e.Key != "" || e.State != turnDone || (e.Open == "") != (how != laterRecord) {
				t.Fatalf("the ledger's turn = %+v, want one with no name", e)
			}
			mark, judged := workMark(s, todo.ID), todoNow(s, todo.ID)
			f.setItems(closed...) // the end record is in the transcript now
			if how == sameRow {
				// Nothing more was written. A list from before the end arrives late, then the current one again.
				nodeListed(s, f, turnRow(proto.StatusWorking, 3, ""))
				startTaken(t, s, todo.ID, mark)
				nodeListed(s, f, done)
				waitFor(t, "the turn to get its name", func() bool { e, _ := s.turnOf(ctx, todo.ID); return e.Key == "turn-1" })
				waitFor(t, "the review to wait again", func() bool {
					now := todoNow(s, todo.ID)
					return now.Check != nil && now.Supervision.State == reviewPending
				})
				turnsQuiet(t, s, todo.ID)
			} else {
				nodeListed(s, f, turnRow(proto.StatusDone, 4, "修好了")) // the row moved with the end record
				sweeps(t, s, todo.ID, 3)
			}
			stillTurns(t, "found named later", oneEach, s, todo.ID, f)
			now := todoNow(s, todo.ID)
			if how != sameRow && !workMark(s, todo.ID).Equal(mark) {
				t.Fatalf("a start was taken for a turn that was handled: %v → %v", mark, workMark(s, todo.ID))
			}
			if now.Supervision.State != reviewPending || now.Check == nil || judged.Check == nil || now.Check.Verdict != judged.Check.Verdict {
				t.Fatalf("the turn was taken for a new one: %+v, check %+v", now.Supervision, now.Check)
			}
			if e, ok := s.turnOf(ctx, todo.ID); !ok || e.Key != "turn-1" || e.Judged == nil {
				t.Fatalf("the ledger's turn = %+v, want turn-1 with its judgment", e)
			}
			// And told once more by the list: still that turn.
			s.TurnEnded(ctx, SessionRef{MachineID: "box", SessionID: "s1"})
			sweeps(t, s, todo.ID, 2)
			stillTurns(t, "told again under its name", oneEach, s, todo.ID, f)
		})
	}
}

// A turn taken up while its transcript could not be read has no prompt to know it by. The turn after it is still its
// own turn, whatever the manager's clock says: here the node's clock is ten minutes behind the manager's, so the
// second turn's prompt carries a time before the moment the manager took up the first.
func TestCompletionAfterAnUnnamedTurnWithTheNodeClockBehind(t *testing.T) { turnBubble(t, clockBehind) }
func clockBehind(t *testing.T, s *Service, f *fakeHub, todo Todo) {
	nodeTime := func() time.Time { return time.Now().Add(-10 * time.Minute) }
	row := func(status string, rev int64, text string) proto.Session {
		r := turnRow(status, rev, text)
		r.UpdatedAt = nodeTime()
		return r
	}
	page := func(turn, reply string) []proto.Item {
		items := turnPage(turn, reply, true)
		for i := range items {
			items[i].TS = nodeTime()
		}
		return items
	}
	nodeListed(s, f, row(proto.StatusIdle, 1, ""))
	sweeps(t, s, todo.ID, 1)
	f.judge = `{"verdict":"not_done","reason":"测试还没补"}`
	f.setItems(page("turn-1", "修了崩溃，测试还没补")...)
	f.mu.Lock()
	f.itemsFailPlain = 1 // the completion read, not the independent next-step suggestion read
	f.mu.Unlock()
	before := workMark(s, todo.ID)
	nodeListed(s, f, row(proto.StatusWorking, 2, ""))
	startTaken(t, s, todo.ID, before)
	nodeListed(s, f, row(proto.StatusDone, 3, "修了崩溃，测试还没补"))
	wantTurns(t, "the first turn, not read", oneEach, s, todo.ID, f)
	turnsQuiet(t, s, todo.ID)
	if e, ok := s.turnOf(context.Background(), todo.ID); !ok || e.Key != "" || e.Open != "" {
		t.Fatalf("the ledger's turn = %+v, want one with no name and no prompt", e)
	}

	f.judge = `{"verdict":"done","reason":"测试补上了"}`
	before = workMark(s, todo.ID)
	nodeListed(s, f, row(proto.StatusWorking, 4, ""))
	startTaken(t, s, todo.ID, before)
	f.setItems(page("turn-2", "测试补上了，PR https://github.com/o/r/pull/901 已合并")...)
	nodeListed(s, f, row(proto.StatusDone, 5, "测试补上了，PR https://github.com/o/r/pull/901 已合并"))
	wantTurns(t, "the turn after it", turnCounts{2, 2, 2}, s, todo.ID, f)
	if e, ok := s.turnOf(context.Background(), todo.ID); !ok || e.Key != "turn-2" {
		t.Fatalf("the ledger's turn = %+v, want turn-2", e)
	}
	sweeps(t, s, todo.ID, 3)
	stillTurns(t, "later ticks", turnCounts{2, 2, 2}, s, todo.ID, f)
}

// A meeting's turn in the task's agent is never the task's completion: found by the sweep with no start heard, it is
// left alone (no receipt, no start taken), kept as seen and not read again.
func TestCompletionUnheardMeetingTurn(t *testing.T) {
	needsRecordingModule(t) // a path of the recording module's; outside the bubble, whose skip would not reach the test
	turnBubble(t, unheardMeetingTurn)
}
func unheardMeetingTurn(t *testing.T, s *Service, f *fakeHub, todo Todo) {
	nodeListed(s, f, turnRow(proto.StatusIdle, 1, ""))
	sweeps(t, s, todo.ID, 1)
	if _, err := s.meetingTurnSent("box", "s1", "rec-1", false); err != nil {
		t.Fatal(err)
	}
	s.meetingTurnStarted("box", "s1", true)
	if !s.meetingTurnNow("box", "s1") {
		t.Fatal("no meeting turn marked")
	}
	before, mark := todoNow(s, todo.ID), workMark(s, todo.ID)
	f.setItems(turnPage("turn-1", "会议纪要整理好了", true)...)
	reads := itemReadsCounted(f)
	nodeListed(s, f, turnRow(proto.StatusDone, 3, "会议纪要整理好了"))
	sweeps(t, s, todo.ID, 5)
	stillTurns(t, "a meeting's turn", turnCounts{}, s, todo.ID, f)
	if got := reads.Load(); got != 1 {
		t.Fatalf("%d transcript reads over 5 ticks, want 1", got)
	}
	if now := todoNow(s, todo.ID); !workMark(s, todo.ID).Equal(mark) || now.Stage != before.Stage || now.Supervision.State != before.Supervision.State {
		t.Fatalf("the task was changed for a meeting's turn: start %v → %v, stage %q → %q, %+v", mark, workMark(s, todo.ID), before.Stage, now.Stage, now.Supervision)
	}
}

// A turn the user stopped between a tool and the answer gets no receipt until something is written (the end's own
// rule, taskTurnAwaitingAnswer). Found by the sweep with no start heard, no start is taken for it either, and its
// transcript is read for the look that found it, not tick after tick.
func TestCompletionUnheardStoppedBeforeItsAnswer(t *testing.T) { turnBubble(t, stoppedBeforeItsAnswer) }
func stoppedBeforeItsAnswer(t *testing.T, s *Service, f *fakeHub, todo Todo) {
	nodeListed(s, f, turnRow(proto.StatusIdle, 1, ""))
	sweeps(t, s, todo.ID, 1)
	before, mark := todoNow(s, todo.ID), workMark(s, todo.ID)
	open := turnPage("turn-1", "", false) // the prompt and a tool call
	f.setItems(append(open, proto.Item{ID: "turn-1-stop#0", Kind: proto.KindNotice, Text: userStoppedNotice, TS: time.Now().UTC()})...)
	reads := itemReadsCounted(f)
	nodeListed(s, f, turnRow(proto.StatusDone, 3, ""))
	sweeps(t, s, todo.ID, 5)
	stillTurns(t, "stopped before its answer", turnCounts{}, s, todo.ID, f)
	if got := reads.Load(); got != 2 {
		t.Fatalf("%d transcript reads over 5 ticks, want 2 (the sweep's and the end's own)", got)
	}
	if now := todoNow(s, todo.ID); !workMark(s, todo.ID).Equal(mark) || now.Stage != before.Stage || now.Supervision.State != before.Supervision.State {
		t.Fatalf("the task was changed for a turn that gets no receipt: start %v → %v, stage %q → %q, %+v", mark, workMark(s, todo.ID), before.Stage, now.Stage, now.Supervision)
	}
}

// An unknown row counts as a stopped agent only at the very row its transcript was read at. A row whose transcript
// is written to while the sweep reads (its size moved) is not taken on that look, with no start taken for it; the
// next tick looks at the row as it is then, and the turn is taken up once.
func TestCompletionUnknownRowMovesDuringTheLook(t *testing.T) { turnBubble(t, rowMovesDuringTheLook) }
func rowMovesDuringTheLook(t *testing.T, s *Service, f *fakeHub, todo Todo) {
	nodeListed(s, f, turnRow(proto.StatusUnknown, 1, ""))
	sweeps(t, s, todo.ID, 1)
	mark := workMark(s, todo.ID)
	f.setItems(turnPage("turn-1", "修好了", true)...)
	nodeListed(s, f, turnRow(proto.StatusUnknown, 3, "修好了"))
	var once sync.Once
	f.hookReads(receiptHooks{before: func(int) {
		once.Do(func() { f.setSessions("box", turnRow(proto.StatusUnknown, 4, "修好了")) }) // written to under the read
	}})
	sweeps(t, s, todo.ID, 1)
	if n := countTurns(t, s, todo.ID, f); n != (turnCounts{}) || !workMark(s, todo.ID).Equal(mark) {
		t.Fatalf("taken on a row that moved under the look: %+v, start %v → %v", n, mark, workMark(s, todo.ID))
	}
	sweeps(t, s, todo.ID, 1)
	wantTurns(t, "the next tick, at the row as it is", oneEach, s, todo.ID, f)
	sweeps(t, s, todo.ID, 3)
	stillTurns(t, "later ticks", oneEach, s, todo.ID, f)
}

// The row the sweep read and the rows the end's own looks get later are the same row as long as the transcript's
// size is: a node's later list can carry another time for a transcript that did not change (its metadata is read a
// few seconds late). An unknown row is still the stopped agent its transcript showed, in the same look and through
// the judgment, and the list that only changed the time costs no second read.
func TestCompletionUnknownRowListedAgainWithALaterTime(t *testing.T) { turnBubble(t, listedLater) }
func listedLater(t *testing.T, s *Service, f *fakeHub, todo Todo) {
	nodeListed(s, f, turnRow(proto.StatusUnknown, 1, ""))
	sweeps(t, s, todo.ID, 1)
	f.setItems(turnPage("turn-1", "修好了", true)...)
	row := turnRow(proto.StatusUnknown, 3, "修好了")
	nodeListed(s, f, row)
	var reads atomic.Int32
	f.hookReads(receiptHooks{beforeCall: func(call DeviceCall) {
		if call.Device != "box" {
			return // the main conversation's relay confirmation is not a read of this Agent's transcript
		}
		later := row
		later.UpdatedAt = row.UpdatedAt.Add(time.Duration(reads.Add(1)) * 3 * time.Second) // listed again with a later time, at every read
		f.setSessions("box", later)
	}})
	sweeps(t, s, todo.ID, 1)
	wantTurns(t, "one look", oneEach, s, todo.ID, f)
	if now := todoNow(s, todo.ID); now.Check == nil || now.Check.Verdict != verdictDone {
		t.Fatalf("the judgment did not land on the first look: %+v", now.Check)
	}
	turnsQuiet(t, s, todo.ID)
	handled := reads.Load()
	sweeps(t, s, todo.ID, 4)
	stillTurns(t, "later ticks", oneEach, s, todo.ID, f)
	if got := reads.Load(); got != handled || f.judged != 1 {
		t.Fatalf("%d more transcript reads and %d judgments for a row whose time alone moved, want none and 1", got-handled, f.judged)
	}
}

// lateStart has a start of todo's work land while the judge is asked, n times: the judgment of the turn that just
// ended does not land then (autoFinishTask: the work changed while it was judged).
func lateStart(s *Service, f *fakeHub, todo string, n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	reply := f.judge
	f.judgeBy = func(string) string {
		if n > 0 {
			n--
			s.tasks.mu.Lock()
			s.tasks.working[todo] = time.Now()
			s.tasks.mu.Unlock()
		}
		return reply
	}
}

// A judgment that did not land (a start told late changed the task's work while the judge was asked, and no turn
// came of it) is asked again by the sweep: the turn still ends with one receipt, one judgment written and one
// supervision message.
func TestCompletionJudgmentThatDidNotLand(t *testing.T) {
	shortTurnRetries(t, time.Millisecond)
	s, f, todo := newSupervisedService(t)
	nodeListed(s, f, turnRow(proto.StatusIdle, 1, ""))
	sweeps(t, s, todo.ID, 1)
	lateStart(s, f, todo.ID, 1)
	f.setItems(turnPage("turn-1", "修好了", true)...)
	nodeListed(s, f, turnRow(proto.StatusDone, 3, "修好了"))
	sweeps(t, s, todo.ID, 1)
	if now := todoNow(s, todo.ID); now.Check != nil || f.judged != 1 {
		t.Fatalf("the first judgment landed: %+v after %d calls", now.Check, f.judged)
	}
	// The looks' retry spacing is turnRetryBase doubled; a ticker paces the sweeps at that same interval.
	pace := time.NewTicker(2 * time.Millisecond)
	defer pace.Stop()
	for range 4 {
		<-pace.C
		sweeps(t, s, todo.ID, 1)
	}
	wantTurns(t, "asked again", turnCounts{receipts: 1, judgments: 2, messages: 1}, s, todo.ID, f)
	waitFor(t, "the review to wait", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })
	if now := todoNow(s, todo.ID); now.Check == nil || now.Check.Verdict != verdictDone {
		t.Fatalf("no judgment on the todo: %+v", now.Check)
	}
	for range 4 {
		<-pace.C
		sweeps(t, s, todo.ID, 1)
	}
	stillTurns(t, "later ticks", turnCounts{receipts: 1, judgments: 2, messages: 1}, s, todo.ID, f)
}

// A judgment that never lands is not asked for ever: after turnJudgeTries more tries the turn is told unjudged, once,
// and the sweep is done with it.
func TestCompletionJudgmentThatNeverLands(t *testing.T) {
	shortTurnRetries(t, time.Millisecond)
	s, f, todo := newSupervisedService(t)
	nodeListed(s, f, turnRow(proto.StatusIdle, 1, ""))
	sweeps(t, s, todo.ID, 1)
	lateStart(s, f, todo.ID, 1000)
	f.setItems(turnPage("turn-1", "修好了", true)...)
	reads := itemReadsCounted(f)
	nodeListed(s, f, turnRow(proto.StatusDone, 3, "修好了"))
	// Past the spacing of the looks (this test's turnRetryBase, doubled); a ticker paces the sweeps at that interval.
	pace := time.NewTicker(20 * time.Millisecond)
	defer pace.Stop()
	for range turnJudgeTries + 4 {
		sweeps(t, s, todo.ID, 1)
		<-pace.C
	}
	want := turnCounts{receipts: 1, judgments: 1 + turnJudgeTries, messages: 1}
	wantTurns(t, "told unjudged", want, s, todo.ID, f)
	if e, ok := s.turnOf(context.Background(), todo.ID); !ok || e.Judged == nil || e.Judged.Err == "" || e.Signal == nil || e.Signal.Kind != sigUnjudged {
		t.Fatalf("the ledger's turn = %+v, want it told unjudged", e)
	}
	turnsQuiet(t, s, todo.ID)
	done := reads.Load()
	for range 5 {
		sweeps(t, s, todo.ID, 1)
		<-pace.C
	}
	stillTurns(t, "later ticks", want, s, todo.ID, f)
	if got := reads.Load(); got != done {
		t.Fatalf("%d more transcript reads after the turn was told unjudged, want none", got-done)
	}
}

// feedDown is a database whose feed cannot be asked while down is set.
type feedDown struct {
	DB   *db.DB
	down atomic.Bool
}

func (d *feedDown) FeedItem(ctx context.Context, id string) (*db.FeedRow, error) {
	if d.down.Load() {
		return nil, errors.New("the database did not answer")
	}
	return d.DB.FeedItem(ctx, id)
}

// The end of a turn the ledger has is told again while the feed cannot be asked for its receipt: the ledger's word
// stands. No second notice and no second judgment over a database error; the judgment it has is put back.
func TestCompletionRepeatedEndWhileTheFeedIsDown(t *testing.T) {
	st := &feedDown{DB: taskRecoveryDatabase(t)}
	s, f, todo := newSupervisedServiceOn(t, overrideDB(st.DB, st))
	nodeListed(s, f, turnRow(proto.StatusIdle, 1, ""))
	before := workMark(s, todo.ID)
	nodeListed(s, f, turnRow(proto.StatusWorking, 2, ""))
	startTaken(t, s, todo.ID, before)
	f.setItems(turnPage("turn-1", "修好了", true)...)
	done := turnRow(proto.StatusDone, 3, "修好了")
	nodeListed(s, f, done)
	wantTurns(t, "the turn", oneEach, s, todo.ID, f)
	waitFor(t, "the review to wait", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })
	turnsQuiet(t, s, todo.ID)
	notices := len(f.notices())

	st.down.Store(true)
	before = workMark(s, todo.ID)
	nodeListed(s, f, turnRow(proto.StatusWorking, 3, "")) // a list from before the end, arriving late
	startTaken(t, s, todo.ID, before)
	nodeListed(s, f, done)
	waitFor(t, "the judgment to be put back", func() bool {
		now := todoNow(s, todo.ID)
		return now.Check != nil && now.Supervision.State == reviewPending
	})
	turnsQuiet(t, s, todo.ID)
	st.down.Store(false)
	stillTurns(t, "the same end again, the feed down", oneEach, s, todo.ID, f)
	if got := len(f.notices()); got != notices {
		t.Fatalf("%d notices, want the %d there were: the turn was handled a second time", got, notices)
	}
}

// With the fleet the manager's own, the rows of a computer that is away are its copy of the node's last list, marked
// unknown: the sweep asks that computer nothing, tick after tick, and looks once it is back.
func TestTurnSweepLeavesAComputerThatIsAwayAlone(t *testing.T) {
	ft := newFleetTestNoStore(t)
	node := ft.d.add("box", "Box")
	away := func(is bool) {
		ft.d.mu.Lock()
		node.away = is
		ft.d.mu.Unlock()
	}
	linked := time.Now().Add(-time.Hour)
	task := Todo{ID: "todo_away", Origin: "conv1", CreatedAt: linked, Supervision: &Supervision{Supervisor: "conv1"},
		Agents: []TodoAgent{{MachineID: "box", SessionID: "s1", LinkedAt: linked}}}
	row := turnRow(proto.StatusUnknown, 3, "修好了") // as its rows are kept when its connection ends
	ft.f.setSessions("box", row)
	ft.f.setItems(turnPage("turn-1", "", false)...) // a turn still open: one read, and the look is done
	reads := itemReadsCounted(ft.f)
	away(true)
	for range 5 {
		ft.s.watchTurn(context.Background(), task, []proto.Session{row})
		turnsQuiet(t, ft.s, task.ID)
	}
	if got := reads.Load(); got != 0 {
		t.Fatalf("%d transcript reads on a computer that is away, want none", got)
	}
	away(false)
	for range 3 {
		ft.s.watchTurn(context.Background(), task, []proto.Session{row})
		turnsQuiet(t, ft.s, task.ID)
	}
	if got := reads.Load(); got != 1 {
		t.Fatalf("%d transcript reads once it is back, want 1 (the row did not move after it)", got)
	}
}

// Antigravity sessions recover missed completions both via structured agy_turn_end turn_duration items and via
// the StatusDone fallback for historical transcripts without turn_duration, and working -> unknown -> done delivers
// completion on the live fleet path without waiting for the sweep.
func TestCompletionAntigravityTurnEndAndRecovery(t *testing.T) {
	agyRow := func(status string, rev int64, text string) proto.Session {
		row := turnRow(status, rev, text)
		row.Agent = "antigravity"
		row.Launcher = "antigravity"
		return row
	}
	agyPage := func(id, reply string, withTurnDuration bool) []proto.Item {
		at := turnStamp().UTC()
		items := []proto.Item{
			{ID: id + "-u#0", Kind: proto.KindText, Role: "user", Text: "Investigate issue", TS: at},
			{ID: id + "-a#0", Kind: proto.KindText, Role: "assistant", Text: reply, TS: at},
		}
		if withTurnDuration {
			items = append(items, proto.Item{
				ID: id + "-a#turn_duration", Kind: "turn_duration", Role: "system", TS: at,
				TurnDuration: &proto.TurnDuration{DurationMS: 0, Source: "agy_turn_end", ParentUUID: id + "-a", UserItemID: id + "-u#0"},
			})
		}
		return items
	}

	runTurnBubble(t, "recoverTurn with agy_turn_end turn_duration while status unknown", func(t *testing.T, s *Service, f *fakeHub, todo Todo) {
		ctx := context.Background()
		nodeListed(s, f, agyRow(proto.StatusUnknown, 1, ""))
		sweeps(t, s, todo.ID, 1) // start the turn ledger before the turn finishes
		f.setItems(agyPage("t1", "Root cause fixed.", true)...)
		row := agyRow(proto.StatusUnknown, 2, "Root cause fixed.")
		nodeListed(s, f, row)
		s.superviseWatch(ctx, time.Now())
		wantTurns(t, "recoverTurn with agy_turn_end", oneEach, s, todo.ID, f)
		sweeps(t, s, todo.ID, 2)
		stillTurns(t, "no duplicate after later sweeps", oneEach, s, todo.ID, f)
	})

	runTurnBubble(t, "recoverTurn compatibility fallback for legacy StatusDone transcript without turn_duration", func(t *testing.T, s *Service, f *fakeHub, todo Todo) {
		ctx := context.Background()
		nodeListed(s, f, agyRow(proto.StatusIdle, 1, ""))
		sweeps(t, s, todo.ID, 1) // start the turn ledger before the turn finishes
		f.setItems(agyPage("legacy1", "Completed on older runtime.", false)...)
		// StatusUnknown without turn_duration must not falsely recover.
		nodeListed(s, f, agyRow(proto.StatusUnknown, 2, "Completed on older runtime."))
		s.superviseWatch(ctx, time.Now())
		stillTurns(t, "legacy unknown without turn_duration", turnCounts{}, s, todo.ID, f)
		// Once the runtime explicitly reports StatusDone, recoverTurn accepts the completed assistant reply.
		done := agyRow(proto.StatusDone, 2, "Completed on older runtime.")
		nodeListed(s, f, done)
		s.superviseWatch(ctx, time.Now())
		wantTurns(t, "legacy done fallback", oneEach, s, todo.ID, f)
		sweeps(t, s, todo.ID, 2)
		stillTurns(t, "no duplicate after legacy fallback", oneEach, s, todo.ID, f)
	})

	t.Run("working -> unknown -> done and working -> unknown -> unknown -> idle trigger supervision completion", func(t *testing.T) {
		for _, terminal := range []string{proto.StatusDone, proto.StatusIdle} {
			runTurnBubble(t, terminal, func(t *testing.T, s *Service, f *fakeHub, todo Todo) {
				ctx := context.Background()
				nodeListed(s, f, agyRow(proto.StatusIdle, 1, ""))
				before := workMark(s, todo.ID)
				nodeListed(s, f, agyRow(proto.StatusWorking, 2, ""))
				startTaken(t, s, todo.ID, before)
				f.setItems(agyPage("t2-"+terminal, "Completed across transient unknown.", true)...)
				nodeListed(s, f, agyRow(proto.StatusUnknown, 3, "Completed across transient unknown."))
				if terminal == proto.StatusIdle {
					nodeListed(s, f, agyRow(proto.StatusUnknown, 3, "Completed across transient unknown."))
				}
				nodeListed(s, f, agyRow(terminal, 3, "Completed across transient unknown."))
				wantTurns(t, "fleet working -> unknown -> "+terminal, oneEach, s, todo.ID, f)
				s.superviseWatch(ctx, time.Now())
				stillTurns(t, "sweep does not duplicate fleet edge", oneEach, s, todo.ID, f)
			})
		}
	})
}

// #33827 P1: the write-boundary re-read sees a working edge newer than the settled round.
func TestStaleAcceptRoundRevalidatedAtWork(t *testing.T) {
	s := newTestService(t, newFakeHub())
	id, marker, work := "todo_p1_revalidate", time.Now().Add(-time.Hour), time.Now().Add(-59*time.Minute)
	s.tasks.turns.mu.Lock()
	s.tasks.turns.loaded = true
	s.tasks.turns.doc.Turns = map[string]taskTurn{id: {State: turnDone, Work: work, Judged: &turnJudged{}}}
	s.tasks.turns.mu.Unlock()
	s.tasks.working[id] = work
	if err := s.staleAcceptRefusalAtWork(id, reviewAccepted, true, true, &marker); err != nil {
		t.Fatalf("settled round at current edge must supersede marker: %v", err)
	}
	s.tasks.working[id] = time.Now().Add(time.Hour) // a turn start landed after any pre-lock snapshot
	if err := s.staleAcceptRefusalAtWork(id, reviewAccepted, true, true, &marker); err == nil {
		t.Fatal("newer working edge at the write boundary must refuse acceptance")
	}
}
