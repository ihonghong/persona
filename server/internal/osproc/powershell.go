package osproc

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf16"
)

// powerShellHost is what the PowerShell 7 resolver asks of the computer. Windows fills it in
// (powershell_windows.go); the decisions made from the answers stay here, where every platform's tests run them.
type powerShellHost struct {
	getenv   func(string) string
	lookPath func(string) (string, error)
	stat     func(string) (fs.FileInfo, error)
	// reparse reads the reparse data of the link at a path itself, never of what it leads to.
	reparse func(string) ([]byte, error)
	// verify runs the version check on a regular file.
	verify func(string, fs.FileInfo) error
}

// resolve picks the PowerShell 7 to use. A path the user named (PERSONA_PWSH, then configured) is the only candidate:
// when it is invalid, that is the answer. With none named, a candidate that does not work is passed over for the next,
// and the first one's failure is reported only when none works (#34259).
func (h powerShellHost) resolve(configured string) (string, error) {
	if path := h.getenv("PERSONA_PWSH"); path != "" {
		return h.check(path)
	}
	if configured != "" {
		return h.check(configured)
	}
	var first error
	candidates := h.candidates()
	for i, path := range candidates {
		if slices.ContainsFunc(candidates[:i], func(tried string) bool { return strings.EqualFold(tried, path) }) {
			continue
		}
		resolved, err := h.check(path)
		if err == nil {
			return resolved, nil
		}
		if first == nil {
			first = err
		}
	}
	const missing = "PowerShell 7 (pwsh.exe) is required on Windows; install it or set PERSONA_PWSH to its executable"
	if first != nil {
		return "", fmt.Errorf("%s: %w", missing, first)
	}
	return "", errors.New(missing)
}

// candidates are the installations to try when none is named: the first pwsh.exe on PATH, then the standard
// installation directories that hold one.
func (h powerShellHost) candidates() []string {
	var out []string
	if path, err := h.lookPath("pwsh.exe"); err == nil {
		out = append(out, path)
	}
	for _, base := range []string{h.getenv("ProgramW6432"), h.getenv("ProgramFiles"), filepath.Join(h.getenv("LOCALAPPDATA"), "Microsoft")} {
		if base == "" || !filepath.IsAbs(base) {
			continue
		}
		path := filepath.Join(base, "PowerShell", "7", "pwsh.exe")
		if _, err := h.stat(path); err == nil {
			out = append(out, path)
		}
	}
	return out
}

// check returns the absolute path of the PowerShell 7 at path once its version is verified. The Microsoft Store's
// execution alias is followed to the executable in the installed package, on every call: a Store update moves that
// executable to a new directory, and the alias is what keeps naming the current one.
func (h powerShellHost) check(path string) (string, error) {
	name := strings.ToLower(filepath.Base(path))
	if name != "pwsh.exe" && name != "pwsh" {
		return "", errors.New("PowerShell 7 must name pwsh.exe")
	}
	resolved, err := h.lookPath(path)
	if err != nil {
		return "", fmt.Errorf("PowerShell 7 executable is unavailable: %w", err)
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", err
	}
	st, err := h.stat(resolved)
	if err == nil && st.Mode()&fs.ModeIrregular != 0 {
		// Go reports a reparse point it does not follow, an execution alias among them, as an irregular file.
		data, rerr := h.reparse(resolved)
		if rerr != nil {
			return "", fmt.Errorf("PowerShell 7 executable is unavailable: %s: %w", resolved, rerr)
		}
		target, rerr := storePowerShellTarget(data)
		if rerr != nil {
			return "", fmt.Errorf("PowerShell 7 executable is unavailable: %s: %w", resolved, rerr)
		}
		resolved = target
		st, err = h.stat(resolved)
	}
	if err != nil || !st.Mode().IsRegular() {
		return "", fmt.Errorf("PowerShell 7 executable is unavailable: %s", resolved)
	}
	if err := h.verify(resolved, st); err != nil {
		return "", fmt.Errorf("PowerShell 7 verification failed: %w", err)
	}
	return resolved, nil
}

const (
	reparseTagAppExecLink = 0x8000001B // IO_REPARSE_TAG_APPEXECLINK, which golang.org/x/sys/windows does not name
	appExecLinkVersion    = 3

	// microsoftStorePublisher is the publisher id Windows derives from the certificate subject Microsoft signs
	// PowerShell's Store packages with. Windows puts it at the end of their package family and package full names.
	microsoftStorePublisher = "8wekyb3d8bbwe"
)

// storePowerShellPackages are the names PowerShell's own packaging gives its Store packages: stable, preview and LTS.
// Each publishes its alias as pwsh.exe. The preview counts because any other pwsh.exe on PATH may be a preview too:
// the version check asks for 7 or later, not for a stable release.
var storePowerShellPackages = []string{"Microsoft.PowerShell", "Microsoft.PowerShellPreview", "Microsoft.PowerShell-LTS"}

// storePowerShellTarget reads the reparse data of a Microsoft Store execution alias and returns the pwsh.exe it starts.
// Anything but an alias of one of PowerShell's own packages, leading to pwsh.exe in a directory of that same package,
// is an error: this is not a general way through reparse points.
//
// The data is a REPARSE_DATA_BUFFER (tag, length of the rest, reserved) around a version and NUL-terminated UTF-16
// strings: package family name, application id, target executable, application type.
func storePowerShellTarget(data []byte) (string, error) {
	const header = 8
	if len(data) < header {
		return "", errors.New("truncated reparse data")
	}
	if tag := binary.LittleEndian.Uint32(data); tag != reparseTagAppExecLink {
		return "", fmt.Errorf("reparse point 0x%08X is not an app execution alias", tag)
	}
	size := int(binary.LittleEndian.Uint16(data[4:]))
	if len(data) < header+size || size < 4 {
		return "", errors.New("truncated app execution alias")
	}
	data = data[header : header+size]
	if version := binary.LittleEndian.Uint32(data); version != appExecLinkVersion {
		return "", fmt.Errorf("app execution alias has unknown version %d", version)
	}
	units := make([]uint16, 0, len(data)/2)
	for data = data[4:]; len(data) >= 2; data = data[2:] {
		units = append(units, binary.LittleEndian.Uint16(data))
	}
	// Every string ends in NUL, so whatever follows the last one is not a string: three of them make four fields.
	fields := strings.Split(string(utf16.Decode(units)), "\x00")
	if len(fields) < 4 {
		return "", errors.New("truncated app execution alias")
	}
	family, target := fields[0], fields[2]
	i := slices.IndexFunc(storePowerShellPackages, func(name string) bool {
		return strings.EqualFold(family, name+"_"+microsoftStorePublisher)
	})
	if i < 0 {
		return "", fmt.Errorf("app execution alias belongs to package %q, not PowerShell", family)
	}
	if !inStorePackage(target, storePowerShellPackages[i]) {
		return "", fmt.Errorf("app execution alias leads to %q, not its package's pwsh.exe", target)
	}
	return target, nil
}

// inStorePackage says target is <drive>:\…\<package full name>\pwsh.exe for a version of the named package. A package
// full name is name_version_architecture_resource_publisher, and no part of it holds an underscore. The path is split
// by hand: it is a Windows path on whichever platform the tests run.
func inStorePackage(target, name string) bool {
	parts := strings.Split(target, `\`)
	n := len(parts)
	if n < 3 || len(parts[0]) != 2 || parts[0][1] != ':' || strings.Contains(target, "/") || !strings.EqualFold(parts[n-1], "pwsh.exe") {
		return false
	}
	if slices.ContainsFunc(parts, func(part string) bool { return part == "" || part == "." || part == ".." }) {
		return false
	}
	full := strings.Split(parts[n-2], "_")
	return len(full) == 5 && strings.EqualFold(full[0], name) && strings.EqualFold(full[4], microsoftStorePublisher)
}
