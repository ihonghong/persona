package codexlivetools

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"sync"
)

// Reading transcripts line by line, forward (what a file gained since the last read) and backward (its latest lines
// first, stopping once the caller has what it looks for). The session list does this every few seconds for many
// files, so the buffers are reused.
//
// ScanLines mirrors usagemeter/local.ScanLines: the leaf cannot import that
// package because it transitively imports internal/node. MaxLine stays equal to
// usagemeterlocal.MaxLine so the two scanners skip exactly the same records.

// MaxLine is the longest line the scanners keep; longer lines (pictures and
// other big payloads) are skipped but counted.
const MaxLine = 16 << 20

// lineReaders are the forward scanner's 1 MiB buffers.
var lineReaders = sync.Pool{New: func() any { return bufio.NewReaderSize(nil, 1<<20) }}

// ScanLines reads complete lines, skipping oversized lines while counting their bytes. It tells fn where in r each
// line starts and how long it is (with its newline), and stops after the line fn returns false for (the bytes
// returned include that line).
func ScanLines(r io.Reader, fn func(line []byte, at, size int64) bool) int64 {
	br := lineReaders.Get().(*bufio.Reader)
	br.Reset(r)
	defer func() {
		br.Reset(nil)
		lineReaders.Put(br)
	}()
	var done, pending int64 // pending: the start of a line longer than the buffer
	var long []byte
	skipping := false
	for {
		chunk, err := br.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			if !skipping && len(long)+len(chunk) <= MaxLine {
				long = append(long, chunk...)
			} else {
				skipping, long = true, long[:0]
			}
			pending += int64(len(chunk))
			continue
		}
		if err != nil { // EOF: whatever is left is an unfinished line
			return done
		}
		at := done
		done += pending + int64(len(chunk))
		if len(long)+len(chunk) > MaxLine {
			skipping = true
		}
		line := chunk
		if len(long) > 0 && !skipping {
			line = append(long, chunk...)
		}
		if !skipping && !fn(bytes.TrimSpace(line), at, done-at) {
			return done
		}
		long, skipping, pending = long[:0], false, 0
	}
}

// BackChunk is how much BackwardLinesAt reads at a time (more for a line that does not fit).
const BackChunk = 64 << 10

// backBufs are the backward scanner's buffers; one grown past backBufKeep for a long line is not kept.
var backBufs = sync.Pool{New: func() any { b := make([]byte, 0, 2*BackChunk); return &b }}

const backBufKeep = 1 << 20

// BackwardLines calls fn for the complete lines of [lo, hi) in r, the last one first, until fn returns false, and
// returns where the complete lines end: just past the last newline (lo when there is none). What follows it is a line
// still being written, as ScanLines leaves it. lo must be where a line starts. Lines of maxLine bytes or more (with
// their newline) are skipped, as ScanLines skips them. A read error ends it early.
func BackwardLines(r io.ReaderAt, lo, hi int64, maxLine int, fn func([]byte) bool) int64 {
	return BackwardLinesAt(r, lo, hi, maxLine, func(line []byte, _ int64) bool { return fn(line) })
}

// BackwardLinesAt also gives the byte offset where the complete line starts.
func BackwardLinesAt(r io.ReaderAt, lo, hi int64, maxLine int, fn func([]byte, int64) bool) int64 {
	bp := backBufs.Get().(*[]byte)
	buf := (*bp)[:0]
	defer func() {
		if cap(buf) <= backBufKeep {
			*bp = buf[:0]
			backBufs.Put(bp)
		}
	}()
	end := int64(-1)  // found with the last newline
	pos := hi         // [lo, pos) is not read yet; buf holds [pos, pos+len(buf)): the end of a line starting earlier
	skipping := false // that line is too long: its bytes are dropped until its start is found
	for pos > lo {
		n := min(max(int64(BackChunk), int64(len(buf))), pos-lo) // at least double what is held
		carry := len(buf)
		if need := int(n) + carry; cap(buf) < need {
			grown := make([]byte, need)
			copy(grown[n:], buf)
			buf = grown
		} else {
			buf = buf[:need]
			copy(buf[n:], buf[:carry])
		}
		got, err := r.ReadAt(buf[:n], pos-n)
		if err != nil && !errors.Is(err, io.EOF) {
			return max(end, lo)
		}
		if got < int(n) {
			if carry > 0 || end >= 0 || skipping {
				return max(end, lo)
			}
			buf = buf[:got]
		}
		pos -= n
		data := buf
		for {
			k := bytes.LastIndexByte(data, '\n')
			if k < 0 {
				break
			}
			line := data[k+1:]
			switch {
			case end < 0:
				end = pos + int64(k) + 1 // what follows is a line still being written
			case skipping || len(line)+1 > maxLine:
			case !fn(bytes.TrimSpace(line), pos+int64(k)+1):
				return end
			}
			skipping = false
			data = data[:k]
		}
		buf = data
		if len(buf)+1 > maxLine {
			skipping, buf = true, buf[:0]
		}
	}
	if end < 0 {
		return lo
	}
	if !skipping { // the range's first line
		fn(bytes.TrimSpace(buf), lo)
	}
	return end
}
