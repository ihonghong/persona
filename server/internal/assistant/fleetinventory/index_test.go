package fleetinventory_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestLogicalIndexOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var book fleetinventory.Index
		var logs strings.Builder
		logf := func(format string, args ...any) { fmt.Fprintf(&logs, format+"\n", args...) }
		errRead := errors.New("logical index test read failed")
		fail, waitForDeadline := true, false
		loads := 0
		load := func(ctx context.Context) ([]db.LogicalConversation, error) {
			loads++
			if fail {
				if waitForDeadline {
					<-ctx.Done()
					time.Sleep(time.Millisecond) // sleep-ok: models latency after the deadline on the synctest clock
				}
				return nil, errRead
			}
			var segment logwire.Segment
			segment.MachineID, segment.SessionID = "mac", "segment"
			return []db.LogicalConversation{{MachineID: "mac", SessionID: "logical", Segments: []logwire.Segment{segment}}}, nil
		}
		read := func(lastGood bool) ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error) {
			return book.Read(lastGood, load, logf)
		}
		const failurePrefix = "logical conversation index read failed"
		checkLogs := func(failed, recovered int) {
			t.Helper()
			got := logs.String()
			if strings.Count(got, failurePrefix) != failed ||
				strings.Count(got, "logical conversation index reads recovered") != recovered {
				t.Fatalf("want %d failure and %d recovery logs, got %s", failed, recovered, got)
			}
		}
		checkLastFailure := func(timing, fallback string) {
			t.Helper()
			got := logs.String()
			want := failurePrefix + " after " + timing + ": " + errRead.Error() + "; " + fallback + "\n"
			if i := strings.LastIndex(got, failurePrefix); i < 0 || !strings.HasPrefix(got[i:], want) {
				t.Fatalf("want last failure log %q, got %s", want, got)
			}
		}
		for range 2 {
			if _, _, err := read(true); !errors.Is(err, errRead) {
				t.Fatalf("cold cache read returned %v", err)
			}
		}
		checkLogs(1, 0)
		checkLastFailure("0s (deadline: false)", "no index to show")

		fail = false
		_, first, err := read(true)
		root, segment := [2]string{"mac", "logical"}, [2]string{"mac", "segment"}
		if err != nil || first[root] == nil || first[root] != first[segment] {
			t.Fatalf("first good index = %v, %v", first, err)
		}
		lastRead := time.Now()
		checkLogs(1, 1)

		time.Sleep(250 * time.Millisecond) // sleep-ok: gives the snapshot a distinct age on the synctest clock
		if _, cached, err := read(false); err != nil || cached[root] != first[root] || loads != 3 {
			t.Fatalf("fresh cache read = %v, %v after %d loads", cached, err, loads)
		}
		fail, waitForDeadline = true, true
		book.Invalidate()
		for range 2 {
			rows, index, err := read(true)
			if err != nil || len(rows) != 1 || index[root] != first[root] || index[segment] != first[segment] {
				t.Fatalf("last good index = %v, %v, %v", rows, index, err)
			}
		}
		waitForDeadline = false
		if _, _, err := read(false); !errors.Is(err, errRead) {
			t.Fatalf("strict read returned %v", err)
		}
		checkLogs(2, 1)
		checkLastFailure("2.001s (deadline: true)", "showing the last index read 2.251s ago")

		// Expiry is measured from the successful read, even after repeated failures and invalidation.
		time.Sleep(time.Until(lastRead.Add(fleetinventory.MaxStale))) // sleep-ok: advances the synctest clock to expiry
		for range 2 {
			if _, _, err := read(true); !errors.Is(err, errRead) {
				t.Fatalf("expired index read returned %v", err)
			}
		}
		if _, cached := book.Cached(); cached[root] != first[root] {
			t.Fatal("read error discarded the index used by memory-only callers")
		}
		checkLogs(2, 1)

		fail = false
		_, recovered, err := read(true)
		if err != nil || recovered[root] == nil || recovered[root] == first[root] {
			t.Fatalf("recovery did not load a new index: %v, %v", recovered, err)
		}
		book.Invalidate()
		if _, _, err := read(true); err != nil {
			t.Fatal(err)
		}
		checkLogs(2, 2)

		time.Sleep(fleetinventory.MaxStale) // sleep-ok: advances the synctest clock to expiry
		fail = true
		if _, _, err := read(true); !errors.Is(err, errRead) {
			t.Fatalf("first failed read with an expired index returned %v", err)
		}
		checkLogs(3, 2)
		checkLastFailure("0s (deadline: false)", "no index to show")
	})
}

func TestLogicalIndexApplyRevisionsSequentialRootsStayAligned(t *testing.T) {
	var book fleetinventory.Index
	rows := []db.LogicalConversation{
		{MachineID: "mac", SessionID: "a", Revision: 1, Segments: []logwire.Segment{
			revisionSegment("a-active", "a-sid", "active", 2),
		}},
		{MachineID: "mac", SessionID: "b", Revision: 3, Segments: []logwire.Segment{
			revisionSegment("b-active", "b-sid", "active", 4),
		}},
		{MachineID: "mac", SessionID: "c", Revision: 5, Segments: []logwire.Segment{
			revisionSegment("c-active", "c-sid", "active", 6),
		}},
	}
	load := func(context.Context) ([]db.LogicalConversation, error) { return rows, nil }
	_, before, err := book.Read(false, load, nil)
	if err != nil {
		t.Fatal(err)
	}
	oldA, oldB := before[[2]string{"mac", "a"}], before[[2]string{"mac", "b"}]

	book.ApplyRevisions("mac", map[string]int64{"a-sid": 10},
		map[string]map[string]int64{"mac": {"a": 11}})
	book.ApplyRevisions("mac", map[string]int64{"b-sid": 20},
		map[string]map[string]int64{"mac": {"b": 21}})

	_, after := book.Cached()
	a, b, c := after[[2]string{"mac", "a"}], after[[2]string{"mac", "b"}], after[[2]string{"mac", "c"}]
	if a == nil || b == nil || c == nil {
		t.Fatalf("root aliases missing: %+v", after)
	}
	if a.Revision != 11 || a.Segments[0].SourceRevision != 10 {
		t.Fatalf("a = revision %d segment %d, want 11/10", a.Revision, a.Segments[0].SourceRevision)
	}
	if b.Revision != 21 || b.Segments[0].SourceRevision != 20 {
		t.Fatalf("b = revision %d segment %d, want 21/20", b.Revision, b.Segments[0].SourceRevision)
	}
	if c.Revision != 5 || c.Segments[0].SourceRevision != 6 {
		t.Fatalf("c changed: revision %d segment %d", c.Revision, c.Segments[0].SourceRevision)
	}
	if after[[2]string{"mac", "a-sid"}] != a || after[[2]string{"mac", "b-sid"}] != b || after[[2]string{"mac", "c-sid"}] != c {
		t.Fatal("segment alias points at the wrong root after sequential updates")
	}
	if oldA.Revision != 1 || oldA.Segments[0].SourceRevision != 2 ||
		oldB.Revision != 3 || oldB.Segments[0].SourceRevision != 4 {
		t.Fatal("an earlier published snapshot was mutated")
	}
}

func revisionSegment(id, session, state string, revision int64) logwire.Segment {
	var segment logwire.Segment
	segment.ID, segment.MachineID, segment.SessionID = id, "mac", session
	segment.State, segment.SourceRevision = state, revision
	return segment
}

func TestLogicalIndexCoalescesOnlySoftInvalidations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var book fleetinventory.Index
		loads := 0
		load := func(context.Context) ([]db.LogicalConversation, error) {
			loads++
			return []db.LogicalConversation{{MachineID: "mac", SessionID: "logical"}}, nil
		}
		read := func(coalesced bool) {
			t.Helper()
			var err error
			if coalesced {
				_, _, err = book.ReadCoalesced(false, load, nil)
			} else {
				_, _, err = book.Read(false, load, nil)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		read(true)
		if loads != 1 {
			t.Fatalf("initial read loaded %d times", loads)
		}
		book.InvalidateCoalesced()
		book.InvalidateCoalesced()
		time.Sleep(100 * time.Millisecond) // sleep-ok: stays inside the one-second cache TTL
		read(true)
		if loads != 1 {
			t.Fatalf("coalesced list event forced %d loads", loads)
		}
		read(false)
		if loads != 2 {
			t.Fatalf("an ordinary fail-closed read did not flush the soft invalidation: %d loads", loads)
		}
		book.InvalidateCoalesced()
		time.Sleep(1100 * time.Millisecond) // sleep-ok: past the snapshot TTL
		read(true)
		if loads != 3 {
			t.Fatalf("TTL refresh loaded %d times", loads)
		}
		book.InvalidateCoalesced()
		book.Invalidate()
		read(true)
		if loads != 4 {
			t.Fatalf("a structural invalidation was coalesced: %d loads", loads)
		}
	})
}

func TestLogicalIndexApplyRevisionsKeepsStructureAndOldSnapshot(t *testing.T) {
	var book fleetinventory.Index
	activity := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	switchState := &db.ConversationSwitch{OperationID: "op", Phase: "active"}
	rows := []db.LogicalConversation{
		{
			MachineID: "mac", SessionID: "logical", Epoch: 4, History: "logical:h", Revision: 1, UpdatedAt: activity,
			Routes: map[string]db.SegmentRoute{"active": {Runtime: "runtime"}}, Switch: switchState,
			Segments: []logwire.Segment{
				revisionSegment("active", "active-sid", "active", 3),
				revisionSegment("retired", "old-sid", "retired", 7),
			},
		},
		{MachineID: "mac", SessionID: "other", Revision: 2, Segments: []logwire.Segment{
			revisionSegment("other-active", "other-sid", "active", 4),
		}},
	}
	load := func(context.Context) ([]db.LogicalConversation, error) { return rows, nil }
	_, before, err := book.Read(false, load, nil)
	if err != nil {
		t.Fatal(err)
	}
	rootKey := [2]string{"mac", "logical"}
	activeKey := [2]string{"mac", "active-sid"}
	retiredKey := [2]string{"mac", "old-sid"}
	oldRoot := before[rootKey]

	book.ApplyRevisions("mac", map[string]int64{"active-sid": 8},
		map[string]map[string]int64{"mac": {"logical": 9}})
	_, after := book.Cached()
	c := after[rootKey]
	if c == nil || c == oldRoot || after[activeKey] != c || after[retiredKey] != c {
		t.Fatalf("updated aliases do not point at the copied root: %+v", after)
	}
	if c.Revision != 9 || c.Segments[0].SourceRevision != 8 || c.Segments[1].SourceRevision != 7 {
		t.Fatalf("revisions not applied: root=%d segments=%+v", c.Revision, c.Segments)
	}
	if c.Epoch != 4 || c.History != "logical:h" || !c.UpdatedAt.Equal(activity) || c.Switch != switchState ||
		c.Routes["active"].Runtime != "runtime" || c.Segments[0].State != "active" || c.Segments[1].State != "retired" {
		t.Fatalf("structural fields changed under a revision-only update: %+v", c)
	}
	if oldRoot.Revision != 1 || oldRoot.Segments[0].SourceRevision != 3 {
		t.Fatalf("the previously published snapshot was mutated: %+v", oldRoot)
	}
	if after[[2]string{"mac", "other"}].Revision != 2 {
		t.Fatal("another root was updated")
	}

	unchanged := after[rootKey]
	book.ApplyRevisions("mac", map[string]int64{"active-sid": 2},
		map[string]map[string]int64{"mac": {"logical": 3}})
	if _, latest := book.Cached(); latest[rootKey] != unchanged {
		t.Fatal("a delayed lower revision replaced the snapshot")
	}

	rows = []db.LogicalConversation{{
		MachineID: "mac", SessionID: "logical", Epoch: 5, History: "logical:h2", Revision: 10, Deleted: false,
		Segments: []logwire.Segment{
			revisionSegment("new-active", "new-sid", "active", 1),
		},
	}}
	book.Invalidate()
	_, reloaded, err := book.Read(false, load, nil)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded[[2]string{"mac", "new-sid"}] == nil || reloaded[activeKey] != nil || reloaded[retiredKey] != nil ||
		reloaded[[2]string{"mac", "other"}] != nil || reloaded[rootKey].Epoch != 5 {
		t.Fatalf("a structural reload did not replace old aliases and removed roots: %+v", reloaded)
	}
}

func TestLogicalIndexSharesFailedRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var book fleetinventory.Index
		rows := []db.LogicalConversation{{MachineID: "mac", SessionID: "root"}}
		if _, _, err := book.Read(false, func(context.Context) ([]db.LogicalConversation, error) { return rows, nil }, nil); err != nil {
			t.Fatal(err)
		}
		book.Invalidate()
		failure := errors.New("unavailable")
		loads := 0
		release := make(chan struct{})
		load := func(context.Context) ([]db.LogicalConversation, error) {
			loads++
			<-release
			return nil, failure
		}
		for i := range 32 {
			go func() {
				display := i%2 == 0
				got, _, err := book.Read(display, load, nil)
				if display && (err != nil || len(got) != 1) || !display && (!errors.Is(err, failure) || got != nil) {
					t.Errorf("display=%t: got %v, %v", display, got, err)
				}
			}()
		}
		synctest.Wait()
		close(release)
		synctest.Wait()
		if loads != 1 {
			t.Errorf("one failed refresh made %d database calls", loads)
		}
	})
}

func TestLogicalIndexChangesDuringRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var book fleetinventory.Index
		loads := 0
		release := make(chan struct{})
		// A store may reuse unchanged rows and segment arrays across reads.
		stored := []db.LogicalConversation{{MachineID: "mac", SessionID: "root", Revision: 1,
			Segments: []logwire.Segment{revisionSegment("active", "source", "active", 1)}}}
		load := func(context.Context) ([]db.LogicalConversation, error) {
			loads++
			if loads == 2 {
				<-release
			}
			return stored, nil
		}
		old, _, err := book.Read(false, load, nil)
		if err != nil {
			t.Fatal(err)
		}
		book.InvalidateCoalesced()
		for range 32 {
			go func() {
				rows, index, err := book.Read(false, load, nil)
				if err != nil || len(rows) != 1 || rows[0].Revision != 9 || rows[0].Segments[0].SourceRevision != 7 || index[[2]string{"mac", "source"}] != &rows[0] {
					t.Errorf("read during revision update: %v, %v", rows, err)
				}
			}()
		}
		synctest.Wait()
		// Neither the display path nor a revision update should wait for the strict refresh.
		if rows, _, err := book.ReadCoalesced(false, load, nil); err != nil || &rows[0] != &old[0] {
			t.Fatal("lost the fresh display snapshot")
		}
		book.ApplyRevisions("mac", map[string]int64{"source": 7}, map[string]map[string]int64{"mac": {"root": 9}})
		if rows, _ := book.Cached(); rows[0].Revision != 9 || old[0].Revision != 1 {
			t.Fatal("revision was delayed or mutated a published snapshot")
		}
		close(release)
		synctest.Wait()
		if old[0].Revision != 1 || old[0].Segments[0].SourceRevision != 1 {
			t.Fatal("publishing the refreshed index mutated the prior snapshot")
		}
		if loads != 2 {
			t.Fatalf("burst triggered %d refreshes", loads-1)
		}
	})
}

func TestLogicalIndexDiscardsSupersededRead(t *testing.T) {
	var book fleetinventory.Index
	loads := 0
	load := func(context.Context) ([]db.LogicalConversation, error) {
		loads++
		if loads == 1 {
			book.Invalidate()
			return []db.LogicalConversation{{MachineID: "mac", SessionID: "removed"}}, nil
		}
		if rows, _ := book.Cached(); len(rows) != 0 {
			t.Fatal("published the superseded result")
		}
		return nil, nil
	}
	rows, index, err := book.ReadCoalesced(false, load, nil)
	if err != nil || len(rows) != 0 || len(index) != 0 || loads != 2 {
		t.Fatalf("after removal: %v, %v, %d loads", rows, err, loads)
	}
}

func TestLogicalIndexListChangeDuringStrictRead(t *testing.T) {
	var book fleetinventory.Index
	loads := 0
	load := func(context.Context) ([]db.LogicalConversation, error) {
		loads++
		if loads == 1 {
			book.InvalidateCoalesced()
		}
		return nil, nil
	}
	if _, _, err := book.Read(false, load, nil); err != nil || loads != 1 {
		t.Fatalf("an overlapping notification restarted the original read: %d loads, %v", loads, err)
	}
	if _, _, err := book.Read(false, load, nil); err != nil || loads != 2 {
		t.Fatalf("the next strict read missed the notification: %d loads, %v", loads, err)
	}
}

func TestLogicalIndexWaiterKeepsOwnDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var book fleetinventory.Index
		load := func(context.Context) ([]db.LogicalConversation, error) {
			return []db.LogicalConversation{{SessionID: "root"}}, nil
		}
		if _, _, err := book.Read(false, load, nil); err != nil {
			t.Fatal(err)
		}
		book.Invalidate()
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _, err := book.Read(false, func(ctx context.Context) ([]db.LogicalConversation, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			}, nil)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("loader returned %v", err)
			}
		}()
		synctest.Wait()
		// Like a reader joining a retry with only a fraction of its budget left.
		book.SetReadTimeout(100 * time.Millisecond)
		for _, display := range []bool{false, true} {
			start := time.Now()
			rows, _, err := book.Read(display, load, nil)
			if time.Since(start) != 100*time.Millisecond || display && (err != nil || len(rows) != 1) ||
				!display && (!errors.Is(err, context.DeadlineExceeded) || rows != nil) {
				t.Errorf("display=%t after %v: got %d rows, %v", display, time.Since(start), len(rows), err)
			}
		}
		<-done
	})
}
