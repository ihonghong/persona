package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/logicalrow"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The store's logical conversations; a component names them from internal/assistant/ports.
type (
	logicalConversationStore = ports.LogicalConversationStore
	logicalSwitchStore       = ports.LogicalSwitchStore
)

type logicalModesStore interface {
	SetConversationSegmentModes(context.Context, string, string, int64, string, *string, *string, *string) error
}

type logicalDeviceState struct {
	index      fleetinventory.Index
	mu         sync.Mutex
	running    map[[2]string]bool
	sweepAfter [2]string
	watches    map[[2]string]json.RawMessage
	// handoffs holds back, for a while, a handoff for the defaults that failed (follow_handoff.go).
	handoffs convswitch.FollowHandoffs
}

// logicalIndex is for display projections. Callers that act on the index or make a
// fail-closed decision use readLogicalIndex(false). Execution still checks Postgres leases.
func (s *Service) logicalIndex() ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error) {
	return s.readLogicalIndex(true)
}

// readLogicalIndex reads the index; coalesce lets soft list/revision invalidations use the TTL snapshot, never structural ones.
func (s *Service) readLogicalIndex(useLastGood bool, coalesce ...bool) ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error) {
	st, ok := s.store().(logicalConversationStore)
	if !ok {
		return nil, nil, nil
	}
	if len(coalesce) > 0 && coalesce[0] {
		return s.logical.index.ReadCoalesced(useLastGood, st.LogicalConversations, s.logf)
	}
	return s.logical.index.Read(useLastGood, st.LogicalConversations, s.logf)
}

func (s *Service) logicalChanged() {
	s.logical.index.Invalidate()
	if search := s.search.Load(); search != nil {
		search.ForgetRefusals()
	}
}

// logicalIndexCached returns the in-memory logical conversation projection without touching
// Postgres. Used by transaction-boundary guards (taskCloseWorkSnapshot, ownerResultDelivery)
// that must never re-enter the DB pool (#18578).
func (s *Service) logicalIndexCached() ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation) {
	return s.logical.index.Cached()
}

// refreshLogicalIndex warms the in-memory logical conversation projection before entering a
// DB transaction whose commit-boundary guard reads live device/session state.
func (s *Service) refreshLogicalIndex() {
	_, _, _ = s.readLogicalIndex(false)
}

// deviceSummaryNoDB reads a machine's live online summary strictly from memory, consulting the
// cached logical index instead of querying Postgres when s.devs is a *logicalDevices wrapper.
func (s *Service) deviceSummaryNoDB(machine string) (devices.Summary, bool) {
	if s.devs == nil {
		return devices.Summary{}, false
	}
	ld, ok := s.devs.(*logicalDevices)
	if !ok {
		return s.devs.Summary(machine)
	}
	if m, found := ld.Devices.Summary(machine); found {
		m.ID = ld.Canonical(machine)
		if !m.Online {
			if target, live := ld.liveTarget(machine); live {
				m.Online = true
				if tm, ok := ld.Devices.Summary(target); ok {
					m.Reachable = tm.Reachable
				}
			}
		}
		return m, true
	}
	rows, _ := s.logicalIndexCached()
	return fleetinventory.ProjectedSummary(rows, machine, ld.Devices.Summary)
}

// nodeSessionNoDB reads a session's live state strictly from memory, consulting the cached
// logical index instead of querying Postgres when s.devs is a *logicalDevices wrapper.
func (s *Service) nodeSessionNoDB(machine, session string) (proto.Session, bool) {
	if s.devs == nil {
		return proto.Session{}, false
	}
	ld, ok := s.devs.(*logicalDevices)
	if !ok {
		return s.devs.Session(machine, session)
	}
	_, index := s.logicalIndexCached()
	if index != nil {
		if c, err := s.physicalLogicalIndex(index, machine, session); err == nil && c != nil {
			if machine != c.MachineID || session != c.SessionID {
				return proto.Session{}, false
			}
			return ld.logicalRow(c, false)
		}
	}
	return ld.Devices.Session(machine, session)
}

// logicalDevices is s.devs when the store keeps logical conversations. Embedding the Devices interface promotes only
// its methods, so an optional capability (nodeAnnouncer, mcpWaitNotifier, machineRedeployer, ReportState) is asked of
// physicalDevices(): asked of s.devs it would never be found (#12928).
type logicalDevices struct {
	Devices
	s *Service
}

func (s *Service) physicalDevices() Devices {
	if d, ok := s.devs.(*logicalDevices); ok {
		return d.Devices
	}
	return s.devs
}

func (d *logicalDevices) Has(machine string) bool {
	if d.Devices.Has(machine) {
		return true
	}
	rows, _, err := d.s.readLogicalIndex(false)
	return err == nil && fleetinventory.HasRoot(rows, machine)
}

func (d *logicalDevices) Canonical(machine string) string {
	physical := d.Devices.Canonical(machine)
	if physical == machine {
		return machine // A logical root would have exactly the same id.
	}
	rows, _, err := d.s.readLogicalIndex(false)
	if err == nil && fleetinventory.HasRoot(rows, machine) {
		return machine
	}
	return physical
}

func (d *logicalDevices) List() []devices.Summary { return d.listMachines(false) }

func (d *logicalDevices) listMachines(useLastGood bool) []devices.Summary {
	out := d.Devices.List()
	rows, _, err := d.s.readLogicalIndex(useLastGood)
	if err != nil {
		return out
	}
	return fleetinventory.ProjectMachines(out, rows, d.Devices.Summary)
}

func (d *logicalDevices) Summary(machine string) (devices.Summary, bool) {
	return d.machineSummary(machine, false)
}

func (d *logicalDevices) machineSummary(machine string, useLastGood bool) (devices.Summary, bool) {
	if m, ok := d.Devices.Summary(machine); ok {
		m.ID = d.Canonical(machine)
		if !m.Online {
			if target, live := d.liveTarget(machine); live {
				m.Online = true
				if tm, found := d.Devices.Summary(target); found {
					m.Reachable = tm.Reachable
				}
			}
		}
		return m, true
	}
	rows, _, err := d.s.readLogicalIndex(useLastGood)
	if err != nil {
		return devices.Summary{}, false
	}
	return fleetinventory.ProjectedSummary(rows, machine, d.Devices.Summary)
}

func (d *logicalDevices) CurrentConnectionListed(machine string) bool {
	target := machine
	if t, ok := d.liveTarget(machine); ok {
		target = t
	} else if !d.Devices.Has(machine) {
		if rows, _, err := d.s.readLogicalIndex(false); err == nil {
			for _, c := range rows {
				if c.MachineID == machine {
					if a, ok := c.Active(); ok {
						target = a.MachineID
						break
					}
				}
			}
		}
	}
	return currentConnectionFresh(d.Devices, target)
}

func currentConnectionFresh(devs Devices, machine string) bool {
	if devs == nil || machine == "" {
		return true
	}
	if ld, ok := devs.(*logicalDevices); ok {
		return ld.CurrentConnectionListed(machine)
	}
	if real, ok := devs.(*devices.Devices); ok {
		return real.CurrentConnectionListed(machine)
	}
	sum, ok := devs.Summary(machine)
	if !ok || !sum.Reachable {
		return false
	}
	if shown, hasShown := devs.Shown(machine); hasShown && (!shown.Listed || !shown.Until.IsZero()) {
		return false
	}
	return true
}

func (d *logicalDevices) Shown(machine string) (devices.Shown, bool) {
	if target, ok := d.liveTarget(machine); ok {
		return d.Devices.Shown(target)
	}
	if shown, ok := d.Devices.Shown(machine); ok {
		return shown, true
	}
	rows, _, err := d.s.readLogicalIndex(false)
	if err != nil {
		return devices.Shown{}, false
	}
	for _, c := range rows {
		if c.MachineID == machine {
			if a, ok := c.Active(); ok {
				return d.Devices.Shown(a.MachineID)
			}
		}
	}
	return devices.Shown{}, false
}

func (d *logicalDevices) ConnectedAt(machine string) time.Time {
	if target, ok := d.liveTarget(machine); ok {
		return d.Devices.ConnectedAt(target)
	}
	if d.Devices.Has(machine) {
		return d.Devices.ConnectedAt(machine)
	}
	rows, _, err := d.s.readLogicalIndex(false)
	if err == nil {
		for _, c := range rows {
			if c.MachineID == machine {
				if a, ok := c.Active(); ok {
					return d.Devices.ConnectedAt(a.MachineID)
				}
			}
		}
	}
	return time.Time{}
}

// logicalConversationSpace recovers the authoritative space of logical conversation c from the
// conversation-space registry across its logical root and segments. Returns known=false when no space
// has been recorded or the store cannot be read so callers fail closed instead of treating an unknown
// space as the default empty space.
func (s *Service) logicalConversationSpace(ctx context.Context, c *db.LogicalConversation) (string, bool) {
	if c == nil {
		return "", false
	}
	return s.notedSpaceForIDs(ctx, logicalrow.ConversationSpaceIDs(c), "")
}

// logicalRowSpace recovers the authoritative space of a LogicalPlaceholder row, consulting both the
// logical conversation's segment ids (when present in the logical index) and any explicit non-empty Space
// already carried on the row. Returns known=false when the space cannot be determined or the store fails.
func (s *Service) logicalRowSpace(ctx context.Context, row proto.Session) (string, bool) {
	_, index, err := s.readLogicalIndex(false)
	if err != nil {
		return "", false
	}
	var c *db.LogicalConversation
	if index != nil && row.SessionID != "" {
		c = index[[2]string{row.MachineID, row.SessionID}]
	}
	return s.notedSpaceForIDs(ctx, logicalrow.ConversationSpaceIDs(c, row.SessionID), row.Space)
}

// isLogicalOfflineRow reports whether row represents an offline logical placeholder with no physical Cwd/Space,
// either in-process (LogicalPlaceholder) or after JSON decoding (where LogicalPlaceholder's json:"-" tag is
// stripped but the row still matches a logical conversation with empty Cwd and Space).
func (s *Service) isLogicalOfflineRow(row proto.Session) bool {
	if row.LogicalPlaceholder {
		return true
	}
	if !row.Assistant || row.Cwd != "" || row.Space != "" || row.SessionID == "" {
		return false
	}
	_, index, err := s.readLogicalIndex(false)
	if err != nil {
		return true
	}
	if index == nil {
		return false
	}
	return index[[2]string{row.MachineID, row.SessionID}] != nil
}

// conversationRowSpace returns row's authoritative space and whether it is known. Physical rows keep
// spaceOf(row); offline logical placeholders never equate an empty Cwd/Space to the default space unless
// their space is affirmatively known.
func (s *Service) conversationRowSpace(ctx context.Context, row proto.Session) (string, bool) {
	if !s.isLogicalOfflineRow(row) {
		return spaceOf(row), true
	}
	return s.logicalRowSpace(ctx, row)
}

func (s *Service) notedSpaceForIDs(ctx context.Context, ids []string, existingSpace string) (string, bool) {
	if len(ids) == 0 && existingSpace == "" {
		return "", false
	}
	lookupCtx := ctx
	var cancel context.CancelFunc
	if lookupCtx == nil {
		lookupCtx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
	} else if _, hasDeadline := lookupCtx.Deadline(); !hasDeadline {
		lookupCtx, cancel = context.WithTimeout(lookupCtx, 2*time.Second)
		defer cancel()
	}
	var noted map[string]string
	if len(ids) > 0 {
		var err error
		noted, err = s.readNotedSpaces(lookupCtx, ids)
		if err != nil {
			return "", false
		}
	}
	return logicalrow.ChooseSpace(ids, existingSpace, noted, s.spaceStrictness(lookupCtx))
}

func (s *Service) spaceStrictness(ctx context.Context) func(string) int {
	return func(space string) int { return s.trackPolicy(ctx, space).strictness() }
}

// A missing segment is not negatively cached. Read all unresolved IDs for a list
// in one snapshot, without sharing a space decision between different roots.
func (s *Service) fillPlaceholderSpaces(machine string, list []proto.Session, index map[[2]string]*db.LogicalConversation) {
	s.resolvePlaceholderSpaces(context.Background(), machine, list, index, nil)
}

// Inventory only fills missing spaces. The assistant view supplies known to
// recheck even explicit spaces and distinguish a confirmed default from a miss.
func (s *Service) resolvePlaceholderSpaces(ctx context.Context, machine string, list []proto.Session, index map[[2]string]*db.LogicalConversation, known []bool) {
	var batch logicalrow.SpaceBatch
	for i := range list {
		row := &list[i]
		if !row.LogicalPlaceholder || (known == nil && (!row.Assistant || row.Space != "")) {
			continue
		}
		if batch.Empty() && index == nil {
			var err error
			_, index, err = s.readLogicalIndex(false)
			if err != nil {
				return
			}
		}
		batch.Add(i, index[[2]string{machine, row.SessionID}], row.SessionID)
	}
	if batch.Empty() {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
	}
	noted, err := s.readNotedSpaces(ctx, batch.LookupIDs())
	batch.Apply(list, known, noted, err, s.spaceStrictness(ctx))
}

func (d *logicalDevices) logicalRow(c *db.LogicalConversation, resolveSpace bool) (proto.Session, bool) {
	a, ok := c.Active()
	if !ok {
		return proto.Session{}, false
	}
	row, found := d.Devices.Session(a.MachineID, a.SessionID)
	logicalrow.ApplyIdentity(&row, found, c, a.MachineID, d.Devices.Canonical(a.MachineID), d.s.physicalSameMachine(a.MachineID, c.MachineID))
	if resolveSpace && row.LogicalPlaceholder {
		if sp, known := d.s.logicalConversationSpace(context.Background(), c); known && sp != "" {
			row.Space = sp
		}
	}
	return row, true
}

func (d *logicalDevices) Session(machine, session string) (proto.Session, bool) {
	_, index, err := d.s.readLogicalIndex(false)
	if err != nil {
		return proto.Session{}, false
	}
	c, err := d.s.physicalLogicalIndex(index, machine, session)
	if err != nil {
		return proto.Session{}, false
	}
	if c != nil {
		if machine != c.MachineID || session != c.SessionID {
			return proto.Session{}, false
		}
		return d.logicalRow(c, true)
	}
	return d.Devices.Session(machine, session)
}

func (d *logicalDevices) Sessions(machine string) ([]proto.Session, bool) {
	list, found, err := d.readSessions(nil, machine, false)
	return list, found && err == nil
}

// readSessions distinguishes an index read error from a successful projection with no such machine.
func (d *logicalDevices) readSessions(dst []proto.Session, machine string, useLastGood bool) ([]proto.Session, bool, error) {
	rows, index, err := d.s.readLogicalIndex(useLastGood, useLastGood)
	if err != nil {
		return nil, false, err
	}
	list, known := d.projectSessions(dst, machine, rows, index)
	return list, known, nil
}

func (d *logicalDevices) projectSessions(dst []proto.Session, machine string, rows []db.LogicalConversation, index map[[2]string]*db.LogicalConversation) ([]proto.Session, bool) {
	out := dst
	known := false
	// The canonical machine already lists the ordinary physical sessions of its aliases.
	if d.Devices.Canonical(machine) == machine {
		var physical []proto.Session
		if dst == nil {
			physical, known = d.Devices.Sessions(machine)
		} else {
			physical, known = d.Devices.AppendSessions(dst, machine)
		}
		// Keep the caller's prefix, and compact only the owned copy of this machine's rows.
		out = physical[:len(dst)]
		aliases := d.s.physicalAliases(machine)
		lookup := conversationhistory.IndexLookup(index, func(string) []string { return aliases })
		for i := len(dst); i < len(physical); i++ {
			if c, err := lookup(machine, physical[i].SessionID); err == nil && c == nil {
				out = append(out, physical[i])
			}
		}
		clear(physical[len(out):])
	} else if d.Devices.Has(machine) {
		known = true
	}
	start := len(out)
	for i := range rows {
		c := &rows[i]
		if c.MachineID == machine {
			if row, ok := d.logicalRow(c, false); ok {
				out = append(out, row)
				known = true
			}
		}
	}
	d.s.fillPlaceholderSpaces(machine, out[start:], index)
	return out, known
}

func (d *logicalDevices) AppendSessions(dst []proto.Session, machine string) ([]proto.Session, bool) {
	list, ok, err := d.readSessions(dst, machine, false)
	if err != nil {
		return dst, false
	}
	return list, ok
}

func (d *logicalDevices) SessionsWhere(machine string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	list, ok := d.Sessions(machine)
	out := list[:0]
	for i := range list {
		if keep(&list[i]) {
			out = append(out, list[i])
		}
	}
	return out, ok
}

func (d *logicalDevices) Watched(machine, session string) bool {
	d.s.logical.mu.Lock()
	_, ok := d.s.logical.watches[[2]string{machine, session}]
	d.s.logical.mu.Unlock()
	return ok || d.Devices.Watched(machine, session)
}

func (d *logicalDevices) CallNode(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, error) {
	if ctx.Value(logicalSourceKey{}) == nil {
		if out, handled, err := d.s.logicalCall(ctx, machine, method, raw); handled {
			return out, err
		}
	}
	return d.Devices.CallNode(ctx, machine, method, raw)
}

func (d *logicalDevices) Request(ctx context.Context, method string, raw json.RawMessage) (any, bool, error) {
	if method == devicewire.MethodCall && ctx.Value(logicalSourceKey{}) == nil {
		var p devicewire.NodeCall
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, true, err
		}
		if out, handled, err := d.s.logicalCall(context.WithValue(ctx, logicalTransportKey{}, p), p.MachineID, p.Method, p.Params); handled {
			return out, true, err
		}
	}
	return d.Devices.Request(ctx, method, raw)
}

func (d *logicalDevices) Follow(ctx context.Context, machine, session string, on bool) error {
	st, ok := d.s.store().(logicalConversationStore)
	if !ok {
		return d.Devices.Follow(ctx, machine, session, on)
	}
	c, err := d.s.physicalLogicalConversation(ctx, st, machine, session)
	if err != nil {
		return err
	}
	if c == nil {
		return d.Devices.Follow(ctx, machine, session, on)
	}
	if c.Deleted {
		return db.ErrConversationDeleted
	}
	if c.MachineID != machine || c.SessionID != session {
		return logicalRefusal(ctx, "private_segment")
	}
	a, ok := c.Active()
	if !ok {
		return errors.New("conversation has no active segment")
	}
	return d.Devices.Follow(ctx, a.MachineID, a.SessionID, on)
}

// The manager retains the root bus destination even if its original computer
// disappeared. It advertises no physical session mapping to the transport hub.
func (s *Service) logicalProjectStates(st devicewire.States) devicewire.States {
	rows, _, err := s.readLogicalIndex(false)
	if err != nil {
		return st
	}
	index := map[string]int{}
	physicalStates := map[string]devicewire.State{}
	for i, state := range st.Machines {
		index[state.Machine.ID] = i
		physicalStates[state.Machine.ID] = state
	}
	// Work on copies: the devices' snapshots may be concurrently read elsewhere.
	st.Machines = append([]devicewire.State(nil), st.Machines...)
	for _, c := range rows {
		a, ok := c.Active()
		if !ok {
			continue
		}
		target, known := physicalStates[a.MachineID]
		if !known {
			if physical := s.physicalDevices(); physical != nil {
				target, known = physicalStates[physical.Canonical(a.MachineID)]
			}
		}
		if !known {
			continue
		}
		if source, exists := index[c.MachineID]; exists {
			if !st.Machines[source].Connected && target.Connected {
				st.Machines[source].Connected = true
				st.Machines[source].ConnectedAt = target.ConnectedAt
				st.Machines[source].Machine.Online = true
			}
			continue
		}
		state := target
		state.Machine.ID = c.MachineID
		state.TransportFor = target.Machine.ID
		state.Config = nil
		state.Derived = true
		st.Machines = append(st.Machines, state)
		index[c.MachineID] = len(st.Machines) - 1
	}
	return st
}

// A retained but disconnected source must not make the public conversation look
// unreachable while its active segment has a live transport on another machine.
// Physical resource/accounting fields remain the source machine's own fields.
func (d *logicalDevices) liveTarget(machine string) (string, bool) {
	if source, ok := d.Devices.Summary(machine); ok && source.Online {
		return "", false
	}
	rows, _, err := d.s.readLogicalIndex(false)
	if err != nil {
		return "", false
	}
	return fleetinventory.OnlineTarget(rows, machine, d.Devices.Summary)
}

type logicalSegmentInputStore interface {
	ConversationSegmentDispatched(context.Context, string, string, string) (bool, error)
	MarkConversationSegmentDispatched(context.Context, string, string, string) error
}

type currentConnectionListState interface {
	CurrentConnectionListed(string) bool
}

func isMissingTranscriptErr(err error) bool {
	if err == nil {
		return false
	}
	var re *rpc.Error
	if errors.As(err, &re) && re.Code == codeSessionNotFound {
		return true
	}
	code, coded := relayErrCode(err)
	return coded && code == codeSessionNotFound
}

// Empty runtime generations are not model turns. Recovery needs explicit
// first-message/preparation evidence, zero durable coverage and no dispatch.
func (s *Service) isZeroTurnPreparedSegment(ctx context.Context, c *db.LogicalConversation, seg logwire.Segment) bool {
	if c == nil || seg.Ordinal <= 1 || seg.State != "active" || seg.FrozenEnd != nil {
		return false
	}
	hs, ok := s.store().(conversationHistoryStore)
	if !ok {
		return false
	}
	h, err := hs.ConversationHistory(ctx, seg.MachineID, seg.SessionID)
	if err != nil {
		return false
	}
	var state struct {
		Awaiting *bool    `json:"awaiting_first_message"`
		Inputs   []string `json:"segment_inputs"`
	}
	_, err = s.store().Setting(ctx, "node_model."+seg.MachineID+"."+seg.SessionID, &state)
	if err != nil || len(state.Inputs) != 0 || state.Awaiting != nil && !*state.Awaiting {
		return false
	}
	if h != nil {
		// A read of agy items creates revision 1/history even before a turn.
		// Revision alone is never sufficient evidence for rebuilding a segment.
		if state.Awaiting == nil || !*state.Awaiting || h.TailSeq == nil || *h.TailSeq != 0 || h.Summary != "" || seg.SourceRevision > h.Revision || seg.SourceHistory != "" && seg.SourceHistory != h.History {
			return false
		}
		for _, r := range h.Coverage {
			if r.From != 0 || r.Through != 0 {
				return false
			}
		}
	} else if seg.SourceHistory != "" || seg.SourceRevision != 0 {
		return false
	}
	// A pristine segment with no observed generation is also proven prepared
	// by its durable activation switch (the DB predicate fails closed otherwise).
	inputs, ok := s.store().(logicalSegmentInputStore)
	if !ok {
		return false
	}
	dispatched, err := inputs.ConversationSegmentDispatched(ctx, c.MachineID, c.SessionID, seg.ID)
	return err == nil && !dispatched
}

// isFirstTranscriptPendingSegment: the active segment of a switched conversation whose runtime has not written a
// transcript yet. Its first message may already be dispatched (so it is no longer the zero-turn placeholder of
// isZeroTurnPreparedSegment), but no generation of its source was ever observed: the runtime is still starting that
// first turn (Claude Code writes its transcript a few seconds after the input arrives). Until then the segment holds
// nothing readable, and the earlier segments are intact. Only while its physical session is listed live: a dispatched
// segment whose session is gone (or not known to be there) lost real history and stays refused.
func (s *Service) isFirstTranscriptPendingSegment(ctx context.Context, c *db.LogicalConversation, seg logwire.Segment) bool {
	if c == nil || seg.Ordinal <= 1 || seg.State != "active" || seg.FrozenEnd != nil || seg.SourceHistory != "" || seg.SourceRevision != 0 {
		return false
	}
	if a, ok := c.Active(); !ok || a.ID != seg.ID {
		return false
	}
	physical := s.physicalDevices()
	if physical == nil {
		return false
	}
	if _, live := physical.Session(seg.MachineID, seg.SessionID); !live {
		return false
	}
	hs, ok := s.store().(conversationHistoryStore)
	if !ok {
		return false
	}
	h, err := hs.ConversationHistory(ctx, seg.MachineID, seg.SessionID)
	if err != nil {
		return false
	}
	if h == nil {
		return true
	}
	if h.Summary != "" || h.TailSeq != nil && *h.TailSeq != 0 {
		return false
	}
	for _, r := range h.Coverage {
		if r.From != 0 || r.Through != 0 {
			return false
		}
	}
	return true
}

// isUnwrittenSegmentReadable is what a history read (pages, windows, the input index) asks of a segment whose source
// answered with no transcript or no generation: true reads it as an empty span instead of refusing the whole
// conversation with missing_generation / not_found, which clients show as a failed sync while its first message is
// being delivered. Switch and recovery decisions keep isZeroTurnPreparedSegment's stricter proof.
func (s *Service) isUnwrittenSegmentReadable(ctx context.Context, c *db.LogicalConversation, seg logwire.Segment) bool {
	return s.isZeroTurnPreparedSegment(ctx, c, seg) || s.isFirstTranscriptPendingSegment(ctx, c, seg)
}

// physicalSessionUnlisted reports that a live machine's current-connection
// inventory is known and contains neither session nor one of its aliases. Any
// match, including ambiguous alias forks, makes the worker live and fail-closed.
// It performs no I/O, so a transaction guard can use it to reject a session that
// has reappeared or a machine whose replacement connection has not supplied a list yet.
func physicalSessionUnlisted(physical Devices, machine, session string) bool {
	if physical == nil {
		return false
	}
	list, known := physical.Sessions(machine)
	if !known {
		return false
	}
	for _, row := range list {
		if sessionNamesID(row, session) {
			return false
		}
	}
	if live, ok := physical.(currentConnectionListState); ok {
		return live.CurrentConnectionListed(machine)
	}
	sum, known := physical.Summary(machine)
	if !known || !sum.Online {
		return false
	}
	shown, ok := physical.Shown(machine)
	return ok && shown.Listed && shown.Until.IsZero()
}

const physicalSessionProbeBudget = 8 * time.Second

func (s *Service) physicalSessionMissing(ctx context.Context, machine, session string) bool {
	return s.probeUnlistedSession(ctx, machine, session, false) == sessionPresenceMissing
}

func (s *Service) physicalSegmentMissing(ctx context.Context, seg logwire.Segment) bool {
	return s.physicalSessionMissing(ctx, seg.MachineID, seg.SessionID)
}

func (s *Service) isVanishedZeroTurnSegment(ctx context.Context, c *db.LogicalConversation, seg logwire.Segment) bool {
	return s.isZeroTurnPreparedSegment(ctx, c, seg) && s.physicalSegmentMissing(ctx, seg)
}

func (s *Service) isZeroTurnPlaceholderConversation(ctx context.Context, machine, session string) bool {
	st, ok := s.store().(logicalConversationStore)
	if !ok {
		return false
	}
	c, err := s.physicalLogicalConversation(ctx, st, machine, session)
	if err != nil || c == nil || c.Deleted || c.MachineID != machine || c.SessionID != session {
		return false
	}
	a, ok := c.Active()
	return ok && s.isZeroTurnPreparedSegment(ctx, c, a)
}

// logicalLiveTarget is the machine a logical machine id's live segment runs on now (liveTarget), with its canonical id;
// false when the assistant's devices are not the logical layer or machine is not redirected.
func (s *Service) logicalLiveTarget(machine string) (target, canonical string, ok bool) {
	ld, logical := s.devs.(*logicalDevices)
	if !logical {
		return "", "", false
	}
	target, redirected := ld.liveTarget(machine)
	if !redirected {
		return "", "", false
	}
	return target, ld.Devices.Canonical(target), true
}
