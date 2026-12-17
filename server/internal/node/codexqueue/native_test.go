package codexqueue_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/codexqueue"
)

func TestDecodePayload(t *testing.T) {
	text, cid, ok := codexqueue.DecodePayload(`{"UserInput":{"client_id":"  cid-1  ","content":[{"type":"text","text":"hello"},{"type":"localImage","path":"/tmp/a.png"}]}}`)
	if !ok || cid != "cid-1" || text != "hello\n\n<attached_images>\n/tmp/a.png\n</attached_images>" {
		t.Fatalf("DecodePayload = (%q, %q, %v)", text, cid, ok)
	}
	_, cid2, ok := codexqueue.DecodePayload(`{"clientUserMessageId":"cid-camel","UserInput":{"content":[{"type":"text","text":"hi"}]}}`)
	if !ok || cid2 != "cid-camel" {
		t.Fatalf("camel fallback = (%q, %v)", cid2, ok)
	}
	if _, _, ok := codexqueue.DecodePayload(`{"Other":{}}`); ok {
		t.Fatal("non-UserInput payload must return ok=false")
	}
}

func TestNativeCacheByFileStamp(t *testing.T) {
	var cache codexqueue.NativeCache
	home := t.TempDir()
	db := filepath.Join(home, "queue_1.sqlite")
	if err := os.WriteFile(db, []byte("v1"), 0o600); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	stamp := "v1"
	payload := `[{"thread_id":"t1","payload_json":"{\"UserInput\":{\"client_id\":\"c1\",\"content\":[{\"type\":\"text\",\"text\":\"first\"}]}}"}]`
	query := func(_ context.Context, _, _ string, into any) error {
		calls.Add(1)
		return json.Unmarshal([]byte(payload), into)
	}

	texts, cids, hasDB, err := cache.Read(home, time.Second, func(string) string { return stamp }, query)
	if err != nil || !hasDB || !reflect.DeepEqual(texts["t1"], []string{"first"}) || !reflect.DeepEqual(cids["t1"], []string{"c1"}) {
		t.Fatalf("first read = %v %v %v %v", texts, cids, hasDB, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", calls.Load())
	}

	// Mutating returned slice does not pollute the cache, and unchanged stamp hits cache.
	texts["t1"][0] = "mutated"
	texts2, _, _, err := cache.Read(home, time.Second, func(string) string { return stamp }, query)
	if err != nil || !reflect.DeepEqual(texts2["t1"], []string{"first"}) || calls.Load() != 1 {
		t.Fatalf("cached read = %v, err=%v, calls=%d", texts2, err, calls.Load())
	}

	// Stamp change invalidates cache and refreshes.
	stamp = "v2"
	payload = `[{"thread_id":"t1","payload_json":"{\"UserInput\":{\"client_id\":\"c1\",\"content\":[{\"type\":\"text\",\"text\":\"first\"}]}}"},{"thread_id":"t1","payload_json":"{\"UserInput\":{\"client_id\":\"c2\",\"content\":[{\"type\":\"text\",\"text\":\"second\"}]}}"}]`
	texts3, cids3, _, err := cache.Read(home, time.Second, func(string) string { return stamp }, query)
	if err != nil || !reflect.DeepEqual(texts3["t1"], []string{"first", "second"}) || !reflect.DeepEqual(cids3["t1"], []string{"c1", "c2"}) || calls.Load() != 2 {
		t.Fatalf("refreshed read = %v %v err=%v calls=%d", texts3, cids3, err, calls.Load())
	}

	// Removing DB clears cache without querying.
	if err := os.Remove(db); err != nil {
		t.Fatal(err)
	}
	texts4, _, hasDB4, err := cache.Read(home, time.Second, func(string) string { return stamp }, query)
	if err != nil || hasDB4 || len(texts4) != 0 || calls.Load() != 2 {
		t.Fatalf("removed db = %v hasDB=%v err=%v calls=%d", texts4, hasDB4, err, calls.Load())
	}
}
