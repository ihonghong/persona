package connectorwire

import (
	"math"
	"regexp"
	"sync"
	"time"
)

// SyncCategory is the allowlisted source name used in user-facing alerts.
type SyncCategory string

const (
	SyncCategoryMail         SyncCategory = "mail"
	SyncCategoryLark         SyncCategory = "lark"
	SyncCategorySubscription SyncCategory = "subscription"
)

// SyncIncident is an in-process projection of a persisted source failure. Its
// identity is used for delivery only. User copy uses the category and health state.
type SyncIncident struct {
	Source      string
	Category    SyncCategory
	Health      SyncHealth
	BlocksInbox bool
	InboxSince  time.Time
	OutageSince time.Time
}

// SyncState describes source synchronization independently of connection and triage state.
type SyncState string

const (
	SyncHealthy   SyncState = "healthy"
	SyncPartial   SyncState = "partial_failure"
	SyncReconnect SyncState = "reconnect"
	SyncDisabled  SyncState = "disabled"
	SyncDegraded  SyncState = "degraded"
)

// SyncStage is the independently observed stage of a source's sync.
type SyncStage string

const (
	SyncInboxAccounts    SyncStage = "inbox_accounts"
	SyncInboxAccount     SyncStage = "inbox_account"
	SyncInboxFolders     SyncStage = "inbox_folders"
	SyncInboxSummaries   SyncStage = "inbox_summaries"
	SyncInboxBody        SyncStage = "inbox_body"
	SyncArchiveAccounts  SyncStage = "archive_accounts"
	SyncArchiveAccount   SyncStage = "archive_account"
	SyncArchiveFolders   SyncStage = "archive_folders"
	SyncArchiveSummaries SyncStage = "archive_summaries"
	SyncArchiveGap       SyncStage = "archive_gap"
	SyncArchiveBody      SyncStage = "archive_body"
	SyncFull             SyncStage = "full"
	SyncIncremental      SyncStage = "incremental"
	SyncSubscription     SyncStage = "subscription"
)

// SyncSubject identifies an account or binding without carrying a display name or address.
type SyncSubject string

// SyncReadCode is a redacted reason shared with source readers.
type SyncReadCode string

const (
	SyncReadFailed          SyncReadCode = "failed"
	SyncReadTimeout         SyncReadCode = "timeout"
	SyncReadRateLimited     SyncReadCode = "rate_limited"
	SyncReadLoginRefused    SyncReadCode = "login_refused"
	SyncReadBodyUnavailable SyncReadCode = "body_unavailable"
)

// SyncHealth is the latest outcome of one source stage. Notification times survive recovery;
// compared to FailureSince, they can also identify notices already sent within the active incident.
type SyncHealth struct {
	Channel       string       `json:"channel,omitempty"`
	Coverage14d   *float64     `json:"coverage_14d,omitempty"`
	Pending       *int         `json:"pending,omitempty"`
	Livelock      *bool        `json:"livelock,omitempty"`
	Subject       SyncSubject  `json:"subject,omitempty"`
	Stage         SyncStage    `json:"stage"`
	State         SyncState    `json:"state"`
	Code          SyncReadCode `json:"code,omitempty"`
	LastAttemptAt time.Time    `json:"last_attempt_at,omitzero"`
	LastSuccessAt time.Time    `json:"last_success_at,omitzero"`
	FailureSince  time.Time    `json:"failure_since,omitzero"`
	Failures      int          `json:"failures,omitempty"`
	Sustained     bool         `json:"sustained,omitempty"`
	LastP0At      time.Time    `json:"last_p0_at,omitzero"`
	LastP1At      time.Time    `json:"last_p1_at,omitzero"`
}

// Observe updates the stage after one attempt. Repeated pages of a single polling
// round should be supplied as one attempt by the caller. An interval of zero
// marks a scheduled source overdue on its first failed run.
func (h SyncHealth) Observe(at time.Time, interval time.Duration, code SyncReadCode) SyncHealth {
	if !at.After(h.LastAttemptAt) {
		return h
	}
	wasReconnect := h.State == SyncReconnect
	h.LastAttemptAt, h.Code = at, code
	switch code {
	case "":
		h.State, h.LastSuccessAt = SyncHealthy, at
		h.Failures, h.FailureSince, h.Sustained = 0, time.Time{}, false
	case SyncReadBodyUnavailable:
		h.State = SyncDegraded
		h.Failures, h.FailureSince, h.Sustained = 0, time.Time{}, false
	default:
		if h.Failures == 0 || code == SyncReadLoginRefused && h.FailureSince.After(at) {
			h.FailureSince = at
		}
		h.Failures = min(h.Failures+1, 3)
		h.State = SyncPartial
		if code == SyncReadLoginRefused || wasReconnect {
			h.State, h.Code = SyncReconnect, SyncReadLoginRefused
		}
		h.Sustained = h.Sustained || h.State == SyncReconnect ||
			(interval == 0 || SustainedSyncFailure(h.Failures, h.FailureSince, at, interval))
	}
	return h
}

// SustainedSyncFailure applies the consecutive-failure and elapsed-time thresholds.
func SustainedSyncFailure(failures int, first, latest time.Time, interval time.Duration) bool {
	return failures >= 3 && !first.IsZero() && latest.Sub(first) >= max(10*time.Minute, 2*interval)
}

// WithElapsed projects the polling grace against the read time. Three
// persisted failures can become sustained while the next poll is pending.
func (h SyncHealth) WithElapsed(at time.Time, interval time.Duration) SyncHealth {
	if interval > 0 && h.State == SyncPartial && !h.Sustained {
		if h.LastAttemptAt.After(at) {
			at = h.LastAttemptAt // do not lose grace already elapsed in a stored observation
		}
		h.Sustained = SustainedSyncFailure(h.Failures, h.FailureSince, at, interval)
	}
	return h
}

// ActiveFailure reports whether the source last observed an outage.
func (h SyncHealth) ActiveFailure() bool { return h.State == SyncPartial || h.State == SyncReconnect }

// Alertable reports whether a failure is sustained or explicitly requires reconnection.
func (h SyncHealth) Alertable() bool {
	return h.State == SyncReconnect || h.State == SyncPartial && h.Sustained
}

// AlertableAt excludes a scheduled outage before its first expected read.
func (h SyncHealth) AlertableAt(now time.Time) bool {
	return h.Alertable() && (h.FailureSince.IsZero() || !now.Before(h.FailureSince))
}

// Disabled hides active failure facts for a paused stage without changing its stored history.
func (h SyncHealth) Disabled() SyncHealth {
	return SyncHealth{Subject: h.Subject, Stage: h.Stage, State: SyncDisabled}
}

// AfterReconnect clears a rejected credential's incident and keeps the last successful read and notification times.
func (h SyncHealth) AfterReconnect() SyncHealth {
	if h.State == SyncReconnect {
		h.State, h.Code, h.FailureSince, h.Failures, h.Sustained = "", "", time.Time{}, 0, false
	}
	return h
}

var knowledgeChannel = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile("^[a-z0-9_-]{1,64}$")
})

// ForKnowledge accepts only public status codes and channel slugs. Unknown
// measurements stay absent, distinct from an observed zero.
func (h SyncHealth) ForKnowledge() (SyncHealth, bool) {
	switch h.State {
	case SyncHealthy, SyncPartial, SyncReconnect, SyncDisabled, SyncDegraded:
	default:
		return SyncHealth{}, false
	}
	if h.Channel != "" && !knowledgeChannel().MatchString(h.Channel) {
		return SyncHealth{}, false
	}
	if h.Pending != nil && *h.Pending < 0 {
		h.Pending = nil
	}
	if p := h.Coverage14d; p != nil && (math.IsNaN(*p) || math.IsInf(*p, 0) || *p < 0 || *p > 1) {
		h.Coverage14d = nil
	}
	return h, true
}
