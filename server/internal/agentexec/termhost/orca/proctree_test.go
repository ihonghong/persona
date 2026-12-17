package orca

import (
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/hostproc"
)

func TestCloseProcessTreeRefusesOtherWork(t *testing.T) {
	procs := map[int]hostproc.Proc{
		1: hostproc.NewProc(0, "pts1", "zsh"),
		2: hostproc.NewProc(1, "pts1", "claude"),
	}
	if !CloseProcessTree(procs, 1, 2) || CloseProcessTree(procs, 1, 0) {
		t.Fatal("only the original shell and foreground task process may remain for task acceptance")
	}
	procs[3] = hostproc.NewProc(2, "", "background worker")
	if CloseProcessTree(procs, 1, 2) {
		t.Fatal("accepted a background child with no controlling terminal")
	}
	delete(procs, 2)
	delete(procs, 3)
	procs[4] = hostproc.NewProc(0, "pts1", "background job")
	if CloseProcessTree(procs, 1, 0) {
		t.Fatal("accepted an unrelated process sharing the terminal")
	}
}

func TestRootShellLoginChild(t *testing.T) {
	procs := map[int]hostproc.Proc{
		10: hostproc.NewProc(0, "tty1", "login"),
		11: hostproc.NewProc(10, "tty1", "zsh"),
	}
	if got := RootShell(procs, 10); got != 11 {
		t.Fatalf("RootShell = %d, want login's shell child 11", got)
	}
	procs[20] = hostproc.NewProc(0, "tty2", "zsh")
	if got := RootShell(procs, 20); got != 20 {
		t.Fatalf("RootShell of a shell root = %d, want 20", got)
	}
}
