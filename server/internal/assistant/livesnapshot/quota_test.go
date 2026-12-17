package livesnapshot

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func quotaTime(t time.Time) *time.Time { return &t }

// The model allowance line (#34143): each account's windows with used percent, reset time in the user's zone and the
// time left, coarse enough that the node re-sends the section only when something meaningful changed.
func TestQuotaLine(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 17, 4, 50, 0, 0, time.UTC) // 12:50 in Shanghai
	staleAt := now.Add(-time.Hour)
	accounts := []proto.UsageAccount{
		{ID: "claude-1", Provider: "claude", Name: "Claude", SampledAt: now.Add(-5 * time.Minute), Local: true, Machines: []string{"MacBook"},
			Windows: []proto.UsageWindow{
				{Label: "5h", WindowMinutes: 300, UsedPercent: 23.4, ResetsAt: quotaTime(now.Add(110 * time.Minute))},
				{Label: "7d", WindowMinutes: 10080, UsedPercent: 7, ResetsAt: quotaTime(now.Add(158 * time.Hour))},
			}},
		{ID: "claude-1", Provider: "claude", Name: "Claude duplicate"}, // a repeated row id is listed once
		{ID: "agy-1", Provider: "antigravity", Name: "Gemini", SampledAt: now.Add(-3 * time.Hour), StaleAt: &staleAt,
			Machines: []string{"MacBook", "devbox", "third"},
			Windows: []proto.UsageWindow{
				{WindowMinutes: 10080, Model: "Gemini Models", UsedPercent: 100, ResetsAt: quotaTime(now.Add(144 * time.Hour))},
				{Label: "5h", UsedPercent: 40, ResetsAt: quotaTime(now.Add(-time.Minute))}, // already started over
			}},
		{ID: "codex-1", Provider: "codex", Name: "Codex Pro", SampledAt: now, Problem: "error", Sources: []string{"Relay"},
			Windows: []proto.UsageWindow{{Label: "5h", UsedPercent: 93.7, ResetsAt: quotaTime(now.Add(30 * time.Minute))}, {Label: "7d", UsedPercent: 55}}},
		{ID: "deepseek-1", Provider: "deepseek", Name: "DeepSeek", SampledAt: now, Balance: &proto.UsageBalance{Amount: "1.00", Currency: "CNY"}},
	}
	q := Quota(accounts, true, now, loc)
	if q == nil || len(q.Accounts) != 3 || q.More != 0 {
		t.Fatalf("accounts = %+v", q)
	}
	got := prompts.RenderSnapshot(prompts.Snapshot{Now: now.In(loc), Zone: loc.String(), Quota: q})
	line := ""
	for l := range strings.SplitSeq(got, "\n") {
		if strings.HasPrefix(l, "- Model allowances (") {
			line = l
		}
	}
	for _, want := range []string{
		"Claude[MacBook] 5h 20%, resets 12-17 14:40 (1h left); 7d 0%, resets 12-24 02:50 (7d left)",
		" | Gemini[MacBook, devbox] (stale: read 12-17 09:50) Gemini Models 7d used up, resets 12-23 12:50 (6d left)",
		" | Codex Pro[Relay] (last read failed: earlier numbers) 5h 93%, resets 12-17 13:20 (<1h left); 7d 50%",
	} {
		if !strings.Contains(line, want) {
			t.Errorf("missing %q in\n%s", want, line)
		}
	}
	for _, unwanted := range []string{"duplicate", "DeepSeek", "third", " 40%"} {
		if strings.Contains(line, unwanted) {
			t.Errorf("%q should be left out:\n%s", unwanted, line)
		}
	}
}

// No fleet leaves the line out; a fleet with nothing reported says so instead of reading as plenty left.
func TestQuotaNoData(t *testing.T) {
	now := time.Date(2026, 12, 17, 4, 50, 0, 0, time.UTC)
	if q := Quota(nil, false, now, time.UTC); q != nil {
		t.Fatalf("no fleet: %+v", q)
	}
	without := prompts.RenderSnapshot(prompts.Snapshot{Now: now, Zone: "UTC"})
	if strings.Contains(without, "Model allowances") {
		t.Fatalf("line without a fleet:\n%s", without)
	}
	got := prompts.RenderSnapshot(prompts.Snapshot{Now: now, Zone: "UTC", Quota: Quota(nil, true, now, time.UTC)})
	if !strings.Contains(got, "- Model allowances (") || !strings.Contains(got, "no computer or gateway reported any") {
		t.Fatalf("no data line:\n%s", got)
	}
}

// Only a handful of accounts are named; the rest are counted.
func TestQuotaLimit(t *testing.T) {
	now := time.Date(2026, 12, 17, 4, 50, 0, 0, time.UTC)
	var accounts []proto.UsageAccount
	for i := range quotaLimit + 2 {
		accounts = append(accounts, proto.UsageAccount{ID: string(rune('a' + i)), Name: "Codex", SampledAt: now,
			Windows: []proto.UsageWindow{{Label: "5h", UsedPercent: 10}}})
	}
	q := Quota(accounts, true, now, time.UTC)
	if len(q.Accounts) != quotaLimit || q.More != 2 {
		t.Fatalf("accounts %d more %d", len(q.Accounts), q.More)
	}
	if got := prompts.RenderSnapshot(prompts.Snapshot{Now: now, Zone: "UTC", Quota: q}); !strings.Contains(got, " | 2 more accounts") {
		t.Fatalf("no count of the rest:\n%s", got)
	}
}

// The coarse numbers: the line's text stays the same while use moves within a step and the reset is hours away.
func TestQuotaIsCoarse(t *testing.T) {
	for _, c := range []struct {
		in   float64
		want int
	}{{-1, 0}, {0, 0}, {9.9, 0}, {23.4, 20}, {89.9, 80}, {90, 90}, {97.6, 97}, {100, 100}, {130, 100}} {
		if got := quotaUsed(c.in); got != c.want {
			t.Errorf("quotaUsed(%v) = %d, want %d", c.in, got, c.want)
		}
	}
	now := time.Date(2026, 12, 17, 4, 50, 0, 0, time.UTC)
	render := func(used float64, at time.Time) string {
		a := []proto.UsageAccount{{ID: "x", Name: "Claude", SampledAt: at, Windows: []proto.UsageWindow{
			{Label: "7d", UsedPercent: used, ResetsAt: quotaTime(now.Add(100 * time.Hour))}}}}
		return prompts.RenderSnapshot(prompts.Snapshot{Now: now, Zone: "UTC", Quota: Quota(a, true, at, time.UTC)})
	}
	if a, b := render(31, now), render(38, now.Add(10*time.Minute)); a != b {
		t.Fatalf("line changed within a step:\n%s\n%s", a, b)
	}
	if a, b := render(31, now), render(41, now); a == b {
		t.Fatal("line did not change across a step")
	}
}
