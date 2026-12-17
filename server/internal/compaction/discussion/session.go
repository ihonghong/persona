package discussion

import (
	"bytes"
	"encoding/json"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Leave room for the evidence wrapper and newline under the runtime's
// 10,000-character PreCompact stdout limit, even with entirely ASCII input.
const maxBlock = 9900

// Only the six sections travel in the legacy checkpoint. The version and
// physical session binding stay in the node's private session record.
type record struct {
	Version  int    `json:"version"`
	Session  string `json:"session"`
	Revision int64  `json:"revision,omitempty"`
	sections
}

func decode(id, saved string) (record, bool) {
	var r record
	if id == "" || saved == "" || len(saved) > assistantwire.DiscussionProfile().Budget() ||
		!utf8.ValidString(saved) || json.Unmarshal([]byte(saved), &r) != nil ||
		r.Version != 1 || r.Revision < 0 || r.Session != id ||
		len(r.Question) == 0 || strings.TrimSpace(r.Question[0]) == "" {
		return record{}, false
	}
	return r, true
}

// Read returns a canonical, escaped checkpoint for the existing recovery
// contract. Missing, incompatible and unrelated records carry no evidence.
func Read(id, saved string) string {
	l, ok := decode(id, saved)
	if !ok {
		return ""
	}
	data, _ := json.Marshal(l.sections)
	if len(data)+len(prefix)+len(suffix) > maxBlock {
		return ""
	}
	return string(data)
}

// Update keeps the original scope and merges source excerpts, never summaries.
// A rescan has the same source lines, so retrying a capture is idempotent.
// Open questions describe the latest branch when the transcript supplies one.
func Update(id, saved string, scan Ledger) string {
	prior, ok := decode(id, saved)
	fresh := scan.entries
	if id == "" || id != scan.session || scan.profile != assistantwire.DiscussionProfile() || saved != "" && !ok {
		return ""
	}
	// An assistant-only tail can enrich an established question. A scan
	// with no usable lines is never a fresh idle checkpoint.
	if len(fresh.Question)+len(fresh.Constraints)+len(fresh.Rejected)+len(fresh.Evidence)+len(fresh.Corrections)+len(fresh.Open) == 0 {
		return ""
	}
	return combine(id, prior, fresh)
}

// Reconcile folds a concurrent local snapshot into the loaded history.
// A strictly older local copy cannot resurrect a superseded open branch.
func Reconcile(id, history, local string) string {
	if history == "" || history == local {
		return local
	}
	prior, ok := decode(id, history)
	current, valid := decode(id, local)
	if !ok || !valid || current.Revision < prior.Revision {
		return history
	}
	if current.Revision > prior.Revision && current.Question[0] == prior.Question[0] {
		return local
	}
	prior.Revision = max(prior.Revision, current.Revision)
	merged := combine(id, prior, current.sections)
	if merged == "" {
		return history
	}
	return merged
}

func combine(id string, prior record, fresh sections) string {
	before, _ := json.Marshal(prior.sections)
	if prior.Version != 0 {
		fresh.Question = prior.Question
		fresh.Constraints = merge(prior.Constraints, fresh.Constraints)
		fresh.Rejected = merge(prior.Rejected, fresh.Rejected)
		fresh.Evidence = merge(prior.Evidence, fresh.Evidence)
		fresh.Corrections = merge(prior.Corrections, fresh.Corrections)
		if len(fresh.Open) == 0 {
			fresh.Open = prior.Open
		}
	}
	data := fresh.encode(maxBlock)
	if len(data) == 0 || prior.Revision == math.MaxInt64 {
		return ""
	}
	revision := prior.Revision
	if revision == 0 || !bytes.Equal(data, before) {
		revision++
	}
	encoded, err := json.Marshal(record{Version: 1, Session: id, Revision: revision, sections: fresh})
	if err != nil || len(encoded) > assistantwire.DiscussionProfile().Budget() {
		return ""
	}
	return string(encoded)
}

// Cached recognizes old unversioned checkpoints and the session-bound
// cache. Never hand a discussion snapshot to a delivery conversation.
func Cached(id, raw string, p assistantwire.CompactionProfile) string {
	var header struct {
		Version int `json:"version"`
	}
	if raw == "" || len(raw) > assistantwire.DiscussionProfile().Budget() || json.Unmarshal([]byte(raw), &header) != nil {
		return ""
	}
	if header.Version == 0 {
		return raw
	}
	if p != assistantwire.DiscussionProfile() {
		return ""
	}
	return Read(id, raw)
}

func merge(older, newer []string) []string {
	// Move overlapping excerpts into transcript order on every full rescan.
	seen := make(map[string]bool, len(newer))
	for _, s := range newer {
		seen[s] = true
	}
	out := older[:0]
	for _, s := range older {
		if !seen[s] {
			out = append(out, s)
		}
	}
	return append(out, newer...)
}

// HookOutput returns nil when the hook should emit nothing.
func HookOutput(id, saved string) any {
	if block := PreCompact(Read(id, saved)); block != "" {
		return block
	}
	return nil
}

// PreCompact returns plain text, never a hook decision. Keep quoted
// transcript data separate from the runtime's own compaction instructions.
func PreCompact(raw string) string {
	block := Render(raw, assistantwire.DiscussionProfile())
	if block == "" || len(block) > maxBlock {
		return ""
	}
	return strings.Replace(block, prefix, `<session-evidence profile="open_discussion" authority="none" source="transcript">`, 1)
}
