package node

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"

	archiveops "github.com/nwverse/persona/server/internal/machineops/local/archive"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Deterministic bzip2 fixtures so tests run portably without requiring a bzip2 CLI binary.
const (
	fixtureSingleBZ2Base64   = "QlpoOTFBWSZTWakiMAAAAAXZgAAQQAAQABNn0BAgACKP1QMj1PUKYAAKYnuVZcITJvHhjfxdyRThQkKkiMAA"
	fixtureTarBZ2Base64      = "QlpoOTFBWSZTWYTYL50AANX/gcuQAQBoAf+AAMAKiH6v3tAEAAgIMAC4gyinlP1R6npA0DRkDTQNHqe1QxkMhoNBo0AaABoYJJKehNMRkYgDI0AaDTCz03PNPU0LA0rAlyjSEh9RX5BgmEzD52GrZwRAkMhUx4kVeNUmBriL3QOOu0lClgRKFCcIC0uugQGgtUNbJ6Z98kgcbI4o5gtxKEMioUEQufEBqYy55StABo5kZntp3G+V47cFhcGeLj+Elm611tEcGQo5M8gdZg2IFKsA2Py/VnNgTetYBA/i7kinChIQmwXzoA=="
	fixtureEmptyTarBZ2Base64 = "QlpoOTFBWSZTWVl7uOQAABRQAMAABAAACCAAMMwFKaYTYieLuSKcKEgsvdxyAA=="
)

func newArchiveTestNode(t *testing.T) (*Node, string) {
	t.Helper()
	home := t.TempDir()
	n := &Node{home: home}
	t.Cleanup(func() { n.archiveStreams.closeAll() })
	return n, home
}

func assertArchiveRPCCode(t *testing.T, err error, wantCode string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected RPC error %q, got nil", wantCode)
	}
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("expected *rpc.Error(%q), got %T: %v", wantCode, err, err)
	}
	if re.Code != wantCode {
		t.Fatalf("RPC error code = %q (message %q), want %q", re.Code, re.Message, wantCode)
	}
}

func readAllArchiveEntry(t *testing.T, n *Node, archivePath, cwd, entry, revision string, chunkSize int) (data []byte, first *proto.ArchiveEntryChunk, chunks int) {
	t.Helper()
	ctx := context.Background()
	var streamID proto.ArchiveStreamID
	var offset int64
	for {
		c, err := n.archiveEntry(ctx, proto.ArchiveEntryRequest{
			Path:     archivePath,
			Cwd:      cwd,
			Entry:    entry,
			Revision: revision,
			StreamID: streamID,
			Offset:   offset,
			Length:   chunkSize,
		})
		if err != nil {
			t.Fatalf("archiveEntry(offset=%d): %v", offset, err)
		}
		if first == nil {
			first = c
		}
		chunks++
		if c.Offset != offset {
			t.Fatalf("chunk offset = %d, want %d", c.Offset, offset)
		}
		data = append(data, c.Data...)
		offset += int64(len(c.Data))
		streamID = c.StreamID
		if c.EOF {
			if c.StreamID != "" {
				t.Fatalf("expected empty stream_id on EOF, got %q", c.StreamID)
			}
			return data, first, chunks
		}
		if c.StreamID == "" {
			t.Fatalf("expected non-empty stream_id before EOF")
		}
	}
}

// ── archive fixture builders ──────────────────────────────

type testArchiveItem struct {
	name      string
	isDir     bool
	isSymlink bool
	target    string
	encrypted bool
	data      []byte
	modTime   time.Time
}

func buildZipBytes(t *testing.T, items []testArchiveItem) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, it := range items {
		h := &zip.FileHeader{
			Name:     it.name,
			Method:   zip.Deflate,
			Modified: it.modTime,
		}
		switch {
		case it.isDir:
			h.SetMode(fs.ModeDir | 0o755)
			h.Method = zip.Store
			if !strings.HasSuffix(h.Name, "/") {
				h.Name += "/"
			}
		case it.isSymlink:
			h.SetMode(fs.ModeSymlink | 0o777)
			h.Method = zip.Store
		default:
			h.SetMode(0o644)
		}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if it.isSymlink {
			if _, err := io.WriteString(w, it.target); err != nil {
				t.Fatal(err)
			}
		} else if !it.isDir && len(it.data) > 0 {
			if _, err := w.Write(it.data); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	// Patch the encryption bit (bit 0 of general purpose bit flag) in both local and central headers for encrypted items.
	for _, it := range items {
		if !it.encrypted {
			continue
		}
		raw = setZipEncryptedFlag(t, raw, it.name)
	}
	return raw
}

func setZipEncryptedFlag(t *testing.T, raw []byte, name string) []byte {
	t.Helper()
	out := append([]byte(nil), raw...)
	nameBytes := []byte(name)
	found := false
	// Local file header: PK\x03\x04, flags at +6, nameLen at +26, extraLen at +28, name at +30.
	for i := 0; i+30+len(nameBytes) <= len(out); i++ {
		if out[i] == 'P' && out[i+1] == 'K' && out[i+2] == 3 && out[i+3] == 4 {
			nLen := int(binary.LittleEndian.Uint16(out[i+26 : i+28]))
			if nLen == len(nameBytes) && bytes.Equal(out[i+30:i+30+nLen], nameBytes) {
				out[i+6] |= 0x01
				found = true
			}
		}
		// Central directory header: PK\x01\x02, flags at +8, nameLen at +28, name at +46.
		if i+46+len(nameBytes) <= len(out) && out[i] == 'P' && out[i+1] == 'K' && out[i+2] == 1 && out[i+3] == 2 {
			nLen := int(binary.LittleEndian.Uint16(out[i+28 : i+30]))
			if nLen == len(nameBytes) && bytes.Equal(out[i+46:i+46+nLen], nameBytes) {
				out[i+8] |= 0x01
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("zip entry %q not found when setting encrypted flag", name)
	}
	return out
}

func buildTarBytes(t *testing.T, items []testArchiveItem) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, it := range items {
		hdr := &tar.Header{
			Name:    it.name,
			ModTime: it.modTime,
			Mode:    0o644,
		}
		switch {
		case it.isDir:
			hdr.Typeflag = tar.TypeDir
			hdr.Mode = 0o755
		case it.isSymlink:
			hdr.Typeflag = tar.TypeSymlink
			hdr.Linkname = it.target
			hdr.Mode = 0o777
		default:
			hdr.Typeflag = tar.TypeReg
			hdr.Size = int64(len(it.data))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if !it.isDir && !it.isSymlink && len(it.data) > 0 {
			if _, err := tw.Write(it.data); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func compressGzip(t *testing.T, data []byte, headerName string, modTime time.Time) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	gw.Name = headerName
	gw.ModTime = modTime
	if _, err := gw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func compressXZ(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	xw, err := xz.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := xw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := xw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func compressZstd(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// buildRAR5Bytes creates a valid minimal RAR5 archive (stored method) for pure-Go unit tests.
func buildRAR5Bytes(items []testArchiveItem, headerEncrypted, multiVolume bool) []byte {
	var out bytes.Buffer
	out.Write([]byte{'R', 'a', 'r', '!', 0x1a, 0x07, 0x01, 0x00})

	writeVint := func(b *bytes.Buffer, v uint64) {
		for {
			c := byte(v & 0x7f)
			v >>= 7
			if v != 0 {
				c |= 0x80
			}
			b.WriteByte(c)
			if v == 0 {
				break
			}
		}
	}
	writeBlock := func(htype, hflags uint64, extra, body, data []byte) {
		var hdr bytes.Buffer
		writeVint(&hdr, htype)
		if len(extra) > 0 {
			hflags |= 0x01
		}
		if len(data) > 0 {
			hflags |= 0x02
		}
		writeVint(&hdr, hflags)
		if len(extra) > 0 {
			writeVint(&hdr, uint64(len(extra)))
		}
		if len(data) > 0 {
			writeVint(&hdr, uint64(len(data)))
		}
		hdr.Write(body)
		hdr.Write(extra)

		var sizeAndHdr bytes.Buffer
		writeVint(&sizeAndHdr, uint64(hdr.Len()))
		sizeAndHdr.Write(hdr.Bytes())

		sum := crc32.ChecksumIEEE(sizeAndHdr.Bytes())
		_ = binary.Write(&out, binary.LittleEndian, sum)
		out.Write(sizeAndHdr.Bytes())
		out.Write(data)
	}

	if headerEncrypted {
		var enc bytes.Buffer
		writeVint(&enc, 0) // AES-256
		writeVint(&enc, 0) // flags
		enc.WriteByte(15)  // kdf count
		enc.Write(make([]byte, 16))
		writeBlock(4, 0, nil, enc.Bytes(), nil)
		return out.Bytes()
	}

	// Main archive block (type 1).
	var mainBody bytes.Buffer
	var arcFlags uint64
	if multiVolume {
		arcFlags |= 0x01
	}
	writeVint(&mainBody, arcFlags)
	writeBlock(1, 0, nil, mainBody.Bytes(), nil)

	// File blocks (type 2).
	for _, it := range items {
		var body bytes.Buffer
		var fileFlags uint64
		if it.isDir {
			fileFlags |= 0x01
		}
		if !it.modTime.IsZero() {
			fileFlags |= 0x02
		}
		if !it.isDir && !it.isSymlink && !it.encrypted {
			fileFlags |= 0x04 // CRC32
		}
		writeVint(&body, fileFlags)
		if it.isDir || it.isSymlink {
			writeVint(&body, 0)
		} else {
			writeVint(&body, uint64(len(it.data)))
		}
		var attr uint64 = 0o100644
		if it.isDir {
			attr = 0o040755
		} else if it.isSymlink {
			attr = 0o120777
		}
		writeVint(&body, attr)
		if !it.modTime.IsZero() {
			_ = binary.Write(&body, binary.LittleEndian, uint32(it.modTime.Unix()))
		}
		if !it.isDir && !it.isSymlink && !it.encrypted {
			_ = binary.Write(&body, binary.LittleEndian, crc32.ChecksumIEEE(it.data))
		}
		writeVint(&body, 0) // compInfo: Store, non-solid
		writeVint(&body, 1) // hostOS: Unix
		writeVint(&body, uint64(len(it.name)))
		body.WriteString(it.name)

		var extra bytes.Buffer
		if it.encrypted {
			var rec bytes.Buffer
			writeVint(&rec, 1) // file encryption record
			writeVint(&rec, 0) // AES-256
			writeVint(&rec, 0) // flags
			rec.WriteByte(15)
			rec.Write(make([]byte, 16)) // salt
			rec.Write(make([]byte, 16)) // iv
			writeVint(&extra, uint64(rec.Len()))
			extra.Write(rec.Bytes())
		}
		if it.isSymlink {
			var rec bytes.Buffer
			writeVint(&rec, 5) // redirection record
			writeVint(&rec, 1) // Unix symlink
			writeVint(&rec, 0) // flags
			writeVint(&rec, uint64(len(it.target)))
			rec.WriteString(it.target)
			writeVint(&extra, uint64(rec.Len()))
			extra.Write(rec.Bytes())
		}
		var data []byte
		if !it.isDir && !it.isSymlink {
			data = it.data
			if it.encrypted && len(data) == 0 {
				data = make([]byte, 16)
			}
		}
		writeBlock(2, 0, extra.Bytes(), body.Bytes(), data)
	}

	// End of archive block (type 5).
	var endBody bytes.Buffer
	var endFlags uint64
	if multiVolume {
		endFlags |= 0x01 // next volume follows
	}
	writeVint(&endBody, endFlags)
	writeBlock(5, 0, nil, endBody.Bytes(), nil)
	return out.Bytes()
}

// buildSevenZipBytes creates a valid minimal 7z archive (Copy coder, or encrypted header) for pure-Go unit tests.
func buildSevenZipBytes(items []testArchiveItem, encryptedHeader bool) []byte {
	write7zUint64 := func(b *bytes.Buffer, v uint64) {
		if v < 0x80 {
			b.WriteByte(byte(v))
			return
		}
		if v < 0x4000 {
			b.WriteByte(byte(0x80 | (v >> 8)))
			b.WriteByte(byte(v & 0xff))
			return
		}
		if v < 0x200000 {
			b.WriteByte(byte(0xc0 | (v >> 16)))
			b.WriteByte(byte(v & 0xff))
			b.WriteByte(byte((v >> 8) & 0xff))
			return
		}
		b.WriteByte(0xff)
		_ = binary.Write(b, binary.LittleEndian, v)
	}
	write7zProp := func(b *bytes.Buffer, id byte, payload []byte) {
		b.WriteByte(id)
		write7zUint64(b, uint64(len(payload)))
		b.Write(payload)
	}

	var packed bytes.Buffer
	var hdr bytes.Buffer

	if encryptedHeader {
		// idEncodedHeader (0x17) referencing a 16-byte AES-256-SHA256 encrypted header stream.
		packed.Write(make([]byte, 16))
		hdr.WriteByte(0x17) // idEncodedHeader
		hdr.WriteByte(0x06) // idPackInfo
		write7zUint64(&hdr, 0)
		write7zUint64(&hdr, 1)
		hdr.WriteByte(0x09) // idSize
		write7zUint64(&hdr, 16)
		hdr.WriteByte(0x00) // idEnd

		hdr.WriteByte(0x07) // idUnpackInfo
		hdr.WriteByte(0x0b) // idFolder
		write7zUint64(&hdr, 1)
		hdr.WriteByte(0x00) // external = 0
		write7zUint64(&hdr, 1)
		// Coder: AES-256-SHA256 (ID 06 f1 07 01, length 4, has properties bit 0x20).
		// Properties: 0x40|0x3f (iv flag + raw cycles), 0x00 (salt=0, iv=1), followed by 1-byte IV.
		hdr.WriteByte(0x24)
		hdr.Write([]byte{0x06, 0xf1, 0x07, 0x01})
		write7zUint64(&hdr, 3)
		hdr.Write([]byte{0x7f, 0x00, 0x01})
		hdr.WriteByte(0x0c) // idCodersUnpackSize
		write7zUint64(&hdr, 16)
		hdr.WriteByte(0x00) // idEnd
		hdr.WriteByte(0x00) // idEnd
	} else {
		var nonEmptySizes []uint64
		for _, it := range items {
			if !it.isDir && !it.isSymlink && len(it.data) > 0 {
				packed.Write(it.data)
				nonEmptySizes = append(nonEmptySizes, uint64(len(it.data)))
			}
		}

		hdr.WriteByte(0x01) // idHeader
		if len(nonEmptySizes) > 0 {
			hdr.WriteByte(0x04) // idMainStreamsInfo
			hdr.WriteByte(0x06) // idPackInfo
			write7zUint64(&hdr, 0)
			write7zUint64(&hdr, 1)
			hdr.WriteByte(0x09) // idSize
			write7zUint64(&hdr, uint64(packed.Len()))
			hdr.WriteByte(0x00) // idEnd

			hdr.WriteByte(0x07) // idUnpackInfo
			hdr.WriteByte(0x0b) // idFolder
			write7zUint64(&hdr, 1)
			hdr.WriteByte(0x00) // external = 0
			write7zUint64(&hdr, 1)
			hdr.WriteByte(0x01) // 1-byte coder ID, simple, no attributes
			hdr.WriteByte(0x00) // Copy coder
			hdr.WriteByte(0x0c) // idCodersUnpackSize
			write7zUint64(&hdr, uint64(packed.Len()))
			hdr.WriteByte(0x00) // idEnd

			if len(nonEmptySizes) > 1 {
				hdr.WriteByte(0x08) // idSubStreamsInfo
				hdr.WriteByte(0x0d) // idNumUnpackStream
				write7zUint64(&hdr, uint64(len(nonEmptySizes)))
				hdr.WriteByte(0x09) // idSize
				for _, sz := range nonEmptySizes[:len(nonEmptySizes)-1] {
					write7zUint64(&hdr, sz)
				}
				hdr.WriteByte(0x00) // idEnd
			}
			hdr.WriteByte(0x00) // idEnd MainStreamsInfo
		}

		if len(items) > 0 {
			hdr.WriteByte(0x05) // idFilesInfo
			write7zUint64(&hdr, uint64(len(items)))

			// EmptyStream / EmptyFile bitmaps.
			var emptyStreams []int
			for i, it := range items {
				if it.isDir || it.isSymlink || len(it.data) == 0 {
					emptyStreams = append(emptyStreams, i)
				}
			}
			if len(emptyStreams) > 0 {
				esBits := make([]byte, (len(items)+7)/8)
				for _, idx := range emptyStreams {
					esBits[idx/8] |= 1 << (7 - (idx % 8))
				}
				write7zProp(&hdr, 0x0e, esBits) // idEmptyStream

				efBits := make([]byte, (len(emptyStreams)+7)/8)
				hasEmptyFile := false
				for j, idx := range emptyStreams {
					if !items[idx].isDir {
						efBits[j/8] |= 1 << (7 - (j % 8))
						hasEmptyFile = true
					}
				}
				if hasEmptyFile {
					write7zProp(&hdr, 0x0f, efBits) // idEmptyFile
				}
			}

			// Names (UTF-16LE, null-terminated).
			var names bytes.Buffer
			names.WriteByte(0x00) // external = 0
			for _, it := range items {
				for _, u := range utf16.Encode([]rune(it.name)) {
					_ = binary.Write(&names, binary.LittleEndian, u)
				}
				_ = binary.Write(&names, binary.LittleEndian, uint16(0))
			}
			write7zProp(&hdr, 0x11, names.Bytes()) // idName

			// Windows/POSIX attributes (dir = 0x10, symlink = Unix mode 0120777 in upper 16 bits + 0x8000 flag).
			var attrs bytes.Buffer
			attrs.WriteByte(0x01) // all defined
			attrs.WriteByte(0x00) // external = 0
			for _, it := range items {
				var a uint32 = 0x20 // FILE_ATTRIBUTE_ARCHIVE
				if it.isDir {
					a = 0x10 // FILE_ATTRIBUTE_DIRECTORY
				} else if it.isSymlink {
					a = (0o120777 << 16) | 0x8000
				}
				_ = binary.Write(&attrs, binary.LittleEndian, a)
			}
			write7zProp(&hdr, 0x15, attrs.Bytes()) // idWinAttrib

			hdr.WriteByte(0x00) // idEnd FilesInfo
		}
		hdr.WriteByte(0x00) // idEnd Header
	}

	var startHdr bytes.Buffer
	_ = binary.Write(&startHdr, binary.LittleEndian, uint64(packed.Len()))
	_ = binary.Write(&startHdr, binary.LittleEndian, uint64(hdr.Len()))
	_ = binary.Write(&startHdr, binary.LittleEndian, crc32.ChecksumIEEE(hdr.Bytes()))

	var out bytes.Buffer
	out.Write([]byte{0x37, 0x7a, 0xbc, 0xaf, 0x27, 0x1c, 0x00, 0x04})
	_ = binary.Write(&out, binary.LittleEndian, crc32.ChecksumIEEE(startHdr.Bytes()))
	out.Write(startHdr.Bytes())
	out.Write(packed.Bytes())
	out.Write(hdr.Bytes())
	return out.Bytes()
}

// ── tests ─────────────────────────────────────────────────

func TestArchiveFormatsListAndEntry(t *testing.T) {
	n, home := newArchiveTestNode(t)
	mod := time.Date(2026, 6, 15, 12, 30, 0, 0, time.UTC)
	pngHead := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 13}
	items := []testArchiveItem{
		{name: "src", isDir: true, modTime: mod},
		{name: "src/readme.md", data: []byte("# Hello\nArchive preview!\n"), modTime: mod},
		{name: "src/icon.png", data: pngHead, modTime: mod},
		{name: "src/link", isSymlink: true, target: "/etc/passwd", modTime: mod},
		{name: "../../escape.txt", data: []byte("bad"), modTime: mod},
		{name: "/abs/secret.txt", data: []byte("bad"), modTime: mod},
	}

	tarRaw := buildTarBytes(t, items)
	tbz2, err := base64.StdEncoding.DecodeString(fixtureTarBZ2Base64)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		file       string
		format     string
		bytes      []byte
		entryPath  string
		wantText   string
		wantMime   string
		hasCompSz  bool
		hasSymlink bool
		wantUnsafe int
	}{
		{"sample.zip", "zip", buildZipBytes(t, items), "src/readme.md", "# Hello\nArchive preview!\n", "text/markdown", true, true, 2},
		{"sample.tar", "tar", tarRaw, "src/readme.md", "# Hello\nArchive preview!\n", "text/markdown", false, true, 2},
		{"sample.tar.gz", "tar.gz", compressGzip(t, tarRaw, "", mod), "src/readme.md", "# Hello\nArchive preview!\n", "text/markdown", false, true, 2},
		{"sample.tgz", "tar.gz", compressGzip(t, tarRaw, "", mod), "src/readme.md", "# Hello\nArchive preview!\n", "text/markdown", false, true, 2},
		{"sample.tar.bz2", "tar.bz2", tbz2, "docs/guide.md", "# Guide\nHello bzip2 tar!\n", "text/markdown", false, true, 1},
		{"sample.tar.xz", "tar.xz", compressXZ(t, tarRaw), "src/readme.md", "# Hello\nArchive preview!\n", "text/markdown", false, true, 2},
		{"sample.tar.zst", "tar.zst", compressZstd(t, tarRaw), "src/readme.md", "# Hello\nArchive preview!\n", "text/markdown", false, true, 2},
		{"sample.7z", "7z", buildSevenZipBytes(items, false), "src/readme.md", "# Hello\nArchive preview!\n", "text/markdown", false, true, 2},
		{"sample.rar", "rar", buildRAR5Bytes(items, false, false), "src/readme.md", "# Hello\nArchive preview!\n", "text/markdown", true, true, 2},
	}

	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			p := filepath.Join(home, tc.file)
			if err := os.WriteFile(p, tc.bytes, 0o644); err != nil {
				t.Fatal(err)
			}
			list, err := n.archiveList(context.Background(), proto.ArchiveListRequest{Path: "~/" + tc.file})
			if err != nil {
				t.Fatalf("archiveList: %v", err)
			}
			if list.Format != tc.format {
				t.Fatalf("format = %q, want %q", list.Format, tc.format)
			}
			if list.UnsafeEntries != tc.wantUnsafe {
				t.Fatalf("unsafe_entries = %d, want %d", list.UnsafeEntries, tc.wantUnsafe)
			}
			byPath := map[string]proto.ArchiveEntry{}
			for _, e := range list.Entries {
				byPath[e.Path] = e
				if strings.Contains(e.Path, "..") || strings.HasPrefix(e.Path, "/") {
					t.Fatalf("unsafe path leaked into listing: %q", e.Path)
				}
			}
			entry, ok := byPath[tc.entryPath]
			if !ok {
				t.Fatalf("entry %q missing from %+v", tc.entryPath, list.Entries)
			}
			if entry.IsDir || !entry.SizeKnown || entry.Size != int64(len(tc.wantText)) {
				t.Fatalf("unexpected file entry metadata: %+v", entry)
			}
			if tc.hasCompSz && entry.CompressedSize == nil {
				t.Fatalf("expected compressed_size for %s", tc.format)
			}

			if tc.hasSymlink {
				linkPath := "src/link"
				if tc.format == "tar.bz2" {
					linkPath = "docs/link"
				}
				sym, ok := byPath[linkPath]
				if !ok || !sym.Symlink {
					t.Fatalf("expected symlink entry %q, got %+v (present=%v)", linkPath, sym, ok)
				}
				_, err := n.archiveEntry(context.Background(), proto.ArchiveEntryRequest{
					Path:   "~/" + tc.file,
					Entry:  linkPath,
					Length: 1024,
				})
				assertArchiveRPCCode(t, err, proto.CodeArchiveSymlink)
			}

			// Read file entry in small chunks to verify streaming & cursor reuse.
			got, first, chunks := readAllArchiveEntry(t, n, "~/"+tc.file, "", tc.entryPath, list.Revision, 8)
			if string(got) != tc.wantText {
				t.Fatalf("entry content = %q, want %q", string(got), tc.wantText)
			}
			if first.Mime != tc.wantMime {
				t.Fatalf("entry mime = %q, want %q", first.Mime, tc.wantMime)
			}
			if chunks < 2 {
				t.Fatalf("expected multi-chunk stream, got %d chunk(s)", chunks)
			}

			// Verify traversal requests are rejected before touching anything.
			for _, bad := range []string{"../../escape.txt", "/abs/secret.txt", "src/../src/readme.md", "C:\\evil.txt", "a\x00b"} {
				_, err := n.archiveEntry(context.Background(), proto.ArchiveEntryRequest{
					Path:   "~/" + tc.file,
					Entry:  bad,
					Length: 1024,
				})
				assertArchiveRPCCode(t, err, proto.CodeArchiveInvalidEntry)
			}
		})
	}
}

func TestArchiveSingleCompressedStreams(t *testing.T) {
	n, home := newArchiveTestNode(t)
	mod := time.Date(2026, 5, 1, 8, 0, 0, 0, time.UTC)
	singleBZ2, err := base64.StdEncoding.DecodeString(fixtureSingleBZ2Base64)
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte("line 1 from compressed log\nline 2\n")
	cases := []struct {
		file      string
		format    string
		bytes     []byte
		wantEntry string
		wantBody  string
	}{
		{"app.log.gz", "gz", compressGzip(t, payload, "inner.log", mod), "inner.log", string(payload)},
		{"notes.txt.bz2", "bz2", singleBZ2, "notes.txt", "hello from bzip2\nline 2\n"},
		{"data.json.xz", "xz", compressXZ(t, []byte(`{"ok":true}`)), "data.json", `{"ok":true}`},
		{"trace.txt.zst", "zst", compressZstd(t, payload), "trace.txt", string(payload)},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			p := filepath.Join(home, tc.file)
			if err := os.WriteFile(p, tc.bytes, 0o644); err != nil {
				t.Fatal(err)
			}
			list, err := n.archiveList(context.Background(), proto.ArchiveListRequest{Path: "~/" + tc.file})
			if err != nil {
				t.Fatalf("archiveList: %v", err)
			}
			if list.Format != tc.format || len(list.Entries) != 1 {
				t.Fatalf("got format=%q entries=%+v", list.Format, list.Entries)
			}
			e := list.Entries[0]
			if e.Path != tc.wantEntry || e.SizeKnown || e.CompressedSize == nil || *e.CompressedSize != int64(len(tc.bytes)) {
				t.Fatalf("unexpected single-stream entry: %+v", e)
			}
			got, _, _ := readAllArchiveEntry(t, n, "~/"+tc.file, "", tc.wantEntry, list.Revision, 10)
			if string(got) != tc.wantBody {
				t.Fatalf("body = %q, want %q", string(got), tc.wantBody)
			}
		})
	}
}

func TestArchiveEmptyArchives(t *testing.T) {
	n, home := newArchiveTestNode(t)
	emptyTBZ2, err := base64.StdEncoding.DecodeString(fixtureEmptyTarBZ2Base64)
	if err != nil {
		t.Fatal(err)
	}
	emptyTar := buildTarBytes(t, nil)
	cases := map[string][]byte{
		"empty.zip":     buildZipBytes(t, nil),
		"empty.tar":     emptyTar,
		"empty.tar.gz":  compressGzip(t, emptyTar, "", time.Time{}),
		"empty.tar.bz2": emptyTBZ2,
		"empty.tar.xz":  compressXZ(t, emptyTar),
		"empty.tar.zst": compressZstd(t, emptyTar),
		"empty.7z":      buildSevenZipBytes(nil, false),
		"empty.rar":     buildRAR5Bytes(nil, false, false),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(home, name), raw, 0o644); err != nil {
				t.Fatal(err)
			}
			list, err := n.archiveList(context.Background(), proto.ArchiveListRequest{Path: "~/" + name})
			if err != nil {
				t.Fatalf("archiveList(%s): %v", name, err)
			}
			if list.Entries == nil || len(list.Entries) != 0 || list.TotalEntries != 0 {
				t.Fatalf("want empty non-nil entries for %s, got %+v", name, list)
			}
		})
	}
}

func TestArchiveEncrypted(t *testing.T) {
	n, home := newArchiveTestNode(t)
	ctx := context.Background()

	// 1. Encrypted ZIP entry: listed with encrypted=true, reading entry returns archive_encrypted.
	zipRaw := buildZipBytes(t, []testArchiveItem{
		{name: "secret.txt", data: []byte("classified"), encrypted: true},
		{name: "public.txt", data: []byte("open")},
	})
	if err := os.WriteFile(filepath.Join(home, "enc.zip"), zipRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	list, err := n.archiveList(ctx, proto.ArchiveListRequest{Path: "~/enc.zip"})
	if err != nil {
		t.Fatalf("archiveList(enc.zip): %v", err)
	}
	if len(list.Entries) != 2 || !list.Entries[0].Encrypted || list.Entries[1].Encrypted {
		t.Fatalf("unexpected encryption flags: %+v", list.Entries)
	}
	_, err = n.archiveEntry(ctx, proto.ArchiveEntryRequest{Path: "~/enc.zip", Entry: "secret.txt", Length: 1024})
	assertArchiveRPCCode(t, err, proto.CodeArchiveEncrypted)

	// 2. Encrypted RAR entry: listed with encrypted=true, reading returns archive_encrypted.
	rarEntryEnc := buildRAR5Bytes([]testArchiveItem{{name: "locked.txt", data: []byte("0123456789abcdef"), encrypted: true}}, false, false)
	if err := os.WriteFile(filepath.Join(home, "entry-enc.rar"), rarEntryEnc, 0o644); err != nil {
		t.Fatal(err)
	}
	list, err = n.archiveList(ctx, proto.ArchiveListRequest{Path: "~/entry-enc.rar"})
	if err != nil {
		t.Fatalf("archiveList(entry-enc.rar): %v", err)
	}
	if len(list.Entries) != 1 || !list.Entries[0].Encrypted {
		t.Fatalf("expected encrypted rar entry, got %+v", list.Entries)
	}
	_, err = n.archiveEntry(ctx, proto.ArchiveEntryRequest{Path: "~/entry-enc.rar", Entry: "locked.txt", Length: 1024})
	assertArchiveRPCCode(t, err, proto.CodeArchiveEncrypted)

	// 3. Header-encrypted RAR: listing itself returns archive_encrypted.
	if err := os.WriteFile(filepath.Join(home, "hdr-enc.rar"), buildRAR5Bytes(nil, true, false), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = n.archiveList(ctx, proto.ArchiveListRequest{Path: "~/hdr-enc.rar"})
	assertArchiveRPCCode(t, err, proto.CodeArchiveEncrypted)

	// 4. Header-encrypted 7z: listing itself returns archive_encrypted.
	if err := os.WriteFile(filepath.Join(home, "hdr-enc.7z"), buildSevenZipBytes(nil, true), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = n.archiveList(ctx, proto.ArchiveListRequest{Path: "~/hdr-enc.7z"})
	assertArchiveRPCCode(t, err, proto.CodeArchiveEncrypted)
}

func TestArchiveCorruptAndUnsupported(t *testing.T) {
	n, home := newArchiveTestNode(t)
	ctx := context.Background()

	corruptFiles := []string{"bad.zip", "bad.tar", "bad.tar.gz", "bad.tar.bz2", "bad.tar.xz", "bad.tar.zst", "bad.7z", "bad.rar", "bad.gz", "bad.bz2", "bad.xz", "bad.zst"}
	for _, name := range corruptFiles {
		t.Run("corrupt/"+name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(home, name), []byte("not-a-valid-archive-payload"), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := n.archiveList(ctx, proto.ArchiveListRequest{Path: "~/" + name})
			assertArchiveRPCCode(t, err, proto.CodeArchiveCorrupt)
		})
	}

	unsupportedFiles := []string{"disk.iso", "old.cab", "split.7z.001", "vol.part1.rar", "split.z01", "notes.txt"}
	for _, name := range unsupportedFiles {
		t.Run("unsupported/"+name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(home, name), []byte("data"), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := n.archiveList(ctx, proto.ArchiveListRequest{Path: "~/" + name})
			assertArchiveRPCCode(t, err, proto.CodeArchiveUnsupported)
		})
	}

	// RAR file with multi-volume flag inside valid RAR5 header.
	if err := os.WriteFile(filepath.Join(home, "multi.rar"), buildRAR5Bytes([]testArchiveItem{{name: "a.txt", data: []byte("hi")}}, false, true), 0o644); err != nil {
		t.Fatal(err)
	}
	// Listing a single-file multi-volume header succeeds or returns unsupported if continuing; reading past volume fails cleanly.
	if _, err := n.archiveList(ctx, proto.ArchiveListRequest{Path: "~/multi.rar"}); err != nil {
		var re *rpc.Error
		if !errors.As(err, &re) || (re.Code != proto.CodeArchiveUnsupported && re.Code != proto.CodeArchiveCorrupt) {
			t.Fatalf("unexpected multi-volume error: %v", err)
		}
	}
}

func TestArchiveLimitsAndBombs(t *testing.T) {
	n, home := newArchiveTestNode(t)
	ctx := context.Background()

	origEntries, origEntryBytes, origTotal := archiveops.MaxEntries, archiveops.MaxEntryBytes, archiveops.MaxTotalReadBytes
	t.Cleanup(func() {
		archiveops.MaxEntries = origEntries
		archiveops.MaxEntryBytes = origEntryBytes
		archiveops.MaxTotalReadBytes = origTotal
	})

	// 1. Entry count limit.
	archiveops.MaxEntries = 3
	var many []testArchiveItem
	for i := range 5 {
		many = append(many, testArchiveItem{name: filepath.ToSlash(filepath.Join("dir", string(rune('a'+i))+".txt")), data: []byte("x")})
	}
	if err := os.WriteFile(filepath.Join(home, "many.zip"), buildZipBytes(t, many), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := n.archiveList(ctx, proto.ArchiveListRequest{Path: "~/many.zip"})
	assertArchiveRPCCode(t, err, proto.CodeArchiveTooLarge)

	if err := os.WriteFile(filepath.Join(home, "many.tar"), buildTarBytes(t, many), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = n.archiveList(ctx, proto.ArchiveListRequest{Path: "~/many.tar"})
	assertArchiveRPCCode(t, err, proto.CodeArchiveTooLarge)

	// 2. Single-entry decompressed size limit (including single-stream gzip bomb where header size is unknown).
	archiveops.MaxEntries = 100
	archiveops.MaxEntryBytes = 1024
	bigPayload := bytes.Repeat([]byte("A"), 4096)

	if err := os.WriteFile(filepath.Join(home, "big-entry.zip"), buildZipBytes(t, []testArchiveItem{{name: "huge.txt", data: bigPayload}}), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = n.archiveEntry(ctx, proto.ArchiveEntryRequest{Path: "~/big-entry.zip", Entry: "huge.txt", Length: 512})
	assertArchiveRPCCode(t, err, proto.CodeArchiveTooLarge)

	if err := os.WriteFile(filepath.Join(home, "bomb.txt.gz"), compressGzip(t, bigPayload, "bomb.txt", time.Time{}), 0o644); err != nil {
		t.Fatal(err)
	}
	// Listing a single .gz does not decompress it, so listing succeeds while reading catches the bomb.
	list, err := n.archiveList(ctx, proto.ArchiveListRequest{Path: "~/bomb.txt.gz"})
	if err != nil || len(list.Entries) != 1 {
		t.Fatalf("list bomb.txt.gz: err=%v list=%+v", err, list)
	}
	var offset int64
	var streamID proto.ArchiveStreamID
	var readErr error
	for range 10 {
		c, e := n.archiveEntry(ctx, proto.ArchiveEntryRequest{Path: "~/bomb.txt.gz", Entry: "bomb.txt", Revision: list.Revision, StreamID: streamID, Offset: offset, Length: 512})
		if e != nil {
			readErr = e
			break
		}
		offset += int64(len(c.Data))
		streamID = c.StreamID
		if c.EOF {
			break
		}
	}
	assertArchiveRPCCode(t, readErr, proto.CodeArchiveTooLarge)

	// 3. Total decompressed scan limit (tar.gz compression bomb).
	archiveops.MaxEntryBytes = 64 << 10
	archiveops.MaxTotalReadBytes = 2048
	bombTar := buildTarBytes(t, []testArchiveItem{
		{name: "p1.bin", data: bytes.Repeat([]byte{0}, 1500)},
		{name: "p2.bin", data: bytes.Repeat([]byte{0}, 1500)},
	})
	if err := os.WriteFile(filepath.Join(home, "bomb.tar.gz"), compressGzip(t, bombTar, "", time.Time{}), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = n.archiveList(ctx, proto.ArchiveListRequest{Path: "~/bomb.tar.gz"})
	assertArchiveRPCCode(t, err, proto.CodeArchiveTooLarge)
}

func TestArchivePathGuardAndRPCDispatch(t *testing.T) {
	n, home := newArchiveTestNode(t)
	ctx := context.Background()

	// Secret directory must be refused by pathguard (same as file.read / file.chunk).
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sshDir, "keys.zip"), buildZipBytes(t, []testArchiveItem{{name: "a.txt", data: []byte("secret")}}), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := n.archiveList(ctx, proto.ArchiveListRequest{Path: "~/.ssh/keys.zip"}); err == nil {
		t.Fatal("expected pathguard refusal for ~/.ssh/keys.zip")
	}

	// Missing file returns CodeNotFound.
	_, err := n.archiveList(ctx, proto.ArchiveListRequest{Path: "~/missing.zip"})
	assertArchiveRPCCode(t, err, proto.CodeNotFound)

	// Dispatch through handleMethod (verifying nodeRPC registration).
	zipPath := filepath.Join(home, "demo.zip")
	body := strings.Repeat("hello archive streaming\n", 100)
	if err := os.WriteFile(zipPath, buildZipBytes(t, []testArchiveItem{
		{name: "folder", isDir: true},
		{name: "folder/hello.txt", data: []byte(body)},
	}), 0o644); err != nil {
		t.Fatal(err)
	}
	rawListParams, _ := json.Marshal(proto.ArchiveListRequest{Path: "~/demo.zip"})
	res, err := n.handleMethod(ctx, proto.MethodFileArchiveList, rawListParams)
	if err != nil {
		t.Fatalf("handleMethod(file.archive_list): %v", err)
	}
	list := res.(*proto.ArchiveListResponse)
	if list.Format != "zip" || list.TotalEntries != 2 {
		t.Fatalf("unexpected handleMethod list: %+v", list)
	}

	// Reading a directory entry returns archive_invalid_entry.
	_, err = n.archiveEntry(ctx, proto.ArchiveEntryRequest{Path: "~/demo.zip", Entry: "folder", Length: 64})
	assertArchiveRPCCode(t, err, proto.CodeArchiveInvalidEntry)

	// Reading with an unknown/evicted stream_id falls back cleanly to reopening and skipping.
	c1, err := n.archiveEntry(ctx, proto.ArchiveEntryRequest{Path: "~/demo.zip", Entry: "folder/hello.txt", Revision: list.Revision, Offset: 0, Length: 100})
	if err != nil || c1.EOF || len(c1.Data) != 100 {
		t.Fatalf("first chunk = %+v, err=%v", c1, err)
	}
	n.archiveStreams.closeAll()
	c2, err := n.archiveEntry(ctx, proto.ArchiveEntryRequest{Path: "~/demo.zip", Entry: "folder/hello.txt", Revision: list.Revision, StreamID: c1.StreamID, Offset: 100, Length: 4096})
	if err != nil || !c2.EOF || string(c1.Data)+string(c2.Data) != body {
		t.Fatalf("fallback chunk failed: len1=%d len2=%d eof=%v err=%v", len(c1.Data), len(c2.Data), c2.EOF, err)
	}

	// Revision mismatch returns file_changed.
	_, err = n.archiveEntry(ctx, proto.ArchiveEntryRequest{Path: "~/demo.zip", Entry: "folder/hello.txt", Revision: "stale-rev", Offset: 0, Length: 64})
	assertArchiveRPCCode(t, err, proto.CodeFileChanged)

	// Probe length=0 returns MIME without consuming bytes, and next chunk starts at offset 0.
	probe, err := n.archiveEntry(ctx, proto.ArchiveEntryRequest{Path: "~/demo.zip", Entry: "folder/hello.txt", Revision: list.Revision, Offset: 0, Length: 0})
	if err != nil || probe.Mime != "text/plain" || len(probe.Data) != 0 || probe.EOF {
		t.Fatalf("probe = %+v, err=%v", probe, err)
	}
	n.archiveStreams.closeAll()

	// Ensure nothing was extracted onto disk in home besides the files we explicitly wrote.
	if _, err := os.Stat(filepath.Join(home, "folder")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("archive entry should never be extracted to disk, stat err=%v", err)
	}
}

type archiveCloserFunc func() error

func (fn archiveCloserFunc) Close() error { return fn() }

func TestArchiveEntryReusesProbedStreamAtOffsetZero(t *testing.T) {
	n, home := newArchiveTestNode(t)
	ctx := context.Background()

	zipPath := filepath.Join(home, "probe-reuse.zip")
	body := strings.Repeat("probed archive payload line\n", 120)
	if err := os.WriteFile(zipPath, buildZipBytes(t, []testArchiveItem{
		{name: "notes.txt", data: []byte(body)},
	}), 0o644); err != nil {
		t.Fatal(err)
	}
	list, err := n.archiveList(ctx, proto.ArchiveListRequest{Path: "~/probe-reuse.zip"})
	if err != nil {
		t.Fatalf("archiveList: %v", err)
	}

	probe, err := n.archiveEntry(ctx, proto.ArchiveEntryRequest{
		Path: "~/probe-reuse.zip", Entry: "notes.txt", Revision: list.Revision, Offset: 0, Length: 0,
	})
	if err != nil || probe.StreamID == "" || probe.Mime != "text/plain" {
		t.Fatalf("probe = %+v, err=%v", probe, err)
	}

	// First data chunk at offset 0 with probe.StreamID must reuse the exact cached cursor.
	c1, err := n.archiveEntry(ctx, proto.ArchiveEntryRequest{
		Path: "~/probe-reuse.zip", Entry: "notes.txt", Revision: list.Revision,
		StreamID: probe.StreamID, Offset: 0, Length: 128,
	})
	if err != nil || c1.EOF || len(c1.Data) != 128 {
		t.Fatalf("c1 = %+v, err=%v", c1, err)
	}
	if c1.StreamID != probe.StreamID {
		t.Fatalf("c1.StreamID = %q, want reused probe.StreamID %q", c1.StreamID, probe.StreamID)
	}
	cached := n.archiveStreams.Len()
	if cached != 1 {
		t.Fatalf("cached streams after offset-0 reuse = %d, want 1", cached)
	}

	// Final chunk reaches EOF and empties the cache.
	c2, err := n.archiveEntry(ctx, proto.ArchiveEntryRequest{
		Path: "~/probe-reuse.zip", Entry: "notes.txt", Revision: list.Revision,
		StreamID: c1.StreamID, Offset: 128, Length: len(body),
	})
	if err != nil || !c2.EOF || string(c1.Data)+string(c2.Data) != body {
		t.Fatalf("c2 failed: len1=%d len2=%d eof=%v err=%v", len(c1.Data), len(c2.Data), c2.EOF, err)
	}
	cached = n.archiveStreams.Len()
	if cached != 0 {
		t.Fatalf("cached streams after EOF = %d, want 0", cached)
	}
}

func TestArchiveEntryDiscardsStaleStreamOnRevisionMismatch(t *testing.T) {
	n, home := newArchiveTestNode(t)
	ctx := context.Background()

	zipPath := filepath.Join(home, "mutating.zip")
	if err := os.WriteFile(zipPath, buildZipBytes(t, []testArchiveItem{
		{name: "data.txt", data: []byte(strings.Repeat("v1 ", 200))},
	}), 0o644); err != nil {
		t.Fatal(err)
	}
	list, err := n.archiveList(ctx, proto.ArchiveListRequest{Path: "~/mutating.zip"})
	if err != nil {
		t.Fatalf("archiveList: %v", err)
	}
	c1, err := n.archiveEntry(ctx, proto.ArchiveEntryRequest{
		Path: "~/mutating.zip", Entry: "data.txt", Revision: list.Revision, Offset: 0, Length: 64,
	})
	if err != nil || c1.StreamID == "" || c1.EOF {
		t.Fatalf("c1 = %+v, err=%v", c1, err)
	}

	// Mutate the archive on disk so its revision changes.
	if err := os.WriteFile(zipPath, buildZipBytes(t, []testArchiveItem{
		{name: "data.txt", data: []byte(strings.Repeat("v2-longer ", 300))},
	}), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = n.archiveEntry(ctx, proto.ArchiveEntryRequest{
		Path: "~/mutating.zip", Entry: "data.txt", Revision: list.Revision,
		StreamID: c1.StreamID, Offset: 64, Length: 64,
	})
	assertArchiveRPCCode(t, err, proto.CodeFileChanged)

	cached := n.archiveStreams.Len()
	if cached != 0 {
		t.Fatalf("stale stream was not discarded on revision mismatch: cached=%d, want 0", cached)
	}
}

func TestNodeServeClosesArchiveStreamsOnExit(t *testing.T) {
	shortHome(t)
	n, err := New("test")
	if err != nil {
		t.Fatal(err)
	}
	n.logger = log.New(io.Discard, "", 0)

	var closed atomic.Bool
	n.archiveStreams.Put(archiveops.NewStream(
		"/demo.zip", "r1", "hello.txt",
		archiveCloserFunc(func() error { closed.Store(true); return nil }),
	))

	pr, pw := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serveDone := make(chan error, 1)
	go func() { serveDone <- n.Serve(ctx, pr, io.Discard, nil) }()

	_ = pw.Close()
	select {
	case err := <-serveDone:
		if err != nil && !errors.Is(err, io.EOF) {
			t.Fatalf("Node.Serve: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Node.Serve did not exit")
	}
	if !closed.Load() {
		t.Fatal("expected Node.Serve exit to close cached archive streams")
	}
}
