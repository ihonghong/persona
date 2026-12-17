package assistant

// What a Feishu run's progress card shows of the run, read from the channels' live state (chanLive), which is the
// core's: the lark module draws the card from it (larkHost.RunProgress).

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
)

// botTargetOf is what a run's conversation is to the chat: replies to the bot's messages about it go there.
func botTargetOf(r *channel.Run) botTarget {
	kind := r.TargetKind
	if kind == "" || kind == targetMain {
		kind = targetPersona
	}
	return botTarget{Kind: kind, MachineID: r.MachineID, SessionID: r.SessionID}
}

// runProgress is what run r's progress card shows besides its steps, now.
func (s *Service) runProgress(r *channel.Run) assistantwire.RunProgress {
	waiting := s.runWaiting(r)
	v := s.runLiveView(r.ID)
	v.Waiting, v.Target = waiting, botTargetOf(r)
	return v
}

// runLiveView is run id's notes and the time now.
func (s *Service) runLiveView(id string) assistantwire.RunProgress {
	c := &s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	if p := c.live[id]; p != nil {
		return p.notes.Snapshot(c.clock())
	}
	return assistantwire.RunProgress{Now: c.clock()}
}

// A projected user input acknowledges receipt. Only the turn's own output
// or tool activity shows that work has started.
func (s *Service) runWaiting(r *channel.Run) string {
	c := &s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	switch p := c.live[r.ID]; {
	case p == nil:
		return ""
	case r.ReceiptPending:
		return "checking"
	case p.from != 0 && (len(p.items) > 0 || p.live != "" || p.notes.HasCalls()):
		return ""
	case p.from != 0 && !p.queued:
		return "received"
	case p.queued || r.Seen:
		return "queued"
	}
	return "preparing"
}
