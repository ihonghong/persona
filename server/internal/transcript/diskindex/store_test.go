package diskindex

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func testStore(t *testing.T, maxBytes int64) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "index"), maxBytes)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func testMeta(ino uint64, size int64, at time.Time, sample uint32, tag string) Meta {
	return NewMeta(ino, size, at, at.Add(time.Second), sample, []byte(tag))
}

func TestRecordRoundTripMetadataAndChecksum(t *testing.T) {
	s := testStore(t, 1<<20)
	now := time.Unix(1700000000, 1234).UTC()
	meta := testMeta(42, 999, now, 0xdeadbeef, "tag-1")
	payload := []byte(`{"lineStarts":[1,2,3]}`)
	if err := s.PutRecord("scan-index", "/transcripts/a.jsonl", meta, payload); err != nil {
		t.Fatal(err)
	}
	got, gotMeta, ok := s.GetRecord("scan-index", "/transcripts/a.jsonl")
	if !ok || !bytes.Equal(got, payload) {
		t.Fatalf("round trip: got %q ok=%v", got, ok)
	}
	if gotMeta.Inode() != 42 || gotMeta.Size() != 999 || !gotMeta.ModTime().Equal(now.UTC()) ||
		!gotMeta.ChangeTime().Equal(now.Add(time.Second)) || gotMeta.Sample() != 0xdeadbeef ||
		string(gotMeta.Tag()) != "tag-1" {
		t.Fatalf("meta mismatch: %+v", gotMeta)
	}
	if _, _, ok := s.GetRecord("cold-projections", "/transcripts/a.jsonl"); ok {
		t.Fatal("record visible under another kind")
	}
	if _, _, ok := s.GetRecord("scan-index", "/transcripts/b.jsonl"); ok {
		t.Fatal("record visible under another key")
	}

	path := s.recordPath("scan-index", "/transcripts/a.jsonl")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)/2] ^= 0xff
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := s.GetRecord("scan-index", "/transcripts/a.jsonl"); ok {
		t.Fatal("corrupted record was accepted")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("corrupt record was left behind: %v", err)
	}

	if err := s.PutRecord("scan-index", "/transcripts/a.jsonl", meta, payload); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, 10); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := s.GetRecord("scan-index", "/transcripts/a.jsonl"); ok {
		t.Fatal("truncated record was accepted")
	}
}

func TestPrivateDirectoryIsRefused(t *testing.T) {
	if os.Getenv("GOOS") == "windows" {
		t.Skip("POSIX permission check")
	}
	dir := filepath.Join(t.TempDir(), "open")
	if err := os.MkdirAll(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, 1<<20); err == nil {
		t.Fatal("accepted a folder open to other users")
	}
	target := filepath.Join(t.TempDir(), "target")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(link, 1<<20); err == nil {
		t.Fatal("followed a symlink cache folder")
	}
	s := testStore(t, 1<<20)
	st, err := os.Stat(s.Dir())
	if err != nil || st.Mode().Perm()&0o077 != 0 {
		t.Fatalf("cache dir mode %v (%v), want user-private", st.Mode(), err)
	}
}

func TestLeavesNoTemporaryFiles(t *testing.T) {
	s := testStore(t, 1<<20)
	for i := 0; i < 5; i++ {
		if err := s.PutRecord("items", "k", testMeta(1, 2, time.Now(), 3, ""), []byte("payload")); err != nil {
			t.Fatal(err)
		}
	}
	var temps int
	_ = filepath.WalkDir(s.Dir(), func(path string, d os.DirEntry, err error) error {
		if err == nil && strings.HasPrefix(d.Name(), ".tmp-") {
			temps++
		}
		return nil
	})
	if temps != 0 {
		t.Fatalf("%d temporary files left", temps)
	}
}

func TestLRUDiskCapEvictsLeastRecentlyUsed(t *testing.T) {
	s := testStore(t, 3000)
	now := time.Unix(1700000000, 0).UTC()
	s.now = func() time.Time { return now }
	write := func(name string, size int) {
		t.Helper()
		if err := s.PutRecord("items", name, testMeta(1, 2, now, 3, ""), bytes.Repeat([]byte(name), size)); err != nil {
			t.Fatal(err)
		}
	}
	write("a", 1000)
	now = now.Add(time.Second)
	write("b", 1000)
	now = now.Add(time.Second)
	// Access a so b becomes the least recently used.
	if _, _, ok := s.GetRecord("items", "a"); !ok {
		t.Fatal("a missing")
	}
	now = now.Add(time.Second)
	write("c", 1000)
	// Three records do not fit: b, the least recently used, must be evicted.
	if _, err := os.Stat(s.recordPath("items", "b")); !os.IsNotExist(err) {
		t.Fatalf("least recently used record stayed: %v", err)
	}
	for _, name := range []string{"a", "c"} {
		if _, err := os.Stat(s.recordPath("items", name)); err != nil {
			t.Fatalf("recently used record %s evicted: %v", name, err)
		}
	}
	if total := walkBytes(s.Dir()); total > s.maxBytes {
		t.Fatalf("disk usage %d over cap %d", total, s.maxBytes)
	}

	// A file larger than the cap is not kept either.
	s.maxBytes = 64
	now = now.Add(time.Second)
	if err := s.PutRecord("items", "huge", testMeta(1, 2, now, 3, ""), bytes.Repeat([]byte("x"), 4096)); err != nil {
		t.Fatal(err)
	}
	if total := walkBytes(s.Dir()); total > s.maxBytes {
		t.Fatalf("disk usage %d over cap %d after oversized write", total, s.maxBytes)
	}
}

func TestSampleDetectsInPlaceEdits(t *testing.T) {
	data := bytes.Repeat([]byte("abcdefgh"), 40000)
	r := bytes.NewReader(data)
	base, ok := Sample(r, int64(len(data)))
	if !ok {
		t.Fatal("sample failed")
	}
	if got, ok := Sample(bytes.NewReader(data), int64(len(data))); !ok || got != base {
		t.Fatal("sample is not deterministic")
	}
	for _, at := range []int{0, len(data) / 2, len(data) - 1} {
		edited := append([]byte(nil), data...)
		edited[at] ^= 0xff
		if got, ok := Sample(bytes.NewReader(edited), int64(len(data))); !ok || got == base {
			t.Fatalf("sample missed edit at %d", at)
		}
	}
	if _, ok := Sample(bytes.NewReader(data[:100]), int64(len(data))); ok {
		t.Fatal("sample accepted a short read")
	}
}

func TestBlobStoreContentAddressedAndO1Read(t *testing.T) {
	s := testStore(t, 1<<20)
	a := bytes.Repeat([]byte("large tool output "), 5000)
	refA, err := s.PutBlob(a)
	if err != nil {
		t.Fatal(err)
	}
	if refA.Offset() != blobHeader || refA.Length() != int64(len(a)) || !refA.Valid() {
		t.Fatalf("ref %+v", refA)
	}
	refAgain, err := s.PutBlob(a)
	if err != nil {
		t.Fatal(err)
	}
	if refA != refAgain {
		t.Fatalf("identical content produced different refs: %v vs %v", refA.DigestHex(), refAgain.DigestHex())
	}
	var files int
	_ = filepath.WalkDir(filepath.Join(s.Dir(), "blobs"), func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files++
		}
		return nil
	})
	if files != 1 {
		t.Fatalf("content addressed store kept %d files for identical content", files)
	}
	got, err := s.ReadBlob(refA)
	if err != nil || !bytes.Equal(got, a) {
		t.Fatalf("ReadBlob: %d bytes, %v", len(got), err)
	}
	// A second distinct content is a separate object.
	b := []byte("small")
	refB, err := s.PutBlob(b)
	if err != nil || refB.DigestHex() == refA.DigestHex() {
		t.Fatalf("second blob: %+v %v", refB, err)
	}
	if got, err := s.ReadBlob(refB); err != nil || !bytes.Equal(got, b) {
		t.Fatalf("small blob: %q %v", got, err)
	}

	path := s.blobPath(sha256Of(a))
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw[blobHeader+len(raw)/3] ^= 0xff
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadBlob(refA); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("corrupt blob read: %v, want ErrCorrupt", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("corrupt blob left behind: %v", err)
	}
	if _, err := ReadRef(t, s, refA); err == nil {
		// already removed; a miss is fine
	}
}

func ReadRef(t *testing.T, s *Store, ref BlobRef) ([]byte, error) {
	t.Helper()
	return s.ReadBlob(ref)
}

func sha256Of(data []byte) [32]byte {
	sum := sha256Sum(data)
	return sum
}

func TestBlobRefWireRoundTrip(t *testing.T) {
	s := testStore(t, 1<<20)
	ref, err := s.PutBlob([]byte("payload"))
	if err != nil {
		t.Fatal(err)
	}
	again, err := NewBlobRef(ref.Digest(), ref.Offset(), ref.Length())
	if err != nil || again != ref {
		t.Fatalf("ref round trip %+v != %+v (%v)", again, ref, err)
	}
	if _, err := NewBlobRef([]byte("short"), ref.Offset(), ref.Length()); err == nil {
		t.Fatal("short digest accepted")
	}
	if _, err := NewBlobRef(ref.Digest(), 0, ref.Length()); err == nil {
		t.Fatal("offset inside header accepted")
	}
}

func TestConcurrentStoreUse(t *testing.T) {
	s := testStore(t, 2<<20)
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			key := "k" + string(rune('0'+g))
			for i := 0; i < 30; i++ {
				payload := []byte(strings.Repeat(key, 20+i))
				if err := s.PutRecord("items", key, testMeta(uint64(g), int64(i), time.Now(), uint32(i), key), payload); err != nil {
					errs <- err
					return
				}
				if got, _, ok := s.GetRecord("items", key); ok && !bytes.Equal(got, payload) {
					errs <- errors.New("stale payload")
					return
				}
				ref, err := s.PutBlob(payload)
				if err != nil {
					errs <- err
					return
				}
				if got, err := s.ReadBlob(ref); err != nil || !bytes.Equal(got, payload) {
					errs <- errors.New("blob read failed")
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestScanSampleRoundTripAcrossReopen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "index")
	s, err := Open(dir, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutRecord("scan-index", "p", testMeta(7, 8, time.Unix(1, 0), 9, "t"), []byte("v")); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(dir, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	got, meta, ok := s2.GetRecord("scan-index", "p")
	if !ok || string(got) != "v" || meta.Sample() != 9 {
		t.Fatalf("reopen read: %q %+v %v", got, meta, ok)
	}
}

func TestPutBlobRepairsPayloadCorruptedFile(t *testing.T) {
	s := testStore(t, 1<<20)
	data := bytes.Repeat([]byte("important tool output "), 128)
	ref, err := s.PutBlob(data)
	if err != nil {
		t.Fatal(err)
	}
	path := s.blobPath(sha256Of(data))
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Flip a byte inside the payload while keeping the 48-byte header and file size intact.
	raw[blobHeader+17] ^= 0xff
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	ref2, err := s.PutBlob(data)
	if err != nil {
		t.Fatalf("PutBlob rewrite failed: %v", err)
	}
	if ref2 != ref {
		t.Fatalf("ref mismatch: %+v vs %+v", ref2, ref)
	}
	got, err := s.ReadBlob(ref2)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("ReadBlob after PutBlob repair failed: err=%v len=%d", err, len(got))
	}
}

func TestReadBlobRejectsTrailingBytesAndUpdatesTotal(t *testing.T) {
	t.Run("trailing garbage", func(t *testing.T) {
		s := testStore(t, 1<<20)
		data := []byte("exact-payload")
		ref, err := s.PutBlob(data)
		if err != nil {
			t.Fatal(err)
		}
		path := s.blobPath(sha256Of(data))
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte("trailing-junk")); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ReadBlob(ref); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("ReadBlob with trailing bytes = %v, want ErrCorrupt", err)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("tampered blob left behind: %v", err)
		}
	})

	t.Run("corrupt header decrements total", func(t *testing.T) {
		s := testStore(t, 1<<20)
		keepData := bytes.Repeat([]byte("k"), 500)
		badData := bytes.Repeat([]byte("b"), 600)
		if _, err := s.PutBlob(keepData); err != nil {
			t.Fatal(err)
		}
		badRef, err := s.PutBlob(badData)
		if err != nil {
			t.Fatal(err)
		}
		path := s.blobPath(sha256Of(badData))
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		raw[0] = 'X' // corrupt magic header
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ReadBlob(badRef); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("ReadBlob with bad header = %v, want ErrCorrupt", err)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("corrupt header blob left behind: %v", err)
		}
		s.mu.Lock()
		counted := s.counted
		s.mu.Unlock()
		if counted {
			t.Fatal("s.counted stayed true after corrupt blob removal; want lazy resync on next write")
		}
		if _, err := s.PutBlob([]byte("resync")); err != nil {
			t.Fatal(err)
		}
		want := walkBytes(s.Dir())
		s.mu.Lock()
		got, resynced := s.total, s.counted
		s.mu.Unlock()
		if !resynced || got != want {
			t.Fatalf("after resync write: counted=%v s.total=%d, want true and %d", resynced, got, want)
		}
	})
}

func TestSameTickPutDoesNotSelfEvict(t *testing.T) {
	t.Run("PutRecord after same-tick GetRecord touch", func(t *testing.T) {
		s := testStore(t, 2500)
		frozen := time.Unix(1700000000, 0).UTC()
		s.now = func() time.Time { return frozen }

		write := func(k string) {
			t.Helper()
			if err := s.PutRecord("items", k, testMeta(1, 2, frozen, 3, ""), bytes.Repeat([]byte("x"), 1000)); err != nil {
				t.Fatal(err)
			}
		}
		write("old")
		if _, _, ok := s.GetRecord("items", "old"); !ok {
			t.Fatal("old missing")
		}
		write("mid")
		write("newest")

		if _, _, ok := s.GetRecord("items", "newest"); !ok {
			t.Fatal("newest record was self-evicted on same-tick PutRecord")
		}
		if total := walkBytes(s.Dir()); total > s.maxBytes {
			t.Fatalf("disk usage %d over cap %d", total, s.maxBytes)
		}
	})

	t.Run("PutBlob after same-tick ReadBlob touch", func(t *testing.T) {
		s := testStore(t, 2500)
		frozen := time.Unix(1700000000, 0).UTC()
		s.now = func() time.Time { return frozen }

		ref1, err := s.PutBlob(bytes.Repeat([]byte("1"), 1000))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.ReadBlob(ref1); err != nil {
			t.Fatal(err)
		}
		ref2, err := s.PutBlob(bytes.Repeat([]byte("2"), 1000))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.ReadBlob(ref2); err != nil {
			t.Fatal(err)
		}
		blob3 := bytes.Repeat([]byte("3"), 1000)
		ref3, err := s.PutBlob(blob3)
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.ReadBlob(ref3)
		if err != nil || !bytes.Equal(got, blob3) {
			t.Fatalf("newest blob was self-evicted on same-tick PutBlob: err=%v", err)
		}
		if total := walkBytes(s.Dir()); total > s.maxBytes {
			t.Fatalf("disk usage %d over cap %d", total, s.maxBytes)
		}
	})
}

func TestCorruptRemovalAndOverwritePreserveMaxBytesEviction(t *testing.T) {
	t.Run("ReadBlob removes externally enlarged corrupt blob", func(t *testing.T) {
		s := testStore(t, 1500)
		if _, err := s.PutBlob(bytes.Repeat([]byte("a"), 600)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.PutBlob(bytes.Repeat([]byte("b"), 500)); err != nil {
			t.Fatal(err)
		}
		badData := bytes.Repeat([]byte("c"), 200)
		badRef, err := s.PutBlob(badData)
		if err != nil {
			t.Fatal(err)
		}
		badPath := s.blobPath(sha256Of(badData))
		f, err := os.OpenFile(badPath, os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(bytes.Repeat([]byte("X"), 2000)); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}

		if _, err := s.ReadBlob(badRef); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("ReadBlob(enlarged corrupt) = %v, want ErrCorrupt", err)
		}
		if _, err := s.PutBlob(bytes.Repeat([]byte("d"), 500)); err != nil {
			t.Fatal(err)
		}
		if total := walkBytes(s.Dir()); total > s.maxBytes {
			t.Fatalf("disk usage %d exceeded cap %d after ReadBlob removed enlarged corrupt blob", total, s.maxBytes)
		}
	})

	t.Run("PutBlob repairs externally enlarged corrupt blob", func(t *testing.T) {
		s := testStore(t, 1500)
		if _, err := s.PutBlob(bytes.Repeat([]byte("a"), 600)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.PutBlob(bytes.Repeat([]byte("b"), 500)); err != nil {
			t.Fatal(err)
		}
		badData := bytes.Repeat([]byte("c"), 200)
		if _, err := s.PutBlob(badData); err != nil {
			t.Fatal(err)
		}
		badPath := s.blobPath(sha256Of(badData))
		f, err := os.OpenFile(badPath, os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(bytes.Repeat([]byte("X"), 2000)); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}

		if _, err := s.PutBlob(badData); err != nil {
			t.Fatal(err)
		}
		if _, err := s.PutBlob(bytes.Repeat([]byte("d"), 500)); err != nil {
			t.Fatal(err)
		}
		if total := walkBytes(s.Dir()); total > s.maxBytes {
			t.Fatalf("disk usage %d exceeded cap %d after PutBlob repaired enlarged corrupt blob", total, s.maxBytes)
		}
	})

	t.Run("GetRecord removes externally enlarged corrupt record", func(t *testing.T) {
		s := testStore(t, 1500)
		now := time.Unix(1700000000, 0).UTC()
		if err := s.PutRecord("items", "a", testMeta(1, 1, now, 1, ""), bytes.Repeat([]byte("a"), 550)); err != nil {
			t.Fatal(err)
		}
		if err := s.PutRecord("items", "b", testMeta(2, 2, now, 2, ""), bytes.Repeat([]byte("b"), 450)); err != nil {
			t.Fatal(err)
		}
		if err := s.PutRecord("items", "bad", testMeta(3, 3, now, 3, ""), bytes.Repeat([]byte("c"), 150)); err != nil {
			t.Fatal(err)
		}
		badPath := s.recordPath("items", "bad")
		f, err := os.OpenFile(badPath, os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(bytes.Repeat([]byte("X"), 2000)); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}

		if _, _, ok := s.GetRecord("items", "bad"); ok {
			t.Fatal("GetRecord accepted externally enlarged corrupt record")
		}
		if err := s.PutRecord("items", "d", testMeta(4, 4, now, 4, ""), bytes.Repeat([]byte("d"), 500)); err != nil {
			t.Fatal(err)
		}
		if total := walkBytes(s.Dir()); total > s.maxBytes {
			t.Fatalf("disk usage %d exceeded cap %d after GetRecord removed enlarged corrupt record", total, s.maxBytes)
		}
	})

	t.Run("PutRecord direct overwrite of externally enlarged record preserves maxBytes eviction", func(t *testing.T) {
		for _, extra := range []int{600, 2000} {
			s := testStore(t, 1500)
			now := time.Unix(1700000000, 0).UTC()
			if err := s.PutRecord("items", "a", testMeta(1, 1, now, 1, ""), bytes.Repeat([]byte("a"), 550)); err != nil {
				t.Fatal(err)
			}
			if err := s.PutRecord("items", "b", testMeta(2, 2, now, 2, ""), bytes.Repeat([]byte("b"), 450)); err != nil {
				t.Fatal(err)
			}
			if err := s.PutRecord("items", "c", testMeta(3, 3, now, 3, ""), bytes.Repeat([]byte("c"), 150)); err != nil {
				t.Fatal(err)
			}
			badPath := s.recordPath("items", "c")
			f, err := os.OpenFile(badPath, os.O_WRONLY|os.O_APPEND, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.Write(bytes.Repeat([]byte("X"), extra)); err != nil {
				_ = f.Close()
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}

			// Overwrite c directly without calling GetRecord first.
			if err := s.PutRecord("items", "c", testMeta(3, 4, now, 4, ""), bytes.Repeat([]byte("c"), 150)); err != nil {
				t.Fatal(err)
			}
			if err := s.PutRecord("items", "d", testMeta(4, 5, now, 5, ""), bytes.Repeat([]byte("d"), 450)); err != nil {
				t.Fatal(err)
			}
			if total := walkBytes(s.Dir()); total > s.maxBytes {
				t.Fatalf("extra=%d: disk usage %d exceeded cap %d after direct PutRecord overwrite", extra, total, s.maxBytes)
			}
		}
	})

	t.Run("DeleteRecord of externally enlarged record preserves maxBytes eviction", func(t *testing.T) {
		for _, extra := range []int{600, 2000} {
			s := testStore(t, 1500)
			now := time.Unix(1700000000, 0).UTC()
			if err := s.PutRecord("items", "a", testMeta(1, 1, now, 1, ""), bytes.Repeat([]byte("a"), 550)); err != nil {
				t.Fatal(err)
			}
			if err := s.PutRecord("items", "b", testMeta(2, 2, now, 2, ""), bytes.Repeat([]byte("b"), 450)); err != nil {
				t.Fatal(err)
			}
			if err := s.PutRecord("items", "c", testMeta(3, 3, now, 3, ""), bytes.Repeat([]byte("c"), 150)); err != nil {
				t.Fatal(err)
			}
			badPath := s.recordPath("items", "c")
			f, err := os.OpenFile(badPath, os.O_WRONLY|os.O_APPEND, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.Write(bytes.Repeat([]byte("X"), extra)); err != nil {
				_ = f.Close()
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}

			// Delete c directly without calling GetRecord first.
			s.DeleteRecord("items", "c")
			if err := s.PutRecord("items", "d", testMeta(4, 5, now, 5, ""), bytes.Repeat([]byte("d"), 550)); err != nil {
				t.Fatal(err)
			}
			if total := walkBytes(s.Dir()); total > s.maxBytes {
				t.Fatalf("extra=%d: disk usage %d exceeded cap %d after direct DeleteRecord", extra, total, s.maxBytes)
			}
		}
	})
}
