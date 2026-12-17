package assistant

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// ownerResultCompactTail reports whether the newer start that turnStartHeard
// hears is only the runtime's context-compaction fragment appended after the
// task's already judged result turn.
//
// A compaction rewrites the worker transcript in place: the /compact command
// and the compaction boundary surface as system notices with no user line and
// no assistant turn, and the fleet watcher can observe that fragment as a fresh
// working edge. The working mark then moves past the done receipt reservation
// and the ledger turn's stretch is re-settled to the newer mark, so
// turnStartHeard reports an unclosed start even though no new work exists.
//
// The predicate is deliberately strict. It only clears the start-heard gate
// when every condition below holds; anything that could be a real resume (a new
// prompt, assistant activity, a tool call, an unreadable or partial page, an
// unsettled agent) keeps the gate closed and the bare accept is refused as
// before. The downstream delivery chain still proves the result was delivered
// (settled rows, raw session state, agent turn end, history reply or live
// supervision round with a substantive result).
func (s *Service) ownerResultCompactTail(ctx context.Context, t Todo) bool {
	turn, ok := s.turnOf(ctx, t.ID)
	if !ok || turn.State != turnDone || turn.Key == "" {
		return false
	}
	// The poisoned ledger signature is that the re-settlement of the compact
	// fragment rewrote this turn's stretch to the current working mark. A mere
	// newer Working edge whose new runtime row has not landed yet (the "start
	// heard before the row" resume shape) leaves turn.Work on the old stretch;
	// that case must keep the gate closed.
	if !s.taskWorkCurrent(t.ID, turn.Work) {
		return false
	}
	agents, gone, _, ok := s.ownerResultAgents(ctx, t, turn)
	if !ok || !taskAgentsSettledCurrent(t, s.proveStoppedAgents(ctx, currentTaskAgents(agents, gone)), gone) {
		return false
	}
	for _, agent := range currentTaskAgents(agents, gone) {
		if agent.MachineID != turn.Machine || agent.SessionID != turn.Session {
			continue
		}
		var page historyPage
		meta := &historyPageMeta{}
		if s.call(withHistoryPageMeta(ctx, meta), agent.MachineID, DeviceSessionItems, map[string]any{
			"session_id": agent.SessionID, "turns": 1, "lazy_images": true,
		}, &page) != nil || !ownerResultPageUsable(page, meta, false) || len(page.Items) == 0 {
			return false
		}
		_, last := splitLastTurn(page.Items)
		// The last paged turn must still be the judged result turn itself: its
		// closing duration names the ledger turn key. A real resume appends a
		// newer open or closed turn and this match fails.
		end, closed := turnEndForSession(agent, last)
		if !closed || !turn.of(agent, end) {
			return false
		}
		// Everything after the result turn's closing item must be compaction
		// meta only. Locate the exact duration, stopped notice, or assistant
		// reply close proven above in the full page and inspect the suffix.
		closeIndex := -1
		for i := len(page.Items) - 1; i >= 0; i-- {
			it := page.Items[i]
			if it.Kind == "turn_duration" {
				key := it.ID
				if d := it.TurnDuration; d != nil && d.TurnID != "" {
					key = d.TurnID
				}
				if key == turn.Key {
					closeIndex = i
					break
				}
			}
			if it.Kind == proto.KindNotice && it.Text == userStoppedNotice && it.ID == turn.Key {
				closeIndex = i
				break
			}
			if it.Kind == proto.KindText && it.Role == "assistant" && !it.Narration &&
				it.TS.Equal(end.At) && strings.TrimSpace(it.Text) != "" && "reply:"+it.ID == end.Key {
				closeIndex = i
				break
			}
		}
		if closeIndex < 0 {
			return false
		}
		// Require an actual stable compaction marker in the suffix. An empty
		// suffix is the ordinary stopped-turn state and must not open the gate
		// on its own; the gate's heard condition exists for exactly that race.
		return transcript.CompactionSuffixOnly(page.Items, closeIndex)
	}
	return false
}
