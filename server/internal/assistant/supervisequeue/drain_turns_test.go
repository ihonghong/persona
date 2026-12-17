package supervisequeue

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestDrainTurnsSeparateIdleCallbacks(t *testing.T) {
	now := time.Unix(120, 0)
	idle := []proto.Session{{SessionID: "a", Status: proto.StatusDone}}
	for _, tc := range []struct {
		name string
		busy proto.Session
	}{
		{"working", proto.Session{SessionID: "a", Status: proto.StatusWorking}},
		{"starting", proto.Session{SessionID: "a", Status: proto.StatusIdle, Starting: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var d DrainTurns
			d.Settling("a", now, time.Second)
			d.Begin("a")
			d.Observe(idle, now)
			if d.End("a", true, now, time.Second) {
				t.Fatal("stale idle completed a new turn")
			}
			d.Observe(idle, now)
			d.Observe([]proto.Session{{SessionID: "other", Status: proto.StatusWorking}}, now)
			if got := d.Remaining("a", now.Add(100*time.Millisecond)); got != 900*time.Millisecond {
				t.Fatalf("another idle callback changed the remaining wait to %s", got)
			}
			d.Observe([]proto.Session{tc.busy}, now)
			d.Observe(idle, now)
			if len(d.bySession) != 0 || d.Remaining("a", now) != 0 {
				t.Fatal("a real turn should release without a timer")
			}
		})
	}
}

func TestDrainTurnsFastCompletionAndDroppedStarts(t *testing.T) {
	now := time.Unix(120, 0)
	var d DrainTurns
	d.Settling("a", now, time.Second)
	d.Begin("a")
	d.Observe([]proto.Session{{SessionID: "a", Status: proto.StatusWorking}}, now)
	d.Observe([]proto.Session{{SessionID: "a", Status: proto.StatusDone}}, now)
	if !d.End("a", true, now, time.Second) || len(d.bySession) != 0 {
		t.Fatal("missed a fast turn that completed during the RPC")
	}
	d.Settling("a", now, time.Second)
	d.Begin("a")
	d.End("a", false, now, time.Second)
	if len(d.bySession) != 0 {
		t.Fatal("an unsent or retired head blocked the queue")
	}
	d.Settling("a", now, time.Second)
	d.Begin("a")
	d.End("a", true, now, time.Second)
	d.Observe(nil, now.Add(time.Second))
	if len(d.bySession) != 0 || d.Remaining("a", now.Add(time.Second)) != 0 {
		t.Fatal("a dropped working update stranded the next input")
	}
}

func TestDrainTurnsBacklogHasNoSettlementCallback(t *testing.T) {
	var d DrainTurns
	now := time.Unix(120, 0)
	for i := 0; i < 3; i++ {
		d.Begin("a")
		d.End("a", true, now, time.Second)
		if d.Remaining("a", now) != 0 {
			t.Fatal("a normal idle backlog must drain on the next list")
		}
	}
	d.Settling("a", now, time.Second)
	d.Observe(nil, now.Add(time.Second))
	if len(d.settling) != 0 {
		t.Fatal("orphaned turn state was retained")
	}
}
