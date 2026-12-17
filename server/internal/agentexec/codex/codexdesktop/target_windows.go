package codexdesktop

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var getCodexPackageFamily = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetPackageFamilyName")

// Windows can keep old copies of the CLI around after an update. Match the
// running GUI's package to the registered codex:// handler before using its CLI.
func codexPackageFamily(pid uint32) string {
	if getCodexPackageFamily.Find() != nil {
		return ""
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	var buf [256]uint16
	n := uint32(len(buf))
	r, _, _ := getCodexPackageFamily.Call(uintptr(h), uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&buf[0])))
	if r != 0 {
		return ""
	}
	return windows.UTF16ToString(buf[:])
}

func codexQueuePackageMatches(handler, family string) bool {
	name, app, ok := strings.Cut(handler, "!")
	return ok && app != "" && strings.HasPrefix(strings.ToLower(name), "openai.codex_") && strings.EqualFold(name, family)
}

// BundledCLI accepts only the GUI in this session that owns the registered protocol.
func BundledCLI(handler string, pid uint32, exe string) string {
	var session, sid uint32
	if handler == "" || !strings.EqualFold(filepath.Base(exe), "ChatGPT.exe") || windows.ProcessIdToSessionId(uint32(os.Getpid()), &session) != nil || windows.ProcessIdToSessionId(pid, &sid) != nil || sid != session || !codexQueuePackageMatches(handler, codexPackageFamily(pid)) {
		return ""
	}
	cli := filepath.Join(filepath.Dir(exe), "resources", "codex.exe")
	if st, err := os.Stat(cli); err == nil && st.Mode().IsRegular() {
		return cli
	}
	return ""
}

// Up reports whether the named pipe exists, from the pipe namespace's listing: opening it (os.Stat does, through
// CreateFile) would take one of the App's free instances for a moment, or connect to it. Kept a few seconds, as the
// session list asks once per App thread every second.
func (p *PipeProbe) Up(name string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.name == name && time.Since(p.at) < codexPipeTTL {
		return p.up
	}
	path, err := windows.UTF16PtrFromString(name)
	up := false
	if err == nil {
		var d windows.Win32finddata
		if h, err := windows.FindFirstFile(path, &d); err == nil {
			windows.FindClose(h)
			up = true
		}
	}
	p.name, p.at, p.up = name, time.Now(), up
	return up
}

const codexPipeTTL = 2 * time.Second

// PipeProbe caches the last pipe lookup for one session list refresh.
type PipeProbe struct {
	mu   sync.Mutex
	name string
	at   time.Time
	up   bool
}
