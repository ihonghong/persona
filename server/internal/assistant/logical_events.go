package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Physical notifications remain synchronization hints. Only an authoritative pull
// may change a source generation; a delayed notification cannot roll it back.
func (s *Service) NodeEvent(machine, event string, raw json.RawMessage) bool {
	if event == "session.echo" {
		var receipt struct {
			ClientMsgID string `json:"client_msg_id"`
		}
		if json.Unmarshal(raw, &receipt) == nil && strings.HasPrefix(receipt.ClientMsgID, proto.A2ADeliveryPrefix) {
			return true // The Hub hands this receipt back to the physical node.
		}
	}
	s.historySignal(machine, event, raw)
	st, ok := s.store().(logicalConversationStore)
	if !ok {
		return s.nodeEvent(machine, event, raw)
	}
	if event == "interaction.cancel" || event == "interaction.dismiss" {
		var p struct {
			ID        string `json:"id"`
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal(raw, &p) != nil {
			return false
		}
		if routes, ok := s.store().(logicalInteractionStore); ok {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			route, err := routes.ConversationInteraction(ctx, p.ID)
			if err != nil {
				return false
			}
			if route != nil {
				if !s.physicalSameMachine(machine, route.PhysicalMachine) || p.SessionID != "" && p.SessionID != route.PhysicalSession {
					return false
				}
				// One short read checks the card's route is still the active segment's; the event is applied with
				// no transaction open (#18578). A switch cannot pass a pending card, and deletion wins anyway.
				if c, err := checkLogicalEpoch(ctx, st, route.MachineID, route.SessionID, route.Epoch); err == nil {
					if a, ok := c.Active(); ok && s.physicalSameMachine(a.MachineID, route.PhysicalMachine) && a.SessionID == route.PhysicalSession {
						s.nodeEvent(route.MachineID, event, raw)
					}
				}
				return false
			}
		}
	}
	if event == "sessions.changed" {
		if s.devs == nil {
			return s.nodeEvent(machine, event, raw)
		}
		s.logical.index.InvalidateCoalesced()
		rows, index, err := s.readLogicalIndex(false, true)
		if err != nil {
			return false
		}
		roots := map[string]bool{machine: true}
		for _, c := range rows {
			for _, seg := range c.Segments {
				if s.physicalSameMachine(seg.MachineID, machine) {
					roots[c.MachineID] = true
				}
			}
		}
		// Project all affected roots from the same snapshot as the alias lookup.
		sessions := s.devs.Sessions
		if d, ok := s.devs.(*logicalDevices); ok {
			sessions = func(root string) ([]proto.Session, bool) { return d.projectSessions(nil, root, rows, index) }
		}
		for root := range roots {
			if list, known := sessions(root); known {
				s.setSessions(root, list)
			}
		}
		s.historyWake()
		return false
	}
	if event == "sessions.revs" {
		// Do not block a node's reader on a write lock held by an in-flight RPC.
		s.inOrder(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			byMachine, ok := histguard.ProjectRevs(raw, func(sid string, rev int64) (string, string, int64, bool) {
				c, err := s.physicalLogicalConversation(ctx, st, machine, sid)
				if err != nil {
					return "", "", 0, false
				}
				if c == nil {
					return machine, sid, rev, true
				}
				a, found := c.Active()
				if !found || !s.physicalSameMachine(a.MachineID, machine) || a.SessionID != sid || st.ObserveConversationRevision(ctx, a.MachineID, a.SessionID, rev) != nil {
					return "", "", 0, false
				}
				if c, err = s.physicalLogicalConversation(ctx, st, machine, sid); err != nil || c == nil {
					return "", "", 0, false
				}
				return c.MachineID, c.SessionID, c.Revision, true
			})
			if !ok {
				return
			}
			s.logical.index.ApplyRevisions(machine, histguard.PhysicalRevisions(raw), byMachine)
			for root, revs := range byMachine {
				s.logicalEmit(root, event, map[string]any{"revs": revs})
			}
		})
		return false
	}
	var p map[string]json.RawMessage
	if json.Unmarshal(raw, &p) != nil {
		return s.nodeEvent(machine, event, raw)
	}
	var sid string
	_ = json.Unmarshal(p["session_id"], &sid)
	if sid == "" {
		return s.nodeEvent(machine, event, raw)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, err := s.physicalLogicalConversation(ctx, st, machine, sid)
	if err != nil {
		return false
	}
	if c == nil {
		return s.nodeEvent(machine, event, raw)
	}
	a, found := c.Active()
	if c.Deleted || !found || !s.physicalSameMachine(a.MachineID, machine) || a.SessionID != sid {
		return false
	}
	if event == "session.items" {
		var page historyPage
		if json.Unmarshal(raw, &page) != nil {
			return false
		}
		if page.History != "" && a.SourceHistory != "" && page.History != a.SourceHistory {
			s.historyWake()
			s.refreshLogicalSourceHistory(st, machine, sid, page.History)
			return false
		}
		if !histguard.ProjectItemsPayload(p, page.Items, page.FromSeq, page.ToSeq, page.CommittedToSeq, a.Offset, c.History, c.ClearFloorSeq,
			func(it proto.Item) (proto.Item, bool, error) {
				return logread.Project(a, it, c.MachineID, c.SessionID, c.History)
			}, func(from, to int) (int, int, error) { return logread.Span(a, from, to) }) {
			return false
		}
	}
	projected, err := histguard.RewriteSessionIdentity(p, c.MachineID, c.SessionID)
	if err != nil {
		return false
	}
	if s.nodeEvent(c.MachineID, event, projected) {
		s.hub.Tell(devicewire.EventNode, devicewire.NodeEvent{MachineID: c.MachineID, Event: event, Params: projected})
	}
	return false
}

func (s *Service) logicalEmit(machine, event string, value any) {
	raw, err := json.Marshal(value)
	if err != nil {
		return
	}
	if s.nodeEvent(machine, event, raw) {
		s.hub.Tell(devicewire.EventNode, devicewire.NodeEvent{MachineID: machine, Event: event, Params: raw})
	}
}

// Rebind subscriptions after the committed epoch, including channels' follows.
// A zero-width bridge preserves the shared integer boundary for an idle target.
func (s *Service) logicalRebind(ctx context.Context, c *db.LogicalConversation) {
	if c == nil {
		return
	}
	ctx = context.WithValue(ctx, logicalTransportKey{}, nil)
	s.logicalChanged()
	if publisher, ok := s.physicalDevices().(interface{ ReportState() }); ok {
		publisher.ReportState()
	}
	a, ok := c.Active()
	if !ok {
		return
	}
	for _, retired := range c.Segments {
		if retired.State == "retired" || retired.State == "abandoned" {
			_, _ = s.logicalPhysical(switchProtocolPhysical(ctx, 0), retired.MachineID, "session.unwatch", map[string]any{"session_id": retired.SessionID})
			if physical := s.physicalDevices(); physical != nil {
				_ = physical.Follow(ctx, retired.MachineID, retired.SessionID, false)
			}
		}
	}
	if logicalSourceMayBeRetired(c) {
		_, _ = s.logicalPhysical(switchProtocolPhysical(ctx, c.Epoch), a.MachineID, "assistant.segment.restore", map[string]any{"session_id": a.SessionID})
	}
	s.logical.mu.Lock()
	watch := append(json.RawMessage(nil), s.logical.watches[[2]string{c.MachineID, c.SessionID}]...)
	s.logical.mu.Unlock()
	if len(watch) > 0 {
		_, _ = s.logicalPhysical(switchProtocolPhysical(ctx, c.Epoch), a.MachineID, "session.watch", histguard.RewriteWatchParams(watch, a.SessionID, a.SourceHistory))
	}
	if s.followed(c.MachineID, c.SessionID) {
		_ = s.physicalDevices().Follow(ctx, a.MachineID, a.SessionID, true)
	}
	s.logicalEmit(c.MachineID, "session.items", histguard.BridgeEvent(c.SessionID, c.History, a.Offset, c.ClearFloorSeq))
	if s.devs != nil {
		if list, known := s.devs.Sessions(c.MachineID); known {
			s.setSessions(c.MachineID, list)
		}
	}
	s.publishSoon()
}

func (s *Service) activeLogicalState(ctx context.Context, st logicalConversationStore, machine, sid string) (histguard.ActiveLogicalState, bool) {
	c, err := s.physicalLogicalConversation(ctx, st, machine, sid)
	if err != nil || c == nil || c.Deleted {
		return histguard.ActiveLogicalState{}, false
	}
	a, ok := c.Active()
	if !ok || !s.physicalSameMachine(a.MachineID, machine) || a.SessionID != sid {
		return histguard.ActiveLogicalState{}, false
	}
	return histguard.NewActiveLogicalState(
		c.MachineID, c.SessionID, c.History, c.ClearFloorSeq,
		a.MachineID, a.SessionID, a.SourceHistory, a.Offset,
	), true
}

func (s *Service) refreshLogicalSourceHistory(st logicalConversationStore, machine, sid, hint string) {
	s.inOrder(func() {
		ctx, cancel := context.WithTimeout(s.runCtx(), 3*time.Second)
		defer cancel()
		histguard.RefreshSourceHistory(ctx, hint,
			func(c context.Context) (histguard.ActiveLogicalState, bool) {
				return s.activeLogicalState(c, st, machine, sid)
			},
			func(c context.Context, m, sID string) (json.RawMessage, error) {
				return s.logicalPhysical(readOnlyPhysical(c), m, DeviceSessionItems, map[string]any{"session_id": sID, "limit": 1, "lazy_images": true})
			},
			st.ObserveConversationSource, s.logicalChanged,
			func(m string, payload map[string]any) { s.logicalEmit(m, "session.items", payload) },
		)
	})
}
