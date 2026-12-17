package node

import (
	"bytes"
	"io"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexlivetools"
)

// Reading transcripts line by line, forward (what a file gained since the last read) and backward (its latest lines
// first, stopping once the caller has what it looks for). The scanner cores and their reused buffers live in
// agentexec/codex/codexlivetools (node-free); these wrappers keep the historical node signatures for every caller
// (#33387, Wave 4).

// backChunk is the leaf scanner's read block size, kept under the historical node name for lines_test.go.
const backChunk = codexlivetools.BackChunk

// eachLine calls fn for every complete line and returns the bytes those lines take (a partial last line is left
// for the next scan).
func eachLine(r io.Reader, fn func([]byte)) int64 {
	return eachLineAt(r, func(line []byte, _, _ int64) bool { fn(line); return true })
}

// eachLineAt is eachLine telling fn where in r each line starts and how long it is (with its newline), and stopping
// after the line fn returns false for (the bytes returned include that line). Lines longer than usageMaxLine are
// skipped, but counted.
func eachLineAt(r io.Reader, fn func(line []byte, at, size int64) bool) int64 {
	return codexlivetools.ScanLines(r, fn)
}

// withLineAt calls fn with the line of size bytes at off in r (one eachLineAt gave).
func withLineAt(r io.ReaderAt, off, size int64, fn func([]byte)) {
	buf := make([]byte, size)
	if n, err := r.ReadAt(buf, off); int64(n) == size || err == nil {
		fn(bytes.TrimSpace(buf[:n]))
	}
}

// eachLineBack calls fn for the complete lines of [lo, hi) in r, the last one first, until fn returns false, and
// returns where the complete lines end: just past the last newline (lo when there is none). What follows it is a line
// still being written, as eachLine leaves it. lo must be where a line starts. Lines of maxLine bytes or more (with
// their newline) are skipped, as eachLine skips them. A read error ends it early.
func eachLineBack(r io.ReaderAt, lo, hi int64, maxLine int, fn func([]byte) bool) int64 {
	return codexlivetools.BackwardLines(r, lo, hi, maxLine, fn)
}

// eachLineBackAt also gives the byte offset where the complete line starts.
func eachLineBackAt(r io.ReaderAt, lo, hi int64, maxLine int, fn func([]byte, int64) bool) int64 {
	return codexlivetools.BackwardLinesAt(r, lo, hi, maxLine, fn)
}
