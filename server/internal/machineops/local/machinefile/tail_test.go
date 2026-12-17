package machinefile_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/machineops/local/machinefile"
)

func TestTailWindowLastLines(t *testing.T) {
	content := strings.Repeat("line\n", 100) // 100 lines, trailing newline
	r := bytes.NewReader([]byte(content))
	buf, offset, trimmed, err := machinefile.TailWindow(r, int64(len(content)), 5, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if !trimmed {
		t.Fatal("expected exact line trim")
	}
	if got := strings.Count(string(buf), "\n"); got != 5 {
		t.Fatalf("newlines=%d, want 5 (buf=%q)", got, buf)
	}
	if offset < 0 || offset >= int64(len(content)) {
		t.Fatalf("bad offset %d", offset)
	}
	if !strings.HasPrefix(string(buf), "line\n") {
		t.Fatalf("tail should start at a line boundary: %q", buf)
	}
}

func TestTailWindowBoundedByMaxBytes(t *testing.T) {
	content := "0123456789\nabcdefghij\nklmnopqrst\n"
	r := bytes.NewReader([]byte(content))
	buf, _, _, err := machinefile.TailWindow(r, int64(len(content)), 100, 14)
	if err != nil {
		t.Fatal(err)
	}
	if len(buf) == 0 {
		t.Fatal("expected a non-empty bounded window")
	}
}

func TestTailWindowEmpty(t *testing.T) {
	buf, offset, _, err := machinefile.TailWindow(bytes.NewReader(nil), 0, 200, 1<<20)
	if err != nil || len(buf) != 0 || offset != 0 {
		t.Fatalf("empty tail: buf=%q offset=%d err=%v", buf, offset, err)
	}
}
