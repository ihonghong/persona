package codexstart_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexstart"
)

func TestPlanArgsWireFields(t *testing.T) {
	ports := codexstart.NewPorts(
		func(string) int { return 0 },
		func(string) (string, bool) { return "", false },
	)
	argv := []string{"codex", "--model", "gpt-test", "--sandbox", "read-only", "-a", "untrusted"}
	plan := codexstart.PlanArgs(argv, "/work", codexstart.NewExecution("", "", ""), ports)
	if !plan.OK() {
		t.Fatal("plan should be ok")
	}
	fields := map[string]any{}
	for _, f := range plan.WireFields() {
		fields[f.Key()] = f.Value()
	}
	if fields["cwd"] != "/work" || fields["model"] != "gpt-test" {
		t.Fatalf("unexpected fields: %#v", fields)
	}
	if fields["sandbox"] != "read-only" || fields["approvalPolicy"] != "untrusted" {
		t.Fatalf("permission fields missing: %#v", fields)
	}
}

func TestApprovalPolicyMatches(t *testing.T) {
	if !codexstart.ApprovalPolicyMatches(json.RawMessage(`"on-request"`), "on-request") {
		t.Fatal("compact equal policies should match")
	}
	if codexstart.ApprovalPolicyMatches(json.RawMessage(`"never"`), "on-request") {
		t.Fatal("different policies must not match")
	}
}

func TestParseReply(t *testing.T) {
	line := []byte(`{"id":7,"result":{"ok":true}}`)
	r, ok := codexstart.ParseReply(line, 7)
	if !ok || r.IsError() {
		t.Fatalf("expected success reply, ok=%v err=%v", ok, r.IsError())
	}
	var got struct {
		OK bool `json:"ok"`
	}
	if err := r.DecodeResult(&got); err != nil || !got.OK {
		t.Fatalf("decode result: %v %#v", err, got)
	}
	if _, ok := codexstart.ParseReply(line, 8); ok {
		t.Fatal("reply to another id must not match")
	}
	errLine := []byte(`{"id":9,"error":{"code":-32601,"message":"method not found"}}`)
	r, ok = codexstart.ParseReply(errLine, 9)
	if !ok || !r.IsError() || r.Code() != -32601 || !strings.Contains(r.Message(), "method") {
		t.Fatalf("expected error reply, ok=%v %+v", ok, r)
	}
}

func TestComposeSeedEnv(t *testing.T) {
	base := []string{"PATH=/usr/bin", "CODEX_HOME=/old", "KEEP=1"}
	extra := []string{"CODEX_HOME=/new", "FOO=bar"}
	env := codexstart.ComposeSeedEnv(base, extra, "/home/codex")
	joined := strings.Join(env, "\n")
	if strings.Contains(joined, "CODEX_HOME=/old") || strings.Contains(joined, "CODEX_HOME=/new") {
		t.Fatalf("old/extra CODEX_HOME must be cleared: %v", env)
	}
	if !contains(env, "CODEX_HOME=/home/codex") || !contains(env, "FOO=bar") || !contains(env, "KEEP=1") {
		t.Fatalf("missing expected entries: %v", env)
	}
}

func contains(env []string, want string) bool {
	for _, kv := range env {
		if kv == want {
			return true
		}
	}
	return false
}

func TestSlug(t *testing.T) {
	if got := codexstart.Slug("Hello, World!"); got != "hello-world" {
		t.Fatalf("slug = %q", got)
	}
	if got := codexstart.Slug("   !!!   "); got != "chat" {
		t.Fatalf("empty slug = %q, want chat", got)
	}
}
