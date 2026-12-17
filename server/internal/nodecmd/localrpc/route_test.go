package localrpc

import (
	"context"
	"debug/pe"
	"encoding/json"
	"flag"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/hooks"
	"github.com/nwverse/persona/server/internal/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

func TestRouteDecisionWithdrawsOnlyMatchingLiveCall(t *testing.T) {
	var auth hooks.Authorizer
	in := hookwire.Input{HookEventName: "PermissionRequest", SessionID: "33333333-3333-4333-8333-333333333333", ToolName: "Bash", ToolUseID: "first", ToolInput: hookwire.Payload(`{"command":"example"}`)}
	live, answered, stop := auth.Watch(t.Context(), in)
	defer stop()
	send := func(in hookwire.Input) {
		t.Helper()
		raw, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		r, handled := RouteHook(t.Context(), nodeclient.Request{Kind: "hook.decided", Input: raw}, nil, &auth)
		if !handled || !r.OK || r.Output != nil || r.Retry {
			t.Fatalf("decision routed to live handler: %+v", r)
		}
	}
	other := in
	other.ToolUseID = "other"
	send(other)
	if answered() || live.Err() != nil {
		t.Fatal("canceled the wrong call")
	}
	send(in)
	if !answered() || live.Err() == nil {
		t.Fatal("matching call still waiting")
	}
}

func TestLocalHookIdentityAndRetry(t *testing.T) {
	req := nodeclient.Request{Kind: "hook", AgentPID: 17, AgentStart: "original"}
	peer := Identify(nil, &req, func(net.Conn) (int, error) { return 5, nil }, func(peer, claimed int, start string) (int, string) {
		if peer != 5 || claimed != 17 || start != "original" {
			t.Fatal("lost kernel or reported identity")
		}
		return 42, "verified"
	})
	r, handled := RouteHook(t.Context(), req, func(_ context.Context, got nodeclient.Request) (any, error) {
		if peer != 5 || got.AgentPID != 42 || got.AgentStart != "verified" {
			t.Fatal("untranslated identity reached handler")
		}
		return nil, hooks.ErrDisconnected
	}, nil)
	if !handled || !r.Retry || r.Output != nil {
		t.Fatalf("retry response: %+v", r)
	}
}

func TestHookIdentityRequiresKernelPeer(t *testing.T) {
	for _, tc := range []struct {
		pid int
		err error
	}{{0, nil}, {0, ErrNoPeer}, {55, ErrNoPeer}} {
		req := nodeclient.Request{Kind: "hook", AgentPID: 77, AgentStart: "reported"}
		pid := Identify(nil, &req, func(net.Conn) (int, error) { return tc.pid, tc.err }, func(int, int, string) (int, string) { t.Fatal("trusted an unverified peer"); return 77, "reported" })
		if pid != 0 || req.AgentPID != 0 || req.AgentStart != "" {
			t.Fatal("unverified identity survived")
		}
	}
	req := nodeclient.Request{Kind: "hook", AgentPID: 42}
	peer := Identify(nil, &req, func(net.Conn) (int, error) { return 9, nil }, func(int, int, string) (int, string) { return 0, "" })
	if peer != 0 {
		t.Fatal("unresolved namespace authorized a hook")
	}
}

// Cross-compiling the node is expensive. Opt in with -run '^TestWindowsHookSocketBuild$'.
// Verify that build constraints also keep the real child-process regression in the Windows suite.
func TestWindowsHookSocketBuild(t *testing.T) {
	if flag.Lookup("test.run").Value.String() != "^"+t.Name()+"$" {
		t.Skip("select this cross-build explicitly")
	}
	binary := filepath.Join(t.TempDir(), "node.test.exe")
	cmd := exec.CommandContext(t.Context(), "go", "test", "-c", "-o", binary, "./internal/node")
	cmd.Dir = filepath.Join("..", "..", "..")
	cmd.Env = append(os.Environ(), "GOOS=windows", "GOARCH=amd64", "CGO_ENABLED=0")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Windows node test build: %v\n%s", err, output)
	}
	file, err := pe.Open(binary)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	for _, symbol := range file.Symbols {
		if file.Machine == pe.IMAGE_FILE_MACHINE_AMD64 && strings.HasSuffix(symbol.Name, "/node.TestCompactDiscussionSocketOwnership") {
			t.Log("Windows amd64 node test executable includes the hook socket ownership test")
			return
		}
	}
	t.Fatal("missing Windows amd64 hook socket ownership test")
}
