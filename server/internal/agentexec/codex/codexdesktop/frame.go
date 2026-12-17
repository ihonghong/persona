package codexdesktop

import (
	"encoding/binary"
	"fmt"
	"io"
)

// maxFrameBytes caps one Codex desktop bus frame payload.
const maxFrameBytes uint32 = 64 << 20

// EncodeFrame prefixes payload with the bus's 4-byte little-endian length.
func EncodeFrame(payload []byte) []byte {
	buf := make([]byte, 4+len(payload))
	binary.LittleEndian.PutUint32(buf[:4], uint32(len(payload)))
	copy(buf[4:], payload)
	return buf
}

// ReadFramePayload reads one length-prefixed frame payload. A zero or
// oversize length is rejected without allocating the body.
func ReadFramePayload(r io.Reader) ([]byte, error) {
	var head [4]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return nil, err
	}
	n := binary.LittleEndian.Uint32(head[:])
	if n == 0 || n > maxFrameBytes {
		return nil, fmt.Errorf("codex app ipc: bad frame length %d", n)
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return nil, err
	}
	return b, nil
}
