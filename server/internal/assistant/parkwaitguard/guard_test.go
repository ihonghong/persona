package parkwaitguard

import (
	"strings"
	"testing"
)

func TestExternalJobText(t *testing.T) {
	external := []string{
		"Waiting for the Hive job to finish before continuing",
		"The CI build is still running; we cannot merge yet",
		"Wait until the deploy pipeline reports SUCCESS",
		"Blocked on the deployment batch from the release window",
		"Waiting on Jenkins job #4821",
		"waiting for github actions checks to pass",
		"等 Hive 任务跑完再继续",
		"CI 构建还在跑，等它通过",
		"等部署流水线完成",
		"工单 12345 的审批还没结果",
		"等待外部脚本执行结束",
		"The external script is still processing the dump",
		"wait for the data pipeline to finish",
	}
	for _, text := range external {
		if !ExternalJobText(text) {
			t.Errorf("ExternalJobText(%q) = false, want true", text)
		}
	}
	internal := []string{
		"Our deployment queue is done for tonight; our next step can wait until morning",
		"Our next step can wait until morning",
		"We can continue after lunch",
		"The team will resume this tomorrow morning",
		"我们今晚先到这里，明天早上继续",
		"主管自己的节奏，晚点再推进",
		"The service is healthy; we can deploy tomorrow morning",
		"Schedule the build for tomorrow at 10am",
		"先做别的，部署放到明天上午",
	}
	for _, text := range internal {
		if ExternalJobText(text) {
			t.Errorf("ExternalJobText(%q) = true, want false for an internal schedule", text)
		}
	}
}

func TestMisrouteRefusalDateInternalExternalJob(t *testing.T) {
	cases := []struct {
		name   string
		reason string
		target string
		wake   string
	}{
		{"hive", "Wait for the Hive batch to finish", "Hive job 8821", "job status SUCCESS"},
		{"ci", "CI is still running on the PR", "ci pipeline", "checks pass"},
		{"deploy", "Wait for the deployment to roll out", "prod deploy", "deploy succeeded"},
		{"zh", "等 Hive 任务跑完", "Hive 批处理", "任务成功"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := MisrouteRefusal("date", "date", "internal", tc.reason, tc.target, tc.wake, false)
			if !strings.Contains(got, "evidence.kind=watch") || !strings.Contains(got, `"trigger":"match"`) {
				t.Fatalf("refusal lacks watch guidance/example: %q", got)
			}
			if strings.Contains(got, "postponement card") && !strings.Contains(got, "must not raise the owner postponement card") {
				t.Fatalf("refusal should explain the card is avoided: %q", got)
			}
		})
	}
}

func TestMisrouteRefusalGenuineInternalDelayIsEmpty(t *testing.T) {
	got := MisrouteRefusal("date", "date", "internal",
		"Our deployment queue is done for tonight; our next step can wait until morning",
		"our next deployment batch", "The supervisor chooses to continue", false)
	if got != "" {
		t.Fatalf("genuine internal delay must not be refused: %q", got)
	}
	// An explicit external actor with a bound object keeps its normal path.
	if got := MisrouteRefusal("date", "date", "external", "Wait for CI", "ci", "pass", true); got != "" {
		t.Fatalf("explicit external actor must not be refused here: %q", got)
	}
	// Owner decisions stay on needs_user.
	if got := MisrouteRefusal("date", "date", "owner", "Wait for the owner decision", "owner", "chosen", false); got != "" {
		t.Fatalf("owner actor must not be refused by this guard: %q", got)
	}
}

func TestMisrouteRefusalExternalEventWithoutBinding(t *testing.T) {
	got := MisrouteRefusal("external_event", "external_event", "external",
		"Waiting for the Hive job", "Hive 8821", "SUCCESS", false)
	if !strings.Contains(got, "evidence.kind=watch") {
		t.Fatalf("unbound external_event should guide to watch: %q", got)
	}
	if got := MisrouteRefusal("external_event", "external_event", "external",
		"Waiting for the Hive job", "Hive 8821", "SUCCESS", true); got != "" {
		t.Fatalf("bound external_event must pass: %q", got)
	}
}

func TestActiveBoundWake(t *testing.T) {
	if ActiveBoundWake(false, false, false) {
		t.Fatal("no bound wake must report false")
	}
	for _, tc := range [3][3]bool{{true, false, false}, {false, true, false}, {false, false, true}} {
		if !ActiveBoundWake(tc[0], tc[1], tc[2]) {
			t.Fatalf("expected active wake for %v", tc)
		}
	}
}

func TestPrepareDateEvidence(t *testing.T) {
	// A genuine internal date delay gets the internal defaults.
	k, a, tg, w, ok := PrepareDateEvidence("date", "our next step can wait until morning", "", "", "", "", false)
	if !ok || k != "date" || a != "internal" || tg == "" || w == "" {
		t.Fatalf("internal defaults wrong: %q %q %q %q ok=%v", k, a, tg, w, ok)
	}
	// An explicit owner decision is left to needs_user.
	if _, _, _, _, ok := PrepareDateEvidence("date", "wait", "date", "owner", "x", "y", true); ok {
		t.Fatal("owner actor must not be normalized into an internal delay")
	}
	// An explicit external wait keeps its strict evidence.
	if _, _, _, _, ok := PrepareDateEvidence("date", "Wait for CI to pass", "date", "external", "ci", "green", true); ok {
		t.Fatal("explicit external wait must be left untouched")
	}
	// Non-date waiting_on is untouched.
	if _, _, _, _, ok := PrepareDateEvidence("external_event", "x", "external_event", "external", "", "", true); ok {
		t.Fatal("non-date park must not be normalized")
	}
}

func TestInternalDateDelayPredicate(t *testing.T) {
	if !InternalDateDelay("date", "internal", "our next step can wait until morning", false) {
		t.Fatal("plain internal date delay should be an internal delay")
	}
	// The predicate keeps the historical shape semantics; external-job prose is refused earlier by
	// MisrouteRefusal before the consent path is reached.
	if !InternalDateDelay("date", "internal", "Wait for the Hive batch", false) {
		t.Fatal("shape-only predicate treats an unbound internal-actor date as internal; the guard refuses it upstream")
	}
	if InternalDateDelay("date", "owner", "wait", false) {
		t.Fatal("owner actor must not be an internal delay")
	}
	if InternalDateDelay("date", "external", "Wait for CI", true) {
		t.Fatal("explicit external actor must not be an internal delay")
	}
	if !InternalDateDelay("date", "", "wait until morning", false) {
		t.Fatal("no actor and no external object should be internal")
	}
	if InternalDateDelay("date", "", "wait", true) {
		t.Fatal("bound external object with no internal actor must not be internal")
	}
}
