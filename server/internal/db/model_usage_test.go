package db

import (
	"context"
	"testing"
	"time"
)

// Calls add up per UTC day and key, the summary covers the last days by purpose, and old days go as new calls come in.
func TestModelUsageAddsUpByDayAndPrunes(t *testing.T) {
	d, ctx := open(t), context.Background()
	now := time.Date(2026, 11, 18, 23, 30, 0, 0, time.UTC)
	call := ModelCall{Purpose: "inbox.triage", Route: "cli", Provider: "launcher.claude", Model: "m", InputTokens: 10, OutputTokens: 2,
		CacheReadInputTokens: 300, CacheCreationInputTokens: 40}
	for _, c := range []struct {
		at     time.Time
		failed bool
	}{{now, false}, {now.Add(-time.Hour), true}, {now.AddDate(0, 0, -6), false}, {now.AddDate(0, 0, -7), false}} {
		call.Failed = c.failed
		if err := d.AddModelCall(ctx, c.at, call); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.AddModelCall(ctx, now, ModelCall{Purpose: "kb", Route: "api", Provider: "p", Model: "m", OutputTokens: 5}); err != nil {
		t.Fatal(err)
	}
	got, err := d.ModelUsageByPurpose(ctx, now, 7)
	if err != nil {
		t.Fatal(err)
	}
	if got["inbox.triage"] != (ModelUsage{Calls: 3, Failures: 1, InputTokens: 30, OutputTokens: 6, CacheReadInputTokens: 900, CacheCreationInputTokens: 120}) ||
		got["kb"] != (ModelUsage{Calls: 1, OutputTokens: 5}) || len(got) != 2 {
		t.Fatalf("summary: %+v", got)
	}
	var rows int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM model_usage WHERE purpose = 'inbox.triage'`).Scan(&rows); err != nil || rows != 3 {
		t.Fatalf("%d rows (one per day), %v", rows, err)
	}
	// A call 60 days on drops every day before the 60 it keeps.
	if err := d.AddModelCall(ctx, now.AddDate(0, 0, ModelUsageKeep), call); err != nil {
		t.Fatal(err)
	}
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM model_usage`).Scan(&rows); err != nil || rows != 3 {
		t.Fatalf("%d rows after pruning, %v", rows, err)
	}
}

// Sorting's operations are counted under purposes of their own with no change to the table (docs/assistant/model-config.md
// "Sorting's operations"): a row written before the upgrade, as Sorting, keeps its calls, and the operations' calls on
// the same day, route, provider and model add up in rows of their own beside it.
func TestModelUsageKeepsSortingRowsBesideItsOperations(t *testing.T) {
	d, ctx := open(t), context.Background()
	now := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	old := ModelCall{Purpose: "inbox.triage", Route: "api", Provider: "launcher.triage", Model: "m", InputTokens: 100, OutputTokens: 10}
	if _, err := d.pool.Exec(ctx, `INSERT INTO model_usage (day, purpose, route, provider, model, calls, failures, input_tokens,
		output_tokens) VALUES ($1, $2, $3, $4, $5, 40, 2, 4000, 400)`, utcDay(now), old.Purpose, old.Route, old.Provider, old.Model); err != nil {
		t.Fatal(err)
	}
	for _, purpose := range []string{"inbox.triage", "inbox.triage.group", "inbox.triage.group", "agent.naming"} {
		c := old
		c.Purpose = purpose
		if err := d.AddModelCall(ctx, now, c); err != nil {
			t.Fatal(err)
		}
	}
	got, err := d.ModelUsageByPurpose(ctx, now, 7)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]ModelUsage{
		"inbox.triage":       {Calls: 41, Failures: 2, InputTokens: 4100, OutputTokens: 410},
		"inbox.triage.group": {Calls: 2, InputTokens: 200, OutputTokens: 20},
		"agent.naming":       {Calls: 1, InputTokens: 100, OutputTokens: 10},
	}
	if len(got) != len(want) {
		t.Fatalf("summary: %+v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("%s: %+v, want %+v (all: %+v)", k, got[k], v, got)
		}
	}
}
