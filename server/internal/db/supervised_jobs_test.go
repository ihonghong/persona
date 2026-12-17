package db

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/bgjobwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestSupervisedJobsEpochAndUniqueSource(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	now := time.Now().UTC()
	lease, err := d.AcquireManagerWriterLease(ctx, "writer", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	d.SetWriterLease(lease)
	j := bgjobwire.Job{ID: "first", SupervisorID: "alpha", Enabled: true, ProbeKind: "builtin", ProbeTarget: "kb_history", ProbeSpec: bgjobwire.ProbeSpec{Source: "demo"}, DedupKey: "builtin|kb_history||demo|", PollIntervalSec: 60, StepTimeoutSec: 900, MaxRestSec: 86400, EscalateAfterSec: 1800, NextPollAt: now, CreatedAt: now, UpdatedAt: now, ObservedState: "unknown", AlertState: "healthy"}
	if err = d.SaveSupervisedJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	if jobs, err := d.SupervisorJobs(ctx, "beta"); err != nil || len(jobs) != 0 {
		t.Fatal("cross-supervisor inventory", jobs, err)
	}
	if jobs, err := d.SupervisorJobs(ctx, "alpha"); err != nil || len(jobs) != 1 || jobs[0].ID != j.ID {
		t.Fatal("lost job", jobs, err)
	}
	other := j
	other.ID, other.SupervisorID = "second", "beta"
	if err = d.SaveSupervisedJob(ctx, other); err == nil {
		t.Fatal("duplicate source across supervisors")
	}
	jobs, err := d.DueSupervisedJobs(ctx, now.Add(time.Second), "demo")
	if err != nil || len(jobs) != 1 || jobs[0].Revision != 1 {
		t.Fatalf("%+v %v", jobs, err)
	}
	j = jobs[0]
	j.ObservedState = "completed"
	j.CompletedNotifiedAt = &now
	if err = d.SaveSupervisedJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	if err = d.SaveSupervisedJob(ctx, j); !errors.Is(err, ErrJobChanged) {
		t.Fatal(err)
	}
	if err = d.SaveSupervisedJob(ctx, other); err != nil {
		t.Fatal(err)
	}
	ext := other
	ext.ID, ext.ProbeKind, ext.ProbeTarget, ext.ProbeSpec, ext.DedupKey = "ext", "extension_rpc", "demo", bgjobwire.ProbeSpec{JobKey: "one"}, "extension_rpc|demo|one||"
	ext.NextPollAt = now.Add(time.Hour)
	if err = d.SaveSupervisedJob(ctx, ext); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"other", "demo"} {
		if err = d.WakeSupervisedJobs(ctx, bgjobwire.JobHint{ExtensionID: wireids.ExtensionID(id), JobKey: "one"}); err != nil {
			t.Fatal(err)
		}
		got, err := d.SupervisedJob(ctx, ext.ID)
		if err != nil || got.ObservedState != "unknown" || got.NextPollAt.After(time.Now().Add(time.Minute)) != (id == "other") {
			t.Fatal(got, err)
		}
	}
	if _, err = connectTestDB(t).TakeoverManagerWriterLease(ctx, "next", time.Minute); err != nil {
		t.Fatal(err)
	}
	if err = d.SaveSupervisedJob(ctx, other); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatal(err)
	}
}
