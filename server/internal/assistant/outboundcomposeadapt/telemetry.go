package outboundcomposeadapt

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/outboundcompose"
)

const (
	// Registered as excluded KB-root diagnostic pattern `outbound_compose.jsonl*` in
	// server/internal/update/webdev.py (RUNTIME_PATH_SPECS) and docs/operations/runtime-layout.md.
	telemetryFileName  = "outbound_compose.jsonl"
	telemetryRotateMax = 20 << 20 // 20 MiB bounded rotating JSONL (active + .1 <= 40 MiB)
)

// LogAndFileSink writes strictly anonymous ComposeOutcome records to the assistant's structured
// server log and, when dir is non-empty, appends compact anonymous JSONL lines to a 0600 rotating
// file pair (outbound_compose.jsonl + outbound_compose.jsonl.1, max 20 MiB each, excluded from
// backups). Zero raw prose, snippet text, URLs, or raw entity/account IDs are persisted.
type LogAndFileSink struct {
	mu   sync.Mutex
	logf func(format string, args ...any)
	dir  string
}

// NewLogAndFileSink constructs an anonymous TelemetrySink. Passing an empty dir disables file
// persistence and emits structured log lines only.
func NewLogAndFileSink(dir string, logf func(format string, args ...any)) *LogAndFileSink {
	return &LogAndFileSink{
		dir:  strings.TrimSpace(dir),
		logf: logf,
	}
}

// RecordComposeOutcome implements outboundcompose.TelemetrySink.
func (s *LogAndFileSink) RecordComposeOutcome(outcome outboundcompose.ComposeOutcome) {
	if s == nil {
		return
	}
	if s.logf != nil {
		s.logf("outboundcompose: %s", outcome.FormatLogFields())
	}
	if s.dir == "" {
		return
	}
	raw, err := json.Marshal(outcome)
	if err != nil {
		return
	}
	raw = append(raw, '\n')
	s.appendJSONL(raw)
}

// RecordDocBriefOutcome implements outboundcompose.DocBriefTelemetrySink with strictly anonymous,
// zero-PII fields.
func (s *LogAndFileSink) RecordDocBriefOutcome(outcome outboundcompose.DocBriefOutcome) {
	if s == nil {
		return
	}
	if s.logf != nil {
		s.logf("outboundcompose: %s", outcome.FormatLogFields())
	}
	if s.dir == "" {
		return
	}
	raw, err := json.Marshal(outcome)
	if err != nil {
		return
	}
	raw = append(raw, '\n')
	s.appendJSONL(raw)
}

type docLinkStaleCheckWire struct {
	Event            string `json:"event"`
	RecordedAt       string `json:"recorded_at,omitempty"`
	Mode             string `json:"mode"`
	AccountScopeHash string `json:"account_scope_hash,omitempty"`
	TargetScopeHash  string `json:"target_scope_hash,omitempty"`
	CheckedCount     int    `json:"checked_count"`
	StaleCount       int    `json:"stale_count"`
}

// RecordDocLinkStaleCheck logs strictly anonymous zero-RPC local doc-link staleness check metrics
// (zero URLs, zero raw doc keys, zero raw account IDs).
func (s *LogAndFileSink) RecordDocLinkStaleCheck(
	mode outboundcompose.Mode,
	accountScopeHash, targetScopeHash string,
	checkedCount, staleCount int,
	recordedAt time.Time,
) {
	if s == nil {
		return
	}
	modeStr := outboundcompose.NormalizeMode(mode).String()
	if s.logf != nil {
		s.logf("outboundcompose: event=doc_link_check mode=%s account_hash=%s target_scope_hash=%s checked=%d stale=%d",
			modeStr, accountScopeHash, targetScopeHash, checkedCount, staleCount)
	}
	if s.dir == "" {
		return
	}
	wire := docLinkStaleCheckWire{
		Event:            "doc_link_check",
		Mode:             modeStr,
		AccountScopeHash: accountScopeHash,
		TargetScopeHash:  targetScopeHash,
		CheckedCount:     checkedCount,
		StaleCount:       staleCount,
	}
	if !recordedAt.IsZero() {
		wire.RecordedAt = recordedAt.UTC().Format(time.RFC3339)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(wire); err != nil {
		return
	}
	s.appendJSONL(buf.Bytes())
}

func (s *LogAndFileSink) appendJSONL(line []byte) {
	s.appendJSONLWithLimit(line, telemetryRotateMax)
}

func (s *LogAndFileSink) appendJSONLWithLimit(line []byte, maxBytes int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return
	}
	path := filepath.Join(s.dir, telemetryFileName)
	backup := path + ".1"
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return
		}
		if maxBytes > 0 && info.Size()+int64(len(line)) > maxBytes {
			if binfo, berr := os.Lstat(backup); berr == nil {
				if binfo.Mode()&os.ModeSymlink != 0 || !binfo.Mode().IsRegular() {
					return
				}
			} else if !os.IsNotExist(berr) {
				return
			}
			if err := os.Rename(path, backup); err != nil {
				return
			}
		}
	} else if !os.IsNotExist(err) {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	if fi, serr := f.Stat(); serr != nil || !fi.Mode().IsRegular() {
		_ = f.Close()
		return
	}
	_, _ = f.Write(line)
	_ = f.Close()
}
