package t3codevisit

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestIssueAndRevoke(t *testing.T) {
	var calls []string
	answer, fails := `{"sessionId":"sess-1","token":"synthetic-token","expiresAt":"2026-12-11T00:00:00.000Z"}`, error(nil)
	run := func(_ context.Context, stdin string, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " ")+stdin)
		return []byte(answer), fails
	}
	ctx := context.Background()

	// The MCP client session the bridge reads with, and an ordinary client's.
	id, token, err := Issue(ctx, run, "mcp-client", "Persona", "7d")
	if err != nil || id != "sess-1" || token != "synthetic-token" {
		t.Fatalf("Issue = %q, %q, %v", id, token, err)
	}
	if _, _, err := Issue(ctx, run, "", "Persona read marks", "15m"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"auth session issue --subject mcp-client --scope orchestration:read --scope orchestration:operate --label Persona --ttl 7d --json",
		"auth session issue --scope orchestration:read --scope orchestration:operate --label Persona read marks --ttl 15m --json",
	}
	if fmt.Sprint(calls) != fmt.Sprint(want) {
		t.Fatalf("calls = %q, want %q", calls, want)
	}

	// An answer that names no session, and the command line failing.
	for _, answer = range []string{``, `not json`, `{}`, `{"sessionId":"sess-1"}`, `{"token":"synthetic-token"}`} {
		if _, _, err := Issue(ctx, run, "", "Persona", "7d"); !errors.Is(err, ErrNoSession) {
			t.Errorf("Issue with the answer %q: %v, want ErrNoSession", answer, err)
		}
	}
	fails = errors.New("t3 auth: not signed in")
	if _, _, err := Issue(ctx, run, "", "Persona", "7d"); !errors.Is(err, fails) {
		t.Errorf("Issue when the command line fails: %v", err)
	}

	// A revoke that fails is said, one that works is not.
	var logs []string
	logf := func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	calls = nil
	Revoke(run, "sess-1", logf)
	fails = nil
	Revoke(run, "sess-2", logf)
	if fmt.Sprint(calls) != "[auth session revoke sess-1 auth session revoke sess-2]" {
		t.Errorf("calls = %q", calls)
	}
	if len(logs) != 1 || logs[0] != "t3code bridge: revoking its session: t3 auth: not signed in" {
		t.Errorf("logs = %q, want the failed revoke only", logs)
	}
}
