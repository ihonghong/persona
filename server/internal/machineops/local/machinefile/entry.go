package machinefile

import (
	"bytes"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// IsWindowsReservedName reports whether name (ignoring any extension or trailing dots/spaces) is a
// Win32 DOS device name.
func IsWindowsReservedName(name string) bool {
	base, _, _ := strings.Cut(name, ".")
	base = strings.ToUpper(strings.TrimRight(base, ". "))
	switch base {
	case "CON", "PRN", "AUX", "NUL":
		return true
	}
	if len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) {
		return base[3] >= '1' && base[3] <= '9'
	}
	return false
}

// ValidateEntryName validates a single file/directory name component before any path join, using the
// running operating system's rules.
func ValidateEntryName(name string) (string, error) {
	return ValidateEntryNameForOS(name, runtime.GOOS == "windows")
}

// ValidateEntryNameForOS is ValidateEntryName with the target operating system supplied explicitly.
func ValidateEntryNameForOS(name string, isWin bool) (string, error) {
	if strings.TrimSpace(name) == "" {
		return "", BoundaryError("entry name is invalid")
	}
	for _, r := range name {
		if r == 0 || r < 0x20 || r == 0x7f {
			return "", BoundaryError("entry name contains invalid control characters")
		}
	}
	if isWin && strings.TrimRight(name, ". ") != name {
		return "", BoundaryError("entry name must not end with a dot or space on Windows")
	}
	if name == "." || name == ".." {
		return "", BoundaryError("entry name is invalid")
	}
	if strings.ContainsAny(name, `/\`) {
		return "", BoundaryError("entry name must not contain path separators")
	}
	if isWin {
		if strings.ContainsRune(name, ':') {
			return "", BoundaryError("entry name must not contain a colon on Windows")
		}
		if IsWindowsReservedName(name) {
			return "", BoundaryError("entry name uses a reserved Windows device name")
		}
	}
	return name, nil
}

// ValidateUTF8Text rejects oversized or binary/non-UTF-8 text payloads.
func ValidateUTF8Text(path string, data []byte) error {
	if len(data) > proto.MachineFileEditMaxBytes {
		return TooLargeError(fmt.Sprintf("text exceeds maximum editable size (%d bytes)", proto.MachineFileEditMaxBytes))
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return BinaryError("content must be valid UTF-8 text without NUL bytes")
	}
	if bin, _ := IsBinaryPreviewContent(path, data, false, false); bin {
		return BinaryError("binary content is not allowed for text editing")
	}
	return nil
}

// DataSecretAncestor reports whether rel (a folded path relative to a Persona data directory)
// is the data directory itself or an ancestor of a protected data secret/directory (such as
// "managers", "managers/<id>", or "extensions" above "extensions/data").
func DataSecretAncestor(rel string) bool {
	if rel == "" {
		return true
	}
	parts := strings.Split(rel, "/")
	if parts[0] == "managers" {
		if len(parts) <= 2 {
			return true
		}
		parts = parts[2:]
	}
	return slices.ContainsFunc(identity.DataSecretDirs, func(dir string) bool {
		d := strings.Split(dir, "/")
		return len(parts) < len(d) && slices.Equal(parts, d[:len(parts)])
	})
}
