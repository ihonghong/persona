package hookreceipt

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/wireids"
)

// A signal is a hint only. Advance the revision even during a pull so
// its late, empty answer cannot clear a newer notification.
type signal struct {
	revision         uint64
	pulling, pending bool
	until            time.Time
}

func (q *Queue) Signal(event string, raw json.RawMessage) bool {
	if event != assistantwire.EventInTurn {
		return false
	}
	var ev assistantwire.InTurnSignal
	if json.Unmarshal(raw, &ev) == nil && ev.SessionID != "" {
		q.mark(ev.SessionID.String(), ev.Pending)
	}
	return true
}

func (q *Queue) mark(id string, pending bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.signals == nil {
		q.signals = make(map[string]*signal)
	}
	now := time.Now()
	for k, v := range q.signals {
		if !v.pulling && now.After(v.until) {
			delete(q.signals, k)
		}
	}
	s := q.signals[id]
	if s == nil {
		s = &signal{}
		q.signals[id] = s
	}
	s.revision++
	s.pending = pending
	s.until = now.Add(time.Hour)
	if !pending && !s.pulling {
		delete(q.signals, id)
	}
}

type callFunc func(context.Context, string, any, any) error

// Attach spends no round trip (or process lookup) on a clean session.
// A failed pull leaves both the existing receipt and the dirty bit intact.
// Only a complete write to the waiting hook may acknowledge the claim.
func (q *Queue) Attach(ctx context.Context, id, tool string, out any, owns func(string) bool, call callFunc) (any, func()) {
	if _, persona := compat.PersonaMCPTool(tool); persona || tool == "" {
		return out, nil
	}
	q.mu.Lock()
	s := q.signals[id]
	if s == nil || !s.pending || s.pulling || time.Now().After(s.until) {
		q.mu.Unlock()
		return out, nil
	}
	rev := s.revision
	s.pulling = true
	q.mu.Unlock()
	more := true
	defer func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		s.pulling = false
		if s.revision == rev {
			s.pending = more
		}
		if !s.pending {
			delete(q.signals, id)
		}
	}()
	if owns == nil || !owns(id) || ctx.Err() != nil {
		return out, nil
	}
	receipt, ok := out.(result)
	if out != nil && !ok {
		return out, nil
	}
	text := receipt.Output.Text
	if text != "" {
		text += "\n\n"
	}
	req := assistantwire.InTurnQuery{SessionID: wireids.SessionID(id), Used: len(text)}
	// The hook client has a two-second total deadline, including event reporting.
	pull, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	var reply assistantwire.InTurnReply
	if err := call(pull, assistantwire.NodeInTurn, req, &reply); err != nil || pull.Err() != nil || (reply.Block == "") != (reply.Receipt == "") {
		return out, nil
	}
	more = reply.More
	if reply.Block == "" {
		return out, nil
	}
	receipt.Output.Event = "PostToolUse"
	receipt.Output.Text = text + reply.Block
	return receipt, func() {
		req.Receipt = reply.Receipt
		for range 2 {
			ack, stop := context.WithTimeout(context.Background(), time.Second)
			err := call(ack, assistantwire.NodeInTurn, req, nil)
			stop()
			if err == nil {
				return
			}
		}
		q.mark(id, true)
	}
}
