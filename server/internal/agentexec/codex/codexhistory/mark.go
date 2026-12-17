package codexhistory

import (
	"encoding/json"
	"os"
)

// Version is the history-converter format version. A mark without it is a
// legacy cache rebuilt once even when the database has not changed.
const Version = 5

// Mark is what <file>.mark records: the last turn written (its rollout_ordinal,
// turn_id and status; -1 and "" for none), the chat's updated_at_ms and the
// history database files it is up to date with, and the file size then
// (-1: no file).
type Mark = mark

type mark struct {
	Version int    `json:"version,omitempty"`
	Turn    int64  `json:"turn"`
	TurnID  string `json:"turn_id"`
	Status  string `json:"status"`
	Updated int64  `json:"updated"`
	History string `json:"history"`
	Size    int64  `json:"size"`
	Lineage string `json:"lineage,omitempty"`
}

// ReadMark returns p's mark and p's size now (-1 when there is no file). A
// missing or unreadable mark yields the historical empty sentinel (Turn -1,
// Size -2) so callers rebuild.
func ReadMark(p string) (Mark, int64) {
	size := int64(-1)
	if st, err := os.Stat(p); err == nil {
		size = st.Size()
	}
	m := Mark{Turn: -1, Size: -2}
	if b, err := os.ReadFile(p + ".mark"); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m, size
}

// WriteMark atomically-ish persists m next to p as p.mark (0600).
func WriteMark(p string, m Mark) error {
	b, _ := json.Marshal(m)
	return os.WriteFile(p+".mark", b, 0o600)
}
