package codexdesktop

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Turn boundary classifications for Codex rollout event_msg lines.
const (
	TurnNone = iota
	TurnStarted
	TurnCompleted
	TurnInterrupted
)

// ReadBoundedTurnLine reads one newline-delimited line up to maxLen bytes. Lines exceeding maxLen (e.g. large tool
// outputs or base64 blobs) are drained to the next newline in O(1) memory and reported as skipped without losing the
// exact byte count or following lines.
func ReadBoundedTurnLine(r *bufio.Reader, maxLen int, buf *[]byte) (line []byte, n int64, skipped, eof bool, err error) {
	var multi bool
	for {
		frag, rerr := r.ReadSlice('\n')
		n += int64(len(frag))
		switch {
		case skipped:
			// Already draining an overlong line; discard bytes until newline or EOF.
		case rerr == nil && !multi:
			if len(frag) > maxLen {
				return nil, n, true, false, nil
			}
			return frag, n, false, false, nil
		case rerr == io.EOF && !multi:
			if len(frag) > maxLen {
				return nil, n, true, true, nil
			}
			return frag, n, false, true, nil
		default:
			if !multi {
				*buf = (*buf)[:0]
				multi = true
			}
			if len(*buf)+len(frag) > maxLen {
				*buf = (*buf)[:0]
				skipped = true
			} else {
				*buf = append(*buf, frag...)
			}
		}
		if rerr == nil {
			if skipped {
				return nil, n, true, false, nil
			}
			return *buf, n, false, false, nil
		}
		if errors.Is(rerr, bufio.ErrBufferFull) {
			continue
		}
		if rerr == io.EOF {
			if skipped {
				return nil, n, true, true, nil
			}
			return *buf, n, false, true, nil
		}
		return nil, n, false, false, rerr
	}
}

// ParseTurnBoundary reports whether a rollout JSONL line starts, completes, or interrupts a turn.
func ParseTurnBoundary(line []byte) int {
	if !bytes.Contains(line, []byte(`"event_msg"`)) ||
		(!bytes.Contains(line, []byte(`"task_started"`)) &&
			!bytes.Contains(line, []byte(`"task_complete"`)) &&
			!bytes.Contains(line, []byte(`"turn_aborted"`))) {
		return TurnNone
	}
	var e struct {
		Type    string `json:"type"`
		Payload struct {
			Type string `json:"type"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &e) != nil || e.Type != "event_msg" {
		return TurnNone
	}
	switch e.Payload.Type {
	case "task_started":
		return TurnStarted
	case "task_complete":
		return TurnCompleted
	case "turn_aborted":
		return TurnInterrupted
	}
	return TurnNone
}

// ApplyTurnBoundary updates status and interrupted for one parsed turn boundary.
func ApplyTurnBoundary(b int, working, done string, status *string, interrupted *bool) bool {
	switch b {
	case TurnStarted:
		*status, *interrupted = working, false
		return true
	case TurnCompleted:
		*status, *interrupted = done, false
		return true
	case TurnInterrupted:
		*status, *interrupted = done, true
		return true
	}
	return false
}

// ScanRolloutTurn scans turn boundaries in a .jsonl or .jsonl.zst rollout, reusing cached incremental state
// when the file only grew. Returns the resulting status, whether the latest turn ended as interrupted, the
// next byte offset for incremental plain-text scans, the observed file size/mtime, and whether to cache the mark.
func ScanRolloutTurn(
	path string,
	haveCache bool,
	cachedSize int64,
	cachedMtime time.Time,
	cachedStatus string,
	cachedInterrupted bool,
	cachedOffset int64,
	working, done, unknown string,
	maxLine int,
	maxZst int64,
	backScan func(io.ReaderAt, int64, int64, int, func([]byte) bool) int64,
	openZst func(*os.File) (io.Reader, func(), error),
) (status string, interrupted bool, offset int64, size int64, mtime time.Time, cacheable bool) {
	st, err := os.Stat(path)
	if err != nil {
		return unknown, false, 0, 0, time.Time{}, false
	}
	size, mtime = st.Size(), st.ModTime()
	status, interrupted = done, false
	var off int64
	compressed := strings.HasSuffix(path, ".zst")
	if haveCache {
		if cachedSize == size && cachedMtime.Equal(mtime) {
			return cachedStatus, cachedInterrupted, cachedOffset, size, mtime, false
		}
		if !compressed && size > cachedSize {
			status, interrupted, off = cachedStatus, cachedInterrupted, cachedOffset
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return unknown, false, 0, size, mtime, false
	}
	defer f.Close()
	if !compressed && off == 0 {
		off = backScan(f, 0, size, maxLine, func(line []byte) bool {
			return !ApplyTurnBoundary(ParseTurnBoundary(line), working, done, &status, &interrupted)
		})
		return status, interrupted, off, size, mtime, true
	}
	var reader *bufio.Reader
	var zstLimit *io.LimitedReader
	if compressed {
		r, closeReader, err := openZst(f)
		if err != nil {
			return unknown, false, 0, size, mtime, true
		}
		defer closeReader()
		zstLimit = &io.LimitedReader{R: r, N: maxZst + 1}
		reader = bufio.NewReaderSize(zstLimit, 32<<10)
	} else {
		if _, err := f.Seek(off, io.SeekStart); err != nil {
			return unknown, false, 0, size, mtime, false
		}
		reader = bufio.NewReaderSize(io.LimitReader(f, size-off), 32<<10)
	}
	var lineBuf []byte
	for {
		line, nBytes, skipped, eof, err := ReadBoundedTurnLine(reader, maxLine, &lineBuf)
		if err != nil {
			return unknown, false, 0, size, mtime, compressed
		}
		if eof && (!compressed || nBytes == 0) {
			break // Retry an unfinished line at the same offset when the rollout grows.
		}
		if !compressed {
			off += nBytes
		}
		if !skipped {
			ApplyTurnBoundary(ParseTurnBoundary(line), working, done, &status, &interrupted)
		}
		if eof {
			break
		}
	}
	if compressed && zstLimit.N == 0 {
		return unknown, false, 0, size, mtime, true
	}
	return status, interrupted, off, size, mtime, true
}

// HistoryThreadKey returns the physical thread_turns.thread_id for the latest segment of thread.
// Paginated continuations store turns under the trailing segment UUID in rolloutPath; all other threads use thread.
func HistoryThreadKey(thread, rolloutPath string) string {
	if IsContinuationPath(rolloutPath) {
		if name, ok := StripRolloutExtension(filepath.Base(rolloutPath)); ok && len(name) >= 36 {
			return name[len(name)-36:]
		}
	}
	return thread
}

// PickLatestHistoryDB returns the highest-numbered thread_history_<N>.sqlite path inside home from directory names.
func PickLatestHistoryDB(home string, names []string) string {
	db, version := "", -1
	for _, name := range names {
		if !strings.HasPrefix(name, "thread_history_") || !strings.HasSuffix(name, ".sqlite") {
			continue
		}
		v, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(name, "thread_history_"), ".sqlite"))
		if err == nil && v > version {
			db, version = filepath.Join(home, name), v
		}
	}
	return db
}

// LatestTurnStatusQuery returns the latest thread_turns.status for every physical thread_id in thread_history_*.sqlite.
const LatestTurnStatusQuery = `SELECT thread_id, status FROM (SELECT thread_id, status, ROW_NUMBER() OVER (PARTITION BY thread_id ORDER BY rollout_ordinal DESC) AS rn FROM thread_turns) WHERE rn = 1`

type lastTurnRow struct {
	Thread string `json:"thread_id"`
	Status string `json:"status"`
}

type lastTurnCacheEntry struct {
	sync.Mutex
	at    time.Time
	stamp string
	rows  map[string]string
	err   error
}

// LastTurnCache caches latest thread_turns.status per thread_id for each Codex home, validated by database + WAL stamp.
// Returned maps are read-only snapshots owned by the cache; callers must not mutate them.
type LastTurnCache struct {
	mu     sync.Mutex
	byHome map[string]*lastTurnCacheEntry
}

// NewLastTurnCache constructs an empty latest-turn status cache.
func NewLastTurnCache() *LastTurnCache {
	return &LastTurnCache{byHome: map[string]*lastTurnCacheEntry{}}
}

// Delete removes cached state for home.
func (c *LastTurnCache) Delete(home string) {
	c.mu.Lock()
	delete(c.byHome, home)
	c.mu.Unlock()
}

// Cached returns the last cached latest-turn map for home without querying SQLite.
func (c *LastTurnCache) Cached(home string) map[string]string {
	c.mu.Lock()
	e := c.byHome[home]
	c.mu.Unlock()
	if e == nil {
		return nil
	}
	e.Lock()
	rows := e.rows
	e.Unlock()
	return rows
}

// ReadHome resolves the newest thread_history_*.sqlite in home and returns its cached latest turn statuses.
func (c *LastTurnCache) ReadHome(
	home string,
	names []string,
	hasNames bool,
	glob func(string) ([]string, error),
	sqliteStamp string,
	retryTTL time.Duration,
	query func(context.Context, string, string, any) error,
) map[string]string {
	var db string
	if hasNames {
		db = PickLatestHistoryDB(home, names)
	} else {
		db = LatestDatabase(home, "thread_history_", glob)
	}
	if db == "" {
		c.Delete(home)
		return nil
	}
	stamp := db + ";" + FileStamp(db) + FileStamp(db+"-wal") + sqliteStamp
	rows, err := c.Read(home, stamp, retryTTL, func(into any) error {
		return query(context.Background(), db, LatestTurnStatusQuery, into)
	})
	if err != nil {
		return nil
	}
	return rows
}

// Read returns cached latest turn statuses for home when stamp is unchanged, or runs query to populate a slice of rows.
func (c *LastTurnCache) Read(home, stamp string, retryTTL time.Duration, query func(into any) error) (map[string]string, error) {
	c.mu.Lock()
	e := c.byHome[home]
	if e == nil {
		e = &lastTurnCacheEntry{}
		c.byHome[home] = e
	}
	c.mu.Unlock()

	e.Lock()
	defer e.Unlock()

	if stamp == e.stamp && (e.err == nil || time.Since(e.at) < retryTTL) {
		return e.rows, e.err
	}

	e.at, e.stamp = time.Now(), stamp
	var rows []lastTurnRow
	err := query(&rows)
	e.err = err
	if err != nil {
		e.rows = nil
		return nil, err
	}
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		if r.Thread != "" {
			out[r.Thread] = r.Status
		}
	}
	e.rows = out
	return out, nil
}
