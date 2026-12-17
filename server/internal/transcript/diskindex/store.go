package diskindex

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultMaxBytes bounds the cache when no cap is given.
	DefaultMaxBytes int64 = 128 << 20
	// DefaultDirectoryName is the user-private cache folder the node stores these indexes under.
	DefaultDirectoryName = "transcript-index"

	recordMagic   = "PDIX"
	recordVersion = 1
)

const (
	maxKeyLen     = 64 << 10
	maxTagLen     = 64 << 10
	maxPayloadLen = 512 << 20
	maxKindLen    = 32
)

// Meta identifies the source file version a record belongs to. It carries the
// inode, size, modification and change times, a checksum of sampled bytes, and an
// opaque tag the caller validates with the payload.
type Meta struct {
	ino    uint64
	size   int64
	mtime  int64
	ctime  int64
	sample uint32
	tag    []byte
}

// NewMeta builds a record identity.
func NewMeta(ino uint64, size int64, mtime, ctime time.Time, sample uint32, tag []byte) Meta {
	m := Meta{ino: ino, size: size, sample: sample, tag: append([]byte(nil), tag...)}
	if !mtime.IsZero() {
		m.mtime = mtime.UTC().UnixNano()
	}
	if !ctime.IsZero() {
		m.ctime = ctime.UTC().UnixNano()
	}
	return m
}

func (m Meta) Inode() uint64 { return m.ino }
func (m Meta) Size() int64   { return m.size }
func (m Meta) ModTime() time.Time {
	if m.mtime == 0 {
		return time.Time{}
	}
	return time.Unix(0, m.mtime).UTC()
}
func (m Meta) ChangeTime() time.Time {
	if m.ctime == 0 {
		return time.Time{}
	}
	return time.Unix(0, m.ctime).UTC()
}
func (m Meta) Sample() uint32 { return m.sample }
func (m Meta) Tag() []byte    { return append([]byte(nil), m.tag...) }

// Store is one open cache directory. Its methods are safe for concurrent use.
type Store struct {
	dir      string
	maxBytes int64
	now      func() time.Time

	mu        sync.Mutex
	total     int64
	sizes     map[string]int64
	counted   bool
	lastTouch time.Time
}

// Open opens (creating with 0700 if needed) the cache directory and checks that
// it is private to the current user.
func Open(dir string, maxBytes int64) (*Store, error) {
	if dir == "" {
		return nil, errors.New("diskindex: empty directory")
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	if err := ensurePrivateDir(dir); err != nil {
		return nil, err
	}
	return &Store{dir: dir, maxBytes: maxBytes, now: time.Now}, nil
}

// Dir is the cache directory this store owns.
func (s *Store) Dir() string { return s.dir }

// MaxBytes is the LRU disk cap.
func (s *Store) MaxBytes() int64 { return s.maxBytes }

func validKind(kind string) bool {
	if kind == "" || len(kind) > maxKindLen {
		return false
	}
	for i := 0; i < len(kind); i++ {
		c := kind[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' {
			continue
		}
		return false
	}
	return true
}

func keyHash(key string) string {
	sum := sha256.Sum256([]byte(key))
	return fmt.Sprintf("%x", sum[:])
}

func (s *Store) recordPath(kind, key string) string {
	return filepath.Join(s.dir, "records", kind, keyHash(key))
}

// PutRecord atomically replaces the record for (kind, key). The envelope checksum
// covers kind, key, metadata, tag and payload.
func (s *Store) PutRecord(kind, key string, meta Meta, payload []byte) error {
	if !validKind(kind) {
		return fmt.Errorf("diskindex: invalid record kind %q", kind)
	}
	if len(key) > maxKeyLen || len(payload) > maxPayloadLen || len(meta.tag) > maxTagLen {
		return errors.New("diskindex: record too large")
	}
	data := encodeRecord(kind, key, meta, payload)
	path := s.recordPath(kind, key)
	s.mu.Lock()
	defer s.mu.Unlock()
	old, statErr := fileSize(path)
	if err := writeAtomic(path, data); err != nil {
		return err
	}
	at := s.nextWriteTimeLocked()
	_ = os.Chtimes(path, at, at)
	switch {
	case statErr == nil:
		s.recordWrittenLocked(path, int64(len(data)), old, true)
	case os.IsNotExist(statErr):
		s.recordWrittenLocked(path, int64(len(data)), 0, false)
	default:
		s.invalidateCountLocked()
	}
	return s.evictLocked(path)
}

// GetRecord returns a record whose envelope checksum and kind/key are valid. A
// corrupt record is removed and reported as a miss.
func (s *Store) GetRecord(kind, key string) ([]byte, Meta, bool) {
	if !validKind(kind) {
		return nil, Meta{}, false
	}
	path := s.recordPath(kind, key)
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, err := readFile(path)
	if err != nil {
		return nil, Meta{}, false
	}
	meta, payload, err := decodeRecord(raw, kind, key)
	if err != nil {
		_ = os.Remove(path)
		s.invalidateCountLocked()
		return nil, Meta{}, false
	}
	s.touchLocked(path)
	return payload, meta, true
}

// DeleteRecord removes a record if it is present.
func (s *Store) DeleteRecord(kind, key string) {
	if !validKind(kind) {
		return
	}
	path := s.recordPath(kind, key)
	s.mu.Lock()
	defer s.mu.Unlock()
	n, statErr := fileSize(path)
	if statErr != nil {
		if os.IsNotExist(statErr) && s.counted {
			if _, tracked := s.sizes[path]; tracked {
				s.invalidateCountLocked()
			}
		}
		return
	}
	if os.Remove(path) != nil {
		return
	}
	if !s.counted {
		return
	}
	prev, tracked := s.sizes[path]
	if !tracked || prev != n {
		s.invalidateCountLocked()
		return
	}
	delete(s.sizes, path)
	s.total -= prev
	if s.total < 0 {
		s.invalidateCountLocked()
	}
}

func (s *Store) invalidateCountLocked() {
	s.counted = false
	s.total = 0
	s.sizes = nil
}

func (s *Store) recordWrittenLocked(path string, newSize, oldSize int64, existed bool) {
	if !s.counted {
		return
	}
	prev, tracked := s.sizes[path]
	if existed {
		if !tracked || prev != oldSize {
			s.invalidateCountLocked()
			return
		}
		s.sizes[path] = newSize
		s.total += newSize - prev
	} else {
		if tracked {
			s.invalidateCountLocked()
			return
		}
		if s.sizes == nil {
			s.sizes = make(map[string]int64)
		}
		s.sizes[path] = newSize
		s.total += newSize
	}
	if s.total < 0 {
		s.invalidateCountLocked()
	}
}

// evictLocked removes the least recently used files until the directory is back
// under its byte cap. keepPath (when non-empty) is evicted last so a newly written
// file that fits within maxBytes is never self-evicted on a timestamp tie.
func (s *Store) evictLocked(keepPath string) error {
	if !s.counted {
		s.total, s.sizes = walkFiles(s.dir)
		s.counted = true
	}
	if s.total <= s.maxBytes {
		return nil
	}
	type entry struct {
		path string
		size int64
		mod  time.Time
	}
	var files []entry
	sizes := make(map[string]int64)
	var total int64
	_ = filepath.WalkDir(s.dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() || strings.HasPrefix(d.Name(), ".tmp-") {
			return nil
		}
		st, err := d.Info()
		if err != nil || !st.Mode().IsRegular() {
			return nil
		}
		files = append(files, entry{path, st.Size(), st.ModTime()})
		sizes[path] = st.Size()
		total += st.Size()
		return nil
	})
	sort.Slice(files, func(i, j int) bool {
		iKeep := keepPath != "" && files[i].path == keepPath
		jKeep := keepPath != "" && files[j].path == keepPath
		if iKeep != jKeep {
			return !iKeep
		}
		if files[i].mod.Equal(files[j].mod) {
			return files[i].path < files[j].path
		}
		return files[i].mod.Before(files[j].mod)
	})
	for _, f := range files {
		if total <= s.maxBytes {
			break
		}
		if os.Remove(f.path) == nil {
			total -= f.size
			delete(sizes, f.path)
		}
	}
	s.total = total
	s.sizes = sizes
	s.counted = true
	return nil
}

func walkFiles(root string) (int64, map[string]int64) {
	sizes := make(map[string]int64)
	var total int64
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() || strings.HasPrefix(d.Name(), ".tmp-") {
			return nil
		}
		if st, err := d.Info(); err == nil && st.Mode().IsRegular() {
			sizes[path] = st.Size()
			total += st.Size()
		}
		return nil
	})
	return total, sizes
}

func walkBytes(root string) int64 {
	total, _ := walkFiles(root)
	return total
}

func (s *Store) nextWriteTimeLocked() time.Time {
	at := s.now()
	if !s.lastTouch.IsZero() && !at.After(s.lastTouch) {
		at = s.lastTouch.Add(time.Nanosecond)
	}
	s.lastTouch = at
	return at
}

func (s *Store) touchLocked(path string) {
	at := s.nextWriteTimeLocked()
	if st, err := os.Stat(path); err == nil && !at.After(st.ModTime()) {
		at = st.ModTime().Add(time.Nanosecond)
		s.lastTouch = at
	}
	_ = os.Chtimes(path, at, at)
}

func fileSize(path string) (int64, error) {
	st, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return st.Size(), nil
}

func readFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > maxPayloadLen+maxKeyLen+maxTagLen+4096 {
		return nil, errors.New("diskindex: invalid record file")
	}
	data := make([]byte, int(st.Size()))
	if _, err := io.ReadFull(f, data); err != nil {
		return nil, err
	}
	return data, nil
}

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := ensurePrivateDir(dir); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	// Close before rename: Windows refuses to replace a destination another handle
	// still holds, and refuses to rename a source handle that is still open.
	if err := f.Close(); err != nil {
		return err
	}
	if err := renameReplace(tmp, path); err != nil {
		return err
	}
	ok = true
	return nil
}

func renameReplace(tmp, path string) error {
	var err error
	for attempt := 0; attempt < 5; attempt++ {
		if err = os.Rename(tmp, path); err == nil {
			return nil
		}
		if runtime.GOOS != "windows" {
			return err
		}
		time.Sleep(time.Duration(attempt+1) * 5 * time.Millisecond)
	}
	return err
}

type encoder struct{ b []byte }

func (e *encoder) u8(v byte)    { e.b = append(e.b, v) }
func (e *encoder) u16(v uint16) { e.b = binary.LittleEndian.AppendUint16(e.b, v) }
func (e *encoder) u32(v uint32) { e.b = binary.LittleEndian.AppendUint32(e.b, v) }
func (e *encoder) u64(v uint64) { e.b = binary.LittleEndian.AppendUint64(e.b, v) }
func (e *encoder) i64(v int64)  { e.b = binary.LittleEndian.AppendUint64(e.b, uint64(v)) }
func (e *encoder) str(s string) {
	e.u32(uint32(len(s)))
	e.b = append(e.b, s...)
}
func (e *encoder) bytes(v []byte) {
	e.u32(uint32(len(v)))
	e.b = append(e.b, v...)
}

type decoder struct {
	b   []byte
	at  int
	err error
}

func (d *decoder) take(n int) []byte {
	if d.err != nil {
		return nil
	}
	if n < 0 || d.at+n > len(d.b) {
		d.err = errors.New("diskindex: truncated record")
		return nil
	}
	v := d.b[d.at : d.at+n]
	d.at += n
	return v
}

func (d *decoder) u8() byte {
	v := d.take(1)
	if v == nil {
		return 0
	}
	return v[0]
}
func (d *decoder) u16() uint16 {
	v := d.take(2)
	if v == nil {
		return 0
	}
	return binary.LittleEndian.Uint16(v)
}
func (d *decoder) u32() uint32 {
	v := d.take(4)
	if v == nil {
		return 0
	}
	return binary.LittleEndian.Uint32(v)
}
func (d *decoder) u64() uint64 {
	v := d.take(8)
	if v == nil {
		return 0
	}
	return binary.LittleEndian.Uint64(v)
}
func (d *decoder) i64() int64 { return int64(d.u64()) }
func (d *decoder) str() string {
	n := d.u32()
	if d.err != nil || n > maxKeyLen {
		d.err = errors.New("diskindex: invalid string length")
		return ""
	}
	v := d.take(int(n))
	return string(v)
}
func (d *decoder) bytes(max int) []byte {
	n := d.u32()
	if d.err != nil || uint64(n) > uint64(max) {
		d.err = errors.New("diskindex: invalid bytes length")
		return nil
	}
	return d.take(int(n))
}

func encodeRecord(kind, key string, meta Meta, payload []byte) []byte {
	var e encoder
	e.b = append(e.b, recordMagic...)
	e.u8(recordVersion)
	e.u16(uint16(len(kind)))
	e.b = append(e.b, kind...)
	e.str(key)
	e.u64(meta.ino)
	e.i64(meta.size)
	e.i64(meta.mtime)
	e.i64(meta.ctime)
	e.u32(meta.sample)
	e.bytes(meta.tag)
	e.u64(uint64(len(payload)))
	e.b = append(e.b, payload...)
	sum := sha256.Sum256(e.b)
	e.b = append(e.b, sum[:]...)
	return e.b
}

func decodeRecord(raw []byte, kind, key string) (Meta, []byte, error) {
	if len(raw) < len(recordMagic)+1+32 {
		return Meta{}, nil, errors.New("diskindex: short record")
	}
	body, sum := raw[:len(raw)-32], raw[len(raw)-32:]
	want := sha256.Sum256(body)
	if !bytes.Equal(sum, want[:]) {
		return Meta{}, nil, errors.New("diskindex: checksum mismatch")
	}
	if string(body[:4]) != recordMagic || body[4] != recordVersion {
		return Meta{}, nil, errors.New("diskindex: bad envelope")
	}
	d := &decoder{b: body[5:]}
	kn := int(d.u16())
	if d.err != nil || kn > maxKindLen {
		return Meta{}, nil, errors.New("diskindex: bad kind length")
	}
	gotKind := string(d.take(kn))
	gotKey := d.str()
	if gotKind != kind || gotKey != key {
		return Meta{}, nil, errors.New("diskindex: record key mismatch")
	}
	var meta Meta
	meta.ino = d.u64()
	meta.size = d.i64()
	meta.mtime = d.i64()
	meta.ctime = d.i64()
	meta.sample = d.u32()
	meta.tag = append([]byte(nil), d.bytes(maxTagLen)...)
	plen := d.u64()
	if d.err == nil && (plen > maxPayloadLen || int(plen) != len(d.b)-d.at) {
		d.err = errors.New("diskindex: payload length mismatch")
	}
	payload := append([]byte(nil), d.take(int(plen))...)
	if d.err != nil {
		return Meta{}, nil, d.err
	}
	return meta, payload, nil
}

// Sample hashes sampled bytes of the first off bytes of a file: its head, tail,
// and evenly spaced windows through the middle. It catches in-place rewrites
// whose stat metadata was restored while reading a bounded amount of data.
func Sample(r io.ReaderAt, off int64) (uint32, bool) {
	if off < 0 {
		return 0, false
	}
	if off == 0 {
		return crc32.ChecksumIEEE(nil), true
	}
	h := crc32.NewIEEE()
	read := func(start, n int64) bool {
		if n <= 0 {
			return true
		}
		b := make([]byte, int(n))
		nr, err := r.ReadAt(b, start)
		if (err != nil && err != io.EOF) || nr != len(b) {
			return false
		}
		_, _ = h.Write(b)
		return true
	}
	const span = 64 << 10
	head := min(off, int64(span))
	if !read(0, head) {
		return 0, false
	}
	tail := min(off, int64(span))
	if !read(off-tail, tail) {
		return 0, false
	}
	const probe = 4 << 10
	for i := int64(1); i < 8; i++ {
		start := off * i / 8
		if start+probe > off {
			continue
		}
		if !read(start, probe) {
			return 0, false
		}
	}
	return h.Sum32(), true
}
