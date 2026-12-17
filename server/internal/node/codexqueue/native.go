package codexqueue

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type nativeItem struct {
	text        string
	clientMsgID string
}

type nativeCacheEntry struct {
	sync.Mutex
	at    time.Time
	stamp string
	rows  map[string][]nativeItem
	err   error
}

// NativeCache caches parsed queue_*.sqlite contents per Codex home, keyed by DB+WAL file stamp.
// Its zero value is ready for use.
type NativeCache struct {
	mu     sync.Mutex
	byHome map[string]*nativeCacheEntry
}

// Delete removes any cached entries for homes.
func (c *NativeCache) Delete(homes ...string) {
	c.mu.Lock()
	for _, home := range homes {
		delete(c.byHome, home)
	}
	c.mu.Unlock()
}

// LatestDB returns the highest-numbered queue_*.sqlite path inside home.
func LatestDB(home string) string {
	paths, _ := filepath.Glob(filepath.Join(home, "queue_*.sqlite"))
	db, version := "", -1
	for _, path := range paths {
		v, perr := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "queue_"), ".sqlite"))
		if perr == nil && v > version {
			db, version = path, v
		}
	}
	return db
}

// Read returns per-thread queued display texts and client_msg_ids from the newest queue_*.sqlite
// database in home, plus whether a queue database exists on disk.
func (c *NativeCache) Read(
	home string,
	errRetry time.Duration,
	stampFor func(dbPath string) string,
	query func(ctx context.Context, dbPath, sql string, into any) error,
) (texts map[string][]string, clientIDs map[string][]string, hasDB bool, err error) {
	return c.ReadDB(home, LatestDB(home), errRetry, stampFor, query)
}

// ReadDB returns per-thread queued display texts and client_msg_ids from db for home, plus whether
// a queue database exists on disk. Passing an empty db clears any cached entry for home.
func (c *NativeCache) ReadDB(
	home, db string,
	errRetry time.Duration,
	stampFor func(dbPath string) string,
	query func(ctx context.Context, dbPath, sql string, into any) error,
) (texts map[string][]string, clientIDs map[string][]string, hasDB bool, err error) {
	if db == "" {
		c.Delete(home)
		return map[string][]string{}, map[string][]string{}, false, nil
	}

	c.mu.Lock()
	if c.byHome == nil {
		c.byHome = map[string]*nativeCacheEntry{}
	}
	entry := c.byHome[home]
	if entry == nil {
		entry = &nativeCacheEntry{}
		c.byHome[home] = entry
	}
	c.mu.Unlock()

	entry.Lock()
	defer entry.Unlock()

	stamp := stampFor(db)
	if stamp == entry.stamp && (entry.err == nil || time.Since(entry.at) < errRetry) {
		if entry.err != nil {
			return nil, nil, true, entry.err
		}
		tx, cids := projectNativeItems(entry.rows)
		return tx, cids, true, nil
	}

	entry.at, entry.stamp = time.Now(), stamp
	out, qerr := readNativeSQLite(db, query)
	entry.err = qerr
	if qerr != nil {
		entry.rows = nil
		return nil, nil, true, qerr
	}
	entry.rows = out
	tx, cids := projectNativeItems(out)
	return tx, cids, true, nil
}

func readNativeSQLite(db string, query func(ctx context.Context, dbPath, sql string, into any) error) (map[string][]nativeItem, error) {
	var rows []struct {
		Thread  string `json:"thread_id"`
		Payload string `json:"payload_json"`
	}
	if err := query(context.Background(), db, "SELECT thread_id, payload_json FROM queued_items ORDER BY thread_id, queue_order, created_at_ms, id", &rows); err != nil {
		return nil, err
	}
	out := map[string][]nativeItem{}
	for _, row := range rows {
		text, cid, ok := DecodePayload(row.Payload)
		if !ok {
			continue
		}
		out[row.Thread] = append(out[row.Thread], nativeItem{text: text, clientMsgID: cid})
	}
	return out, nil
}

// DecodePayload extracts display text and any client_msg_id from one queue_*.sqlite payload_json row.
func DecodePayload(raw string) (text, clientMsgID string, ok bool) {
	var payload struct {
		ClientID            string `json:"client_id"`
		ClientUserMessageID string `json:"client_user_message_id"`
		ClientUserMsgCamel  string `json:"clientUserMessageId"`
		UserInput           *struct {
			ClientID            string `json:"client_id"`
			ClientUserMessageID string `json:"client_user_message_id"`
			ClientUserMsgCamel  string `json:"clientUserMessageId"`
			Content             []struct {
				Type string `json:"type"`
				Text string `json:"text"`
				Path string `json:"path"`
			} `json:"content"`
		} `json:"UserInput"`
	}
	if json.Unmarshal([]byte(raw), &payload) != nil || payload.UserInput == nil {
		return "", "", false
	}
	var parts []string
	for _, input := range payload.UserInput.Content {
		switch input.Type {
		case "text":
			parts = append(parts, input.Text)
		case "localImage":
			parts = append(parts, "<attached_images>\n"+input.Path+"\n</attached_images>")
		}
	}
	cid := FirstTrimmedNonEmpty(
		payload.UserInput.ClientID,
		payload.UserInput.ClientUserMessageID,
		payload.UserInput.ClientUserMsgCamel,
		payload.ClientID,
		payload.ClientUserMessageID,
		payload.ClientUserMsgCamel,
	)
	return strings.Join(parts, "\n\n"), cid, true
}

// FirstTrimmedNonEmpty returns the first non-whitespace value, trimmed.
func FirstTrimmedNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func projectNativeItems(rows map[string][]nativeItem) (texts map[string][]string, clientIDs map[string][]string) {
	texts = make(map[string][]string, len(rows))
	clientIDs = make(map[string][]string, len(rows))
	for thread, list := range rows {
		if len(list) == 0 {
			continue
		}
		tx := make([]string, len(list))
		var cids []string
		for i, it := range list {
			tx[i] = it.text
			if it.clientMsgID != "" {
				cids = append(cids, it.clientMsgID)
			}
		}
		texts[thread] = tx
		if len(cids) > 0 {
			clientIDs[thread] = cids
		}
	}
	return texts, clientIDs
}
