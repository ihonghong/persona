package larkgateport

import (
	"testing"

	"github.com/nwverse/persona/server/internal/shellcmd"
)

func TestFileProjection(t *testing.T) {
	allowed := func(path string) bool { return path == "doc.json" }
	for want, commands := range map[bool][]string{
		true: {
			"head -c 200 doc.json", "head -n 10 doc.json", "head -n10 doc.json", "head -c200 doc.json",
			"head -20 doc.json", "head --lines=10 doc.json", "head --lines 10 doc.json",
			"head --bytes=200 doc.json", "head --bytes 200 doc.json",
			"jq -r '.data.title' doc.json",
			"jq -S --indent 2 '.data.title' doc.json",
		},
		false: {
			"head -c 200", "head -c bad doc.json", "head -c $count doc.json", "head -c 1 a doc.json",
			"head -n+10 doc.json", "head -n-10 doc.json", "head --lines=bad doc.json",
			"head -q doc.json", "head -20 .env", "head -n10 a doc.json",
			"jq .", "jq -S doc.json", "jq -S env", "jq . a doc.json", "jq -f other doc.json", "jq --rawfile x other . doc.json",
			"jq env doc.json", "jq 'include \"x\"; .' doc.json", "jq . $file", "jq . .env",
			"head -n 1 .env", "cat doc.json",
		},
	} {
		for _, command := range commands {
			segs, ok := shellcmd.Split(command)
			if !ok || len(segs) != 1 {
				t.Fatalf("bad fixture %q", command)
			}
			if got := FileProjection(segs[0].Words, nil, allowed); got != want {
				t.Errorf("%s: got %v, want %v", command, got, want)
			}
		}
	}
}

func TestPrintedLoopOutput(t *testing.T) {
	allowed := func(path string) bool { return path == "doc_a.json" || path == "doc_b.json" }
	for _, tc := range []struct {
		command string
		want    bool
	}{
		{`for row in "1 a" "2 b"; do set -- $row; ex GET /items > doc_$2.json`, true},
		{`for row in "1 a" "2 other"; do set -- $row; ex GET /items > doc_$2.json`, false},
		{`for row in "1 a"; do set -- $row; ex GET /items > doc_$1.json`, false},
		{`for row in "1 a"; do set -- $row; ex GET /items > doc_$2.json; shift`, false},
		{`for row in "1 $file"; do set -- $row; ex GET /items > doc_$2.json`, false},
	} {
		prior, ok := shellcmd.Split(tc.command)
		if !ok || FileProjection([]string{"jq", ".title", "doc_$2.json"}, prior, allowed) != tc.want {
			t.Errorf("unexpected file decision after %q", tc.command)
		}
	}
}

func TestStaticReadRequestClusteredFlags(t *testing.T) {
	allowed := [][]string{
		{"GET", "/items", "-sS"},
		{"HEAD", "/items", "-sSi"},
		{"GET", "/items", "-is"},
		{"GET", "/items", "-m10"},
		{"GET", "/items", "-sSm", "10"},
		{"GET", "/items", "-sSm10"},
		{"GET", "/items", "-sH", "X-Foo: bar"},
		{"GET", "/items", "-sHX-Foo:bar", "-i"},
		{"GET", "/items", "--silent", "--max-time=10", "--header=X-Foo: bar"},
	}
	for _, args := range allowed {
		if !StaticReadRequest(args) {
			t.Errorf("StaticReadRequest(%q) = false, want true", args)
		}
	}
	refused := [][]string{
		{"POST", "/items", "-sS"},
		{"GET", "/items", "-sSo", "/tmp/out"},
		{"GET", "/items", "-sX"},
		{"GET", "/items", "-sd", "body"},
		{"GET", "/items", "-sH", "@/etc/passwd"},
		{"GET", "/items", "-sH@/etc/passwd"},
		{"GET", "/items", "-sH=@/etc/passwd"},
		{"GET", "/items", "-sSm"},
		{"GET", "/items", "--silent=1"},
		{"GET", "/items", "-"},
	}
	for _, args := range refused {
		if StaticReadRequest(args) {
			t.Errorf("StaticReadRequest(%q) = true, want false", args)
		}
	}
}
