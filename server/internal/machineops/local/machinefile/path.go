package machinefile

import (
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
)

// Fold canonicalizes a path string for case-insensitive comparisons: forward slashes, lower case.
func Fold(p string) string { return strings.ToLower(filepath.ToSlash(p)) }

// ValidateRawPath rejects empty, control-character-injected, or unsafe Windows device/ADS/trailing-dot
// paths before any filesystem touch, using the running operating system.
func ValidateRawPath(raw string) (string, error) {
	return ValidateRawPathForOS(raw, runtime.GOOS == "windows")
}

// ValidateRawPathForOS is ValidateRawPath with the target operating system supplied explicitly so
// the Windows rules are testable on every platform.
func ValidateRawPathForOS(raw string, isWin bool) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", fmt.Errorf("path is required")
	}
	for _, r := range raw {
		if r == 0 || r < 0x20 || r == 0x7f {
			return "", BoundaryError("path contains invalid control characters")
		}
	}
	if isWin {
		if strings.TrimRight(raw, ". ") != raw {
			return "", BoundaryError("path component must not end with a dot or space on Windows")
		}
	}
	if isWin {
		slashed := strings.ReplaceAll(raw, `\`, `/`)
		// Block UNC paths (\\server\share, //127.0.0.1/C$/...) as well as device/verbatim prefixes (\\?\, \\.\, \??\).
		if strings.HasPrefix(slashed, "//") || slashed == "/??" || strings.HasPrefix(slashed, "/??/") {
			return "", BoundaryError("UNC, device, and verbatim paths are not allowed")
		}
		rest := slashed
		// Permit only a full drive-rooted prefix ("C:/..."); reject drive-relative forms ("C:", "C:foo", "a:stream").
		if len(rest) >= 2 && ((rest[0] >= 'a' && rest[0] <= 'z') || (rest[0] >= 'A' && rest[0] <= 'Z')) && rest[1] == ':' {
			if len(rest) < 3 || rest[2] != '/' {
				return "", BoundaryError("drive-relative paths are not allowed on Windows")
			}
			rest = rest[2:]
		}
		if strings.ContainsRune(rest, ':') {
			return "", BoundaryError("path contains invalid colon or alternate data stream")
		}
		for _, seg := range strings.Split(rest, "/") {
			if seg == "" || seg == "." || seg == ".." {
				continue
			}
			if strings.TrimRight(seg, ". ") != seg {
				return "", BoundaryError("path component must not end with a dot or space on Windows")
			}
			if IsWindowsReservedName(seg) {
				return "", BoundaryError("path component uses a reserved Windows device name")
			}
		}
	}
	return raw, nil
}

// WithinCanonicalRoot reports whether target lies at or strictly beneath canonical root.
// Both paths must be absolute and cleaned; prefix collisions like /home/alice2 vs /home/alice return false.
func WithinCanonicalRoot(target, root string) bool {
	t := filepath.Clean(target)
	r := filepath.Clean(root)
	if !filepath.IsAbs(t) || !filepath.IsAbs(r) {
		return false
	}
	if !strings.EqualFold(filepath.VolumeName(t), filepath.VolumeName(r)) {
		return false
	}
	rel, err := filepath.Rel(r, t)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}
