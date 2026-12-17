//go:build linux

package managedworkspace

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

type fakeProcDirEntry struct{ name string }

func (e fakeProcDirEntry) Name() string               { return e.name }
func (e fakeProcDirEntry) IsDir() bool                { return true }
func (e fakeProcDirEntry) Type() fs.FileMode          { return fs.ModeDir }
func (e fakeProcDirEntry) Info() (fs.FileInfo, error) { return nil, errors.New("unused") }

type fakeProcEntry struct {
	cwd       string
	cwdErr    error
	status    string
	statusErr error
	cwdUID    uint32
	cwdUIDErr error
}

func makeFakeProcFS(t *testing.T, entries map[string]fakeProcEntry) procScanFS {
	t.Helper()
	var dirEntries []os.DirEntry
	names := make([]string, 0, len(entries))
	for name := range entries {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		dirEntries = append(dirEntries, fakeProcDirEntry{name: name})
	}
	return procScanFS{
		readDir: func(string) ([]os.DirEntry, error) {
			return dirEntries, nil
		},
		readlink: func(path string) (string, error) {
			pid := filepath.Base(filepath.Dir(path))
			e, ok := entries[pid]
			if !ok {
				return "", os.ErrNotExist
			}
			if e.cwdErr != nil {
				return "", e.cwdErr
			}
			return e.cwd, nil
		},
		readFile: func(path string) ([]byte, error) {
			pid := filepath.Base(filepath.Dir(path))
			e, ok := entries[pid]
			if !ok {
				return nil, os.ErrNotExist
			}
			if e.statusErr != nil {
				return nil, e.statusErr
			}
			return []byte(e.status), nil
		},
		cwdUID: func(path string) (uint32, error) {
			pid := filepath.Base(filepath.Dir(path))
			e, ok := entries[pid]
			if !ok {
				return 0, os.ErrNotExist
			}
			if e.cwdUIDErr != nil {
				return 0, e.cwdUIDErr
			}
			return e.cwdUID, nil
		},
	}
}

func TestScanProcCwdsSkipsNonDumpableAndSetuidSameUserProcesses(t *testing.T) {
	permErr := func(pid string) error {
		return &os.PathError{Op: "readlink", Path: "/proc/" + pid + "/cwd", Err: os.ErrPermission}
	}
	f := makeFakeProcFS(t, map[string]fakeProcEntry{
		"self": {cwd: "/ignored"},
		"100":  {cwd: "/self/cwd"},
		"101":  {cwd: "/work/active"},
		"102": {
			cwdErr: permErr("102"),
			status: "Name:\tinit\nUid:\t0\t0\t0\t0\n",
			cwdUID: 0,
		},
		"103": {
			cwdErr: permErr("103"),
			status: "Name:\tsystemd\nUid:\t1000\t1000\t1000\t1000\n",
			cwdUID: 0,
		},
		"104": {
			cwdErr: permErr("104"),
			status: "Name:\tssh-agent\nUid:\t1000\t1000\t1000\t1000\n",
			cwdUID: 0,
		},
		"105": {
			cwdErr: permErr("105"),
			status: "Name:\t(sd-pam)\nUid:\t1000\t1000\t1000\t1000\n",
			cwdUID: 0,
		},
		"106": {
			cwdErr: permErr("106"),
			status: "Name:\tsudo\nUid:\t1000\t0\t0\t0\n",
			cwdUID: 0,
		},
		"107": {
			cwdErr: os.ErrNotExist,
		},
		"108": {
			cwdErr:    permErr("108"),
			statusErr: os.ErrNotExist,
		},
		"109": {
			cwdErr:    permErr("109"),
			status:    "Name:\tshortlived\nUid:\t1000\t1000\t1000\t1000\n",
			cwdUIDErr: os.ErrNotExist,
		},
	})

	cwds, err := scanProcCwds("/proc", 100, 1000, f)
	if err != nil {
		t.Fatalf("scanProcCwds returned unexpected error: %v", err)
	}
	want := []string{"/work/active"}
	if !slices.Equal(cwds, want) {
		t.Fatalf("cwds = %v, want %v", cwds, want)
	}
}

func TestScanProcCwdsSkipsSameUserElevatedCapsProcess(t *testing.T) {
	fs := makeFakeProcFS(t, map[string]fakeProcEntry{
		"101": {cwd: "/tmp/work"},
		"2822": {
			cwdErr: os.ErrPermission,
			status: "Name:\tsystemd\nUid:\t1000\t1000\t1000\t1000\nCapPrm:\t0000000800000000\nCapEff:\t0000000800000000\n",
			cwdUID: 1000,
		},
	})
	cwds, err := scanProcCwds("/proc", 1, 1000, fs)
	if err != nil {
		t.Fatalf("unexpected error for elevated-caps same-UID process: %v", err)
	}
	if !slices.Equal(cwds, []string{"/tmp/work"}) {
		t.Fatalf("cwds = %v, want [/tmp/work]", cwds)
	}
}

func TestScanProcCwdsFailsClosedWhenDumpableSameUserCwdDenied(t *testing.T) {
	permErr := func(pid string) error {
		return &os.PathError{Op: "readlink", Path: "/proc/" + pid + "/cwd", Err: os.ErrPermission}
	}

	t.Run("same-uid dumpable process blocked by LSM", func(t *testing.T) {
		f := makeFakeProcFS(t, map[string]fakeProcEntry{
			"202": {
				cwdErr: permErr("202"),
				status: "Name:\tbash\nUid:\t1000\t1000\t1000\t1000\n",
				cwdUID: 1000,
			},
		})
		_, err := scanProcCwds("/proc", 100, 1000, f)
		if err == nil {
			t.Fatal("expected error for dumpable same-UID EACCES")
		}
		if !errors.Is(err, os.ErrPermission) {
			t.Fatalf("expected permission error, got %v", err)
		}
		if !strings.Contains(err.Error(), "202") || !strings.Contains(err.Error(), "bash") {
			t.Fatalf("expected error to name PID and process name, got %q", err.Error())
		}
	})

	t.Run("root caller fails closed on root EACCES", func(t *testing.T) {
		f := makeFakeProcFS(t, map[string]fakeProcEntry{
			"203": {
				cwdErr: permErr("203"),
				status: "Name:\tsshd\nUid:\t0\t0\t0\t0\n",
				cwdUID: 0,
			},
		})
		_, err := scanProcCwds("/proc", 100, 0, f)
		if err == nil {
			t.Fatal("expected error for root caller hitting root EACCES")
		}
		if !strings.Contains(err.Error(), "203") || !strings.Contains(err.Error(), "sshd") {
			t.Fatalf("expected error to name PID and process name, got %q", err.Error())
		}
	})

	t.Run("malformed status fails closed", func(t *testing.T) {
		f := makeFakeProcFS(t, map[string]fakeProcEntry{
			"204": {
				cwdErr: permErr("204"),
				status: "Name:\todd\n",
				cwdUID: 0,
			},
		})
		if _, err := scanProcCwds("/proc", 100, 1000, f); err == nil {
			t.Fatal("expected error when status lacks Uid line")
		}
	})

	t.Run("lstat failure fails closed", func(t *testing.T) {
		f := makeFakeProcFS(t, map[string]fakeProcEntry{
			"205": {
				cwdErr:    permErr("205"),
				status:    "Name:\tworker\nUid:\t1000\t1000\t1000\t1000\n",
				cwdUIDErr: errors.New("stat failed"),
			},
		})
		if _, err := scanProcCwds("/proc", 100, 1000, f); err == nil {
			t.Fatal("expected error when lstat fails")
		}
	})

	t.Run("non-permission readlink error fails closed", func(t *testing.T) {
		f := makeFakeProcFS(t, map[string]fakeProcEntry{
			"206": {
				cwdErr: errors.New("i/o error"),
			},
		})
		if _, err := scanProcCwds("/proc", 100, 1000, f); err == nil {
			t.Fatal("expected error on non-permission readlink error")
		}
	})
}

func TestProcCwdsChildHelper(t *testing.T) {
	mode := os.Getenv("PERSONA_TEST_PROC_CWDS_CHILD")
	if mode == "" {
		return
	}
	if mode == "nondumpable" {
		if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
			fmt.Fprintf(os.Stderr, "prctl(PR_SET_DUMPABLE, 0): %v\n", err)
			os.Exit(2)
		}
	}
	fmt.Println("ready")
	_, _ = io.Copy(io.Discard, os.Stdin)
	os.Exit(0)
}

func startProcCwdsHelper(t *testing.T, mode, dir string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestProcCwdsChildHelper$")
	cmd.Env = append(os.Environ(), "PERSONA_TEST_PROC_CWDS_CHILD="+mode)
	if dir != "" {
		cmd.Dir = dir
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "ready" {
		t.Fatalf("helper %s did not signal ready: line=%q err=%v", mode, line, err)
	}
	return cmd
}

func TestProcCwdsLiveHandlesNonDumpableChildWhileDetectingBusyChild(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("non-dumpable /proc/<pid>/cwd is only hidden from non-root users")
	}
	busyDir := t.TempDir()
	resolvedBusy, err := filepath.EvalSymlinks(busyDir)
	if err != nil {
		resolvedBusy = busyDir
	}

	nonDumpable := startProcCwdsHelper(t, "nondumpable", "")
	busyChild := startProcCwdsHelper(t, "dumpable", resolvedBusy)

	// Confirm the kernel genuinely denies readlink on our non-dumpable same-UID child.
	nonDumpableCwd := filepath.Join("/proc", strconv.Itoa(nonDumpable.Process.Pid), "cwd")
	if _, err := os.Readlink(nonDumpableCwd); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("expected EACCES reading non-dumpable child %s, got %v", nonDumpableCwd, err)
	}

	cwds, err := ProcCwds()
	if err != nil {
		t.Fatalf("ProcCwds failed with non-dumpable same-UID child pid=%d: %v", nonDumpable.Process.Pid, err)
	}
	if !slices.Contains(cwds, resolvedBusy) {
		t.Fatalf("ProcCwds missed busy child pid=%d dir %q (saw %d cwds)", busyChild.Process.Pid, resolvedBusy, len(cwds))
	}
}
