package assistantwire

import "time"

// DispatchGuardTarget names one assistant conversation on one machine and the dispatch tools it may not call.
type DispatchGuardTarget struct {
	MachineID string   `json:"machine_id"`
	SessionID string   `json:"session_id"`
	Deny      []string `json:"deny"`
}

// DispatchGuard is the stored policy. ExpiresAt is required for an enabled policy written by an extension, and must
// be at most one hour ahead. A full credential may store one without an expiry.
type DispatchGuard struct {
	Enabled   bool                  `json:"enabled"`
	ExpiresAt *time.Time            `json:"expires_at,omitempty"`
	Targets   []DispatchGuardTarget `json:"targets"`
}
