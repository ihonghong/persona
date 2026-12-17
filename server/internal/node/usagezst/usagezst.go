// Package usagezst provides pooled, bounded zstd decompression and single-pass
// cross-week caching for token-usage readers of compressed .jsonl.zst rollouts.
//
//persona:layer application
package usagezst

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/nwverse/persona/server/internal/tokenuse"
)

const (
	// MaxWindow and MaxMemory bound per-decoder allocations in the shared zstd pool.
	MaxWindow = 32 << 20
	MaxMemory = 64 << 20
)

// ErrLimitExceeded is returned when a compressed rollout exceeds the decompressed
// byte safety cap so backfill aborts instead of silently truncating and marking done.
var ErrLimitExceeded = errors.New("compressed rollout exceeded decompression limit")

var (
	decoders sync.Pool

	limitsMu   sync.RWMutex
	minLimit   int64 = 64 << 20
	maxRatio   int64 = 128
	cacheLimit       = 100_000
)

// IsZst reports whether path names a zstd-compressed rollout.
func IsZst(path string) bool { return strings.HasSuffix(path, ".zst") }

// ReadLimit returns the maximum decompressed bytes allowed for a compressed file of compressedSize bytes.
func ReadLimit(compressedSize int64) int64 {
	limitsMu.RLock()
	minL, ratio := minLimit, maxRatio
	limitsMu.RUnlock()
	if compressedSize <= 0 {
		return minL
	}
	if compressedSize > math.MaxInt64/ratio {
		return math.MaxInt64
	}
	return max(minL, compressedSize*ratio)
}

// DefaultCacheLimit returns the default per-run future-week record cache cap.
func DefaultCacheLimit() int {
	limitsMu.RLock()
	n := cacheLimit
	limitsMu.RUnlock()
	return n
}

// SetLimitsForTest overrides the decompression cap and cache record budget for tests and returns a restore func.
func SetLimitsForTest(minBytes, ratio int64, maxCacheRecords int) func() {
	limitsMu.Lock()
	oldMin, oldRatio, oldCache := minLimit, maxRatio, cacheLimit
	if minBytes > 0 {
		minLimit = minBytes
	}
	if ratio > 0 {
		maxRatio = ratio
	}
	if maxCacheRecords > 0 {
		cacheLimit = maxCacheRecords
	}
	limitsMu.Unlock()
	return func() {
		limitsMu.Lock()
		minLimit, maxRatio, cacheLimit = oldMin, oldRatio, oldCache
		limitsMu.Unlock()
	}
}

// NewReader wraps r in a pooled single-threaded bounded zstd decoder. Callers must invoke the returned close func.
func NewReader(r io.Reader) (io.Reader, func(), error) {
	var dec *zstd.Decoder
	if v := decoders.Get(); v != nil {
		dec = v.(*zstd.Decoder)
		if err := dec.Reset(r); err != nil {
			dec.Close()
			return nil, func() {}, err
		}
	} else {
		var err error
		dec, err = zstd.NewReader(r,
			zstd.WithDecoderConcurrency(1),
			zstd.WithDecoderMaxWindow(MaxWindow),
			zstd.WithDecoderMaxMemory(MaxMemory),
		)
		if err != nil {
			return nil, func() {}, err
		}
	}
	var once sync.Once
	return dec, func() {
		once.Do(func() {
			if dec.Reset(nil) == nil {
				decoders.Put(dec)
			} else {
				dec.Close()
			}
		})
	}, nil
}

// OpenFile returns a streaming reader for f, decompressing through the shared zstd pool when f.Name() ends in .zst.
func OpenFile(f *os.File) (io.Reader, func(), error) {
	if !IsZst(f.Name()) {
		return f, func() {}, nil
	}
	return NewReader(f)
}

// LimitReader wraps r with a +1 sentinel byte so callers can detect cap truncation via lr.N == 0.
func LimitReader(r io.Reader, compressedSize int64) *io.LimitedReader {
	return &io.LimitedReader{R: r, N: ReadLimit(compressedSize) + 1}
}

// LiveStamp tracks the last scanned (size, mtime) snapshot of a compressed rollout in the live meter so unchanged
// .jsonl.zst files are never re-decompressed on subsequent sweeps.
type LiveStamp struct {
	done  bool
	size  int64
	mtime time.Time
}

// Unchanged reports whether the file snapshot matches the last completed scan.
func (s *LiveStamp) Unchanged(size int64, mtime time.Time) bool {
	return s.done && s.size == size && s.mtime.Equal(mtime)
}

// Mark records a completed scan for the given file snapshot.
func (s *LiveStamp) Mark(size int64, mtime time.Time) {
	s.done, s.size, s.mtime = true, size, mtime
}

// StartOffsetFrom finds where cutoff begins in a large plaintext transcript by stepping back from EOF; compressed
// .zst files and small files return (0, 0).
func StartOffsetFrom(path string, size int64, cutoff time.Time, small int64) (off, probed int64) {
	if size <= small || IsZst(path) {
		return 0, 0
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, 0
	}
	defer f.Close()
	buf := make([]byte, 256<<10)
	const maxLongLineSkip = 16 << 20
	for step := small; ; step *= 2 {
		pos := size - step
		if pos <= 0 {
			return 0, probed
		}
		lineStart := int64(-1)
		var sample []byte
		for scan, skipped := pos, int64(0); scan < size && skipped < maxLongLineSkip; {
			nr, _ := f.ReadAt(buf, scan)
			if nr <= 0 {
				break
			}
			probed += int64(nr)
			chunk := buf[:nr]
			if nl := bytes.IndexByte(chunk, '\n'); nl >= 0 {
				lineStart = scan + int64(nl) + 1
				sample = chunk[nl+1:]
				if len(sample) < 256 && lineStart < size {
					nr2, _ := f.ReadAt(buf, lineStart)
					probed += int64(nr2)
					sample = buf[:nr2]
				}
				break
			}
			scan += int64(nr)
			skipped += int64(nr)
		}
		if lineStart < 0 || lineStart >= size {
			continue
		}
		if ts := FirstTime(sample); !ts.IsZero() && ts.Before(cutoff) {
			return lineStart, probed
		}
	}
}

// StreamLive streams path through the pooled bounded zstd decoder and returns bytes read.
func StreamLive(path string, compressedSize int64, open func(string) (*os.File, error), eachLine func(io.Reader, func([]byte)) int64, fn func([]byte)) (int64, bool) {
	fh, err := open(path)
	if err != nil {
		return 0, false
	}
	defer fh.Close()
	reader, closeReader, err := NewReader(fh)
	if err != nil {
		return 0, true
	}
	defer closeReader()
	return eachLine(LimitReader(reader, compressedSize), fn), true
}

// FirstTime returns the first "timestamp" or "created_at" RFC3339Nano value in b.
func FirstTime(b []byte) time.Time {
	bestIdx := -1
	var bestRest []byte
	for _, key := range [][]byte{[]byte(`"timestamp":"`), []byte(`"created_at":"`)} {
		if i := bytes.Index(b, key); i >= 0 && (bestIdx < 0 || i < bestIdx) {
			bestIdx = i
			bestRest = b[i+len(key):]
		}
	}
	if bestIdx < 0 {
		return time.Time{}
	}
	j := bytes.IndexByte(bestRest, '"')
	if j < 0 {
		return time.Time{}
	}
	t, _ := time.Parse(time.RFC3339Nano, string(bestRest[:j]))
	return t
}

// FirstCwd returns the value of the first unescaped `"cwd":"..."` in b.
func FirstCwd(b []byte) string {
	key := []byte(`"cwd":"`)
	i := bytes.Index(b, key)
	if i < 0 {
		return ""
	}
	start := i + len(key) - 1
	for j := start + 1; j < len(b); j++ {
		switch b[j] {
		case '\\':
			j++
		case '"':
			var s string
			if err := json.Unmarshal(b[start:j+1], &s); err != nil {
				return ""
			}
			return s
		case '\n':
			return ""
		}
	}
	return ""
}

// HeadCwd reads up to headMost bytes from path's head (decompressing .zst in bounded steps) and returns the first cwd.
func HeadCwd(path string, open func(string) (*os.File, error), headMost int) string {
	f, err := open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	if IsZst(path) {
		reader, closeReader, err := NewReader(f)
		if err != nil {
			return ""
		}
		defer closeReader()
		var buf []byte
		for target := 16 << 10; ; target *= 4 {
			if target > headMost {
				target = headMost
			}
			chunk := make([]byte, target-len(buf))
			n, rerr := io.ReadFull(reader, chunk)
			if n > 0 {
				buf = append(buf, chunk[:n]...)
				if cwd := FirstCwd(buf); cwd != "" {
					return cwd
				}
			}
			if rerr != nil || len(buf) >= headMost {
				return ""
			}
		}
	}
	for size := 16 << 10; ; size *= 4 {
		buf := make([]byte, min(size, headMost))
		nr, _ := f.ReadAt(buf, 0)
		if cwd := FirstCwd(buf[:nr]); cwd != "" || nr < len(buf) || len(buf) >= headMost {
			return cwd
		}
	}
}

// ReadHead reads up to len(buf) bytes from path (in 4 KiB -> 16 KiB -> len(buf) steps for .zst) and returns the first
// timestamp and cwd found.
func ReadHead(
	ctx context.Context,
	path string,
	open func(string) (*os.File, error),
	buf []byte,
	wrap func(io.Reader) io.Reader,
	onPlainRead func(int),
) (time.Time, string) {
	fh, err := open(path)
	if err != nil {
		return time.Time{}, ""
	}
	defer fh.Close()
	if !IsZst(path) {
		nr, _ := io.ReadFull(fh, buf)
		if onPlainRead != nil {
			onPlainRead(nr)
		}
		return FirstTime(buf[:nr]), FirstCwd(buf[:nr])
	}
	var src io.Reader = fh
	if wrap != nil {
		src = wrap(fh)
	}
	reader, closeReader, err := NewReader(src)
	if err != nil {
		return time.Time{}, ""
	}
	defer closeReader()
	var n int
	for target := min(4<<10, len(buf)); ; {
		if ctx.Err() != nil {
			return time.Time{}, ""
		}
		nr, rerr := io.ReadFull(reader, buf[n:target])
		n += nr
		if ts := FirstTime(buf[:n]); !ts.IsZero() {
			return ts, FirstCwd(buf[:n])
		}
		if rerr != nil || target >= len(buf) {
			return time.Time{}, FirstCwd(buf[:n])
		}
		target = min(target*4, len(buf))
	}
}

// BackfillBudget bounds total future-week records stashed across one backfill run.
type BackfillBudget struct {
	used  int
	limit int
}

// NewBackfillBudget creates a shared record budget for one backfill run.
func NewBackfillBudget(limit int) *BackfillBudget { return &BackfillBudget{limit: limit} }

// Used returns the number of currently stashed future-week records.
func (b *BackfillBudget) Used() int { return b.used }

type stashedRecord struct {
	rec  tokenuse.Record
	time time.Time
}

// BackfillState keeps one compressed rollout's single-pass scan state across weekly slices.
type BackfillState struct {
	budget    *BackfillBudget
	scanned   bool
	nextStart time.Time
	pending   []stashedRecord
	dir       string
	dirSet    bool
}

// NewBackfillState creates a BackfillState backed by budget.
func NewBackfillState(budget *BackfillBudget) *BackfillState {
	return &BackfillState{budget: budget}
}

// Scanned reports whether this file has already been streamed completely.
func (s *BackfillState) Scanned() bool { return s != nil && s.scanned }

// CachedDir returns the previously resolved start directory, if cached.
func (s *BackfillState) CachedDir() (string, bool) {
	if s == nil || !s.dirSet {
		return "", false
	}
	return s.dir, true
}

// SetDir caches the resolved start directory so replay weeks do not re-open the file for headCwd.
func (s *BackfillState) SetDir(dir string) {
	if s != nil {
		s.dir, s.dirSet = dir, true
	}
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// ScanSlice streams a compressed rollout once per backfill run when s is non-nil: records in [start, end) are emitted
// via emit immediately, and later records within horizon are stashed under s's budget so subsequent weekly slices
// replay them with zero disk opens. Returns ErrLimitExceeded (without marking s scanned) if the stream exceeds ReadLimit.
func (s *BackfillState) ScanSlice(
	ctx context.Context,
	path string,
	compressedSize int64,
	open func(string) (*os.File, error),
	wrap func(io.Reader) io.Reader,
	eachLine func(io.Reader, func([]byte) bool) int64,
	parseLine func([]byte) (tokenuse.Record, bool),
	emit func(tokenuse.Record),
	start, end, horizon time.Time,
	pastLimit int,
) (int64, error) {
	if s != nil && s.scanned && !start.Before(s.nextStart) {
		if len(s.pending) == 0 {
			return 0, ctx.Err()
		}
		var keep []stashedRecord
		for _, e := range s.pending {
			if ctx.Err() != nil {
				return 0, ctx.Err()
			}
			if e.time.Before(end) {
				emit(e.rec)
			} else {
				keep = append(keep, e)
			}
		}
		if s.budget != nil {
			s.budget.used -= len(s.pending) - len(keep)
		}
		s.pending = keep
		s.nextStart = end
		return 0, ctx.Err()
	}
	fh, err := open(path)
	if err != nil {
		return 0, ctx.Err()
	}
	defer fh.Close()
	var src io.Reader = fh
	if wrap != nil {
		src = wrap(fh)
	}
	dec, closeReader, err := NewReader(src)
	if err != nil {
		if ctx.Err() == nil && s != nil {
			s.scanned, s.nextStart, s.pending = true, end, nil
		}
		return 0, ctx.Err()
	}
	defer closeReader()
	zstLimit := LimitReader(ctxReader{ctx: ctx, r: dec}, compressedSize)
	caching := s != nil && (horizon.IsZero() || end.Before(horizon))
	var stashed []stashedRecord
	var lastRecTime time.Time
	lastRecStashed := false
	budgetExceeded := false
	past := 0
	read := eachLine(zstLimit, func(line []byte) bool {
		if ctx.Err() != nil {
			return false
		}
		if ts := FirstTime(line); !ts.IsZero() {
			bound := horizon
			if !caching || budgetExceeded {
				bound = end
			}
			if !bound.IsZero() {
				if ts.Before(bound) {
					past = 0
				} else if past++; past >= pastLimit {
					return false
				}
			}
		}
		if rec, ok := parseLine(line); ok {
			if rec.More {
				if lastRecStashed && !budgetExceeded {
					if s.budget == nil || s.budget.used < s.budget.limit {
						stashed = append(stashed, stashedRecord{rec: rec, time: lastRecTime})
						if s.budget != nil {
							s.budget.used++
						}
					} else {
						s.budget.used -= len(stashed)
						stashed = nil
						budgetExceeded = true
						lastRecStashed = false
					}
				} else if !lastRecStashed {
					emit(rec)
				}
				return true
			}
			recTime := time.Time{}
			if rec.TimeNanos != 0 {
				recTime = time.Unix(0, rec.TimeNanos).UTC()
			}
			lastRecTime = recTime
			lastRecStashed = false
			if recTime.Before(end) {
				emit(rec)
			} else if caching && !budgetExceeded && (horizon.IsZero() || recTime.Before(horizon)) {
				if s.budget == nil || s.budget.used < s.budget.limit {
					stashed = append(stashed, stashedRecord{rec: rec, time: recTime})
					if s.budget != nil {
						s.budget.used++
					}
					lastRecStashed = true
				} else {
					s.budget.used -= len(stashed)
					stashed = nil
					budgetExceeded = true
				}
			}
		}
		return true
	})
	if err := ctx.Err(); err != nil {
		if s != nil && s.budget != nil && len(stashed) > 0 {
			s.budget.used -= len(stashed)
		}
		return read, err
	}
	if zstLimit.N == 0 {
		if s != nil && s.budget != nil && len(stashed) > 0 {
			s.budget.used -= len(stashed)
		}
		return read, ErrLimitExceeded
	}
	if s != nil && !budgetExceeded {
		s.scanned, s.nextStart, s.pending = true, end, stashed
	}
	return read, nil
}
