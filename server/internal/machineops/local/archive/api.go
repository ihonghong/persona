package archive

import (
	"context"
	"io"
	"os"

	"github.com/nwverse/persona/server/internal/proto"
)

// DetectFormat identifies the archive format from its file name.
func DetectFormat(baseName string) (string, error) { return detectArchiveFormat(baseName) }

// ValidateRequestedEntry normalizes and validates one requested entry path.
func ValidateRequestedEntry(raw string) (string, bool) { return validateRequestedEntry(raw) }

// ListEntries lists the entries of an open archive in the given format.
func ListEntries(ctx context.Context, f *os.File, st os.FileInfo, baseName, format string) ([]proto.ArchiveEntry, int, error) {
	switch format {
	case "zip":
		return listZipArchive(ctx, f, st.Size())
	case "tar":
		return listTarArchive(ctx, f)
	case "tar.gz", "tar.bz2", "tar.xz", "tar.zst":
		return listCompressedTarArchive(ctx, f, format)
	case "7z":
		return listSevenZipArchive(ctx, f, st.Size())
	case "rar":
		return listRarArchive(ctx, f)
	case "gz", "bz2", "xz", "zst":
		entries, err := listSingleCompressedArchive(f, baseName, format, st)
		return entries, 0, err
	default:
		return nil, 0, errArchiveUnsupported("this archive format is not supported")
	}
}

// OpenEntryStream opens a bounded stream for one entry of an archive.
func OpenEntryStream(ctx context.Context, f *os.File, resolved, revision string, st os.FileInfo, format, wantEntry string) (*Stream, error) {
	return openArchiveEntryStream(ctx, f, resolved, revision, st, format, wantEntry)
}

// NewStream builds a cursor with explicit closers, letting callers and the node shutdown test
// inject a recording closer without reaching into unexported fields.
func NewStream(path, revision, entry string, closers ...io.Closer) *Stream {
	return &Stream{path: path, revision: revision, entry: entry, closers: closers}
}

// Len reports how many cursors are currently cached.
func (c *Cache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.streams)
}

// ReadChunk produces one bounded chunk for s and, when the stream continues, stores it back in
// the cache so the client can resume by stream id.
func (c *Cache) ReadChunk(s *Stream, wantLen int) (*proto.ArchiveEntryChunk, error) {
	// Metadata-only probe (offset 0, length 0): sniff MIME from leading bytes without consuming them.
	if wantLen == 0 {
		if err := s.ensureMime(); err != nil {
			s.close()
			return nil, err
		}
		eof := len(s.pending) == 0 && s.eof
		chunk := &proto.ArchiveEntryChunk{
			Path:      s.path,
			Entry:     s.entry,
			Name:      s.name,
			Size:      s.size,
			SizeKnown: s.sizeKnown,
			Mime:      s.mime,
			Modified:  s.modified,
			Revision:  s.revision,
			Offset:    0,
			EOF:       eof,
		}
		if eof {
			s.close()
			return chunk, nil
		}
		chunk.StreamID = c.Put(s)
		return chunk, nil
	}

	if s.offset == 0 {
		if err := s.ensureMime(); err != nil {
			s.close()
			return nil, err
		}
	}

	startOffset := s.offset
	data, eof, err := s.readChunk(wantLen)
	if err != nil {
		s.close()
		return nil, err
	}
	if eof && !s.sizeKnown {
		s.size = s.offset
		s.sizeKnown = true
	}
	chunk := &proto.ArchiveEntryChunk{
		Path:      s.path,
		Entry:     s.entry,
		Name:      s.name,
		Size:      s.size,
		SizeKnown: s.sizeKnown,
		Mime:      s.mime,
		Modified:  s.modified,
		Revision:  s.revision,
		Offset:    startOffset,
		Data:      data,
		EOF:       eof,
	}
	if eof {
		s.close()
		return chunk, nil
	}
	chunk.StreamID = c.Put(s)
	return chunk, nil
}

// SkipTo advances a freshly opened stream to offset.
func (s *Stream) SkipTo(offset int64) error { return s.skipTo(offset) }

// Close releases the stream's underlying files and decompressors.
func (s *Stream) Close() { s.close() }
