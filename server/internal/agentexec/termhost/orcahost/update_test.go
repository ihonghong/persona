package orcahost

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

// The read asks Orca and the process table again each time: the listing's cached look, its kept worktree.ps snapshot
// and its last process scan are not evidence.
func TestOrcaUpdateReadIsFresh(t *testing.T) {
	o, h, procs := plainHost(t)

	o.SetWorktrees(orcarttest.Worktree("repo::"+orcaCwd, orcaCwd, "refs/heads/feature-x"))
	if _, err := h.Snapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	o.Reset()
	scans := procs.scans
	for range 2 {
		if _, err := h.SnapshotForUpdate(context.Background()); err != nil {
			t.Fatal(err)
		}
		if procs.maxAge != 0 {
			t.Fatalf("update allowed a cached process scan up to %s old", procs.maxAge)
		}
	}
	if o.Count("terminal.list") != 2 || o.Count("worktree.ps") != 2 || procs.scans != scans+2 {
		t.Fatalf("cached reads: terminal.list %d, worktree.ps %d, scans %d", o.Count("terminal.list"), o.Count("worktree.ps"), procs.scans-scans)
	}
	for _, p := range o.Params("worktree.ps") {
		if p["afterSnapshotId"] != nil {
			t.Fatalf("worktree.ps inside the listing's snapshot series: %v", p)
		}
	}
	for _, p := range o.Params("terminal.list") {
		if p["includeVisualLayouts"] != true {
			t.Fatalf("terminal.list without its layouts: %v", p)
		}
	}
	if tr := o.Trace("terminal.agentStatus"); len(tr) != 0 {
		t.Fatalf("display status asked: %v", tr)
	}
}
