package integration_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// settleAnswer is the grouping model's answer for the batch c handed last: its messages go to event, and the model
// says they closed it (settled over). The batch counts as related.
func (c *convo) settleAnswer(event string) string {
	type assign struct {
		Message string `json:"message"`
		Event   string `json:"event"`
	}
	type closed struct {
		Event   string `json:"event"`
		Title   string `json:"title"`
		Summary string `json:"summary"`
		Tier    string `json:"tier"`
		Reason  string `json:"reason"`
		Settled string `json:"settled"`
	}
	out := struct {
		Assign []assign `json:"assign"`
		Events []closed `json:"events"`
	}{Events: []closed{{event, "Deploy", "an example", "fyi", "an example", "over"}}}
	c.batchMu.Lock()
	defer c.batchMu.Unlock()
	for _, i := range c.others[c.placed:c.handed] {
		out.Assign = append(out.Assign, assign{c.msgs[i].ID, event})
	}
	c.placed = c.handed
	raw, _ := json.Marshal(out)
	return string(raw)
}

// The grouping model's word on a batch counts as its reading only once the batch's events are written (R3-4): when
// writing the event the batch closed fails at the connector, the event stays open, and the hourly recheck reads the
// batch's message as one no grouping model read, so it asks whether a third party handled the event.
func TestARecheckReadsWhatAGroupingWriteLost(t *testing.T) {
	e := newEnv(t, nil)
	g := e.groupedChat("deploys")
	g.say(e.clock.Now(), "Alice", "Alex Example, please deploy the fix", msgOpt{})
	e.model.set(func(m *model) {
		m.relate = func(string) string {
			return g.relateAnswer(func(text string) bool { return strings.Contains(text, "please deploy") })
		}
	})
	e.round()
	ev := e.item(g)
	if ev.Tier != "action" || ev.Group == nil {
		t.Fatalf("the request: tier %q group %v (want a Needs-you event)", ev.Tier, ev.Group)
	}
	e.clock.Advance(time.Minute)
	e.round() // the recheck looks at the new event: nothing after it yet, the next look is an hour on
	e.clock.Advance(time.Minute)
	e.meta = true // its events are written through the connector from now on, which fails
	g.say(e.clock.Now(), "Dana", "already deployed and verified, nothing left to do", msgOpt{})
	e.model.set(func(m *model) { m.relate = func(string) string { return g.settleAnswer(ev.ID) } })
	e.round()
	if row := e.item(g); row.ID != ev.ID {
		t.Fatalf("the event the model closed is not the open one: %q, want %q", row.ID, ev.ID)
	}
	_, before := e.model.counts()
	e.clock.Advance(61 * time.Minute)
	e.round()
	if _, after := e.model.counts(); after == before {
		t.Fatalf("the recheck after the lost write asked nothing: the batch the write lost counted as read by the model")
	}
}
