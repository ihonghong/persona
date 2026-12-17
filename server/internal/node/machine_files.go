package node

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// machinePathOptions controls canonical path and symlink boundary resolution.
// AllowMissingLeaf is designed so Phase 2 write operations (create, mkdir, upload)
// can reuse the exact same canonical ancestor + boundary validation helpers.
type machinePathOptions struct {
	AllowMissingLeaf bool
}

// machinePathResolution is the validated result of resolving an operator-supplied path.
type machinePathResolution struct {
	Input           string
	DisplayPath     string
	CanonicalPath   string
	RootPath        string
	Symlink         bool
	LinkTarget      string
	Sensitive       bool
	SensitiveReason string
}

// handleMachineFiles dispatches machine file browser RPCs (Phase 6A reads + Phase 6B writes/uploads). A read of a path
// that is not there answers not_found (readMissing); the writes say so themselves (errNotFound).
func (n *Node) handleMachineFiles(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case proto.MethodMachineFilesRoots:
		return n.machineFileRoots(ctx), nil
	case proto.MethodMachineFilesList:
		var req proto.MachineFileListRequest
		if len(params) > 0 {
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, fmt.Errorf("bad params: %w", err)
			}
		}
		res, err := n.machineFileList(req)
		return res, readMissing(err)
	case proto.MethodMachineFilesPreview:
		var req proto.MachineFilePreviewRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		res, err := n.machineFilePreview(req)
		return res, readMissing(err)
	case proto.MethodMachineFilesTail:
		var req proto.MachineFileTailRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		res, err := n.machineFileTail(req)
		return res, readMissing(err)
	case proto.MethodMachineFilesChunk:
		var req proto.MachineFileChunkRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		res, err := n.machineFileChunk(req)
		return res, readMissing(err)
	case proto.MethodMachineFilesWrite:
		var req proto.MachineFileWriteRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return n.machineFileWrite(req)
	case proto.MethodMachineFilesCreate:
		var req proto.MachineFileCreateRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return n.machineFileCreate(req)
	case proto.MethodMachineFilesRename:
		var req proto.MachineFileRenameRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return n.machineFileRename(req)
	case proto.MethodMachineFilesDelete:
		var req proto.MachineFileDeleteRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return n.machineFileDelete(req)
	case proto.MethodMachineFilesUploadBegin:
		var req proto.MachineFileUploadBeginRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return n.machineFileUploadBegin(req)
	case proto.MethodMachineFilesUploadChunk:
		var req proto.MachineFileUploadChunkRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return n.machineFileUploadChunk(req)
	case proto.MethodMachineFilesUploadEnd:
		var req proto.MachineFileUploadEndRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return n.machineFileUploadEnd(req)
	case proto.MethodMachineFilesUploadAbort:
		var req proto.MachineFileUploadAbortRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		n.machineFileUploadAbort(req)
		return map[string]any{"aborted": true}, nil
	default:
		return nil, fmt.Errorf("unknown method %s", method)
	}
}

func machineBoundaryError(msg string) error {
	return machinefile.BoundaryError(msg)
}

// validateRawMachinePath rejects empty, control-character-injected, or unsafe Windows device/ADS/trailing-dot paths
// before any filesystem touch.
func validateRawMachinePath(raw string) (string, error) {
	return machinefile.ValidateRawPath(raw)
}

func validateRawMachinePathForOS(raw string, isWin bool) (string, error) {
	return machinefile.ValidateRawPathForOS(raw, isWin)
}

// expandMachinePath expands ~ / ~/ against n.home and optionally anchors a relative path to boundaryRoot.
func (n *Node) expandMachinePath(raw, boundaryRoot string) (string, error) {
	p, err := validateRawMachinePath(raw)
	if err != nil {
		return "", err
	}
	switch {
	case p == "~":
		if n.home == "" {
			return "", fmt.Errorf("home directory is unavailable")
		}
		p = n.home
	case strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`):
		if n.home == "" {
			return "", fmt.Errorf("home directory is unavailable")
		}
		p = filepath.Join(n.home, p[2:])
	case !filepath.IsAbs(p):
		if strings.TrimSpace(boundaryRoot) == "" {
			return "", machineBoundaryError("path must be absolute or start with ~/")
		}
		p = filepath.Join(boundaryRoot, p)
	}
	return filepath.Clean(p), nil
}

// isWithinCanonicalRoot reports whether target lies at or strictly beneath canonical root.
// Both paths must be absolute and cleaned; prefix collisions like /home/alice2 vs /home/alice return false.
func isWithinCanonicalRoot(target, root string) bool {
	return machinefile.WithinCanonicalRoot(target, root)
}

// resolveCanonicalBoundary validates an optional root boundary directory and returns its canonical path.
func (n *Node) resolveCanonicalBoundary(boundaryRoot string) (string, error) {
	expanded, err := n.expandMachinePath(boundaryRoot, "")
	if err != nil {
		return "", err
	}
	realRoot, err := n.realPath(absPath(expanded))
	if err != nil {
		if errors.Is(err, errOffLimits) || errors.Is(err, errICloud) || errors.Is(err, errTooManyLinks) {
			return "", machineBoundaryError(err.Error())
		}
		return "", explainDenied(expanded, n.home, err)
	}
	st, err := os.Stat(realRoot)
	if err != nil {
		return "", explainDenied(expanded, n.home, err)
	}
	if !st.IsDir() {
		return "", machineBoundaryError("root boundary must be a directory")
	}
	return filepath.Clean(realRoot), nil
}

// resolveMachinePath performs canonical path and symlink-boundary validation.
// It resolves symlinks component-by-component through n.realPath (enforcing off-limits secrets,
// iCloud, /proc & /sys protections, and symlink loop bounds) and enforces containment within
// boundaryRoot when provided.
func (n *Node) resolveMachinePath(asked, boundaryRoot string, opts machinePathOptions) (*machinePathResolution, error) {
	var realRoot string
	var expandedRoot string
	if strings.TrimSpace(boundaryRoot) != "" {
		var err error
		expandedRoot, err = n.expandMachinePath(boundaryRoot, "")
		if err != nil {
			return nil, err
		}
		realRoot, err = n.resolveCanonicalBoundary(boundaryRoot)
		if err != nil {
			return nil, err
		}
	}

	display, err := n.expandMachinePath(asked, expandedRoot)
	if err != nil {
		return nil, err
	}

	absDisplay := absPath(display)
	canonical, err := n.realPath(absDisplay)
	if err != nil {
		switch {
		case errors.Is(err, errOffLimits), errors.Is(err, errICloud), errors.Is(err, errTooManyLinks):
			return nil, machineBoundaryError(err.Error())
		case opts.AllowMissingLeaf && errors.Is(err, fs.ErrNotExist):
			canonical, err = n.resolveMissingLeaf(absDisplay)
			if err != nil {
				if errors.Is(err, errOffLimits) || errors.Is(err, errICloud) || errors.Is(err, errTooManyLinks) {
					return nil, machineBoundaryError(err.Error())
				}
				return nil, explainDenied(display, n.home, err)
			}
		default:
			return nil, explainDenied(display, n.home, err)
		}
	}
	canonical = filepath.Clean(canonical)

	if realRoot != "" && !isWithinCanonicalRoot(canonical, realRoot) {
		return nil, machineBoundaryError("path escapes the allowed root boundary")
	}

	res := &machinePathResolution{
		Input:         asked,
		DisplayPath:   display,
		CanonicalPath: canonical,
		RootPath:      realRoot,
	}

	// Inspect whether the leaf itself is a symlink without re-traversing off-limits paths.
	parent := filepath.Dir(absDisplay)
	if parent != absDisplay {
		if realParent, perr := n.realPath(parent); perr == nil {
			leaf := filepath.Join(realParent, filepath.Base(absDisplay))
			if lst, lerr := os.Lstat(leaf); lerr == nil && lst.Mode()&fs.ModeSymlink != 0 {
				res.Symlink = true
				if target, rerr := os.Readlink(leaf); rerr == nil {
					res.LinkTarget = target
				}
			}
		}
	}
	if !res.Symlink && fold(canonical) != fold(absDisplay) {
		res.Symlink = true
	}

	res.Sensitive, res.SensitiveReason = classifyMachineSensitivePath(display, canonical)
	return res, nil
}

// resolveMissingLeaf resolves the deepest existing ancestor through realPath and validates the
// missing relative suffix against off-limits rules so Phase 2 writes cannot escape via ancestor symlinks.
func (n *Node) resolveMissingLeaf(absDisplay string) (string, error) {
	cur := filepath.Clean(absDisplay)
	var tail []string
	for {
		realCur, err := n.realPath(cur)
		if err == nil {
			slices.Reverse(tail)
			joined := filepath.Clean(filepath.Join(append([]string{realCur}, tail...)...))
			if !isWithinCanonicalRoot(joined, realCur) {
				return "", machineBoundaryError("path traversal outside resolved ancestor")
			}
			if err := n.offLimitsResolved(joined); err != nil {
				return "", err
			}
			return joined, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", err
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// openSafeMachineRegularFile opens a resolved regular file and verifies against TOCTOU swaps.
func (n *Node) openSafeMachineRegularFile(res *machinePathResolution) (*os.File, os.FileInfo, error) {
	before, err := os.Stat(res.CanonicalPath)
	if err != nil {
		return nil, nil, explainDenied(res.DisplayPath, n.home, err)
	}
	if before.IsDir() {
		return nil, nil, fmt.Errorf("path is a directory, not a regular file")
	}
	if !before.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("only regular files can be read")
	}
	f, err := os.Open(res.CanonicalPath)
	if err != nil {
		return nil, nil, explainDenied(res.DisplayPath, n.home, err)
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if !st.Mode().IsRegular() {
		f.Close()
		return nil, nil, fmt.Errorf("only regular files can be read")
	}
	if !sameFileRead(before, st) {
		f.Close()
		return nil, nil, errFileChanged
	}
	// Re-verify the original display path still resolves to the exact same canonical file.
	rechecked, err := n.realPath(absPath(res.DisplayPath))
	if err != nil {
		f.Close()
		if errors.Is(err, errOffLimits) || errors.Is(err, errICloud) || errors.Is(err, errTooManyLinks) {
			return nil, nil, machineBoundaryError(err.Error())
		}
		return nil, nil, explainDenied(res.DisplayPath, n.home, err)
	}
	if res.RootPath != "" && !isWithinCanonicalRoot(rechecked, res.RootPath) {
		f.Close()
		return nil, nil, machineBoundaryError("path escapes the allowed root boundary")
	}
	after, err := os.Stat(rechecked)
	if err != nil || !sameFileRead(st, after) {
		f.Close()
		return nil, nil, errFileChanged
	}
	return f, st, nil
}

// classifyMachineSensitivePath flags sensitive config/secret files so the UI warns operators clearly.
func classifyMachineSensitivePath(paths ...string) (bool, string) {
	return machinefile.ClassifySensitivePath(paths...)
}

// isBinaryExtension is a lightweight listing-time hint (exact binary refusal uses byte sniffing).
func isBinaryExtension(name string) bool {
	return machinefile.IsBinaryExtension(name)
}

// isBinaryPreviewContent detects binary payloads so raw text rendering is refused.
func isBinaryPreviewContent(path string, data []byte, trimLeadingUTF8, trimTrailingUTF8 bool) (bool, string) {
	return machinefile.IsBinaryPreviewContent(path, data, trimLeadingUTF8, trimTrailingUTF8)
}

// trimLeadingPartialRune skips up to 3 leading UTF-8 continuation bytes when a slice begins mid-rune.
func trimLeadingPartialRune(b []byte) []byte {
	return machinefile.TrimLeadingPartialRune(b)
}

// machineFileRoots returns quick root shortcuts: $HOME, workspaces, and common config directories.
func (n *Node) machineFileRoots(ctx context.Context) proto.MachineFileRootsResponse {
	resp := proto.MachineFileRootsResponse{
		Home:  n.home,
		OS:    runtime.GOOS,
		Roots: []proto.MachineFileRoot{},
	}
	seen := map[string]bool{}
	add := func(id proto.MachineFileRootID, label, path string, kind proto.MachineFileRootKind) {
		if strings.TrimSpace(path) == "" {
			return
		}
		res, err := n.resolveMachinePath(path, "", machinePathOptions{})
		if err != nil {
			return
		}
		st, err := os.Stat(res.CanonicalPath)
		if err != nil || !st.IsDir() {
			return
		}
		key := fold(res.CanonicalPath)
		if seen[key] {
			return
		}
		seen[key] = true
		resp.Roots = append(resp.Roots, proto.MachineFileRoot{
			ID:     id,
			Label:  label,
			Path:   res.DisplayPath,
			Kind:   kind,
			Exists: true,
		})
	}

	if n.home != "" {
		add(proto.MachineFileRootID("home"), "$HOME", n.home, proto.MachineFileRootKindHome)
	}
	for _, drive := range logicalDriveRoots() {
		label := strings.TrimSuffix(drive, `\`)
		add(proto.MachineFileRootID("drive:"+strings.ToLower(label)), label, drive, proto.MachineFileRootKindDrive)
	}

	// Active workspaces from terminal/runtime hosts (if available).
	if n.hosts != nil {
		if ws, err := n.listWorkspaces(ctx); err == nil {
			wsCount := 0
			for _, w := range ws.Workspaces {
				if w.Cwd == "" {
					continue
				}
				label := strings.TrimSpace(w.Title)
				if label == "" {
					label = filepath.Base(w.Cwd)
				}
				add(proto.MachineFileRootID("ws:"+w.ID), label, w.Cwd, proto.MachineFileRootKindWorkspace)
				wsCount++
				if wsCount >= 8 {
					break
				}
			}
		}
	}

	// Recently used agent directories as workspace shortcuts.
	for i, d := range n.recentDirs() {
		if i >= 6 {
			break
		}
		add(proto.MachineFileRootID(fmt.Sprintf("recent:%d", i)), d.Name, d.Path, proto.MachineFileRootKindWorkspace)
	}

	// Config directories (existing only).
	if n.home != "" {
		dataDir := identity.DataDir(n.home)
		if dataDir != "" {
			add(proto.MachineFileRootID("cfg:persona"), filepath.Base(dataDir), dataDir, proto.MachineFileRootKindConfig)
		}
		add(proto.MachineFileRootID("cfg:config"), ".config", filepath.Join(n.home, ".config"), proto.MachineFileRootKindConfig)
		add(proto.MachineFileRootID("cfg:claude"), ".claude", filepath.Join(n.home, ".claude"), proto.MachineFileRootKindConfig)
		add(proto.MachineFileRootID("cfg:codex"), ".codex", filepath.Join(n.home, ".codex"), proto.MachineFileRootKindConfig)
	}
	if runtime.GOOS != "windows" {
		add(proto.MachineFileRootID("cfg:etc"), "/etc", "/etc", proto.MachineFileRootKindConfig)
	}

	return resp
}

// machineFileList performs a strictly single-level os.ReadDir listing (never recursive).
func (n *Node) machineFileList(req proto.MachineFileListRequest) (*proto.MachineFileListResponse, error) {
	path := req.Path
	if path == "" {
		if strings.TrimSpace(req.Root) != "" {
			path = req.Root
		} else {
			path = "~"
		}
	}
	res, err := n.resolveMachinePath(path, req.Root, machinePathOptions{})
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(res.CanonicalPath)
	if err != nil {
		return nil, explainDenied(res.DisplayPath, n.home, err)
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("path is not a directory")
	}
	ents, err := os.ReadDir(res.CanonicalPath)
	if err != nil {
		return nil, explainDenied(res.DisplayPath, n.home, err)
	}

	limit := req.Limit
	if limit <= 0 || limit > proto.MachineFileListMaxLimit {
		limit = proto.MachineFileListDefaultLimit
	}

	type sortable struct {
		entry proto.MachineFileEntry
		key   string
		dir   bool
	}
	all := make([]sortable, 0, len(ents))
	for _, e := range ents {
		name := e.Name()
		entryDisplay := filepath.Join(res.DisplayPath, name)
		entryReal := filepath.Join(res.CanonicalPath, name)
		isSymlink := e.Type()&fs.ModeSymlink != 0

		item := proto.MachineFileEntry{
			Name:    name,
			Path:    entryDisplay,
			Symlink: isSymlink,
		}
		if info, ierr := e.Info(); ierr == nil {
			item.Size = info.Size()
			item.Mode = info.Mode().String()
			item.Perm = uint32(info.Mode().Perm())
			item.ModTime = info.ModTime().UTC()
		}

		isDir := e.IsDir()
		switch {
		case isSymlink:
			item.Kind = proto.MachineFileEntryKindSymlink
			if target, rerr := os.Readlink(entryReal); rerr == nil {
				item.LinkTarget = target
			}
			resolvedTarget, tst, serr := n.statSafe(entryReal)
			switch {
			case serr == nil:
				if res.RootPath != "" && !isWithinCanonicalRoot(resolvedTarget, res.RootPath) {
					// Symlink points outside boundary root: keep metadata minimal and do not advertise traversal.
					item.TargetKind = proto.MachineFileTargetKindOther
				} else if tst.IsDir() {
					item.TargetKind = proto.MachineFileTargetKindDir
					isDir = true
				} else if tst.Mode().IsRegular() {
					item.TargetKind = proto.MachineFileTargetKindFile
					item.Size = tst.Size()
				} else {
					item.TargetKind = proto.MachineFileTargetKindOther
				}
			case errors.Is(serr, fs.ErrNotExist), errors.Is(serr, errTooManyLinks):
				item.LinkBroken = true
			}
		case isDir:
			item.Kind = proto.MachineFileEntryKindDir
		case e.Type().IsRegular():
			item.Kind = proto.MachineFileEntryKindFile
		default:
			item.Kind = proto.MachineFileEntryKindOther
		}

		sensitive, reason := classifyMachineSensitivePath(entryDisplay, entryReal)
		if !sensitive && n.offLimitsResolved(entryReal) != nil {
			sensitive = true
			reason = "protected"
		}
		item.Sensitive = sensitive
		item.SensitiveReason = reason
		if item.Kind == proto.MachineFileEntryKindFile || (item.Symlink && item.TargetKind == proto.MachineFileTargetKindFile) {
			item.Binary = isBinaryExtension(name)
		}

		all = append(all, sortable{entry: item, key: strings.ToLower(name), dir: isDir})
	}

	slices.SortFunc(all, func(a, b sortable) int {
		if a.dir != b.dir {
			if a.dir {
				return -1
			}
			return 1
		}
		if c := strings.Compare(a.key, b.key); c != 0 {
			return c
		}
		return strings.Compare(a.entry.Name, b.entry.Name)
	})

	total := len(all)
	truncated := total > limit
	kept := min(total, limit)
	out := make([]proto.MachineFileEntry, kept)
	for i := 0; i < kept; i++ {
		out[i] = all[i].entry
	}

	parent := filepath.Dir(res.DisplayPath)
	if parent == res.DisplayPath {
		parent = ""
	}
	if res.RootPath != "" && parent != "" {
		if pres, perr := n.resolveMachinePath(parent, req.Root, machinePathOptions{}); perr != nil || !isWithinCanonicalRoot(pres.CanonicalPath, res.RootPath) {
			parent = ""
		}
	}

	return &proto.MachineFileListResponse{
		Path:          res.DisplayPath,
		CanonicalPath: res.CanonicalPath,
		Parent:        parent,
		Entries:       out,
		Total:         total,
		Truncated:     truncated,
	}, nil
}

// machineFilePreview returns a bounded UTF-8 text preview (hard cap 2 MiB) or refuses raw text for binaries.
func (n *Node) machineFilePreview(req proto.MachineFilePreviewRequest) (*proto.MachineFilePreviewResponse, error) {
	maxBytes := req.MaxBytes
	if maxBytes <= 0 {
		maxBytes = proto.MachineFilePreviewDefaultBytes
	}
	if maxBytes > proto.MachineFilePreviewMaxBytes {
		maxBytes = proto.MachineFilePreviewMaxBytes
	}

	const maxPreviewAttempts = 2
	for attempt := 0; attempt < maxPreviewAttempts; attempt++ {
		res, err := n.resolveMachinePath(req.Path, req.Root, machinePathOptions{})
		if err != nil {
			return nil, err
		}
		f, st, err := n.openSafeMachineRegularFile(res)
		if err != nil {
			return nil, err
		}

		size := st.Size()
		want := min(size, int64(maxBytes))
		buf := make([]byte, want)
		var nr int
		var readErr error
		if want > 0 {
			nr, readErr = f.ReadAt(buf, 0)
			if readErr != nil && !errors.Is(readErr, io.EOF) {
				_ = f.Close()
				return nil, readErr
			}
			buf = buf[:nr]
		}

		more := size > int64(len(buf))
		virtualZero := false
		// Handle virtual zero-size regular files (e.g. /proc/cpuinfo) safely within maxBytes.
		if size == 0 {
			vbuf, verr := io.ReadAll(io.LimitReader(f, int64(maxBytes)+1))
			if verr == nil && len(vbuf) > 0 {
				virtualZero = true
				if len(vbuf) > maxBytes {
					more = true
					vbuf = vbuf[:maxBytes]
				}
				buf = vbuf
				size = int64(len(buf))
			}
		}

		if n.machineFilePreviewAfterRead != nil {
			n.machineFilePreviewAfterRead()
		}

		// Verify the file was not modified or replaced while being read so CAS mtime/revision/sha256 match buf.
		if !virtualZero {
			after, serr := f.Stat()
			_ = f.Close()
			if serr != nil {
				return nil, serr
			}
			pathNow, perr := os.Stat(res.CanonicalPath)
			if perr != nil {
				return nil, explainDenied(res.DisplayPath, n.home, perr)
			}
			if int64(len(buf)) != want || !sameFileRead(st, after) || !sameFileRead(st, pathNow) {
				if attempt+1 < maxPreviewAttempts {
					continue
				}
				return nil, machineFileChangedError(pathNow, "")
			}
		} else {
			_ = f.Close()
		}

		binary, mime := isBinaryPreviewContent(res.DisplayPath, buf, false, more)
		resp := &proto.MachineFilePreviewResponse{
			Path:            res.DisplayPath,
			CanonicalPath:   res.CanonicalPath,
			Name:            filepath.Base(res.DisplayPath),
			Size:            size,
			Mode:            st.Mode().String(),
			Perm:            uint32(st.Mode().Perm()),
			ModTime:         st.ModTime().UTC(),
			Mime:            mime,
			Revision:        fileRevision(st),
			EditMaxBytes:    proto.MachineFileEditMaxBytes,
			Symlink:         res.Symlink,
			LinkTarget:      res.LinkTarget,
			Sensitive:       res.Sensitive,
			SensitiveReason: res.SensitiveReason,
			Binary:          binary,
			BytesRead:       int64(len(buf)),
			Truncated:       more,
			MaxBytes:        maxBytes,
		}
		if binary {
			return resp, nil
		}

		if !more && !virtualZero && size <= proto.MachineFileEditMaxBytes {
			sum := sha256.Sum256(buf)
			resp.SHA256 = hex.EncodeToString(sum[:])
			resp.Editable = true
		}

		text := buf
		if more {
			text = trimPartialRune(text)
			if idx := bytes.LastIndexByte(text, '\n'); idx >= 0 {
				text = text[:idx+1]
			}
		}
		resp.Text = string(text)
		resp.BytesRead = int64(len(text))
		if !strings.HasPrefix(resp.Mime, "text/") && !strings.Contains(resp.Mime, "json") && !strings.Contains(resp.Mime, "xml") {
			resp.Mime = "text/plain; charset=utf-8"
		}
		return resp, nil
	}
	return nil, &rpc.Error{Code: proto.CodeFileChanged, Message: "file changed during preview"}
}

// machineFileTail reads the last N lines (bounded by MaxBytes) from the end of a file without reading the whole file.
func (n *Node) machineFileTail(req proto.MachineFileTailRequest) (*proto.MachineFileTailResponse, error) {
	res, err := n.resolveMachinePath(req.Path, req.Root, machinePathOptions{})
	if err != nil {
		return nil, err
	}
	f, st, err := n.openSafeMachineRegularFile(res)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	lines := req.Lines
	if lines <= 0 {
		lines = proto.MachineFileTailDefaultLines
	}
	if lines > proto.MachineFileTailMaxLines {
		lines = proto.MachineFileTailMaxLines
	}
	maxBytes := req.MaxBytes
	if maxBytes <= 0 {
		maxBytes = proto.MachineFileTailDefaultBytes
	}
	if maxBytes > proto.MachineFileTailMaxBytes {
		maxBytes = proto.MachineFileTailMaxBytes
	}

	size := st.Size()
	resp := &proto.MachineFileTailResponse{
		Path:            res.DisplayPath,
		CanonicalPath:   res.CanonicalPath,
		Name:            filepath.Base(res.DisplayPath),
		Size:            size,
		ModTime:         st.ModTime().UTC(),
		Revision:        fileRevision(st),
		Sensitive:       res.Sensitive,
		SensitiveReason: res.SensitiveReason,
		RequestedLines:  lines,
	}

	if size == 0 {
		resp.Mime = fileMime(res.DisplayPath, nil)
		return resp, nil
	}

	// Probe file head first so binary files with trailing text headers/comments are still refused.
	headLen := min(size, int64(sniffBytes))
	head := make([]byte, headLen)
	if hn, herr := f.ReadAt(head, 0); herr == nil || errors.Is(herr, io.EOF) {
		head = head[:hn]
		if bin, mime := isBinaryPreviewContent(res.DisplayPath, head, false, size > int64(len(head))); bin {
			resp.Binary = true
			resp.Mime = mime
			return resp, nil
		}
	}

	// Walk backwards from EOF in bounded chunks to select the last lines within maxBytes. The
	// windowing/line-trimming core lives in machinefile; this keeps the response assembly here.
	buf, offset, _, terr := machinefile.TailWindow(f, size, lines, maxBytes)
	if terr != nil {
		return nil, terr
	}

	binary, mime := isBinaryPreviewContent(res.DisplayPath, buf, offset > 0, false)
	resp.Mime = mime
	if binary {
		resp.Binary = true
		return resp, nil
	}

	text := string(buf)
	lineCount := strings.Count(text, "\n")
	if len(text) > 0 && !strings.HasSuffix(text, "\n") {
		lineCount++
	}
	resp.Text = text
	resp.Lines = lineCount
	resp.BytesRead = int64(len(buf))
	resp.Offset = offset
	resp.Truncated = offset > 0
	if !strings.HasPrefix(resp.Mime, "text/") && !strings.Contains(resp.Mime, "json") && !strings.Contains(resp.Mime, "xml") {
		resp.Mime = "text/plain; charset=utf-8"
	}
	return resp, nil
}

// machineFileChunk serves one bounded chunk for streaming downloads without buffering whole files.
func (n *Node) machineFileChunk(req proto.MachineFileChunkRequest) (*proto.MachineFileChunkResponse, error) {
	if req.Offset < 0 || req.Length < 0 || req.Length > proto.MachineFileDownloadChunkBytes {
		return nil, fmt.Errorf("invalid file chunk range")
	}
	res, err := n.resolveMachinePath(req.Path, req.Root, machinePathOptions{})
	if err != nil {
		return nil, err
	}
	f, st, err := n.openSafeMachineRegularFile(res)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	revision := fileRevision(st)
	if req.Revision != "" && req.Revision != revision {
		return nil, errFileChanged
	}
	if req.Offset > st.Size() {
		return nil, fmt.Errorf("offset is outside the file")
	}

	out := &proto.MachineFileChunkResponse{
		Path:          res.DisplayPath,
		CanonicalPath: res.CanonicalPath,
		Name:          filepath.Base(res.DisplayPath),
		Size:          st.Size(),
		ModTime:       st.ModTime().UTC(),
		Revision:      revision,
		Offset:        req.Offset,
	}
	if req.Length == 0 {
		out.Mime = fileMime(res.DisplayPath, readHead(f))
		return out, nil
	}
	out.Data = make([]byte, min(int64(req.Length), st.Size()-req.Offset))
	nr, err := f.ReadAt(out.Data, req.Offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if nr != len(out.Data) {
		return nil, io.ErrUnexpectedEOF
	}
	after, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if after.Size() != st.Size() || !after.ModTime().Equal(st.ModTime()) {
		return nil, errFileChanged
	}
	return out, nil
}
