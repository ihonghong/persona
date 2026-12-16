package agypromptnotice

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPlannerFailureClassification(t *testing.T) {
	for _, tc := range []struct {
		name, status, errText, content string
		want                           Failure
	}{
		{"status error", "ERROR", "", "", Failure{kind: FailureError, text: "Error"}},
		{"cortex status error with content", "CORTEX_STEP_STATUS_ERROR", "", "generation failed", Failure{kind: FailureError, text: "generation failed"}},
		{"error field on done", "DONE", "response encountered a generation error", "", Failure{kind: FailureError, text: "response encountered a generation error"}},
		{"cancelled status", "CORTEX_STEP_STATUS_CANCELLED", "Cancelled request", "", Failure{kind: FailureCancelled}},
		{"interrupted text", "ERROR", "The stream was interrupted. Please continue the task you were working on.", "", Failure{kind: FailureInterrupted}},
		{"normal step", "DONE", "", "Finished.", Failure{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := PlannerFailure(tc.status, tc.errText, tc.content); got != tc.want {
				t.Fatalf("PlannerFailure() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestRenderedStatus(t *testing.T) {
	for _, tc := range []struct {
		status, want string
	}{
		{"ERROR", "ERROR"},
		{"CORTEX_STEP_STATUS_ERROR", "ERROR"},
		{" error ", "ERROR"},
		{"CANCELLED", "CANCELLED"},
		{"CANCELED", "CANCELLED"},
		{"CORTEX_STEP_STATUS_CANCELLED", "CANCELLED"},
		{"CORTEX_STEP_STATUS_CANCELED", "CANCELLED"},
		{"RUNNING", ""},
		{"DONE", ""},
		{"", ""},
	} {
		if got := RenderedStatus(tc.status); got != tc.want {
			t.Fatalf("RenderedStatus(%q) = %q, want %q", tc.status, got, tc.want)
		}
	}
}

func TestComparableTextAndDigest(t *testing.T) {
	if got := ComparableText("/plan  Check <attached_images>\n/tmp/a.png\n</attached_images>\n"); got != "Check" {
		t.Fatalf("ComparableText() = %q", got)
	}
	if PromptTextHash("Check") != "9d60841e0a7891df0fd55b24d5c883a5d92ae544808675c2ec84537c12589c49" {
		t.Fatalf("PromptTextHash changed: %s", PromptTextHash("Check"))
	}
}

func TestReadAndMatchPersistedNotice(t *testing.T) {
	dir := t.TempDir()
	ts := "2026-01-01T00:00:05Z"
	receipt := Receipt{
		input:     2,
		startedAt: float64(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()),
		textHash:  PromptTextHash("Check the result."),
		notice: Notice{
			text: "API Error: Verification Required", ts: ts,
			err: &Error{turnError: "Verification Required", turnErrorKind: "user"},
		},
	}
	raw := map[string]any{"version": 1, "notices": []any{map[string]any{
		"input": receipt.input, "startedAt": receipt.startedAt, "textHash": receipt.textHash,
		"notice": map[string]any{"text": receipt.notice.text, "ts": receipt.notice.ts,
			"error": map[string]any{"turn_error": "Verification Required", "turn_error_kind": "user"}},
	}}}
	data, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, FileName), data, 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if Stat(root) == nil {
		t.Fatal("Stat() missed the receipt file")
	}
	receipts := Read(root)
	if len(receipts) != 1 {
		t.Fatalf("Read() = %+v", receipts)
	}
	index := NewIndex(receipts)
	created := "2026-01-01T00:00:01Z"
	match := index.Match(2, created, "Check the result.")
	if match == nil || match.Text() != "API Error: Verification Required" || match.Err() == nil ||
		match.Err().TurnErrorKind() != "user" {
		t.Fatalf("Match() = %+v", match)
	}
	if index.Match(1, created, "Check the result.") != nil {
		t.Fatal("Match() ignored the input ordinal")
	}
	if index.Match(2, created, "Another prompt") != nil {
		t.Fatal("Match() ignored the prompt digest")
	}
	if index.Match(2, "2026-01-01T00:00:06Z", "Check the result.") != nil {
		t.Fatal("Match() ignored the notice timestamp")
	}

	// A symlinked receipt file is not a regular file and is never read.
	linkDir := t.TempDir()
	if err := os.Symlink(filepath.Join(dir, FileName), filepath.Join(linkDir, FileName)); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	linkRoot, err := os.OpenRoot(linkDir)
	if err != nil {
		t.Fatal(err)
	}
	defer linkRoot.Close()
	if Stat(linkRoot) != nil || len(Read(linkRoot)) != 0 {
		t.Fatal("a symlinked receipt file was read")
	}

	// Too many entries or a damaged root object are refused rather than trusted.
	many := make([]any, maxReceipts+1)
	for i := range many {
		many[i] = raw["notices"].([]any)[0]
	}
	for _, value := range []any{
		map[string]any{"version": 2, "notices": []any{}},
		map[string]any{"version": 1, "notices": many},
	} {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, FileName), data, 0o600); err != nil {
			t.Fatal(err)
		}
		if got := Read(root); len(got) != 0 {
			t.Fatalf("Read() trusted %+v", got)
		}
	}
}

func TestAgyPromptNoticeReadAcceptsCompanionUTF16NoticeTextLimit(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	write := func(text string) {
		t.Helper()
		raw, err := json.Marshal(map[string]any{
			"version": 1,
			"notices": []any{map[string]any{
				"input": 1, "startedAt": float64(at.UnixMilli()), "textHash": PromptTextHash("Check"),
				"notice": map[string]any{"text": text, "ts": at.Add(time.Second).Format(time.RFC3339)},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) > maxFileBytes {
			t.Fatalf("fixture receipt is %d bytes, above the 64 KiB shared limit", len(raw))
		}
		if err := os.WriteFile(filepath.Join(dir, FileName), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	cjk := strings.Repeat("中", 16_384) // 16,384 UTF-16 code units, 49,152 UTF-8 bytes (under the 64 KiB file cap)
	write(cjk)
	if got := Read(root); len(got) != 1 || got[0].notice.text != cjk {
		t.Fatalf("Read() rejected a valid 16,384-UTF-16-unit CJK notice: got %d receipts", len(got))
	}
	write(cjk + "中") // 16,385 UTF-16 code units
	if got := Read(root); len(got) != 0 {
		t.Fatalf("Read() accepted a notice over 16,384 UTF-16 code units: %d receipts", len(got))
	}
	multibyte := strings.Repeat("中", 6000) // 18,000 UTF-8 bytes but only 6,000 UTF-16 code units
	write(multibyte)
	if got := Read(root); len(got) != 1 || got[0].notice.text != multibyte {
		t.Fatalf("Read() rejected a valid multibyte notice by UTF-8 byte length: got %d receipts", len(got))
	}
	emoji := strings.Repeat("😀", 8192) // 16,384 UTF-16 code units (2 each), 32,768 UTF-8 bytes
	write(emoji)
	if got := Read(root); len(got) != 1 || got[0].notice.text != emoji {
		t.Fatalf("Read() rejected a valid surrogate-pair notice: got %d receipts", len(got))
	}
	write(strings.Repeat("😀", 8193))
	if got := Read(root); len(got) != 0 {
		t.Fatalf("Read() accepted a surrogate-pair notice over 16,384 UTF-16 code units: %d receipts", len(got))
	}
}

func TestAgyPromptNoticeMixStepHashChangesWithNotice(t *testing.T) {
	base := [32]byte{1, 2, 3}
	a := Notice{text: "API Error: first", ts: "2026-01-01T00:00:05Z"}
	b := Notice{text: "API Error: second", ts: "2026-01-01T00:00:05Z"}
	ha, hb := a.MixStepHash(base), b.MixStepHash(base)
	if ha == base || hb == base || ha == hb {
		t.Fatalf("MixStepHash did not separate base and changed notices: base=%x a=%x b=%x", base, ha, hb)
	}
	if a.MixStepHash(base) != ha {
		t.Fatal("MixStepHash is not deterministic")
	}
}
