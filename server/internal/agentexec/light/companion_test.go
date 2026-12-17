package light

import (
	"strings"
	"testing"
)

func TestBridgeErrorLinesExtractsErrorHead(t *testing.T) {
	lines := []string{
		"some benign line",
		"SyntaxError: Unexpected token",
		"    at foo (bar.js:1:2)",
	}
	got := BridgeErrorLines(lines)
	if !strings.HasPrefix(got, "SyntaxError: Unexpected token") {
		t.Fatalf("error head not extracted: %q", got)
	}
	if strings.Contains(got, "at foo") {
		t.Fatalf("stack frame should be left out: %q", got)
	}
}

func TestBridgeErrorLinesFallsBackToLastRealLine(t *testing.T) {
	got := BridgeErrorLines([]string{"Node.js v22.0.0", "at Object.<anonymous>", "bridge refused to start"})
	if got != "bridge refused to start" {
		t.Fatalf("want last non-noise line, got %q", got)
	}
}

func TestClipNote(t *testing.T) {
	long := strings.Repeat("a", 500)
	got := ClipNote(long)
	if len([]rune(got)) != 301 || !strings.HasSuffix(got, "…") {
		t.Fatalf("clip length wrong: %d", len([]rune(got)))
	}
	if ClipNote("short") != "short" {
		t.Fatal("short note should pass through")
	}
}

func TestVersionAtLeast(t *testing.T) {
	min := [3]int{0, 15, 0}
	if !VersionAtLeast("0.15.0", min) || !VersionAtLeast("0.16.2", min) || !VersionAtLeast("1.0.0", min) {
		t.Fatal("expected versions at/above min")
	}
	if VersionAtLeast("0.14.9", min) {
		t.Fatal("0.14.9 must be below min")
	}
	if VersionAtLeast("not-a-version", min) {
		t.Fatal("unparseable version must be false")
	}
}

func TestOtherSessionIDSanitizes(t *testing.T) {
	if got := OtherSessionID("opencode", "w1:p2"); got != "opencode-w1-p2" {
		t.Fatalf("unexpected id %q", got)
	}
	if got := OtherSessionID("a b", "x/y"); strings.ContainsAny(got, " /") {
		t.Fatalf("id not sanitized: %q", got)
	}
}

func TestFamilyIdentity(t *testing.T) {
	if !IsPiFamily("pi") || !IsPiFamily("omp") || IsPiFamily("claude") {
		t.Fatal("family predicate wrong")
	}
	if NoExtensionCode("omp") != "omp_no_extension" {
		t.Fatal("code wrong")
	}
	if !strings.Contains(NoExtensionNotice("omp"), "omp") {
		t.Fatal("omp notice missing")
	}
}

func TestHeadersParse(t *testing.T) {
	h := Headers("X-Test: yes\nBadLine\nX-Other: value\n")
	if h["X-Test"] != "yes" || h["X-Other"] != "value" || len(h) != 2 {
		t.Fatalf("headers parsed wrong: %+v", h)
	}
}

func TestModelIDStripsBracketSuffix(t *testing.T) {
	if ModelID("claude-opus[1m]") != "claude-opus" {
		t.Fatal("bracket suffix not stripped")
	}
}
