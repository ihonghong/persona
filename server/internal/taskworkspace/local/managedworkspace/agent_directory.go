package managedworkspace

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
)

// CheckAgentDirectory checks both the submitted and resolved locations.
// The caller also needs the physical paths for guest and room checks.
func CheckAgentDirectory(path string, state, homeState string) (string, []string, bool) {
	states := []string{state, homeState}
	blocked := protectedSpaceDirectory(path, states...)
	for i, dir := range states {
		if real, err := resolveAgentDirectory(dir); err == nil {
			states[i] = real
		}
	}
	real, err := resolveAgentDirectory(path)
	return real, states, blocked || err != nil || protectedSpaceDirectory(real, states...)
}

// resolveAgentDirectory resolves the longest existing ancestor before
// attaching a missing suffix. Cleaning first would change link/.. semantics.
func resolveAgentDirectory(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	var suffix string
	for {
		resolved, err := filepath.EvalSymlinks(path)
		if err == nil {
			return filepath.Join(resolved, suffix), nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		// A trailing separator forces Lstat to follow a directory link on
		// POSIX. Strip it before deciding that a component is really absent.
		trimmed := strings.TrimRightFunc(path, func(r rune) bool { return r < 128 && os.IsPathSeparator(uint8(r)) })
		if trimmed == "" || trimmed == filepath.VolumeName(path) {
			return "", err
		}
		if _, statErr := os.Lstat(trimmed); !os.IsNotExist(statErr) {
			return "", err
		}
		parent, leaf := filepath.Split(trimmed)
		if parent == trimmed || leaf == "" || leaf == ".." || (parent == "" && (filepath.IsAbs(path) || filepath.VolumeName(path) != "")) {
			return "", err
		}
		suffix = filepath.Join(leaf, suffix)
		if parent == "" {
			parent = "."
		}
		path = parent
	}
}

// protectedSpaceDirectory checks the default layout on the destination,
// including custom state roots. The RPC carries no trusted workdir_root,
// so the node enforces the default work directory even for custom profiles.
// The health space is the exception below its own directory: its runs live in
// subdirectories of it (charts, reports, wherever a shell went since), so only
// the health directory itself is refused (#33582).
func protectedSpaceDirectory(path string, states ...string) bool {
	if path == "" {
		return false
	}
	child := ""
	for dir := filepath.Clean(path); ; {
		parent := filepath.Dir(dir)
		if parent == dir {
			return false
		}
		base := strings.ToLower(filepath.Base(dir))
		if identity.IsMainAssistantDir(dir) {
			return true
		}
		slug := identity.SpaceOf(dir)
		space, health := slug != "", slug == identity.SpaceHealth
		for _, state := range states {
			if state == "" {
				continue
			}
			if (base == "assistant" || strings.HasPrefix(base, "assistant-m-")) && (strings.EqualFold(parent, state) || SamePath(parent, state)) {
				return true
			}
			if identity.IsManagerDirName(base, identity.SpaceHealth) && SamePath(parent, state) {
				space, health = true, true
			}
			if identity.ValidTrackSlug(base) && identity.IsManagerDirName(filepath.Base(parent), "tracks") && SamePath(filepath.Dir(parent), state) {
				space = true
			}
		}
		blocked := space && !strings.EqualFold(child, "work")
		if health {
			blocked = space && child == ""
		}
		if blocked {
			return true
		}
		child = filepath.Base(dir)
		dir = parent
	}
}

// ProtectedAlias also covers an assistant directory that is itself a
// symbolic link and a worker entering through the physical target.
func ProtectedAlias(cwd, expected, name string) bool {
	if name != "assistant" && !strings.HasPrefix(name, "assistant-m-") {
		return false
	}
	root, err := filepath.EvalSymlinks(expected)
	if err != nil {
		return false
	}
	for dir := filepath.Clean(cwd); ; dir = filepath.Dir(dir) {
		if strings.EqualFold(dir, root) || SamePath(dir, root) {
			return true
		}
		if filepath.Dir(dir) == dir {
			return false
		}
	}
}
