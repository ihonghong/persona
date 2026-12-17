package node

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/mcpcatalog"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	mcpDiscoverFlightTimeout = 15 * time.Second
	mcpPrewarmTimeout        = 10 * time.Second
	mcpPrewarmMaxFlights     = 16
)

type mcpFlightKey = assistantwire.FlightKey[mcpcatalog.Key]
type mcpDiscoverFlight = assistantwire.DiscoverFlight
type toolVisibilityCache = assistantwire.VisibilityCache[mcpcatalog.Key, mcpcatalog.Snapshots]

func init() {
	nodeRPC(assistantwire.NodeMCPVisibilityInvalidate, (*Node).invalidateToolVisibility)
}

func (n *Node) invalidateToolVisibility(_ context.Context, _ struct{}) (struct{}, error) {
	c := &n.toolVisibility
	c.Mu.Lock()
	defer c.Mu.Unlock()
	c.Epoch++
	mcpcatalog.ClearLocked(c)
	return struct{}{}, nil
}

// visibilityStateLocked also notices transport resumes, when the same Node and runtimes remain in use.
func (n *Node) visibilityStateLocked() (epoch uint64, transport uint64, live bool) {
	c := &n.toolVisibility
	if n.peer == nil {
		return c.Epoch, c.Transport, false
	}
	transport, live = n.peer.TransportEpoch()
	if !live || transport != c.Transport {
		c.Epoch++
		c.Transport = transport
		mcpcatalog.ClearLocked(c)
	}
	return c.Epoch, c.Transport, live
}

func (n *Node) visibilityEpochLocked() (uint64, bool) {
	epoch, _, live := n.visibilityStateLocked()
	return epoch, live
}

func (n *Node) normalizeMCPQuery(params assistantwire.MCPToolsQuery) assistantwire.MCPToolsQuery {
	if params.ToolSet == "" && params.SessionID != "" && n.assistantOrigin(params.SessionID.String()) == originAside {
		params.ToolSet = asideToolSet
	}
	params.ModelSourceKnown, params.ModelSourceRoutine = false, ""
	if routine, known := n.assistantRoutineAttestation(params.SessionID.String()); known {
		params.ModelSourceKnown, params.ModelSourceRoutine = true, routine
	}
	return params
}

// assistantRoutineAttestation reads only node-owned start/process metadata. Discovery fields arriving from a runtime
// are deliberately overwritten above, so a model cannot turn a routine id into page authority.
func (n *Node) assistantRoutineAttestation(id string) (string, bool) {
	if id == "" {
		return "", false
	}
	if n.state != nil {
		if st, ok := n.state.get(id); ok && st.ModelSource.Role == "routine" && st.ModelSource.Routine != "" {
			return st.ModelSource.Routine, true
		}
	}
	read := func(p *assistantProc) (string, bool) {
		if p == nil {
			return "", false
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.model.Source.Role == "routine" && p.model.Source.Routine != "" {
			return p.model.Source.Routine, true
		}
		return "", false
	}
	if p := n.processes.Session(id); p != nil {
		return read(p)
	}
	if p := n.processes.Provisional(id); p != nil {
		return read(p)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if p := n.spare; p != nil && p.id == id {
		return read(p)
	}
	return "", false
}

func (n *Node) runMCPDiscoverFlight(ctx context.Context, peer *rpc.Peer, params assistantwire.MCPToolsQuery, key mcpcatalog.Key, fkey mcpFlightKey, flight *mcpDiscoverFlight) {
	flightCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), mcpDiscoverFlightTimeout)
	defer cancel()
	var res assistantwire.MCPToolsReply
	err := peer.Call(flightCtx, assistantwire.NodeMCPTools, params, &res)

	c := &n.toolVisibility
	c.Mu.Lock()
	retired := c.Flights[fkey] != flight
	if !retired {
		delete(c.Flights, fkey)
	}
	if err == nil {
		current, curTransport, curLive := n.visibilityStateLocked()
		if !curLive || fkey.Epoch != current || fkey.Transport != curTransport {
			res = assistantwire.MCPToolsReply{}
			err = i18n.Err("assistant-tool_visibility.unavailable")
		} else if retired {
			// The revision-aware watcher won the race. Give earlier callers the accepted directory when
			// it covers their client variant, or let them retry without restoring the obsolete snapshot.
			var ok bool
			if res, ok = c.Snapshots.Get(key, curTransport, current, mcpcatalog.NowTime(c)); !ok {
				err = i18n.Err("assistant-tool_visibility.unavailable")
			}
		} else if n.managerToolVisibility.Load() && (params.SessionID.String() != "" || params.VisibilityOnly) && res.Error == "" && res.ToolVisibility == nil {
			res = assistantwire.MCPToolsReply{}
			err = i18n.Err("assistant-tool_visibility.unavailable")
		} else {
			if params.SessionID.String() != "" && res.Error == "" {
				if c.Decisions == nil {
					c.Decisions = make(map[string]assistantwire.ToolVisibilityDecision)
				}
				c.Decisions[params.SessionID.String()] = discoveryVisibility(res)
			}
			if mcpcatalog.Cacheable(res) {
				c.Snapshots.Put(key, curTransport, current, res, mcpcatalog.NowTime(c))
			}
		}
	}
	flight.Res = res
	flight.Err = err
	close(flight.Done)
	c.Mu.Unlock()
}

// prewarmMCPDiscovery starts a bounded, non-blocking tool-snapshot discovery for session so a cold cache miss
// overlaps with runtime process startup instead of counting against a runtime's MCP preload deadline.
func (n *Node) prewarmMCPDiscovery(session string, assistant bool) {
	if n == nil || session == "" {
		return
	}
	if assistant {
		session = n.canonicalAssistantSession(session)
	}
	if isGuest, _, _, _, _ := n.guestSessionInfoFast(session, ""); session == "" || isGuest {
		return
	}
	params := n.normalizeMCPQuery(assistantwire.MCPToolsQuery{
		SessionID:      wireids.SessionID(session),
		Assistant:      assistant,
		WithVisibility: true,
	})
	key, cacheable := mcpcatalog.CacheKey(params)
	if !cacheable {
		return
	}
	c := &n.toolVisibility
	c.Mu.Lock()
	epoch, transport, live := n.visibilityStateLocked()
	if !live {
		c.Mu.Unlock()
		return
	}
	if _, ok := c.Snapshots.Get(key, transport, epoch, mcpcatalog.NowTime(c)); ok {
		c.Mu.Unlock()
		return
	}
	fkey := mcpFlightKey{Transport: transport, Epoch: epoch, Key: key}
	if c.Flights[fkey] != nil || len(c.Flights) >= mcpPrewarmMaxFlights {
		c.Mu.Unlock()
		return
	}
	c.Mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), mcpPrewarmTimeout)
		defer cancel()
		_, _ = n.discoverMCP(ctx, params)
	}()
}

func (n *Node) discoverMCP(ctx context.Context, params assistantwire.MCPToolsQuery) (assistantwire.MCPToolsReply, error) {
	params = n.normalizeMCPQuery(params)
	session := params.SessionID.String()
	key, cacheable := mcpcatalog.CacheKey(params)

	c := &n.toolVisibility
	c.Mu.Lock()
	epoch, transport, live := n.visibilityStateLocked()
	if !live {
		c.Mu.Unlock()
		return assistantwire.MCPToolsReply{}, errors.New("Persona hub is not connected")
	}
	peer := n.peer
	if cacheable {
		if hit, ok := c.Snapshots.Get(key, transport, epoch, mcpcatalog.NowTime(c)); ok {
			if session != "" && hit.Error == "" {
				if c.Decisions == nil {
					c.Decisions = make(map[string]assistantwire.ToolVisibilityDecision)
				}
				c.Decisions[session] = discoveryVisibility(hit)
			}
			c.Mu.Unlock()
			return hit, nil
		}
		fkey := mcpFlightKey{Transport: transport, Epoch: epoch, Key: key}
		flight := c.Flights[fkey]
		if flight == nil {
			if err := ctx.Err(); err != nil {
				c.Mu.Unlock()
				return assistantwire.MCPToolsReply{}, err
			}
			flight = &mcpDiscoverFlight{Done: make(chan struct{})}
			if c.Flights == nil {
				c.Flights = make(map[mcpFlightKey]*mcpDiscoverFlight)
			}
			c.Flights[fkey] = flight
			go n.runMCPDiscoverFlight(ctx, peer, params, key, fkey, flight)
		}
		c.Mu.Unlock()
		select {
		case <-ctx.Done():
			return assistantwire.MCPToolsReply{}, ctx.Err()
		case <-flight.Done:
			if flight.Err != nil {
				return assistantwire.MCPToolsReply{}, flight.Err
			}
			return mcpcatalog.Clone(flight.Res), nil
		}
	}
	c.Mu.Unlock()

	var res assistantwire.MCPToolsReply
	if err := peer.Call(ctx, assistantwire.NodeMCPTools, params, &res); err != nil {
		return res, err
	}
	c.Mu.Lock()
	defer c.Mu.Unlock()
	current, curTransport, curLive := n.visibilityStateLocked()
	if !curLive || epoch != current || transport != curTransport {
		return assistantwire.MCPToolsReply{}, i18n.Err("assistant-tool_visibility.unavailable")
	}
	if n.managerToolVisibility.Load() && (session != "" || params.VisibilityOnly) && res.Error == "" && res.ToolVisibility == nil {
		return assistantwire.MCPToolsReply{}, i18n.Err("assistant-tool_visibility.unavailable")
	}
	if session != "" && res.Error == "" {
		if c.Decisions == nil {
			c.Decisions = make(map[string]assistantwire.ToolVisibilityDecision)
		}
		c.Decisions[session] = discoveryVisibility(res)
	}
	if params.Revision != "" && session != "" && !res.Unchanged {
		c.Snapshots.Evict(session)
		if params.WithSOTASurface && params.SOTAClient != nil {
			for key := range c.Flights {
				if key.Key.CompactFor(session) {
					delete(c.Flights, key)
				}
			}
		}
		params.Revision = ""
		if watchKey, ok := mcpcatalog.CacheKey(params); ok && mcpcatalog.Cacheable(res) {
			c.Snapshots.Put(watchKey, curTransport, current, res, mcpcatalog.NowTime(c))
		}
	}
	return res, nil
}

func discoveryVisibility(res assistantwire.MCPToolsReply) assistantwire.ToolVisibilityDecision {
	if res.ToolVisibility == nil {
		// Older managers do not send a decision and have no visibility policy.
		return assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen}
	}
	return *res.ToolVisibility
}

func (n *Node) localToolVisible(ctx context.Context, session, name string) bool {
	return n.localToolVisibleThrough(ctx, session, name, name)
}

func (n *Node) localToolVisibleThrough(ctx context.Context, session, name, authority string) bool {
	c := &n.toolVisibility
	c.Mu.Lock()
	_, live := n.visibilityEpochLocked()
	decision := c.Decisions[session]
	c.Mu.Unlock()
	if !live {
		return false
	}
	if decision.Mode == assistantwire.ToolVisibilityOpen {
		return true
	}
	// Recheck missing, restricted and fail-closed decisions. An empty session never borrows any cached decision.
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	res, err := n.discoverMCP(ctx, assistantwire.MCPToolsQuery{
		SessionID: wireids.SessionID(session), VisibilityOnly: true,
	})
	return err == nil && res.Error == "" && discoveryVisibility(res).AllowsAdapter(name, authority)
}

func toolVisibilityDenied() proto.ToolResult {
	return proto.TextResult(i18n.Err("assistant-tool_visibility.refused").Error(), true)
}
