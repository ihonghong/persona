package node

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// A node with many Antigravity conversations (hundreds on a long-lived computer) sweeps every one of them on each
// one-second list rebuild. These fixtures reproduce that scale.

const agyScaleConversations = 463

func agyScaleID(i int) string { return fmt.Sprintf("%08x-0000-4000-8000-%012x", i, i) }

// agyScaleTranscript is a plausible native export: planner turns with usage and tool calls, tool output, and
// system messages, steps of them.
func agyScaleTranscript(steps int, marker string) string {
	var b strings.Builder
	body := strings.Repeat("The quick brown fox jumps over the lazy dog. ", 40)
	for i := 0; i < steps; i++ {
		switch i % 3 {
		case 0:
			fmt.Fprintf(&b, `{"step_index":%d,"type":"PLANNER_RESPONSE","created_at":"2026-06-01T10:00:%02dZ","model":"gemini-3-pro","input_tokens":%d,"output_tokens":%d,"cache_read_tokens":100,"content":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"ls -la"}}]}`+"\n",
				i, i%60, 1000+i, 10+i, marker+body)
		case 1:
			fmt.Fprintf(&b, `{"step_index":%d,"type":"GENERIC","created_at":"2026-06-01T10:00:%02dZ","content":%q}`+"\n", i, i%60, body)
		default:
			fmt.Fprintf(&b, `{"step_index":%d,"type":"SYSTEM_MESSAGE","created_at":"2026-06-01T10:00:%02dZ","content":%q}`+"\n", i, i%60, body+body)
		}
	}
	return b.String()
}

// agyScaleNode writes conversations transcripts of steps each, all last written an hour ago.
func agyScaleNode(tb testing.TB, conversations, steps int) (*Node, []string) {
	tb.Helper()
	n := &Node{home: tb.TempDir()}
	root := n.agyDataRoot()
	old := time.Now().Add(-time.Hour)
	ids := make([]string, conversations)
	raw := agyScaleTranscript(steps, "A")
	for i := range ids {
		ids[i] = agyScaleID(i)
		file := filepath.Join(root, "brain", ids[i], agyTranscriptPath)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			tb.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(raw), 0o600); err != nil {
			tb.Fatal(err)
		}
		if err := os.Chtimes(file, old, old); err != nil {
			tb.Fatal(err)
		}
	}
	return n, ids
}

// TestAgyTranscriptMetaSweepStaysCached pins that a list rebuild over more conversations than the old cache held
// reads each unchanged transcript once, not on every rebuild: the second sweep must answer from the cache. The files
// are rewritten in place with the same size and time, so only a re-read could see the new content.
func TestAgyTranscriptMetaSweepStaysCached(t *testing.T) {
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n, ids := agyScaleNode(t, agyScaleConversations, 6)
	first := make([]int, len(ids))
	for i, id := range ids {
		meta, ok := n.agyTranscriptMeta(id)
		if !ok || meta.OutputTokens() == 0 {
			t.Fatalf("conversation %d unread: %+v", i, meta)
		}
		first[i] = int(meta.ContextTokens())
	}
	// Same size, same modification time, different token counts.
	replaced := strings.ReplaceAll(agyScaleTranscript(6, "A"), `"cache_read_tokens":100,`, `"cache_read_tokens":900,`)
	for _, id := range ids {
		file := filepath.Join(n.agyDataRoot(), "brain", id, agyTranscriptPath)
		info, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(replaced), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(file, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
	}
	for i, id := range ids {
		meta, ok := n.agyTranscriptMeta(id)
		if !ok || int(meta.ContextTokens()) != first[i] {
			t.Fatalf("conversation %d of %d was read again on the second sweep (context %d, was %d)", i, len(ids), meta.ContextTokens(), first[i])
		}
	}
}

// BenchmarkAgyTranscriptMetaSweep is one list rebuild's metadata pass over a computer's Antigravity conversations,
// after the first rebuild warmed the cache.
func BenchmarkAgyTranscriptMetaSweep(b *testing.B) {
	b.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n, ids := agyScaleNode(b, agyScaleConversations, 300)
	for _, id := range ids {
		n.agyTranscriptMeta(id)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		for _, id := range ids {
			if _, ok := n.agyTranscriptMeta(id); !ok {
				b.Fatal("unread")
			}
		}
	}
}

// BenchmarkAgyTranscriptParse is one cache miss: a whole transcript of system messages, tool output and planner
// turns read into its summary and background work.
func BenchmarkAgyTranscriptParse(b *testing.B) {
	raw := []byte(agyScaleTranscript(300, "A"))
	id := agyScaleID(1)
	now := time.Now()
	b.ReportAllocs()
	b.SetBytes(int64(len(raw)))
	for b.Loop() {
		steps, _ := parseAgySteps(raw, id)
		_ = extractAgyUsage(steps)
		_ = agyBackgroundAt(steps, id, "", nil, now)
	}
}

// The literal checks in front of agyTaskEnd and agyTaskMessage never turn a match away.
func TestAgyTaskPatternGates(t *testing.T) {
	for _, content := range []string{
		`Task id "a/task-1" finished`, `task ID "a/task-1" was killed`, `TASK Id "x" failed.`,
		"[Message] timestamp=2026-06-01T10:00:00Z sender=task-1 priority=normal content=done",
		"  \t[Message] timestamp=t sender=system priority=high content=line one\nline two",
		"no match here", `id"x" finished`, "[message] timestamp=t sender=s priority=p content=c",
	} {
		if got, want := agyTaskEndIn(content), agyTaskEnd.FindStringSubmatch(content); !slices.Equal(got, want) {
			t.Errorf("agyTaskEndIn(%q) = %q, want %q", content, got, want)
		}
		if got, want := agyTaskMessageIn(content), agyTaskMessage.FindStringSubmatch(content); !slices.Equal(got, want) {
			t.Errorf("agyTaskMessageIn(%q) = %q, want %q", content, got, want)
		}
	}
}
