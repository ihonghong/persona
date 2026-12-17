package codexdesktop

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexrewrite"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// StripRolloutExtension removes a plain or compressed Codex rollout extension.
func StripRolloutExtension(name string) (string, bool) {
	if stem, ok := strings.CutSuffix(name, ".jsonl.zst"); ok {
		return stem, true
	}
	return strings.CutSuffix(name, ".jsonl")
}

// IsContinuationPath reports whether a rollout name carries a continuation UUID.
func IsContinuationPath(path string) bool {
	name, ok := StripRolloutExtension(filepath.Base(path))
	return ok && len(name) > 37 && name[len(name)-37] == '_' && codexrewrite.IsUUID(name[len(name)-36:])
}

// HistoryReply tracks the last preview published for a watched Codex desktop chat.
type HistoryReply struct {
	stamp   string
	turn    string
	text    string
	visible bool
	expires time.Time
}

// A recent write to this turn corroborates the desktop process. A quiet preview
// can expire even if the database still marks the turn as running.
const previewActivityWindow = 5 * time.Minute

type historyReplyRow struct {
	Turn       string `json:"turn"`
	ActivityMS int64  `json:"activity_ms"`
	Text       string `json:"text"`
}

// Poll reads a changed history revision. The WAL can change without the App's thread metadata moving.
// An empty first read or an unverified thread clears text held by the hub.
func (p *HistoryReply) Poll(ctx context.Context, db, thread string, now time.Time, historyReady bool, read func(context.Context, string, string, any) error) (string, bool) {
	// The completed transcript must arrive before a valid thread's preview can be cleared.
	if !historyReady && thread != "" {
		return "", false
	}
	stamp := db + ";" + thread + ";"
	if db != "" && thread != "" {
		stamp += FileStamp(db) + FileStamp(db+"-wal")
	}
	if stamp == p.stamp {
		if p.visible && !now.Before(p.expires) {
			p.visible = false
			return "", true
		}
		return "", false
	}
	next := HistoryReply{stamp: stamp}
	if db != "" && thread != "" {
		row, err := readCodexHistoryReply(ctx, db, thread, read)
		if err != nil {
			return "", false
		}
		next.turn = db + ";" + thread + ";" + row.Turn
		next.expires = time.UnixMilli(row.ActivityMS).Add(previewActivityWindow)
		if next.turn == p.turn && p.text != "" {
			if p.expires.After(next.expires) {
				next.expires = p.expires
			}
			if row.Text != "" && row.Text != p.text {
				next.expires = now.Add(previewActivityWindow)
			}
		}
		next.text = row.Text
		next.visible = next.text != "" && now.Before(next.expires)
	}
	previous := p.visibleText()
	first := p.stamp == ""
	*p = next
	text := p.visibleText()
	return text, first || text != previous
}

func (p HistoryReply) visibleText() string {
	if p.visible {
		return p.text
	}
	return ""
}

// readCodexHistoryReply reads at most one text block. Completed turns use the ordinary transcript
// projection. The newest turn must still be running, so an older interrupted turn cannot reappear.
func readCodexHistoryReply(ctx context.Context, db, thread string, read func(context.Context, string, string, any) error) (historyReplyRow, error) {
	if !nodeclient.ValidSessionID(thread) {
		return historyReplyRow{}, fmt.Errorf("invalid Codex history thread")
	}
	// Leave room for JSON escaping under the client socket's 4 MiB frame budget.
	// Beyond the budget a moving suffix keeps showing the newest text.
	const previewRunes = 256 << 10
	query := fmt.Sprintf(`
		WITH latest AS (
			SELECT turn_id, status FROM thread_turns WHERE thread_id = '%[1]s'
			ORDER BY rollout_ordinal DESC LIMIT 1
		), reply AS (
			SELECT t.turn_id AS turn, json_extract(i.item_json, '$.text') AS text
			FROM latest t JOIN thread_items i ON i.thread_id = '%[1]s' AND i.turn_id = t.turn_id
			WHERE t.status = 'inProgress' AND i.item_type = 'agentMessage'
				AND COALESCE(json_extract(i.item_json, '$.delivery'), '') <> 'async'
				AND trim(COALESCE(json_extract(i.item_json, '$.text'), '')) <> ''
			ORDER BY i.rollout_ordinal DESC LIMIT 1
		)
		SELECT turn, CASE WHEN length(text) > %[2]d THEN '…' || substr(text, -%[2]d) ELSE text END AS text,
			(SELECT max(a.created_at_ms) FROM thread_items a WHERE a.thread_id = '%[1]s' AND a.turn_id = reply.turn) AS activity_ms
		FROM reply`, thread, previewRunes)
	var rows []historyReplyRow
	if err := read(ctx, db, query, &rows); err != nil {
		return historyReplyRow{}, err
	}
	if len(rows) == 0 {
		return historyReplyRow{}, nil
	}
	return rows[0], nil
}

// ReadArchivedIDs reads thread ids marked archived in state_*.sqlite.
// Returns nil when the database, sqlite3, or archived column is unavailable.
func ReadArchivedIDs(ctx context.Context, db string, read func(context.Context, string, string, any) error) map[string]bool {
	var rows []struct {
		ID string `json:"id"`
	}
	if err := read(ctx, db, `SELECT id FROM threads WHERE archived != 0`, &rows); err != nil || len(rows) == 0 {
		return nil
	}
	out := make(map[string]bool, len(rows))
	for _, r := range rows {
		if r.ID != "" {
			out[r.ID] = true
		}
	}
	return out
}

// FileStamp identifies a database file revision by its timestamp and size.
func FileStamp(path string) string {
	st, err := os.Stat(path)
	if err != nil {
		return "-;"
	}
	return fmt.Sprintf("%d.%d;", st.ModTime().UnixNano(), st.Size())
}

// LatestDatabase finds the database with the largest numeric suffix.
func LatestDatabase(home, prefix string, glob func(string) ([]string, error)) string {
	paths, _ := glob(filepath.Join(home, prefix+"*.sqlite"))
	best, bestN := "", -1
	for _, p := range paths {
		n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(filepath.Base(p), prefix), ".sqlite"))
		if err == nil && n > bestN {
			best, bestN = p, n
		}
	}
	return best
}

// PruneHistory removes the files of home's chats the App no longer lists, and temporary files a stopped write left
// behind.
func PruneHistory(dir, tag string, keep func(string) bool) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".write-") {
			if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > time.Hour {
				os.Remove(filepath.Join(dir, name))
			}
			continue
		}
		if !strings.HasPrefix(name, tag+"-") {
			continue
		}
		thread := strings.TrimPrefix(name, tag+"-")
		for _, ext := range []string{".lock", ".mark", ".jsonl"} {
			thread = strings.TrimSuffix(thread, ext)
		}
		if !keep(thread) {
			os.Remove(filepath.Join(dir, name))
		}
	}
}
