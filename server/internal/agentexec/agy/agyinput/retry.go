package agyinput

import (
	"encoding/json"
	"math"
	"os"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// RetryFileName is the companion's bounded list of automatic retry markers.
const RetryFileName = ".persona-prompt-retries"

const (
	maxRetryBytes    = 64 << 10
	maxRetries       = 64
	maxRetryInput    = 1_000_000
	maxRetryTimeMs   = 8.64e15
	transient401RE   = `(?i)\b401\b.*\bUNAUTHENTICATED\b|\bUNAUTHENTICATED\b.*\b401\b`
	missingCredsRE   = `(?i)missing (?:the )?(?:required )?(?:authentication |auth )?credentials?\b`
	signInRequiredRE = `(?i)\b(?:signed out|logged out|not signed in|not logged in|(?:log|sign)[ -]?in required|please (?:sign|log)[ -]?in|invalid_grant)\b`
)

var (
	transient401Code = lazyre.New(transient401RE)
	missingCreds     = lazyre.New(missingCredsRE)
	signInRequired   = lazyre.New(signInRequiredRE)
)

type retryMarkerJSON struct {
	Base       *int            `json:"base"`
	InputCount *int            `json:"inputCount"`
	Text       *string         `json:"text"`
	StartedAt  *float64        `json:"startedAt"`
	RetriedAt  *float64        `json:"retriedAt"`
	EndedAt    json.RawMessage `json:"endedAt"`
}

// RetryMarker is one persisted automatic retry marker from the companion.
type RetryMarker struct {
	base       int
	inputCount int
	text       string
	startedAt  float64
	retriedAt  float64
	endedAt    float64
}

// Base returns the transcript step index before the retried input.
func (m RetryMarker) Base() int { return m.base }

// InputCount returns the logical explicit-input ordinal of the retried input.
func (m RetryMarker) InputCount() int { return m.inputCount }

// Text returns the comparable prompt text of the retried input.
func (m RetryMarker) Text() string { return m.text }

// StartedAt returns the original prompt start time in Unix milliseconds.
func (m RetryMarker) StartedAt() float64 { return m.startedAt }

// RetriedAt returns the automatic retry send time in Unix milliseconds.
func (m RetryMarker) RetriedAt() float64 { return m.retriedAt }

// EndedAt returns the automatic retry completion time in Unix milliseconds.
func (m RetryMarker) EndedAt() float64 { return m.endedAt }

// Retries holds persisted automatic retry markers for one conversation.
type Retries struct {
	markers []RetryMarker
}

// Markers returns the persisted retry markers.
func (r *Retries) Markers() []RetryMarker {
	if r == nil {
		return nil
	}
	return r.markers
}

// StatRetries returns the retry marker file's regular-file info for cache invalidation, or nil when absent or unsafe.
func StatRetries(root *os.Root) os.FileInfo {
	if root == nil {
		return nil
	}
	info, err := root.Lstat(RetryFileName)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	return info
}

func validRetryTime(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= maxRetryTimeMs
}

// ReadRetries loads the companion's bounded automatic retry markers from an already-rooted conversation directory.
func ReadRetries(root *os.Root) *Retries {
	if root == nil {
		return nil
	}
	info := StatRetries(root)
	if info == nil || info.Size() <= 0 || info.Size() > maxRetryBytes {
		return nil
	}
	raw, err := root.ReadFile(RetryFileName)
	if err != nil || len(raw) == 0 || len(raw) > maxRetryBytes {
		return nil
	}
	var file struct {
		Version int               `json:"version"`
		Retries []json.RawMessage `json:"retries"`
	}
	if json.Unmarshal(raw, &file) != nil || file.Version != 1 || len(file.Retries) > maxRetries {
		return nil
	}
	markers := make([]RetryMarker, 0, len(file.Retries))
	for _, entry := range file.Retries {
		var parsed retryMarkerJSON
		if json.Unmarshal(entry, &parsed) != nil || parsed.Base == nil || parsed.InputCount == nil || parsed.Text == nil ||
			parsed.StartedAt == nil || parsed.RetriedAt == nil {
			continue
		}
		if *parsed.Base < -1 || *parsed.Base > maxRetryInput || *parsed.InputCount <= 0 || *parsed.InputCount > maxRetryInput ||
			len(*parsed.Text) > maxRetryInput || !validRetryTime(*parsed.StartedAt) || !validRetryTime(*parsed.RetriedAt) {
			continue
		}
		endedAt := math.MaxFloat64
		if len(parsed.EndedAt) > 0 && string(parsed.EndedAt) != "null" {
			var value float64
			if json.Unmarshal(parsed.EndedAt, &value) != nil || !validRetryTime(value) {
				continue
			}
			endedAt = value
		}
		markers = append(markers, RetryMarker{base: *parsed.Base, inputCount: *parsed.InputCount, text: *parsed.Text,
			startedAt: *parsed.StartedAt, retriedAt: *parsed.RetriedAt, endedAt: endedAt})
	}
	if len(markers) == 0 {
		return nil
	}
	return &Retries{markers: markers}
}

// AtOrAfter mirrors the companion's second-resolution bound tolerance for millisecond timestamps.
func AtOrAfter(at, bound float64) bool {
	if math.Mod(at, 1000) == 0 {
		return at >= math.Floor(bound/1000)*1000
	}
	return at >= bound
}

// Transient401 reports whether an ERROR_MESSAGE carries the companion's transient-401 wording.
func Transient401(errorText, content string) bool {
	text := strings.TrimSpace(strings.Join([]string{errorText, content}, " "))
	if text == "" || signInRequired.MatchString(text) {
		return false
	}
	return transient401Code.MatchString(text) && missingCreds.MatchString(text)
}
