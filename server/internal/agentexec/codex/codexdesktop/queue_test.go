package codexdesktop

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
)

func TestCodexDesktopQueueAppBundleLayouts(t *testing.T) {
	for _, tc := range []struct{ cli, app string }{
		{"/Applications/Codex.app/Contents/Resources/codex", "/Applications/Codex.app"},
		{"/Applications/Codex.app/Contents/Resources/codex-cli/bin/codex", "/Applications/Codex.app"},
		{"/Applications/ChatGPT.app/Contents/Resources/codex", "/Applications/ChatGPT.app"},
		{"/Applications/ChatGPT.app/Contents/Resources/codex-cli/bin/codex", "/Applications/ChatGPT.app"},
		{"/usr/local/bin/codex", ""},
	} {
		if got := AppBundle(filepath.FromSlash(tc.cli)); got != filepath.FromSlash(tc.app) {
			t.Fatalf("bundle for %s = %q, want %q", tc.cli, got, tc.app)
		}
	}
}

func TestQueueIdentity(t *testing.T) {
	const help = "--message --thread --client-user-message-id"
	args, err := Args(help, "chat", "request", []string{"hello"}, nil, nil)
	if err != nil || !slices.Equal(args, []string{"queue", "--thread", "chat", "--client-user-message-id", "request", "--message=hello"}) {
		t.Fatalf("args %v: %v", args, err)
	}
	if _, err := Args("--thread --message", "chat", "request", nil, nil, nil); err == nil {
		t.Fatal("lost message ID")
	}
	const ack = `{"queuedSubmission":{"id":"queued","threadId":"chat","clientUserMessageId":"request"}}`
	if !Receipt(ack, "chat", "request") || Receipt(ack, "other", "request") || Receipt(ack, "chat", "other") {
		t.Fatal("receipt identity mismatch")
	}
}

func TestQueueSeedSettings(t *testing.T) {
	for _, tt := range []struct {
		found         bool
		model, effort string
		ok            bool
	}{
		{true, "test-model", "low", true},
		{true, "", "low", true},
		{true, "other", "low", false},
		{true, "test-model", "high", false},
		{false, "test-model", "low", false},
	} {
		if err := CheckSettings(tt.found, tt.model, tt.effort, "test-model", "low"); (err == nil) != tt.ok {
			t.Errorf("%+v: %v", tt, err)
		}
	}
}

func TestQueueLegacyOwnerAndAttachments(t *testing.T) {
	const help = "--resume --image"
	if _, err := Args(help, "chat", "", nil, nil, func() bool { return false }); err == nil {
		t.Fatal("accepted an unowned legacy thread")
	}
	if _, err := Args("--thread", "chat", "", nil, []string{"image"}, nil); err == nil {
		t.Fatal("discarded an unsupported attachment")
	}
	args, err := Args(help, "chat", "", []string{"one", "two"}, []string{"image"}, func() bool { return true })
	want := []string{"queue", "--resume", "chat", "--image", "image", "--", "one\n\ntwo"}
	if err != nil || !slices.Equal(args, want) {
		t.Fatalf("args %v: %v", args, err)
	}
}

func TestQueueEntryAndSteerInput(t *testing.T) {
	raw := `[
		{"id":"q1","input":[{"type":"text","text":"line one"},{"type":"text","text":"line two"}]},
		{"id":"q2","input":[{"type":"text","text":"caption"},{"type":"localImage","path":"/tmp/a.png"}]},
		{"id":"","input":[{"type":"localImage","path":"/tmp/b.png"}]}
	]`
	var entries []QueueEntry
	if err := json.Unmarshal([]byte(raw), &entries); err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 || entries[0].ID() != "q1" || !entries[0].HasID() || entries[0].Text() != "line one\nline two" || !entries[0].TextOnly() {
		t.Fatalf("entry 0 = %+v", entries[0])
	}
	if entries[1].ID() != "q2" || entries[1].Text() != "caption" || entries[1].TextOnly() {
		t.Fatalf("entry 1 = %+v", entries[1])
	}
	if entries[2].HasID() || entries[2].Text() != "" || entries[2].TextOnly() {
		t.Fatalf("entry 2 = %+v", entries[2])
	}
	if got := QueueEntryTexts(entries); !slices.Equal(got, []string{"line one\nline two", "caption"}) {
		t.Fatalf("QueueEntryTexts = %v", got)
	}
	in := SteerInput("hello")
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	const wantJSON = `[{"type":"text","text":"hello","text_elements":[]}]`
	if string(b) != wantJSON {
		t.Fatalf("SteerInput JSON = %s, want %s", b, wantJSON)
	}
}
