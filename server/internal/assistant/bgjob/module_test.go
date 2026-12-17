package bgjob

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	w "github.com/nwverse/persona/server/internal/bgjobwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

type fixture struct {
	readErr                       error
	caller                        w.Caller
	j                             w.Job
	muted, standby, lost, private bool
	snapshots                     []w.JobSnapshot
	targets, kinds                []string
	wakes                         []w.Wake
	reads                         int
}

func (f *fixture) JobCaller(context.Context) w.Caller { return f.caller }
func (f *fixture) JobStore() Store                    { return f }
func (f *fixture) JobReady(context.Context) bool      { return !f.standby }
func (f *fixture) JobRoute(context.Context, string) (string, string, bool, bool) {
	return "main", "", f.private, !f.private
}
func (f *fixture) JobSignal(kind, to string, wake w.Wake) bool {
	f.targets = append(f.targets, to)
	f.kinds = append(f.kinds, kind)
	f.wakes = append(f.wakes, wake)
	return true
}
func (f *fixture) JobLink(context.Context, string, string) string { return "link" }
func (f *fixture) Logf(string, ...any)                            {}
func (f *fixture) JobSnapshots(context.Context) []w.JobSnapshot   { f.reads++; return f.snapshots }
func (f *fixture) JobWakes() <-chan string                        { return nil }
func (f *fixture) SupervisedJobsWritable(context.Context) error {
	if f.lost {
		return errors.New("lost")
	}
	return nil
}
func (f *fixture) DueSupervisedJobs(context.Context, time.Time, string) ([]w.Job, error) {
	return []w.Job{f.j}, nil
}
func (f *fixture) SupervisorJobs(_ context.Context, owner w.SupervisorID) ([]w.Job, error) {
	if owner != f.j.SupervisorID {
		return []w.Job{}, nil
	}
	return []w.Job{f.j}, nil
}
func (f *fixture) SupervisedJob(context.Context, w.JobID) (w.Job, error) { return f.j, f.readErr }
func (f *fixture) SaveSupervisedJob(_ context.Context, j w.Job) error {
	if f.j.Revision != j.Revision {
		return errors.New("conflict")
	}
	j.Revision++
	f.j = j
	return nil
}
func (f *fixture) Setting(_ context.Context, _ string, out any) (bool, error) {
	*out.(*bool) = f.muted
	return true, nil
}

func registered(t *testing.T) (Module, *fixture) {
	t.Helper()
	t.Setenv("PERSONA_BGJOB_OFF", "")
	f := &fixture{caller: w.Caller{Session: "lead", Leader: true, Trusted: true}}
	m := New(f, f)
	if _, err := m.call(t.Context(), "bgjob_register", json.RawMessage(`{"title":"Archive","probe_kind":"builtin","probe_target":"kb_history","probe_spec":{"source":"logs"}}`)); err != nil {
		t.Fatal(err)
	}
	return m, f
}
func TestSupervisedJobsTools(t *testing.T) {
	m, f := registered(t)
	ctx := t.Context()
	leader := f.caller
	for _, name := range []string{"bgjob_register", "bgjob_update", "bgjob_status", "bgjob_ack"} {
		for _, c := range []w.Caller{{Session: "ordinary", Trusted: true}, {Session: "background", Trusted: true}, {Session: "guest", Leader: true, Guest: true, Trusted: true}} {
			f.caller = c
			if _, err := m.call(ctx, name, nil); !errors.Is(err, errDenied) {
				t.Fatalf("%s allowed %v", name, c)
			}
		}
		if name != "bgjob_status" {
			for _, c := range []w.Caller{{Session: "lead", Leader: true, Trusted: true, Tainted: true}, {Session: "lead", Leader: true}} {
				f.caller = c
				if _, err := m.call(ctx, name, nil); !errors.Is(err, errDenied) {
					t.Fatal(name)
				}
			}
		}
	}
	f.caller = leader
	if _, err := m.call(ctx, "bgjob_register", json.RawMessage(`{"title":"Sync","probe_kind":"extension_rpc","probe_target":"demo","probe_spec":{"job_key":"one"}}`)); err == nil || !strings.Contains(err.Error(), "probe_unsupported") {
		t.Fatal(err)
	}
	ref := `{"job_id":"` + string(f.j.ID) + `"`
	call := func(name, tail string) {
		t.Helper()
		if _, err := m.call(ctx, "bgjob_"+name, json.RawMessage(ref+tail+"}")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.call(ctx, "bgjob_update", json.RawMessage(ref+`,"title":" \u0000 "}`)); !errors.Is(err, errInvalid) || f.j.Title != "Archive" {
		t.Fatal("accepted empty normalized title", err, f.j.Title)
	}
	if _, err := m.call(ctx, "bgjob_register", json.RawMessage(`{"title":"\u0000","probe_kind":"builtin","probe_target":"kb_history","probe_spec":{"source":"logs"}}`)); !errors.Is(err, errInvalid) {
		t.Fatal("registered empty normalized title", err)
	}
	call("status", "")
	if text, err := m.call(ctx, "bgjob_status", json.RawMessage("{}")); err != nil || !strings.Contains(text, string(f.j.ID)) {
		t.Fatal(text, err)
	}
	f.caller.Session = "other"
	if _, err := m.call(ctx, "bgjob_update", json.RawMessage(ref+`,"enabled":false}`)); err == nil {
		t.Fatal("cross-owner update")
	}
	if text, err := m.call(ctx, "bgjob_status", json.RawMessage("{}")); err != nil || text != "[]" {
		t.Fatal("cross-owner inventory", text, err)
	}
	f.caller = leader
	call("update", `,"shadow":true`)
	now := time.Now()
	f.snapshots = []w.JobSnapshot{{JobKey: "logs", State: w.StateWaitingConfirmation, ReasonCode: "plan_changed", Cursor: "a"}}
	m.round(ctx, "logs", now, false)
	if f.j.IncidentSeq != 1 || len(f.wakes) > 0 {
		t.Fatal("shadow did not just observe")
	}
	call("update", `,"shadow":false`)
	m.round(ctx, "logs", now, false)
	if len(f.wakes) != 1 || f.wakes[0].Reminder != 0 {
		t.Fatal(f.wakes)
	}
	call("ack", `,"incident_seq":1`)
	m.round(ctx, "", now.Add(time.Hour), false)
	if len(f.wakes) != 1 {
		t.Fatal("acknowledged episode notified")
	}
	// No authorization path may ask the owner to approve internal monitoring.
	for _, file := range []string{"tools.go", "module.go", "extensions.go", "digest.go"} {
		tree, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(tree, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				word := strings.ToLower(id.Name)
				if strings.HasPrefix(word, "ask") || strings.HasPrefix(word, "confirm") || word == "authorize" {
					t.Error(id.Name)
				}
			}
			return true
		})
	}
}

func TestSupervisedJobsIncidentDelivery(t *testing.T) {
	m, f := registered(t)
	now := time.Now()
	tick := func(mins int) { m.round(t.Context(), "", now.Add(time.Duration(mins)*time.Minute), false) }
	f.private = true
	f.snapshots = []w.JobSnapshot{{JobKey: "logs", State: w.StatePaused, ReasonCode: "stop_file", Cursor: "a", Summary: "private detail", ActionHint: "token=example"}}
	tick(0)
	key := f.j.IncidentKey
	f.snapshots[0].Cursor = "b"
	tick(29)
	if len(f.wakes) != 1 || f.j.IncidentKey != key || f.j.ActionHint != "[redacted]" {
		t.Fatal(f.j)
	}
	tick(30)
	if f.reads != 5 || len(f.wakes) != 3 || f.wakes[1].Reminder != 1 || f.targets[2] != "main" || f.kinds[2] != Escalated || f.wakes[2].ReasonCode != "" {
		t.Fatal(f.wakes, f.targets, f.reads)
	}
	e, valid, _ := DigestEntry(t.Context(), f, f.wakes[2], Escalated, "main", "")
	if !valid || e.Title == f.j.Title || e.Link != "" || strings.Contains(e.Detail, "private detail") {
		t.Fatal(e)
	}
	tick(149)
	if len(f.wakes) != 3 {
		t.Fatal(f.wakes)
	}
	tick(150)
	if len(f.wakes) != 4 || f.wakes[3].Reminder != 2 {
		t.Fatal(f.wakes)
	}
	f.snapshots[0].State = w.StateRunning
	tick(151)
	if f.j.IncidentKey != "" || f.j.EscalatedAt != nil || f.j.NotifyCount != 0 {
		t.Fatal("still escalating")
	}
	if _, ok, retry := DigestEntry(t.Context(), f, f.wakes[0], Alert, "lead", ""); ok || retry {
		t.Fatal("stale delivery")
	}
	stamp := now.Add(166 * time.Minute)
	f.snapshots[0].ProgressAt = &stamp
	tick(166)
	if f.j.AlertState != "stalled" {
		t.Fatal("heartbeat reset stall")
	}
	f.snapshots[0].Cursor = "c"
	tick(167)
	if f.j.AlertState != "healthy" {
		t.Fatal(f.j)
	}
	f.snapshots[0].State = w.StateCompleted
	tick(168)
	tick(169)
	if f.j.CompletedNotifiedAt == nil || len(f.wakes) != 6 || f.kinds[5] != Completed {
		t.Fatal(f.wakes)
	}
}

func TestSupervisedJobsAvailability(t *testing.T) {
	m, f := registered(t)
	now := time.Now()
	tick := func(grace bool) { m.round(t.Context(), "", now, grace); now = now.Add(time.Minute) }
	f.lost = true
	tick(false)
	f.lost = false
	f.standby = true
	tick(false)
	if f.reads != 0 {
		t.Fatal("passive manager probed")
	}
	f.standby = false
	tick(true)
	tick(false)
	tick(false)
	if len(f.wakes) > 0 || f.j.ConsecutiveProbeErr != 2 {
		t.Fatal(f.j)
	}
	tick(false)
	if len(f.wakes) != 1 || f.j.AlertState != "probe_error" {
		t.Fatal(f.j)
	}
	f.snapshots = []w.JobSnapshot{{State: w.StateUnavailable}}
	tick(false)
	if f.j.ConsecutiveProbeErr != 0 || f.j.AlertState != "healthy" {
		t.Fatal(f.j)
	}
	f.snapshots = []w.JobSnapshot{{JobKey: "logs", State: w.StateUnknown, ReasonCode: "idle"}}
	tick(false)
	if f.j.AlertState != "healthy" {
		t.Fatal("no grace")
	}
	f.muted = true
	tick(false)
	if f.j.AlertState != "paused" || len(f.wakes) != 1 {
		t.Fatal(f.j)
	}
	f.muted = false
	t.Setenv("PERSONA_BGJOB_OFF", "1")
	tick(false)
	if len(f.wakes) != 1 {
		t.Fatal(f.wakes)
	}
	t.Setenv("PERSONA_BGJOB_OFF", "")
	tick(false)
	if len(f.wakes) != 2 {
		t.Fatal(f.wakes)
	}
	approved := now
	f.snapshots[0].ApprovedAt = &approved
	now = now.Add(time.Hour)
	tick(false)
	if len(f.wakes) != 2 {
		t.Fatal("approval ignored")
	}
}

func TestSupervisedJobsSnoozeAndReadback(t *testing.T) {
	m, f := registered(t)
	now := time.Now().Add(-time.Minute)
	ctx := t.Context()
	f.snapshots = []w.JobSnapshot{{State: w.StateFailed, JobKey: "logs", ReasonCode: "read_failed"}}
	m.round(ctx, "", now, false)
	ack := func(until time.Time, seq int) error {
		b, err := json.Marshal(map[string]any{"job_id": f.j.ID, "until": until, "incident_seq": seq})
		if err != nil {
			t.Fatal(err)
		}
		_, err = m.call(ctx, "bgjob_ack", b)
		return err
	}
	if ack(now.Add(25*time.Hour), 1) == nil || ack(now.Add(time.Hour), 2) == nil {
		t.Fatal("accepted invalid acknowledgement")
	}
	if err := ack(now.Add(time.Hour), 1); err != nil {
		t.Fatal(err)
	}
	m.round(ctx, "", now.Add(45*time.Minute), false)
	if len(f.wakes) != 1 {
		t.Fatal("snooze ignored")
	}
	f.snapshots[0].State = w.StateRunning
	// A stale batch still reports failure. A forced read before escalation sees recovery.
	stale := []w.JobSnapshot{{JobKey: "logs", State: w.StateFailed, ReasonCode: "read_failed"}}
	if err := m.poll(ctx, f, f.j, stale, now.Add(time.Hour), false, nil); err != nil {
		t.Fatal(err)
	}
	if len(f.wakes) != 1 || f.j.IncidentOpenedAt != nil || f.j.AckUntil != nil {
		t.Fatal("escalated stale incident")
	}
}

func TestSupervisedJobsRestAndOverdue(t *testing.T) {
	m, f := registered(t)
	ctx := t.Context()
	now := time.Now()
	resume := now.Add(3 * time.Hour)
	f.snapshots = []w.JobSnapshot{{State: w.StateResting, JobKey: "logs", ResumeAt: &resume}}
	m.round(ctx, "", now, false)
	if len(f.wakes) != 0 || !f.j.NextPollAt.Equal(now.Add(5*time.Minute)) {
		t.Fatal(f.j)
	}
	m.round(ctx, "", resume.Add(15*time.Minute), false)
	if len(f.wakes) != 0 {
		t.Fatal("early reminder")
	}
	m.round(ctx, "", resume.Add(15*time.Minute+time.Millisecond), false)
	if len(f.wakes) != 1 || f.wakes[0].AlertState != "resting_overdue" {
		t.Fatal(f.wakes)
	}
}

func TestSupervisedJobsRetryOnlyTransientReadErrors(t *testing.T) {
	_, f := registered(t)
	for _, tc := range []struct {
		err   error
		retry bool
	}{
		{errors.New("temporary failure"), true},
		{fmt.Errorf("lookup: %w", pgx.ErrNoRows), false},
	} {
		f.readErr = tc.err
		if _, ok, retry := DigestEntry(t.Context(), f, w.Wake{JobID: f.j.ID}, Alert, "lead", ""); ok || retry != tc.retry {
			t.Fatalf("lookup %v: valid=%t retry=%t", tc.err, ok, retry)
		}
	}
}

func TestSupervisedJobsRestRespectsSlowPolling(t *testing.T) {
	m, f := registered(t)
	f.j.PollIntervalSec = 900
	now := time.Now()
	for _, delay := range []time.Duration{time.Hour, 2 * time.Minute} {
		resume := now.Add(delay)
		f.snapshots = []w.JobSnapshot{{State: w.StateResting, JobKey: "logs", ResumeAt: &resume}}
		m.round(t.Context(), "", now, false)
		if want := now.Add(min(15*time.Minute, delay)); !f.j.NextPollAt.Equal(want) {
			t.Fatalf("next poll %v, want %v", f.j.NextPollAt, want)
		}
	}
}

func (f *fixture) ProbeJobs(context.Context, string) (w.JobsStatusResult, error) {
	f.reads++
	return w.JobsStatusResult{Jobs: f.snapshots}, f.readErr
}
func (f *fixture) JobHintConsumed(wireids.ExtensionID) {}
func (f *fixture) JobHints() <-chan w.JobHint          { return nil }
func (f *fixture) ProbeJob(context.Context, string, w.ProbeSpec) (w.JobSnapshot, error) {
	f.reads++
	return f.snapshots[0], f.readErr
}
func (f *fixture) WakeSupervisedJobs(_ context.Context, h w.JobHint) error {
	if f.j.ProbeTarget == string(h.ExtensionID) && f.j.ProbeSpec.JobKey == h.JobKey {
		f.j.NextPollAt = time.Now()
	}
	return nil
}
func TestSupervisedJobsExtensionRegistration(t *testing.T) {
	ctx := t.Context()
	_, f := registered(t)
	keys := map[string]bool{f.j.DedupKey: true}
	var b Binding
	b.Bind(f)
	m := WithExtensions(f, f, &b)
	f.snapshots = []w.JobSnapshot{{State: w.StateRunning, Summary: "Bearer abcdefghijklmnopqrstuvwxyz", ActionHint: strings.Repeat("a", 300)}}
	for _, kind := range []string{"extension_rpc", "extension_read_tool"} {
		f.j = w.Job{}
		spec := w.ProbeSpec{JobKey: "one"}
		if kind == "extension_read_tool" {
			spec.Tool = "sync_status"
		}
		title := "Sync"
		args, _ := json.Marshal(registration{options: options{Title: &title}, Kind: kind, Target: "demo", Spec: spec})
		if spec.Tool != "" {
			if _, err := m.call(ctx, "bgjob_register", args); !errors.Is(err, errDenied) {
				t.Fatal(err)
			}
			f.caller.MainSpace = true
		}
		if _, err := m.call(ctx, "bgjob_register", args); err != nil {
			t.Fatal(err)
		}
		if keys[f.j.DedupKey] {
			t.Fatal(f.j.DedupKey)
		}
		keys[f.j.DedupKey] = true
		f.j.NextPollAt = time.Now().Add(time.Hour)
		if spec.Tool == "" {
			m.wake(ctx, w.JobHint{ExtensionID: "demo", JobKey: "one"})
			if f.j.NextPollAt.After(time.Now()) || len(f.wakes) != 0 {
				t.Fatal(f.j)
			}
		}
		m.round(ctx, "", time.Now(), false)
		if f.j.ObservedState != w.StateRunning || len(f.j.ActionHint) != 256 || f.j.Summary != "[redacted]" || len(f.wakes) != 0 {
			t.Fatal(f.j)
		}
		f.snapshots[0].State = w.StateUnavailable
		m.round(ctx, "", time.Now(), false)
		if f.j.ConsecutiveProbeErr != 0 || f.j.ObservedState != w.StateUnavailable {
			t.Fatal(f.j)
		}
		f.snapshots[0].State = w.StateRunning
	}
}

func TestReadToolRegistrationPolicy(t *testing.T) {
	f := &fixture{snapshots: []w.JobSnapshot{{State: w.StateRunning}}}
	var b Binding
	b.Bind(f)
	m := WithExtensions(f, f, &b)
	args := json.RawMessage(`{"title":"Sync","probe_kind":"extension_read_tool","probe_target":"demo","probe_spec":{"job_key":"one","tool":"sync_status","probe_args":{}}}`)
	for _, caller := range []w.Caller{
		{Session: "ordinary", Trusted: true, MainSpace: true},
		{Session: "guest", Trusted: true, Leader: true, MainSpace: true, Guest: true},
		{Session: "tainted", Trusted: true, Main: true, Tainted: true},
		{Session: "space", Trusted: true, Leader: true},
	} {
		f.caller = caller
		if _, err := m.call(t.Context(), "bgjob_register", args); !errors.Is(err, errDenied) || f.reads != 0 {
			t.Fatal(caller, err)
		}
	}
	f.caller = w.Caller{Session: "main", Main: true, Trusted: true}
	f.readErr = errors.New("probe_unsupported")
	if _, err := m.call(t.Context(), "bgjob_register", args); err != f.readErr || f.j.ID != "" {
		t.Fatal(err, f.j)
	}
	f.readErr = nil
	if _, err := m.call(t.Context(), "bgjob_register", args); err != nil || f.reads != 2 {
		t.Fatal(err)
	}
}
