package logicalrow

import (
	"slices"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// ConversationSpaceIDs collects distinct non-empty session IDs from initial IDs and
// a logical conversation's root and segments, preserving first-seen order.
func ConversationSpaceIDs(c *db.LogicalConversation, initial ...string) []string {
	capHint := len(initial)
	if c != nil {
		capHint += 1 + len(c.Segments)
	}
	ids := make([]string, 0, capHint)
	seen := make(map[string]struct{}, capHint)
	add := func(id string) {
		if id == "" {
			return
		}
		if _, dup := seen[id]; dup {
			return
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	for _, id := range initial {
		add(id)
	}
	if c != nil {
		add(c.SessionID)
		for _, seg := range c.Segments {
			add(seg.SessionID)
		}
	}
	return ids
}

// SpaceBatch collects a single lookup while keeping each row's evidence separate.
type SpaceBatch struct {
	ids   []string
	spans []spaceSpan
}

type spaceSpan struct{ row, end int }

func (b *SpaceBatch) Empty() bool { return len(b.spans) == 0 }

// LookupIDs returns the ordered keys for the store read. The caller must leave them intact.
func (b *SpaceBatch) LookupIDs() []string { return b.ids }

func (b *SpaceBatch) Add(row int, c *db.LogicalConversation, sessionID string) {
	b.ids = append(b.ids, ConversationSpaceIDs(c, sessionID)...)
	b.spans = append(b.spans, spaceSpan{row, len(b.ids)})
}

// Apply updates resolved rows and, when supplied, marks their positions in known.
// On a failed read only roots with every ID cached can still be resolved.
func (b *SpaceBatch) Apply(rows []proto.Session, known []bool, noted map[string]string, readErr error, strictness func(string) int) {
	start := 0
	for _, span := range b.spans {
		ids := b.ids[start:span.end]
		start = span.end
		if readErr != nil && slices.ContainsFunc(ids, func(id string) bool { _, ok := noted[id]; return !ok }) {
			continue
		}
		if space, ok := ChooseSpace(ids, rows[span.row].Space, noted, strictness); ok {
			rows[span.row].Space = space
			if known != nil {
				known[span.row] = true
			}
		}
	}
}

// ChooseSpace prefers the strictest named space, breaking ties by name.
// Only a recorded empty value confirms the default space.
func ChooseSpace(ids []string, existingSpace string, noted map[string]string, strictness func(string) int) (string, bool) {
	found := false
	best := ""
	bestRank := -1
	consider := func(sp string) {
		rank := 0
		if sp != "" {
			rank = 1 + strictness(sp)
		}
		if !found || rank > bestRank || (rank == bestRank && sp < best) {
			found, best, bestRank = true, sp, rank
		}
	}
	for _, id := range ids {
		if sp, ok := noted[id]; ok {
			consider(sp)
		}
	}
	if existingSpace != "" {
		consider(existingSpace)
	}
	return best, found
}
