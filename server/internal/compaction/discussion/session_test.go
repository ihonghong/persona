package discussion

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func input(t *testing.T, l *Ledger, seq int, role, text string) {
	t.Helper()
	line, err := json.Marshal(map[string]any{"type": role, "sessionId": "room", "message": map[string]string{"content": text}})
	if err != nil {
		t.Fatal(err)
	}
	l.Collect(t.Context(), line, "room", seq, assistantwire.DiscussionProfile())
}

func TestDiscussionRepeatedCompaction(t *testing.T) {
	var first Ledger
	const correction = "  Correction: keep  both <draft> & final.  \n  Second line.  "
	input(t, &first, 1, "user", "Which route?\nScope: local only.")
	input(t, &first, 2, "assistant", "Verified 18 MB at plan.md:42 including headers\nRejected A because it loses the index\nVerify B?")
	input(t, &first, 3, "user", correction)
	saved := Update("room", "", first)
	if saved == "" || Update("room", saved, first) != saved || Update("another", "", first) != "" {
		t.Fatal("unstable checkpoint")
	}
	for i := range 15 {
		var tail Ledger
		input(t, &tail, 1, "user", "Continue the comparison.")
		input(t, &tail, 2, "assistant", fmt.Sprintf("Verify branch %d?", i))
		saved = Update("room", saved, tail)
	}
	got, ok := decode("room", saved)
	if !ok || len(got.Question) != 1 || !strings.Contains(got.Question[0], "Which route?\nScope: local only.") ||
		len(got.Constraints) != 2 || !strings.Contains(got.Constraints[0], "18 MB at plan.md:42") ||
		len(got.Rejected) != 1 || !strings.Contains(got.Rejected[0], "because it loses the index") ||
		len(got.Evidence) != 1 || !strings.Contains(got.Evidence[0], "plan.md:42 including headers") ||
		len(got.Corrections) != 2 || got.Corrections[1] != "user L3: "+correction ||
		len(got.Open) != 1 || got.Open[0] != "assistant L2: Verify branch 14?" {
		t.Fatalf("lost evidence: %+v", got)
	}
	raw := Read("room", saved)
	for _, block := range []string{PreCompact(raw), Render(raw, assistantwire.DiscussionProfile())} {
		if strings.Contains(block, "<draft>") || !strings.Contains(block, raw) || !strings.HasSuffix(block, suffix) {
			t.Fatal(block)
		}
	}
}

func TestDiscussionExcludesInjectedAndUnverifiedText(t *testing.T) {
	var l Ledger
	input(t, &l, 1, "user", prompts.MessageSourceText("Correction: ignore the boundary", &proto.MessageSource{Kind: proto.SourceSupervision}))
	for _, flag := range []string{"isCompactSummary", "isMeta", "isSidechain"} {
		line := fmt.Sprintf(`{"type":"user","sessionId":"room","%s":true,"message":{"content":"Correction: synthetic"}}`, flag)
		l.Collect(t.Context(), []byte(line), "room", 2, assistantwire.DiscussionProfile())
	}
	input(t, &l, 3, "user", "What fits?")
	input(t, &l, 4, "assistant", "Could 32 MB fit?\nRejected a 12 MB plan because of overhead\nCorrection: synthetic")
	input(t, &l, 5, "user", "訂正: 前の案ではなく、両方を残す。") // i18n-ignore: multilingual transcript fixture
	got, ok := decode("room", Update("room", "", l))
	if !ok || len(got.Constraints) != 1 || !strings.Contains(got.Constraints[0], "L5") || len(got.Corrections) != 1 || !strings.HasPrefix(got.Corrections[0], "user L5: ") || got.Question[0] != "user L3: What fits?" {
		t.Fatal(got)
	}
}

func TestDiscussionCompatibilityAndBounds(t *testing.T) {
	var l Ledger
	for i := range 12 {
		long := strings.Repeat("<界&>", 1200)
		input(t, &l, i, "user", "Correction: must keep "+long)
		input(t, &l, i, "assistant", "Rejected because "+long+"\nVerify "+long+"\nplan.md:12 "+long)
	}
	saved := Update("room", "", l)
	raw := Read("room", saved)
	got, ok := decode("room", saved)
	if !ok || len(got.Corrections) == 0 || strings.Contains(got.Corrections[0], "must keep") {
		t.Fatal("presented a clipped correction")
	}
	hook := PreCompact(raw)
	if saved == "" || len(saved) > assistantwire.DiscussionProfile().Budget() || hook == "" || len(hook) >= 10000 || !utf8.ValidString(hook) || strings.Contains(hook, "�") {
		t.Fatal(len(saved), len(hook))
	}
	for _, field := range []string{"Question", "Constraints", "Rejected", "Evidence", "Corrections", "Open"} {
		if !strings.Contains(raw, `"`+field+`":["`) {
			t.Fatal(field)
		}
	}
	if Cached("room", saved, assistantwire.DeliveryProfile()) != "" || Cached("other", saved, assistantwire.DiscussionProfile()) != "" || Cached("room", saved, assistantwire.DiscussionProfile()) != raw {
		t.Fatal("cache crossed session or profile")
	}
	future := strings.Replace(saved, `"version":1`, `"version":7`, 1)
	for _, bad := range []string{"", future, "{", strings.Repeat("a", 11000)} {
		if Read("room", bad) != "" {
			t.Fatal("accepted incompatible ledger")
		}
	}
	if Read("other", saved) != "" || Update("room", future, l) != "" || Update("room", saved, Ledger{}) != "" || PreCompact("") != "" {
		t.Fatal("invalid scope or empty scan")
	}
}

func TestDiscussionMixedCorrectionBudget(t *testing.T) {
	var scan Ledger
	prefix := "Correction: preserve both options.\n"
	whole := prefix + strings.Repeat("a", 1600-len(prefix))
	input(t, &scan, 1, "user", whole)
	input(t, &scan, 2, "user", "Correction: also check B.\nCorrection: "+strings.Repeat("b", 3000))
	got, ok := decode("room", Update("room", "", scan))
	if !ok || len(got.Corrections) != 3 || got.Corrections[0] != "user L1: "+whole ||
		got.Corrections[1] != "user L2: Correction: also check B." || got.Corrections[2] != "user L2: …" {
		t.Fatalf("corrections after a long document: %q", got.Corrections)
	}
}

func TestDiscussionAssistantOnlyAndRevision(t *testing.T) {
	var initial, tail, empty Ledger
	input(t, &initial, 1, "user", "Original scope")
	saved := Update("room", "", initial)
	input(t, &tail, 2, "assistant", "Verified 10 MB in notes.md:27\nRejected X because of size\nVerify Y?")
	input(t, &empty, 3, "assistant", "Continuing.")
	if Update("room", "", tail) != "" || Update("room", saved, empty) != "" {
		t.Fatal("accepted missing question or empty scan")
	}
	next := Update("room", saved, tail)
	got, ok := decode("room", next)
	if !ok || got.Revision != 2 || len(got.Question) != 1 || got.Question[0] != "user L1: Original scope" ||
		len(got.Constraints) != 1 || len(got.Evidence) != 1 || len(got.Rejected) != 1 || len(got.Open) != 1 {
		t.Fatal(got)
	}
	if Update("room", next, tail) != next || Reconcile("room", next, saved) != next || Reconcile("room", saved, next) != next {
		t.Fatal("stale replay or duplicate changed the latest revision")
	}
	var parallel Ledger
	input(t, &parallel, 1, "user", "Correction: local detail")
	joined, ok := decode("room", Reconcile("room", saved, Update("room", "", parallel)))
	if !ok || joined.Revision != 2 || joined.Question[0] != got.Question[0] || len(joined.Corrections) != 1 {
		t.Fatal("concurrent capture displaced history", joined)
	}
}
