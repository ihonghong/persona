//go:build darwin

package node

import (
	"context"
	"os"
	"os/exec"
	"testing"

	"golang.org/x/sys/unix"
)

// On this Mac: a child started with its own argv[0] is listed by that name, under this process,
// exactly as ps lists it; and the table agrees with ps for every process of this user that did not
// change between two listings. The pure cache/table cases move with the portscan package.
func TestSysctlProcsMatchesPs(t *testing.T) {
	cmd := &exec.Cmd{Path: "/bin/sleep", Args: []string{"/no/such/dir/claude", "60"}}
	if err := cmd.Start(); err != nil { // Start returns once the child has exec'd
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	child := cmd.Process.Pid

	before, err := sysctlProcs()
	if err != nil {
		t.Fatal(err)
	}
	ps, err := psProcs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	after, err := sysctlProcs()
	if err != nil {
		t.Fatal(err)
	}
	if p := before[child]; p.cmd != "claude" || p.ppid != os.Getpid() || p != ps[child] {
		t.Fatalf("child: sysctl %+v, ps %+v (want claude under %d)", p, ps[child], os.Getpid())
	}
	mine, err := unix.SysctlKinfoProcSlice("kern.proc.uid", os.Getuid())
	if err != nil {
		t.Fatal(err)
	}
	same, differ := 0, 0
	for i := range mine {
		pid := int(mine[i].Proc.P_pid)
		p, q := before[pid], ps[pid]
		if _, ok := ps[pid]; !ok || after[pid] != p {
			continue // started, exited or changed between the listings
		}
		if p == q {
			same++
			continue
		}
		differ++
		if differ <= 5 {
			t.Logf("pid %d: sysctl %+v, ps %+v", pid, p, q)
		}
	}
	// A process may rename itself after its name was kept (procNameSettle), so one may differ now and then.
	if same == 0 || differ > same/100 {
		t.Fatalf("%d processes agree with ps, %d differ", same, differ)
	}
}
