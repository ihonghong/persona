package node

import (
	"context"
	"path/filepath"
	"strings"

	archiveops "github.com/nwverse/persona/server/internal/machineops/local/archive"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// archiveStreamCache is the node-side binding for the standalone archive cursor cache. node.go
// owns the field and calls closeAll on shutdown; the bounded cache and its timer live in
// machineops/local/archive.
type archiveStreamCache struct {
	archiveops.Cache
}

func (c *archiveStreamCache) closeAll() { c.Cache.CloseAll() }

func archiveInvalidEntry(msg string) error {
	return &rpc.Error{Code: proto.CodeArchiveInvalidEntry, Message: msg}
}

func init() {
	nodeRPC(proto.MethodFileArchiveList, (*Node).archiveList)
	nodeRPC(proto.MethodFileArchiveEntry, (*Node).archiveEntry)
}

// archiveList handles file.archive_list: inspects an archive directly on this computer without extracting anything to
// disk, returning a display-only entry list plus format and revision metadata.
func (n *Node) archiveList(ctx context.Context, req proto.ArchiveListRequest) (*proto.ArchiveListResponse, error) {
	if strings.TrimSpace(req.Path) == "" {
		return nil, archiveInvalidEntry("archive path is required")
	}
	resolved, f, st, err := n.openRegular(req.Path, req.Cwd)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	base := filepath.Base(resolved)
	format, err := archiveops.DetectFormat(base)
	if err != nil {
		return nil, err
	}
	revision := fileRevision(st)

	entries, unsafeCount, err := archiveops.ListEntries(ctx, f, st, base, format)
	if err != nil {
		return nil, err
	}
	if after, statErr := f.Stat(); statErr != nil || !sameFileRead(st, after) {
		return nil, errFileChanged
	}
	if entries == nil {
		entries = []proto.ArchiveEntry{}
	}
	return &proto.ArchiveListResponse{
		Path:          resolved,
		Name:          base,
		Format:        format,
		Size:          st.Size(),
		Revision:      revision,
		Entries:       entries,
		TotalEntries:  len(entries),
		UnsafeEntries: unsafeCount,
		MaxEntryBytes: archiveops.MaxEntryBytes,
	}, nil
}

// archiveEntry handles file.archive_entry: streams a single regular file entry from an archive in bounded chunks.
func (n *Node) archiveEntry(ctx context.Context, req proto.ArchiveEntryRequest) (*proto.ArchiveEntryChunk, error) {
	if strings.TrimSpace(req.Path) == "" {
		return nil, archiveInvalidEntry("archive path is required")
	}
	wantEntry, ok := archiveops.ValidateRequestedEntry(req.Entry)
	if !ok {
		return nil, archiveInvalidEntry("invalid archive entry path")
	}
	if req.Offset < 0 || req.Length < 0 || req.Length > proto.ArchiveEntryChunkBytes {
		return nil, archiveInvalidEntry("invalid chunk range")
	}
	wantLen := req.Length
	if wantLen == 0 && req.Offset > 0 {
		wantLen = proto.ArchiveEntryChunkBytes
	}

	// Fast path: continue from an open in-memory cursor for sequential reads (including offset 0 after a length=0 probe),
	// verifying the path and on-disk revision still match what opened the cursor.
	if req.StreamID != "" && req.Revision != "" {
		if resolved := n.resolvePath(req.Path, req.Cwd); resolved != "" {
			if _, st, err := n.statSafe(resolved); err == nil && st.Mode().IsRegular() && fileRevision(st) == req.Revision {
				if stream := n.archiveStreams.Take(req.StreamID, resolved, req.Revision, wantEntry, req.Offset); stream != nil {
					return n.archiveStreams.ReadChunk(stream, wantLen)
				}
			} else {
				n.archiveStreams.Discard(req.StreamID, resolved, req.Revision, wantEntry)
			}
		}
	}

	resolved, f, st, err := n.openRegular(req.Path, req.Cwd)
	if err != nil {
		return nil, err
	}
	revision := fileRevision(st)
	if req.Revision != "" && req.Revision != revision {
		f.Close()
		return nil, errFileChanged
	}
	format, err := archiveops.DetectFormat(filepath.Base(resolved))
	if err != nil {
		f.Close()
		return nil, err
	}

	stream, err := archiveops.OpenEntryStream(ctx, f, resolved, revision, st, format, wantEntry)
	if err != nil {
		f.Close()
		return nil, err
	}
	// Transfer ownership of f to stream.closers; if anything below fails, stream.Close closes everything.
	if req.Offset > 0 {
		if err := stream.SkipTo(req.Offset); err != nil {
			stream.Close()
			return nil, err
		}
	}
	return n.archiveStreams.ReadChunk(stream, wantLen)
}
