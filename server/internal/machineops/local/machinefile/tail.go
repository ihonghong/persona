package machinefile

import (
	"bytes"
	"errors"
	"io"
)

// TailBlockSize is the backward-read block size for log tailing.
const TailBlockSize int64 = 32 << 10

// TailWindow reads the last bounded window of a size-byte file and trims it to the requested number
// of lines. It returns the selected bytes, the absolute offset of buf[0] in the file and whether the
// trim landed on an exact line boundary. The read is bounded by maxBytes and walks backwards in
// TailBlockSize chunks.
func TailWindow(r io.ReaderAt, size int64, lines, maxBytes int) (buf []byte, offset int64, trimmedByLines bool, err error) {
	maxBytes64 := int64(maxBytes)
	readStart := max(int64(0), size-maxBytes64)
	pos := size
	var chunks [][]byte
	totalRead := int64(0)
	newlineCount := 0
	// If the file ends with '\n', that trailing newline terminates the last line, so we need
	// lines+1 newlines to find the start of the N-th line from the end.
	targetNewlines := lines

	for pos > readStart {
		step := min(TailBlockSize, pos-readStart)
		pos -= step
		chunk := make([]byte, step)
		nr, rerr := r.ReadAt(chunk, pos)
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return nil, 0, false, rerr
		}
		chunk = chunk[:nr]
		if len(chunks) == 0 && len(chunk) > 0 && chunk[len(chunk)-1] == '\n' {
			targetNewlines = lines + 1
		}
		chunks = append(chunks, chunk)
		totalRead += int64(len(chunk))
		newlineCount += bytes.Count(chunk, []byte{'\n'})
		if newlineCount >= targetNewlines {
			break
		}
	}

	// Assemble collected chunks in forward order.
	buf = make([]byte, 0, totalRead)
	for i := len(chunks) - 1; i >= 0; i-- {
		buf = append(buf, chunks[i]...)
	}
	offset = pos

	// Trim to exact last N lines when we found enough newlines.
	if newlineCount >= targetNewlines {
		seen := 0
		for i := len(buf) - 1; i >= 0; i-- {
			if buf[i] == '\n' {
				seen++
				if seen == targetNewlines {
					offset += int64(i + 1)
					buf = buf[i+1:]
					trimmedByLines = true
					break
				}
			}
		}
	}

	// If we stopped mid-file due to maxBytes (not on an exact line boundary), advance to the next
	// full line.
	if offset > 0 && !trimmedByLines {
		if nl := bytes.IndexByte(buf, '\n'); nl >= 0 && nl+1 < len(buf) {
			offset += int64(nl + 1)
			buf = buf[nl+1:]
		} else {
			trimmed := TrimLeadingPartialRune(buf)
			offset += int64(len(buf) - len(trimmed))
			buf = trimmed
		}
	}
	return buf, offset, trimmedByLines, nil
}
