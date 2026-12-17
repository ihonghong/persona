package usagezst_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/nwverse/persona/server/internal/node/usagezst"
	"github.com/nwverse/persona/server/internal/node/usagezst/zsttest"
	"github.com/nwverse/persona/server/internal/tokenuse"
	"github.com/nwverse/persona/server/internal/tokenuse/usageparse"
)

func scanLines(r io.Reader, fn func([]byte) bool) int64 {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	var total int64
	for sc.Scan() {
		b := sc.Bytes()
		total += int64(len(b)) + 1
		if !fn(bytes.TrimSpace(b)) {
			break
		}
	}
	return total
}

func TestFirstCwd(t *testing.T) {
	for in, want := range map[string]string{
		`{"type":"mode"}` + "\n" + `{"parentUuid":null,"cwd":"/Users/me/code/app","message":{"content":"cd /tmp && \"cwd\":\"/x\""}}`: "/Users/me/code/app",
		`{"type":"session_meta","payload":{"id":"t","cwd":"/work/a \"quoted\" dir","originator":"codex"}}`:                            `/work/a "quoted" dir`,
		`{"type":"session","id":"s","cwd":"/srv/pi"}`:                                                                                 "/srv/pi",
		`{"message":{"content":"he said \"cwd\":\"/no\""}}`:                                                                           "",
		`{"cwd":"/cut-of`: "",
	} {
		if got := usagezst.FirstCwd([]byte(in)); got != want {
			t.Errorf("%s = %q, want %q", in, got, want)
		}
	}
}

func TestReadHeadAndHeadCwdStepBounded(t *testing.T) {
	dir := t.TempDir()
	ts := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	workDir := "/work/step-bounded"
	body := fmt.Sprintf(`{"timestamp":%q,"type":"session_meta","payload":{"instructions":%q,"cwd":%q}}`+"\n",
		ts.Format(time.RFC3339Nano), strings.Repeat("p", 80<<10), workDir)
	p := filepath.Join(dir, "rollout-head.jsonl.zst")
	if err := os.WriteFile(p, zsttest.Encode(t, body), 0o600); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64<<10)
	gotTS, gotCwd := usagezst.ReadHead(context.Background(), p, os.Open, buf, nil, nil)
	if !gotTS.Equal(ts) {
		t.Fatalf("ReadHead ts = %v, want %v", gotTS, ts)
	}
	if gotCwd != "" {
		t.Fatalf("expected cwd past 64 KiB head to be empty, got %q", gotCwd)
	}
	if cwd := usagezst.HeadCwd(p, os.Open, 256<<10); cwd != workDir {
		t.Fatalf("HeadCwd = %q, want %q", cwd, workDir)
	}
}

func TestBackfillStateSinglePassBudgetAndCancel(t *testing.T) {
	dir := t.TempDir()
	w1 := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	w2 := w1.Add(7 * 24 * time.Hour)
	w3 := w2.Add(7 * 24 * time.Hour)
	horizon := w3.Add(7 * 24 * time.Hour)

	var sb strings.Builder
	fmt.Fprintf(&sb, `{"timestamp":%q,"type":"turn_context","payload":{"model":"gpt-6-codex"}}`+"\n", w1.Add(time.Hour).Format(time.RFC3339Nano))
	for i, at := range []time.Time{w1.Add(time.Hour), w2.Add(time.Hour), w3.Add(time.Hour)} {
		sb.WriteString(zsttest.TokenCountLine(at, int64((i+1)*1000), 100, 50, int64((i+1)*10)))
	}
	p := filepath.Join(dir, "rollout-multi.jsonl.zst")
	if err := os.WriteFile(p, zsttest.Encode(t, sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}

	var opens atomic.Int64
	open := func(name string) (*os.File, error) {
		opens.Add(1)
		return os.Open(name)
	}
	runWeeks := func(limit int) ([]int64, *usagezst.BackfillState, *usagezst.BackfillBudget) {
		budget := usagezst.NewBackfillBudget(limit)
		state := usagezst.NewBackfillState(budget)
		if _, ok := state.CachedDir(); ok {
			t.Fatal("fresh BackfillState unexpectedly had cached dir")
		}
		state.SetDir("~/repo")
		var outputs []int64
		for _, span := range [][2]time.Time{{w1, w2}, {w2, w3}, {w3, horizon}} {
			parser := usageparse.CodexParser(tokenuse.Codex)
			if _, err := state.ScanSlice(context.Background(), p, st.Size(), open, nil, scanLines, parser.Line, func(r tokenuse.Record) {
				recTime := time.Unix(0, r.TimeNanos).UTC()
				if !recTime.Before(span[0]) && recTime.Before(span[1]) {
					outputs = append(outputs, r.Tokens.Output)
				}
			}, span[0], span[1], horizon, 50); err != nil {
				t.Fatal(err)
			}
		}
		return outputs, state, budget
	}

	outputs, state, budget := runWeeks(100)
	if opens.Load() != 1 {
		t.Fatalf("opens across 3 weeks = %d, want 1", opens.Load())
	}
	if len(outputs) != 3 || outputs[0] != 10 || outputs[1] != 20 || outputs[2] != 30 {
		t.Fatalf("outputs = %v, want [10 20 30]", outputs)
	}
	if dir, ok := state.CachedDir(); !ok || dir != "~/repo" {
		t.Fatalf("CachedDir = (%q, %v), want (~/repo, true)", dir, ok)
	}
	if budget.Used() != 0 {
		t.Fatalf("budget.Used() after draining all weeks = %d, want 0", budget.Used())
	}

	// Budget exhaustion degrades cleanly and preserves exact totals across all weeks.
	opens.Store(0)
	fallbackOut, _, fallbackBudget := runWeeks(1)
	if len(fallbackOut) != 3 || fallbackOut[0] != 10 || fallbackOut[1] != 20 || fallbackOut[2] != 30 || fallbackBudget.Used() != 0 {
		t.Fatalf("budget fallback outputs=%v used=%d", fallbackOut, fallbackBudget.Used())
	}

	// Cancelled ctx never marks BackfillState scanned.
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	cancelState := usagezst.NewBackfillState(usagezst.NewBackfillBudget(100))
	parser := usageparse.CodexParser(tokenuse.Codex)
	if _, err := cancelState.ScanSlice(cancelledCtx, p, st.Size(), open, nil, scanLines, parser.Line, func(tokenuse.Record) {}, w1, w2, horizon, 50); err == nil || cancelState.Scanned() {
		t.Fatalf("cancelled ScanSlice err=%v scanned=%v", err, cancelState.Scanned())
	}
}

func TestStreamLiveStampCaching(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC().Truncate(time.Minute)
	p := filepath.Join(dir, "rollout-live.jsonl.zst")
	zsttest.WriteRollout(t, p, zsttest.SyntheticCodexRollout("019b7000-0000-7000-8000-000000000001", "/work/app", now, "gpt-6-codex", 2, time.Second), true, now)

	var opens atomic.Int64
	open := func(name string) (*os.File, error) {
		opens.Add(1)
		return os.Open(name)
	}
	var stamp usagezst.LiveStamp
	scan := func() int {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if stamp.Unchanged(st.Size(), st.ModTime()) {
			return 0
		}
		parser := usageparse.CodexParser(tokenuse.Codex)
		var reqs int
		_, ok := usagezst.StreamLive(p, st.Size(), open, func(r io.Reader, fn func([]byte)) int64 {
			return scanLines(r, func(b []byte) bool { fn(b); return true })
		}, func(line []byte) {
			if _, ok := parser.Line(line); ok {
				reqs++
			}
		})
		if !ok {
			t.Fatal("StreamLive failed on valid .zst")
		}
		stamp.Mark(st.Size(), st.ModTime())
		return reqs
	}

	if got := scan(); got != 2 || opens.Load() != 1 {
		t.Fatalf("initial scan reqs=%d opens=%d, want 2/1", got, opens.Load())
	}
	opens.Store(0)
	for range 4 {
		if got := scan(); got != 0 {
			t.Fatalf("unchanged tick emitted %d reqs", got)
		}
	}
	if opens.Load() != 0 {
		t.Fatalf("unchanged .zst reopened %d times, want 0", opens.Load())
	}
	zsttest.WriteRollout(t, p, zsttest.SyntheticCodexRollout("019b7000-0000-7000-8000-000000000001", "/work/app", now, "gpt-6-codex", 3, time.Second), true, now.Add(time.Second))
	if got := scan(); got != 3 || opens.Load() != 1 {
		t.Fatalf("updated scan reqs=%d opens=%d, want 3/1", got, opens.Load())
	}
}

func TestWindowCapDecompressionLimitAndPoolRecovery(t *testing.T) {
	dir := t.TempDir()
	// Valid RFC 8878 frame requesting a 64 MiB window (> MaxWindow 32 MiB).
	bigWindow := []byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 0x80, 0x01, 0x00, 0x00}
	bigPath := filepath.Join(dir, "rollout-big-window.jsonl.zst")
	if err := os.WriteFile(bigPath, bigWindow, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(bigPath)
	if err != nil {
		t.Fatal(err)
	}
	r, closeR, err := usagezst.OpenFile(f)
	if err != nil {
		f.Close()
		t.Fatalf("OpenFile: %v", err)
	}
	_, readErr := io.ReadAll(r)
	closeR()
	f.Close()
	if !errors.Is(readErr, zstd.ErrWindowSizeExceeded) && !errors.Is(readErr, zstd.ErrDecoderSizeExceeded) {
		t.Fatalf("oversized window err = %v, want ErrWindowSizeExceeded or ErrDecoderSizeExceeded", readErr)
	}

	// Decompression bomb hits ErrLimitExceeded and does NOT mark BackfillState scanned.
	t.Cleanup(usagezst.SetLimitsForTest(16<<10, 2, 0))
	start := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	bombPath := filepath.Join(dir, "rollout-bomb.jsonl.zst")
	zsttest.WriteRollout(t, bombPath, zsttest.BombRollout("019b8000-0000-7000-8000-000000000001", "/work/ok", start, 128<<10), true, time.Time{})
	st, _ := os.Stat(bombPath)
	state := usagezst.NewBackfillState(usagezst.NewBackfillBudget(10))
	end := start.Add(7 * 24 * time.Hour)
	parser := usageparse.CodexParser(tokenuse.Codex)
	if _, err := state.ScanSlice(context.Background(), bombPath, st.Size(), os.Open, nil, scanLines, parser.Line, func(tokenuse.Record) {}, start, end, end, 50); !errors.Is(err, usagezst.ErrLimitExceeded) {
		t.Fatalf("bomb ScanSlice err = %v, want ErrLimitExceeded", err)
	}
	if state.Scanned() {
		t.Fatal("bomb ScanSlice marked state scanned")
	}

	// Pool recovers cleanly for a valid .jsonl.zst immediately afterwards.
	validPath := filepath.Join(dir, "rollout-ok.jsonl.zst")
	validLine := `{"timestamp":"2026-02-03T04:05:06Z","type":"session_meta","payload":{"cwd":"/work/ok"}}` + "\n"
	if err := os.WriteFile(validPath, zsttest.Encode(t, validLine), 0o600); err != nil {
		t.Fatal(err)
	}
	if cwd := usagezst.HeadCwd(validPath, os.Open, 64<<10); cwd != "/work/ok" {
		t.Fatalf("HeadCwd after errors = %q, want /work/ok", cwd)
	}
}

func TestStartOffsetFromLongLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	oldTS := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	cutoff := oldTS.Add(24 * time.Hour)
	newTS := cutoff.Add(time.Hour)
	var b strings.Builder
	// Prefix with old records.
	for range 20 {
		b.WriteString(`{"timestamp":"` + oldTS.Format(time.RFC3339) + `","type":"response_item","payload":{"text":"` + strings.Repeat("a", 64<<10) + `"}}` + "\n")
	}
	// A >512 KiB line (larger than StartOffsetFrom's 256 KiB probe window) right around the step-back boundary.
	b.WriteString(`{"timestamp":"` + oldTS.Add(time.Hour).Format(time.RFC3339) + `","type":"response_item","payload":{"blob":"` + strings.Repeat("b", 600<<10) + `"}}` + "\n")
	afterBig := int64(b.Len())
	b.WriteString(`{"timestamp":"` + oldTS.Add(2*time.Hour).Format(time.RFC3339) + `","type":"event_msg","payload":{"type":"token_count"}}` + "\n")
	for range 10 {
		b.WriteString(`{"timestamp":"` + newTS.Format(time.RFC3339) + `","type":"response_item","payload":{"text":"` + strings.Repeat("c", 64<<10) + `"}}` + "\n")
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	off, probed := usagezst.StartOffsetFrom(path, st.Size(), cutoff, 256<<10)
	if off <= 0 || off > afterBig {
		t.Fatalf("StartOffsetFrom = (%d, probed=%d), want > 0 and <= %d", off, probed, afterBig)
	}
}
