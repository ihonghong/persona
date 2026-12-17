package osproc

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows"
)

var powerShellVersions sync.Map

var windowsPowerShellHost = powerShellHost{
	getenv:   os.Getenv,
	lookPath: exec.LookPath,
	stat:     os.Stat,
	reparse:  readReparseData,
	verify:   verifyPowerShellVersion,
}

// PowerShell resolves one validated PowerShell 7 installation. The caller owns
// its configuration source; this low-level package never imports the node.
// An explicit invalid environment or configured candidate is an error.
func PowerShell(configured string) (string, error) { return windowsPowerShellHost.resolve(configured) }

// CheckPowerShell returns an absolute pwsh path only after checking its version.
// The Microsoft Store's pwsh.exe alias gives the executable it leads to.
func CheckPowerShell(path string) (string, error) { return windowsPowerShellHost.check(path) }

// verifyPowerShellVersion runs the executable once per file it has not seen: the key is the real file, never an alias,
// so a Store update (a new directory) is checked again. This short, fixed probe is the resolver's bootstrap, not a CLI
// launch.
func verifyPowerShellVersion(path string, st fs.FileInfo) error {
	key := fmt.Sprintf("%s:%d:%d", strings.ToLower(path), st.Size(), st.ModTime().UnixNano())
	if _, ok := powerShellVersions.Load(key); ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", "if ($PSVersionTable.PSVersion.Major -lt 7) { exit 1 }")
	if err := cmd.Run(); err != nil {
		return err
	}
	powerShellVersions.Store(key, true)
	return nil
}

// readReparseData reads the reparse data of path itself. Opening an execution alias without
// FILE_FLAG_OPEN_REPARSE_POINT fails with ERROR_CANT_ACCESS_FILE; reading the data needs no access right.
func readReparseData(path string) ([]byte, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(name, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, fmt.Errorf("open reparse point: %w", err)
	}
	defer windows.CloseHandle(h)
	data := make([]byte, windows.MAXIMUM_REPARSE_DATA_BUFFER_SIZE)
	var n uint32
	if err := windows.DeviceIoControl(h, windows.FSCTL_GET_REPARSE_POINT, nil, 0, &data[0], uint32(len(data)), &n, nil); err != nil {
		return nil, fmt.Errorf("read reparse point: %w", err)
	}
	return data[:n], nil
}

// PowerShellEnvironment pins descendants to the installation selected by their
// parent. It returns a copy and preserves every unrelated environment value.
func PowerShellEnvironment(path string, env []string) []string {
	if env == nil {
		env = os.Environ()
	}
	out := make([]string, 0, len(env)+2)
	search := ""
	for _, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		switch {
		case strings.EqualFold(name, "PERSONA_PWSH"):
		case strings.EqualFold(name, "PATH"):
			search = value
		default:
			out = append(out, entry)
		}
	}
	dir := filepath.Dir(path)
	if first, _, _ := strings.Cut(search, string(os.PathListSeparator)); !strings.EqualFold(filepath.Clean(first), filepath.Clean(dir)) {
		if search == "" {
			search = dir
		} else {
			search = dir + string(os.PathListSeparator) + search
		}
	}
	return append(out, "PERSONA_PWSH="+path, "PATH="+search)
}
