package node

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
)

// The model allowance line (#34143) is a section of its own: a message after the first carries it again only when its
// text changed, and a change elsewhere does not bring it along.
func TestContextDeltaQuotaLine(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 50, 0, 0, time.UTC)
	quota := func(used int) *prompts.SnapshotQuota {
		return &prompts.SnapshotQuota{Accounts: []prompts.SnapshotQuotaAccount{{Name: "Claude", Windows: []prompts.SnapshotQuotaWindow{
			{Label: "5h", Used: used, Resets: now.Add(2 * time.Hour), Hours: 2}}}}}
	}
	snap := func(used int, machine string) string {
		return prompts.RenderSnapshot(prompts.Snapshot{Now: now, Zone: "UTC", Quota: quota(used),
			Machines: []prompts.SnapshotMachine{{Name: machine, ID: "m1", Online: true}}})
	}
	first, seen := contextDelta(nil, snap(20, "box"))
	if !strings.Contains(first, "- Model allowances (") {
		t.Fatalf("first block lacks the line:\n%s", first)
	}
	same, seen := contextDelta(seen, snap(20, "box2"))
	if strings.Contains(same, "Model allowances") {
		t.Fatalf("unchanged line sent again:\n%s", same)
	}
	for _, sec := range snapshotSections(snap(20, "box")) {
		if strings.HasPrefix(sec.text, quotaSection) && sec.key != quotaSection {
			t.Fatalf("section key %q, want %q", sec.key, quotaSection)
		}
	}
	changed, _ := contextDelta(seen, snap(30, "box2"))
	if !strings.Contains(changed, "Claude 5h 30%") {
		t.Fatalf("changed line not sent:\n%s", changed)
	}
}
