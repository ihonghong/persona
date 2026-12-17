package main

import (
	"bytes"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"
)

// The Windows tray is only built on Windows (tray_windows.go), but its process control is trayControl in the
// platform-neutral tray.go. These tests run on Linux with a fake control and prove the quit/remove/recovery assembly
// always reaches the tray and never hangs or panics when the tray is absent or its data cannot be removed at once —
// the same "no embedded browser / no tray process" degradation the linktray catalog guards on Windows.
func TestTrayLifecycleAlwaysReachesControl(t *testing.T) {
	var quitDir string
	quitCalls := 0
	e := &env{stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}, sleep: func(time.Duration) {}}
	e.tray = trayControl{
		quit: func(dir string, _ time.Duration) bool {
			quitCalls++
			quitDir = dir
			return true
		},
		running:    func(string) bool { return false },
		autostart:  func() bool { return false },
		removeData: func() error { return nil },
	}

	stopTray(e)
	if quitCalls != 1 || quitDir != e.personaDir() {
		t.Fatalf("stopTray quit calls=%d dir=%q, want one quit for %q", quitCalls, quitDir, e.personaDir())
	}

	// A tray that will not quit is reported, not swallowed or panicked.
	e.tray.quit = func(string, time.Duration) bool { return false }
	var out bytes.Buffer
	e.stdout, e.stderr = &out, &out
	stopTray(e)
	if strings.TrimSpace(out.String()) == "" {
		t.Fatal("a failed quit should say so")
	}
}

func TestRemoveTrayStopsDisablesAndCleans(t *testing.T) {
	var calls []string
	e := &env{stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}, sleep: func(time.Duration) {}}
	e.tray = trayControl{
		setAutostart:    func(string, bool) error { calls = append(calls, "autostart-off"); return nil },
		unregisterLinks: func() { calls = append(calls, "unlinks") },
		quit:            func(string, time.Duration) bool { calls = append(calls, "quit"); return true },
		removeData:      func() error { calls = append(calls, "data"); return nil },
	}
	removeTray(e)
	joined := strings.Join(calls, ",")
	for _, want := range []string{"quit", "autostart-off", "unlinks", "data"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("removeTray calls %v, missing %s", calls, want)
		}
	}
}

// WebView2 processes can hold the profile for a moment: removeData is retried without sleeping for real in tests.
func TestRemoveTrayRetriesDataWithoutHanging(t *testing.T) {
	attempts := 0
	e := &env{stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}, sleep: func(time.Duration) {}}
	e.tray = trayControl{
		setAutostart:    func(string, bool) error { return nil },
		unregisterLinks: func() {},
		quit:            func(string, time.Duration) bool { return true },
		removeData: func() error {
			attempts++
			return errors.New("in use")
		},
	}
	done := make(chan struct{})
	go func() { removeTray(e); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("removeTray retried forever")
	}
	if attempts != 10 {
		t.Fatalf("removeData attempts = %d, want 10", attempts)
	}
}

func TestTrayStatusReflectsControl(t *testing.T) {
	e := &env{}
	e.tray = trayControl{
		running:   func(string) bool { return true },
		autostart: func() bool { return true },
	}
	st := trayStatus(e)
	if st == nil || !st.Running || !st.Autostart {
		t.Fatalf("trayStatus = %+v", st)
	}
}

// On non-Windows builds systemTray is the inert control: every call is safe and reports the tray as absent, so the
// CLI paths that share tray.go cannot crash on Linux/macOS where there is no Windows tray.
func TestNonWindowsTrayControlIsInert(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the real Windows trayControl is active; the inert control is tray_other.go")
	}
	c := systemTray()
	if c.running("x") || c.autostart() {
		t.Fatal("the non-Windows tray must report absent")
	}
	if !c.quit("x", time.Millisecond) {
		t.Fatal("quit on a non-Windows tray must be a no-op success")
	}
	if err := c.setAutostart("x", true); err == nil {
		t.Fatal("setAutostart on a non-Windows tray must report unsupported")
	}
	if err := c.removeData(); err != nil {
		t.Fatalf("removeData on a non-Windows tray must be safe: %v", err)
	}
	c.unregisterLinks() // must not panic
}
