// Package a2adirectory owns the pure projection rules for the a2a_sessions tool: the
// default Space scope, deterministic ordering, entry limits and output-size budgets. The
// root assistant package does the IO (node session lists, privacy and capability filters)
// and maps its session rows to assistantwire.A2ASessionPeer; this package decides which
// peers the response keeps and how large the session array may grow, so the volume contract
// is unit-testable without a Service harness.
//
//persona:layer library
package a2adirectory

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Scope values for the optional a2a_sessions scope parameter.
const (
	// ScopeSpace keeps only sessions whose Space equals the caller's Space.
	ScopeSpace = "space"
	// ScopeMain keeps only ordinary conversations with no Space.
	ScopeMain = "main"
	// ScopeAll restores the legacy global peer directory (privacy filters still apply upstream).
	ScopeAll = "all"
)

const (
	// DefaultSessionLimit is the default maximum number of sessions in one response.
	DefaultSessionLimit = 50
	// MaxSessionLimit is the hard cap a caller may request with session_limit.
	MaxSessionLimit = 200
	// MaxPeerJSONBytes bounds the encoded sessions array of a default response, well under
	// the tens-of-thousands-of-characters blow-up the un-scoped directory produced.
	MaxPeerJSONBytes = 12000
)

// ErrInvalidScope is returned for an unknown scope value.
var ErrInvalidScope = errors.New("invalid scope: use space, main, or all")

// ResolveScope maps the optional request ("" means the default) and the caller's Space to
// the effective scope. A caller inside a named Space defaults to that Space (the scoped directory
// closure); a caller with no Space (the main conversation or a runtime peer) defaults to
// all, preserving the global control-plane directory. The requested value is matched
// case-insensitively after trimming.
func ResolveScope(callerSpace, requested string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(requested)) {
	case "":
		if strings.TrimSpace(callerSpace) != "" {
			return ScopeSpace, nil
		}
		return ScopeAll, nil
	case ScopeSpace:
		return ScopeSpace, nil
	case ScopeMain:
		return ScopeMain, nil
	case ScopeAll:
		return ScopeAll, nil
	default:
		return "", ErrInvalidScope
	}
}

func statusRank(s assistantwire.A2ASessionStatus) int {
	switch s {
	case assistantwire.A2ASessionWorking:
		return 0
	case assistantwire.A2ASessionBlocked:
		return 1
	case assistantwire.A2ASessionIdle:
		return 2
	case assistantwire.A2ASessionInterrupted:
		return 3
	case assistantwire.A2ASessionDone:
		return 4
	case assistantwire.A2ASessionOffline:
		return 6
	default:
		return 5
	}
}

type machineBucket struct {
	id      string
	offline bool
	hasLive bool
	peers   []assistantwire.A2ASessionPeer
}

func appendRoundRobin(dst []assistantwire.A2ASessionPeer, buckets []*machineBucket) []assistantwire.A2ASessionPeer {
	for round := 0; ; round++ {
		added := false
		for _, b := range buckets {
			if round < len(b.peers) {
				dst = append(dst, b.peers[round])
				added = true
			}
		}
		if !added {
			return dst
		}
	}
}

// Filter applies the scope, a deterministic per-machine round-robin order (online machines
// first, active and recently updated sessions first within each machine) and the entry
// limit. It returns the kept peers, the total count after scope filtering and before
// limiting, and whether the limit truncated the list. limit <= 0 uses DefaultSessionLimit;
// values above MaxSessionLimit are clamped.
func Filter(peers []assistantwire.A2ASessionPeer, callerSpace, scope string, limit int) (kept []assistantwire.A2ASessionPeer, total int, truncated bool) {
	byMachine := map[string]*machineBucket{}
	filteredCount := 0
	for _, p := range peers {
		switch scope {
		case ScopeSpace:
			if p.Space != callerSpace {
				continue
			}
		case ScopeMain:
			if p.Space != "" {
				continue
			}
		case ScopeAll:
		default:
			// ResolveScope validates before Filter; an unknown scope matches nothing.
			continue
		}
		b := byMachine[p.MachineID]
		if b == nil {
			b = &machineBucket{id: p.MachineID, offline: p.MachineOffline}
			byMachine[p.MachineID] = b
		}
		if !p.MachineOffline {
			b.offline = false
		}
		if p.Status != assistantwire.A2ASessionOffline {
			b.hasLive = true
		}
		b.peers = append(b.peers, p)
		filteredCount++
	}
	var online, offline []*machineBucket
	for _, b := range byMachine {
		sort.SliceStable(b.peers, func(i, j int) bool {
			ri, rj := statusRank(b.peers[i].Status), statusRank(b.peers[j].Status)
			if ri != rj {
				return ri < rj
			}
			if !b.peers[i].UpdatedAt.Equal(b.peers[j].UpdatedAt) {
				return b.peers[i].UpdatedAt.After(b.peers[j].UpdatedAt)
			}
			if b.peers[i].SessionID != b.peers[j].SessionID {
				return b.peers[i].SessionID < b.peers[j].SessionID
			}
			return b.peers[i].Title < b.peers[j].Title
		})
		if b.offline {
			offline = append(offline, b)
		} else {
			online = append(online, b)
		}
	}
	sortBuckets := func(bs []*machineBucket) {
		sort.SliceStable(bs, func(i, j int) bool {
			if bs[i].hasLive != bs[j].hasLive {
				return bs[i].hasLive
			}
			return bs[i].id < bs[j].id
		})
	}
	sortBuckets(online)
	sortBuckets(offline)

	ordered := make([]assistantwire.A2ASessionPeer, 0, filteredCount)
	ordered = appendRoundRobin(ordered, online)
	ordered = appendRoundRobin(ordered, offline)

	total = len(ordered)
	if limit <= 0 {
		limit = DefaultSessionLimit
	}
	if limit > MaxSessionLimit {
		limit = MaxSessionLimit
	}
	truncated = len(ordered) > limit
	if truncated {
		ordered = ordered[:limit]
	}
	return ordered, total, truncated
}

// Select runs Filter and CapToBytes together and propagates byte-cap truncation into truncated.
func Select(peers []assistantwire.A2ASessionPeer, callerSpace, scope string, limit, maxBytes int) (kept []assistantwire.A2ASessionPeer, total int, truncated bool) {
	kept, total, truncated = Filter(peers, callerSpace, scope, limit)
	beforeCap := len(kept)
	kept, _ = CapToBytes(kept, maxBytes)
	if len(kept) < beforeCap {
		truncated = true
	}
	return kept, total, truncated
}

// TruncationHint explains that the session list was truncated and how to retrieve omitted sessions.
func TruncationHint(returned, total int) string {
	return fmt.Sprintf("Showing %d of %d sessions (truncated). Pass machine_id to list one computer or raise session_limit (up to %d).", returned, total, MaxSessionLimit)
}

// CapToBytes trims the deterministic peer prefix until the JSON encoding of the peer array
// fits maxBytes (a non-positive max uses MaxPeerJSONBytes). It returns the kept peers and
// the encoded byte length of the final array.
func CapToBytes(peers []assistantwire.A2ASessionPeer, maxBytes int) ([]assistantwire.A2ASessionPeer, int) {
	if maxBytes <= 0 {
		maxBytes = MaxPeerJSONBytes
	}
	encoded, err := json.Marshal(peers)
	if err != nil || len(encoded) <= maxBytes {
		return peers, len(encoded)
	}
	lo, hi := 0, len(peers)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		b, err := json.Marshal(peers[:mid])
		if err == nil && len(b) <= maxBytes {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	kept := peers[:lo]
	b, _ := json.Marshal(kept)
	return kept, len(b)
}

// JSONBytes returns the compact JSON encoding length of v, for response budget checks.
func JSONBytes(v any) int {
	b, err := json.Marshal(v)
	if err != nil {
		return 0
	}
	return len(b)
}

// SessionsResponse builds the a2a_sessions tool result:
// catalog_only returns the catalog envelope with an empty session array; presets returns
// the full envelope; a non-presets call returns the bare peer array when complete
// (preserving existing bare-array callers) and wraps truncated results in the session
// envelope with session_total, session_returned, session_truncated and truncation_hint so
// callers are never misled into thinking omitted machines have no sessions.
func SessionsResponse(catalogOnly, presets bool, scope string, peers []assistantwire.A2ASessionPeer, total, returned int, truncated bool, computers any, dispatchLimit int, basis ...string) any {
	dispatchBasis := ""
	if len(basis) > 0 {
		dispatchBasis = basis[0]
	}
	if peers == nil {
		peers = []assistantwire.A2ASessionPeer{}
	}
	if catalogOnly {
		out := map[string]any{
			"sessions": []assistantwire.A2ASessionPeer{}, "computers": computers,
			"dispatch_limit": dispatchLimit, "catalog_only": true,
			"scope": scope, "scope_effective": scope,
			"session_total": total, "session_returned": 0, "session_truncated": truncated,
		}
		if dispatchBasis != "" {
			out["dispatch_limit_basis"] = dispatchBasis
		}
		if truncated {
			out["truncation_hint"] = TruncationHint(0, total)
		}
		return out
	}
	if !presets {
		if !truncated {
			return peers
		}
		return map[string]any{
			"sessions": peers,
			"scope":    scope, "scope_effective": scope,
			"session_total": total, "session_returned": returned, "session_truncated": true,
			"truncation_hint": TruncationHint(returned, total),
		}
	}
	out := map[string]any{
		"sessions": peers, "computers": computers,
		"dispatch_limit": dispatchLimit, "scope": scope, "scope_effective": scope,
		"session_total": total, "session_returned": returned, "session_truncated": truncated,
	}
	if dispatchBasis != "" {
		out["dispatch_limit_basis"] = dispatchBasis
	}
	if truncated {
		out["truncation_hint"] = TruncationHint(returned, total)
	}
	return out
}
