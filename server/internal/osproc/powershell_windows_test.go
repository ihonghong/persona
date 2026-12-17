package osproc

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestPowerShellPreferenceResolver(t *testing.T) {
	path, err := PowerShell("")
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(path) || !strings.EqualFold(filepath.Base(path), "pwsh.exe") {
		t.Fatal(path)
	}
	env := PowerShellEnvironment(path, []string{"Path=other", "KEEP=value", "PERSONA_PWSH=old"})
	if len(env) != 3 || env[0] != "KEEP=value" || env[1] != "PERSONA_PWSH="+path || !strings.HasPrefix(env[2], "PATH="+filepath.Dir(path)+";") {
		t.Fatal(env)
	}
	t.Setenv("PERSONA_PWSH", "powershell.exe")
	if _, err := PowerShell(path); err == nil {
		t.Fatal("invalid explicit selector fell back")
	}
	_ = os.PathListSeparator
}

// writeReparsePoint makes an execution alias the way Windows stores one, without installing a package.
func writeReparsePoint(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	var n uint32
	if err := windows.DeviceIoControl(h, windows.FSCTL_SET_REPARSE_POINT, &data[0], uint32(len(data)), nil, 0, &n, nil); err != nil {
		t.Skipf("this volume takes no reparse point: %v", err)
	}
}

func TestPowerShellReadsExecutionAlias(t *testing.T) {
	const missing = `C:\Program Files\WindowsApps\Microsoft.PowerShell_7.0.0.0_x64__8wekyb3d8bbwe\pwsh.exe`
	for name, tc := range map[string]struct {
		data []byte
		want string
	}{
		"PowerShell's package, no longer installed": {storeAlias(storeFamily, missing), missing},
		"another package": {storeAlias("Example.App_8wekyb3d8bbwe", storeTarget), "Example.App_8wekyb3d8bbwe"},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "pwsh.exe")
			writeReparsePoint(t, path, tc.data)
			if st, err := os.Stat(path); err != nil || st.Mode()&fs.ModeIrregular == 0 {
				t.Fatalf("an execution alias is not an irregular file: %v, %v", st, err)
			}
			if data, err := readReparseData(path); err != nil || !bytes.Equal(data, tc.data) {
				t.Fatalf("read %x, %v; want %x", data, err, tc.data)
			}
			if got, err := CheckPowerShell(path); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %q, %v; want an error naming %q", got, err, tc.want)
			}
		})
	}
}

// With PowerShell 7 installed from the Microsoft Store, its alias gives the packaged executable.
func TestPowerShellInstalledStoreAlias(t *testing.T) {
	alias := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WindowsApps", "pwsh.exe")
	if _, err := os.Lstat(alias); err != nil {
		t.Skipf("no Microsoft Store PowerShell 7: %v", err)
	}
	got, err := CheckPowerShell(alias)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(got); err != nil || !st.Mode().IsRegular() || strings.EqualFold(got, alias) {
		t.Fatalf("the alias gave %q: %v, %v", got, st, err)
	}
}
