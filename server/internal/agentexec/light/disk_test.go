package light

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func writeDiskSession(t *testing.T, sessions, dir, id, title, cwd string, modified time.Time) string {
	t.Helper()
	d := filepath.Join(sessions, dir)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	q := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	body := ""
	if title != "" {
		body += `{"type":"title","v":1,"title":` + q(title) + "}\n"
	}
	body += `{"type":"session","version":3,"id":"` + id + `","cwd":` + q(cwd) + `,"title":` + q(title) + "}\n"
	p := filepath.Join(d, "2026-11-09T00-00-00-000Z_"+id+".jsonl")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, modified, modified); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDiskScanOrderCacheAndBadLines(t *testing.T) {
	home := t.TempDir()
	sessions := filepath.Join(home, ".omp", "agent", "sessions")
	now := time.Now()
	writeDiskSession(t, sessions, "-w-app", "id-1", "fix the parser", "/w/app", now.Add(-time.Minute))
	writeDiskSession(t, sessions, "-w-lib", "id-2", "", "/w/lib", now.Add(-2*time.Minute))
	writeDiskSession(t, sessions, "-w-old", "id-3", "old", "/w/old", now.Add(-8*24*time.Hour))

	d := NewDiskStore()
	rows := d.Sessions(sessions)
	if len(rows) != 2 {
		t.Fatalf("rows %+v", rows)
	}
	if rows[0].ID != "id-1" || rows[0].Title != "fix the parser" || rows[1].ID != "id-2" {
		t.Fatalf("order/fields wrong: %+v", rows)
	}
	reads := d.Reads
	if got := d.Sessions(sessions); len(got) != 2 || d.Reads != reads {
		t.Fatalf("cache window rescanned: reads %d -> %d", reads, d.Reads)
	}

	// A changed file is read again.
	writeDiskSession(t, sessions, "-w-app", "id-1", "fix the parser", "/w/app", now)
	d.At = time.Time{}
	_ = d.Sessions(sessions)
	if d.Reads != reads+1 {
		t.Fatalf("one changed file should be read once more: %d -> %d", reads, d.Reads)
	}
}

func TestDiskScanCap(t *testing.T) {
	sessions := filepath.Join(t.TempDir(), "sessions")
	now := time.Now()
	for i := range DiskMax + 5 {
		id := fmt.Sprintf("id-%012d", i)
		writeDiskSession(t, sessions, "-w-many", id, "", "/w/many", now.Add(-time.Duration(i)*time.Second))
	}
	d := NewDiskStore()
	rows := d.Sessions(sessions)
	if len(rows) != DiskMax {
		t.Fatalf("%d rows", len(rows))
	}
	if rows[0].ID != "id-000000000000" || !rows[0].Modified.After(rows[1].Modified) {
		t.Fatalf("not newest first: %+v", rows[:2])
	}
}

func TestDiskScanSlowGoesOn(t *testing.T) {
	sessions := filepath.Join(t.TempDir(), "sessions")
	now := time.Now()
	for i := 1; i <= 3; i++ {
		writeDiskSession(t, sessions, fmt.Sprintf("-w-slow%d", i), fmt.Sprintf("id-%d", i), "slow", "/w/slow",
			now.Add(-time.Duration(i)*time.Minute))
	}
	d := NewDiskStore()
	d.Timeout = time.Nanosecond
	var rows []DiskSession
	for scan := 0; scan < 3 && len(rows) == 0; scan++ {
		d.At = time.Time{}
		rows = d.Sessions(sessions)
	}
	if len(rows) != 3 {
		t.Fatalf("slow disk listed %d, want 3", len(rows))
	}
	if d.Reads != 3 {
		t.Fatalf("read %d heads for 3 files", d.Reads)
	}
}

func TestDiskStoreTimeoutWriteIsSynchronized(t *testing.T) {
	sessions := filepath.Join(t.TempDir(), "sessions")
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	d := NewDiskStore()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(2)
		go func() { defer wg.Done(); d.SetTimeout(time.Millisecond) }()
		go func() { defer wg.Done(); _ = d.Sessions(sessions) }()
	}
	wg.Wait()
}

func TestFullIndexDedupsNewestFirst(t *testing.T) {
	sessions := filepath.Join(t.TempDir(), "sessions")
	now := time.Now()
	// Same id in two encoded cwd dirs; the newest file wins.
	writeDiskSession(t, sessions, "-w-a", "dup", "older", "/w/a", now.Add(-2*time.Hour))
	writeDiskSession(t, sessions, "-w-b", "dup", "newer", "/w/b", now.Add(-time.Minute))
	writeDiskSession(t, sessions, "-w-c", "other", "other", "/w/c", now.Add(-30*24*time.Hour))

	idx := NewFullIndex()
	rows := idx.Sessions(sessions)
	if len(rows) != 2 {
		t.Fatalf("want deduped 2 rows, got %+v", rows)
	}
	if rows[0].ID != "dup" || rows[0].Title != "newer" || rows[0].Cwd != "/w/b" {
		t.Fatalf("newest duplicate should win: %+v", rows[0])
	}
	if s, ok := idx.Find(sessions, "other"); !ok || s.ID != "other" {
		t.Fatalf("Find other failed: %+v %v", s, ok)
	}
}
