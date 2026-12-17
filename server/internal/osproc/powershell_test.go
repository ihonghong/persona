package osproc

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

const (
	storeFamily = "Microsoft.PowerShell_8wekyb3d8bbwe"
	storeApp    = storeFamily + "!App"
	storeTarget = `C:\Program Files\WindowsApps\Microsoft.PowerShell_7.7.1.0_x64__8wekyb3d8bbwe\pwsh.exe`
)

// reparseData is a REPARSE_DATA_BUFFER as FSCTL_GET_REPARSE_POINT returns it for an app execution alias.
func reparseData(tag, version uint32, fields ...string) []byte {
	body := binary.LittleEndian.AppendUint32(nil, version)
	for _, field := range fields {
		for _, unit := range utf16.Encode([]rune(field + "\x00")) {
			body = binary.LittleEndian.AppendUint16(body, unit)
		}
	}
	out := binary.LittleEndian.AppendUint32(nil, tag)
	out = binary.LittleEndian.AppendUint16(out, uint16(len(body)))
	out = binary.LittleEndian.AppendUint16(out, 0)
	return append(out, body...)
}

func storeAlias(family, target string) []byte {
	return reparseData(reparseTagAppExecLink, appExecLinkVersion, family, family+"!App", target, "0")
}

func TestStorePowerShellTarget(t *testing.T) {
	const dir = `C:\Program Files\WindowsApps\`
	good := storeAlias(storeFamily, storeTarget)
	withPadding := append(slices.Clone(good), 0, 0, 0, 0)
	for _, tc := range []struct {
		name string
		data []byte
		want string
	}{
		{"stable", good, storeTarget},
		{"bytes past the declared length", withPadding, storeTarget},
		{"preview", storeAlias("Microsoft.PowerShellPreview_8wekyb3d8bbwe", dir+`Microsoft.PowerShellPreview_7.8.0.1_arm64__8wekyb3d8bbwe\pwsh.exe`), dir + `Microsoft.PowerShellPreview_7.8.0.1_arm64__8wekyb3d8bbwe\pwsh.exe`},
		{"LTS", storeAlias("Microsoft.PowerShell-LTS_8wekyb3d8bbwe", dir+`Microsoft.PowerShell-LTS_7.6.2.0_x64__8wekyb3d8bbwe\pwsh.exe`), dir + `Microsoft.PowerShell-LTS_7.6.2.0_x64__8wekyb3d8bbwe\pwsh.exe`},
		{"apps kept on another drive", storeAlias(storeFamily, `D:\WindowsApps\Microsoft.PowerShell_7.7.1.0_x64__8wekyb3d8bbwe\PWSH.EXE`), `D:\WindowsApps\Microsoft.PowerShell_7.7.1.0_x64__8wekyb3d8bbwe\PWSH.EXE`},

		{"symlink tag", reparseData(0xA000000C, appExecLinkVersion, storeFamily, storeApp, storeTarget, "0"), ""},
		{"unknown version", reparseData(reparseTagAppExecLink, 4, storeFamily, storeApp, storeTarget, "0"), ""},
		{"no target", reparseData(reparseTagAppExecLink, appExecLinkVersion, storeFamily, storeApp), ""},
		{"another package", storeAlias("Python.Python_8wekyb3d8bbwe", dir+`Python.Python_3.14.0.0_x64__8wekyb3d8bbwe\pwsh.exe`), ""},
		{"PowerShell from another publisher", storeAlias("Microsoft.PowerShell_abcdefghjkmnp", dir+`Microsoft.PowerShell_7.7.1.0_x64__abcdefghjkmnp\pwsh.exe`), ""},
		{"a longer package name", storeAlias("Microsoft.PowerShellTools_8wekyb3d8bbwe", dir+`Microsoft.PowerShellTools_1.0.0.0_x64__8wekyb3d8bbwe\pwsh.exe`), ""},
		{"target is not pwsh.exe", storeAlias(storeFamily, dir+`Microsoft.PowerShell_7.7.1.0_x64__8wekyb3d8bbwe\cmd.exe`), ""},
		{"target in another package", storeAlias(storeFamily, dir+`Example.App_1.0.0.0_x64__8wekyb3d8bbwe\pwsh.exe`), ""},
		{"target outside a package", storeAlias(storeFamily, `C:\tools\pwsh.exe`), ""},
		{"target climbs out", storeAlias(storeFamily, dir+`..\Microsoft.PowerShell_7.7.1.0_x64__8wekyb3d8bbwe\pwsh.exe`), ""},
		{"relative target", storeAlias(storeFamily, `Microsoft.PowerShell_7.7.1.0_x64__8wekyb3d8bbwe\pwsh.exe`), ""},
		{"network target", storeAlias(storeFamily, `\\server\share\Microsoft.PowerShell_7.7.1.0_x64__8wekyb3d8bbwe\pwsh.exe`), ""},
		{"empty target", storeAlias(storeFamily, ""), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := storePowerShellTarget(tc.data)
			if got != tc.want || (err == nil) != (tc.want != "") {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

// Data cut short anywhere before the target's end is refused, whether the declared length still names the missing bytes
// or was cut with them.
func TestStorePowerShellTargetTruncated(t *testing.T) {
	whole := reparseData(reparseTagAppExecLink, appExecLinkVersion, storeFamily, storeApp, storeTarget)
	for n := range whole {
		cut := slices.Clone(whole[:n])
		if got, err := storePowerShellTarget(cut); err == nil {
			t.Fatalf("%d of %d bytes gave %q", n, len(whole), got)
		}
		if n < 8 {
			continue
		}
		binary.LittleEndian.PutUint16(cut[4:], uint16(n-8))
		if got, err := storePowerShellTarget(cut); err == nil {
			t.Fatalf("a length of %d, cut from %d, gave %q", n-8, len(whole)-8, got)
		}
	}
}

type fakeFile struct {
	fs.FileInfo
	mode fs.FileMode
}

func (f fakeFile) Mode() fs.FileMode  { return f.mode }
func (f fakeFile) Size() int64        { return 1 }
func (f fakeFile) ModTime() time.Time { return time.Time{} }

// fakeWindows is a computer with the given files: "" is a working PowerShell 7, an error is one whose version check
// fails with it, and bytes are a reparse point with that data.
type fakeWindows struct {
	env     map[string]string
	onPath  string
	files   map[string]any
	checked []string
}

func (f *fakeWindows) host() powerShellHost {
	stat := func(path string) (fs.FileInfo, error) {
		switch f.files[path].(type) {
		case nil:
			return nil, fs.ErrNotExist
		case []byte:
			return fakeFile{mode: fs.ModeIrregular | 0o666}, nil
		}
		return fakeFile{mode: 0o666}, nil
	}
	return powerShellHost{
		getenv: func(name string) string { return f.env[name] },
		lookPath: func(name string) (string, error) {
			if name == "pwsh.exe" {
				name = f.onPath
			}
			_, err := stat(name)
			return name, err
		},
		stat: stat,
		reparse: func(path string) ([]byte, error) {
			data, ok := f.files[path].([]byte)
			if !ok {
				return nil, fmt.Errorf("%s is not a reparse point", path)
			}
			return data, nil
		},
		verify: func(path string, _ fs.FileInfo) error {
			f.checked = append(f.checked, path)
			err, _ := f.files[path].(error)
			return err
		},
	}
}

func TestPowerShellAutomaticChoice(t *testing.T) {
	root, err := filepath.Abs(string(filepath.Separator))
	if err != nil {
		t.Fatal(err)
	}
	var (
		alias     = filepath.Join(root, "local", "Microsoft", "WindowsApps", "pwsh.exe")
		other     = filepath.Join(root, "tools", "pwsh.exe")
		native    = filepath.Join(root, "programs", "PowerShell", "7", "pwsh.exe")
		wow64     = filepath.Join(root, "programs32", "PowerShell", "7", "pwsh.exe")
		perUser   = filepath.Join(root, "local", "Microsoft", "PowerShell", "7", "pwsh.exe")
		storeLink = storeAlias(storeFamily, storeTarget)
		foreign   = storeAlias("Example.App_8wekyb3d8bbwe", storeTarget)
		tooOld    = errors.New("exit status 1")
		broken    = errors.New("exit status 2")
	)
	env := map[string]string{"ProgramW6432": filepath.Join(root, "programs"), "ProgramFiles": filepath.Join(root, "programs32"), "LOCALAPPDATA": filepath.Join(root, "local")}
	for _, tc := range []struct {
		name    string
		onPath  string
		files   map[string]any
		want    string
		checked []string
		failure string
	}{
		{"the Store alias gives the packaged executable", alias, map[string]any{alias: storeLink, storeTarget: ""}, storeTarget, []string{storeTarget}, ""},
		{"the first on PATH wins", other, map[string]any{other: "", native: ""}, other, []string{other}, ""},
		{"another app's alias is passed over", alias, map[string]any{alias: foreign, storeTarget: "", native: ""}, native, []string{native}, ""},
		{"an alias whose package is gone is passed over", alias, map[string]any{alias: storeLink, perUser: ""}, perUser, []string{perUser}, ""},
		{"an alias to an alias is passed over", alias, map[string]any{alias: storeLink, storeTarget: storeLink, native: ""}, native, []string{native}, ""},
		{"an old version on PATH is passed over", other, map[string]any{other: tooOld, native: ""}, native, []string{other, native}, ""},
		{"directories are tried in order", "", map[string]any{native: tooOld, wow64: "", perUser: ""}, wow64, []string{native, wow64}, ""},
		{"one installation is checked once", native, map[string]any{native: tooOld, perUser: ""}, perUser, []string{native, perUser}, ""},
		{"the first failure is reported", other, map[string]any{other: tooOld, native: broken}, "", []string{other, native}, "verification failed: exit status 1"},
		{"a refused alias is the first failure", alias, map[string]any{alias: foreign, native: broken}, "", []string{native}, "Example.App_8wekyb3d8bbwe"},
		{"none installed", "", nil, "", nil, "install it or set PERSONA_PWSH"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeWindows{env: env, onPath: tc.onPath, files: tc.files}
			got, err := f.host().resolve("")
			if got != tc.want || (err == nil) != (tc.want != "") {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
			if !slices.Equal(f.checked, tc.checked) {
				t.Fatalf("checked %q, want %q", f.checked, tc.checked)
			}
			if err != nil && (!strings.Contains(err.Error(), tc.failure) || !strings.Contains(err.Error(), "install it or set PERSONA_PWSH")) {
				t.Fatalf("error %q does not say %q", err, tc.failure)
			}
		})
	}
}

// A path the user named is the only one tried, whatever else is installed. Naming the Store alias is valid, and follows
// the package through an update.
func TestPowerShellNamedPathNeverFallsBack(t *testing.T) {
	root, err := filepath.Abs(string(filepath.Separator))
	if err != nil {
		t.Fatal(err)
	}
	named := filepath.Join(root, "named", "pwsh.exe")
	native := filepath.Join(root, "programs", "PowerShell", "7", "pwsh.exe")
	const updated = `C:\Program Files\WindowsApps\Microsoft.PowerShell_7.7.2.0_x64__8wekyb3d8bbwe\pwsh.exe`
	for _, source := range []string{"PERSONA_PWSH", "configured"} {
		resolve := func(path string, file any) (string, error) {
			f := &fakeWindows{env: map[string]string{"ProgramW6432": filepath.Join(root, "programs")}, onPath: native, files: map[string]any{native: "", storeTarget: "", updated: ""}}
			if file != nil {
				f.files[path] = file
			}
			configured := path
			if source == "PERSONA_PWSH" {
				f.env["PERSONA_PWSH"], configured = path, native
			}
			return f.host().resolve(configured)
		}
		for name, bad := range map[string]struct {
			path string
			file any
		}{
			"missing":             {named, nil},
			"not PowerShell 7":    {named, errors.New("exit status 1")},
			"another app's alias": {named, storeAlias("Example.App_8wekyb3d8bbwe", storeTarget)},
			"another link":        {named, reparseData(0xA0000003, appExecLinkVersion, storeFamily, storeApp, storeTarget, "0")},
			"another program":     {filepath.Join(root, "named", "powershell.exe"), ""},
		} {
			if got, err := resolve(bad.path, bad.file); err == nil || got != "" {
				t.Errorf("%s, %s: got %q, %v", source, name, got, err)
			}
		}
		for _, target := range []string{storeTarget, updated} {
			if got, err := resolve(named, storeAlias(storeFamily, target)); err != nil || got != target {
				t.Errorf("%s names the Store alias: got %q, %v; want %q", source, got, err, target)
			}
		}
	}
}
