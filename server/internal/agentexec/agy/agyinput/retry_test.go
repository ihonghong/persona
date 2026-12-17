package agyinput

import (
	"math"
	"os"
	"path/filepath"
	"testing"
)

func TestAgyInputReadsRetryMarkersAndBoundsThem(t *testing.T) {
	dir := t.TempDir()
	raw := `{"version":1,"retries":[
		{"base":-1,"inputCount":1,"text":"Retry me.","startedAt":1000,"retriedAt":2500,"endedAt":9000},
		{"base":3,"inputCount":2,"text":"Second","startedAt":2000,"retriedAt":3000,"endedAt":null},
		{"base":0,"inputCount":0,"text":"invalid"}
	]}`
	if err := os.WriteFile(filepath.Join(dir, RetryFileName), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if StatRetries(root) == nil {
		t.Fatal("StatRetries() missed the marker file")
	}
	retries := ReadRetries(root)
	if retries == nil || len(retries.Markers()) != 2 {
		t.Fatalf("ReadRetries() = %+v, want 2 valid markers", retries)
	}
	first, second := retries.Markers()[0], retries.Markers()[1]
	if first.Base() != -1 || first.InputCount() != 1 || first.Text() != "Retry me." || first.StartedAt() != 1000 || first.RetriedAt() != 2500 || first.EndedAt() != 9000 {
		t.Fatalf("first marker = %+v", first)
	}
	if second.EndedAt() != math.MaxFloat64 {
		t.Fatalf("null endedAt = %v, want +Infinity sentinel", second.EndedAt())
	}
	if !AtOrAfter(2000, 1500) || AtOrAfter(500, 1500) {
		t.Fatal("AtOrAfter did not mirror the companion's second-resolution tolerance")
	}
	if !Transient401("", "UNAUTHENTICATED (code 401): Request is missing required authentication credential.") {
		t.Fatal("Transient401() missed the companion's transient 401 wording")
	}
	if Transient401("Please sign in. UNAUTHENTICATED (code 401): missing credentials", "") {
		t.Fatal("Transient401() accepted sign-in-required wording")
	}

	linkDir := t.TempDir()
	if err := os.Symlink(filepath.Join(dir, RetryFileName), filepath.Join(linkDir, RetryFileName)); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	linkRoot, err := os.OpenRoot(linkDir)
	if err != nil {
		t.Fatal(err)
	}
	defer linkRoot.Close()
	if StatRetries(linkRoot) != nil || ReadRetries(linkRoot) != nil {
		t.Fatal("retry markers followed a symlink")
	}
	if err := os.WriteFile(filepath.Join(dir, RetryFileName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ReadRetries(root) != nil {
		t.Fatal("ReadRetries() accepted malformed JSON")
	}
}
