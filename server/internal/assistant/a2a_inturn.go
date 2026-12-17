package assistant

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convinturn"
	"github.com/nwverse/persona/server/internal/assistant/inturn"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// inTurnNote is one in-turn entry: a child report, a held card, or a conversation relay (conv); each carries its
// delivery text, and the conv kind claims its durable relay queue entry by id when shown.
type inTurnNote struct {
	task, card string
	seq        int
	at         time.Time
	text       string
	relayed    bool // a chain card whose relay is queued too (relayChainCard)
	conv       *relayMsg
}

// a2aHoldInTurn keeps event i of task t, a child's report to assistant conversation to that cannot be delivered now,
// for that conversation's next tool call. A request (a message) is not a report and is never kept.
func (s *Service) a2aHoldInTurn(ctx context.Context, t *a2aTask, i int, to, from a2aRef, sess proto.Session) {
	e := t.Events[i]
	if e.Kind == "message" || !sess.Assistant || e.Delivery != a2aQueued || to.Session == "" {
		return
	}
	body, err := s.budgetA2AReceipt(ctx, t, &e, to, from)
	if err != nil {
		return
	}
	event := e
	event.Text = body
	s.a2aInTurn.Hold(to.Session, a2aDeliveryID(t.ID, e.Seq), time.Now(), inTurnNote{task: t.ID, seq: e.Seq,
		text: a2aPrompt(t, &event, from, string(s.lang(ctx)), "")})
	s.signalInTurn(ctx, to.Machine, to.Session)
}

// Ordinary messages stay in the durable queue. Verified quotes also
// need a book entry to suppress their separate owner notice.
func (s *Service) holdConversationInTurn(ctx context.Context, machine, to string, msg relayMsg) {
	if msg.Tool != "conversation_send" || to == "" {
		return
	}
	if msg.Quote != nil {
		text := relayText(msg, s.quoteWords(ctx, msg.Quote))
		s.a2aInTurn.Hold(to, convinturn.Key(relayMsgID(to, msg)), msg.At, inTurnNote{at: msg.At, text: text, conv: &msg})
	}
	s.signalInTurn(ctx, machine, to)
}

func (m relayMsg) readyInTurn(now time.Time) bool {
	return m.Tool == "conversation_send" && m.Quote == nil && !m.Due.After(now) && m.TriedAt.IsZero() &&
		!m.DeliveryQueued && !m.NoWake && !m.DeferredWake && !m.Withdrawn && m.DoubtedAt.IsZero()
}

func (s *Service) pendingInTurn(id string, except convinturn.Reservation) bool {
	if s.a2aInTurn.HasMatching(id, nil) {
		return true
	}
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	for _, m := range b.st.Queue[id] {
		if m.readyInTurn(now) && !except.Includes(relayMsgID(id, m)) {
			return true
		}
	}
	return false
}

func (s *Service) signalInTurn(ctx context.Context, machine, id string) {
	if _, ok := s.physicalDevices().(mcpWaitNotifier); !ok {
		return
	}
	target := id
	if c, err := s.logicalPickConversation(ctx, machine, id); err != nil {
		return
	} else if c != nil {
		a, _ := c.Active()
		machine, target = a.MachineID, a.SessionID
	}
	s.a2aInTurn.Signal(s.physicalDevices(), machine, target, func() bool { return s.pendingInTurn(id, nil) })
}

func (s *Service) pullInTurn(ctx context.Context, machine string, q assistantwire.InTurnQuery) (assistantwire.InTurnReply, error) {
	id := q.SessionID.String()
	_, guest, err := s.guestOf(ctx, machine, id)
	if err != nil || guest || !s.assistantCaller(ctx, machine, id) || !s.listedAssistant(machine, id) || s.isShadowedAssistant(s.settings(ctx), machine, id) {
		return assistantwire.InTurnReply{}, errors.New("unverified in-turn session")
	}
	return s.a2aInTurn.Pull(ctx, machine, q, func(budget int) (string, bool, func(bool)) {
		block, claim := s.claimInTurn(ctx, nil, id, true, budget, true)
		return block, s.pendingInTurn(id, claim.reserved), func(delivered bool) {
			keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			if delivered && len(claim.reserved) > 0 {
				s.deliverInTurn(keep, id, s.takeQueued(id, false, false, func(m relayMsg) bool { return claim.reserved.Includes(relayMsgID(id, m)) }))
			}
			s.finishWakeInTurn(keep, nil, claim, a2aDelivered, "hook delivery not acknowledged", !delivered)
			if !delivered && block != "" {
				s.signalInTurn(keep, machine, id)
			}
		}
	})
}

func (s *Service) a2aAttachInTurn(ctx context.Context, session string, res proto.ToolResult, machine ...string) proto.ToolResult {
	budget, ok := inturn.InlineBudget(res)
	if !ok {
		return res
	}
	if merged := s.inTurnBlock(ctx, session, true, budget); merged != "" {
		res.Content = append(res.Content, proto.Content{Type: "text", Text: merged})
		if len(machine) > 0 {
			s.signalInTurn(ctx, machine[0], session)
		}
	}
	return res
}

// Tool results share a single claim. The hook keeps it through the socket
// acknowledgement. MCP can complete it synchronously.
func (s *Service) inTurnBlock(ctx context.Context, session string, includeConv bool, maxBytes int) string {
	if !s.a2aInTurn.Begin(session) {
		return ""
	}
	defer s.a2aInTurn.End(session)
	block, _ := s.claimInTurn(ctx, nil, session, includeConv, maxBytes, false)
	return block
}

type wakeInTurnClaim struct {
	session         string
	reports, quotes []inTurnNote
	cards           []claimedWakeCard
	reserved        convinturn.Reservation
}
type claimedWakeCard struct {
	inTurnNote
	prevSince, prevInTurn time.Time
	relays                []relayMsg
}

func (c wakeInTurnClaim) empty() bool { return len(c.reports)+len(c.cards)+len(c.quotes) == 0 }

func (s *Service) takeInTurnForWake(ctx context.Context, st a2aStore, session string) (string, wakeInTurnClaim) {
	return s.claimInTurn(ctx, st, session, false, 0, true)
}

func (s *Service) deliverInTurn(ctx context.Context, id string, msgs []relayMsg) {
	if len(msgs) == 0 {
		return
	}
	for _, m := range msgs {
		s.relayDelivered(ctx, id, m)
	}
	s.publish(ctx)
}

// A wake has no inline ceiling and leaves conversation relays untouched.
// A hook uses the wake's reversible report and card transitions, and pins
// relay identities in place until its reply reaches the waiting process.
func (s *Service) claimInTurn(ctx context.Context, st a2aStore, session string, includeConv bool, maxBytes int, deferCommit bool) (string, wakeInTurnClaim) {
	claim := wakeInTurnClaim{session: session}
	if session == "" {
		return "", claim
	}
	now := time.Now()
	var texts []string
	var notes []inTurnNote
	accept := func(n inTurnNote) bool { return includeConv || n.conv == nil }
	if deferCommit && !includeConv {
		notes = s.a2aInTurn.TakeMatching(session, now, accept)
	} else {
		notes = s.a2aInTurn.TakeFitting(session, now, accept, func(n inTurnNote) string { return n.text }, maxBytes)
	}
	if deferCommit && includeConv {
		claim.reserved = convinturn.Reservation{}
	}
	for _, n := range notes {
		switch {
		case n.conv != nil:
			once := relayMsgID(session, *n.conv)
			taken := s.takeQueued(session, true, deferCommit, func(m relayMsg) bool {
				return m.Tool == "conversation_send" && m.TriedAt.IsZero() && relayMsgID(session, m) == once
			})
			if len(taken) == 0 {
				// Retain a failed claim only while the original is still waiting.
				b := &s.relays
				b.mu.Lock()
				for _, m := range b.st.Queue[session] {
					if m.TriedAt.IsZero() && relayMsgID(session, m) == once {
						s.a2aInTurn.Hold(session, convinturn.Key(once), n.at, n)
						break
					}
				}
				b.mu.Unlock()
				continue
			}
			if deferCommit {
				claim.reserved.Add(once)
				claim.quotes = append(claim.quotes, n)
			} else {
				s.deliverInTurn(ctx, session, taken)
			}
		case n.card != "":
			var dropped []relayMsg
			if n.relayed {
				dropped = s.takeQueued(session, false, false, func(m relayMsg) bool { return m.CardRouted && m.Card == n.card && m.At.Equal(n.at) })
				if len(dropped) == 0 {
					continue
				}
			}
			since, prev, ok := s.cardShownInTurnWithPrev(session, n.card, n.at, deferCommit)
			if !ok {
				continue
			}
			if deferCommit {
				claim.cards = append(claim.cards, claimedWakeCard{n, since, prev, dropped})
			}
		default:
			if st == nil {
				st, _ = s.a2aStore()
			}
			if st == nil {
				continue
			}
			delivery := a2aDelivered
			if deferCommit {
				delivery = a2aSending
			}
			ok, err := s.changeInTurnReport(ctx, st, n, a2aQueued, delivery, "")
			if err != nil {
				s.logf("A2A %s: keep the report for its delivery: %v", a2aDeliveryID(n.task, n.seq), err)
				s.a2aInTurn.Hold(session, a2aDeliveryID(n.task, n.seq), now, n)
			}
			if !ok {
				continue
			}
			if deferCommit {
				claim.reports = append(claim.reports, n)
			}
		}
		texts = append(texts, n.text)
	}
	if includeConv && s.queuedFor(session) > 0 {
		words := s.quoteWords(ctx, nil)
		prefix := inturn.NewPrefix(texts, maxBytes)
		taken := s.takeQueued(session, true, deferCommit, func(m relayMsg) bool {
			return !prefix.Blocked() && m.readyInTurn(now) && prefix.Add(relayText(m, words))
		})
		if len(taken) > 0 {
			texts = prefix.Texts()
			if deferCommit {
				for _, m := range taken {
					claim.reserved.Add(relayMsgID(session, m))
				}
			} else {
				s.deliverInTurn(ctx, session, taken)
			}
		}
	}
	return inturn.Merge(texts), claim
}

func (s *Service) finishWakeInTurn(ctx context.Context, st a2aStore, claim wakeInTurnClaim, receipt, reason string, noDelivery bool) {
	id := claim.session
	if st == nil && len(claim.reports) > 0 {
		st, _ = s.a2aStore()
	}
	for _, n := range claim.reports {
		if st == nil {
			break
		}
		var err error
		if noDelivery {
			var restored bool
			restored, err = s.changeInTurnReport(ctx, st, n, a2aSending, a2aQueued, reason)
			if restored {
				s.a2aInTurn.Hold(id, a2aDeliveryID(n.task, n.seq), time.Now(), n)
			}
		} else {
			if receipt != a2aUncertain {
				receipt = a2aDelivered
			}
			err = s.a2aReceipt(ctx, st, n.task, n.seq, receipt)
		}
		if err != nil {
			s.logf("A2A %s: settle in-turn report: %v", a2aDeliveryID(n.task, n.seq), err)
		}
	}
	for _, c := range claim.cards {
		if !noDelivery {
			s.commitCardShownInTurnWake(id, c.card, c.at)
		} else if s.undoCardShownInTurn(id, c.card, c.at, c.prevSince, c.prevInTurn) {
			if s.restoreQueued(id, c.relays) {
				s.publish(ctx)
			}
			s.a2aInTurn.Hold(id, "card:"+c.card, time.Now(), c.inTurnNote)
		}
	}
	if noDelivery {
		for _, n := range claim.quotes {
			s.a2aInTurn.Hold(id, convinturn.Key(relayMsgID(id, *n.conv)), n.at, n)
		}
	}
}

// Compare and save against the same durable event as turn-end delivery.
// A failed send cannot revive a report superseded while it was in flight.
func (s *Service) changeInTurnReport(ctx context.Context, st a2aStore, n inTurnNote, from, to, reason string) (bool, error) {
	for range 5 {
		t, err := decodeA2A(st.A2AGet(ctx, n.task))
		if err != nil || t == nil {
			return false, err
		}
		i := a2aEventIndex(t, n.seq)
		if i < 0 {
			return false, nil
		}
		e := &t.Events[i]
		if e.Kind == "message" || e.Delivery != from {
			return false, nil
		}
		e.Delivery, e.DeliveryReason = to, reason
		switch to {
		case a2aSending:
			e.Attempted = time.Now().UTC()
		case a2aQueued:
			e.Attempted = time.Time{}
			if a2aReportSuperseded(t, i) {
				e.Delivery, e.DeliveryReason = a2aDiscarded, ""
			}
		}
		if err = s.a2aSave(ctx, st, t); errors.Is(err, errA2AConflict) {
			continue
		} else if err != nil {
			return false, err
		}
		if to == a2aDelivered {
			s.a2aRecordDeliveredHop(ctx, t, *e)
			s.a2aSignal()
		}
		return e.Delivery == to, nil
	}
	return false, errA2AConflict
}

func a2aReportSuperseded(t *a2aTask, idx int) bool {
	return relaypriority.Superseded(t.Events, idx)
}
