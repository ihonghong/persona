package node

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// olGate is the example gate with its API on host.
func olGate(host string) []proto.CommandGate {
	return []proto.CommandGate{exampleGate("https://" + host)}
}

func olCfg(user ...proto.LarkRule) proto.AssistantLark {
	return proto.AssistantLark{Gates: []proto.CommandGate{exampleGate("", user...)}}
}

func TestAssistantLarkAccountEnvironment(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	n := &Node{dir: t.TempDir(), logger: log.New(io.Discard, "", 0)}
	n.setPolicy(proto.AssistantLark{
		CLI: &proto.LarkCLI{Bin: filepath.Join(t.TempDir(), "lark-cli"), Profile: "work"},
		Gates: []proto.CommandGate{func() proto.CommandGate {
			g := exampleGate("http://127.0.0.1:18000")
			g.Env["EXAMPLE_ACCOUNT"] = "2"
			return g
		}()},
	}, time.Now())
	cwd := t.TempDir()
	skill := filepath.Join(cwd, ".claude", "skills", "example", "scripts")
	_ = os.MkdirAll(skill, 0o755)
	_ = os.WriteFile(filepath.Join(skill, "ex.sh"), []byte("#!/bin/bash\n"), 0o755)
	env, _ := n.assistantLarkEnv(cwd, "")
	if envValue(env, "EXAMPLE_ACCOUNT") != "2" || envValue(env, larkProfileEnvName) != "work" {
		t.Fatal("assistant did not inherit both the gated account and the default CLI profile")
	}
}

// ex is on the assistant's PATH only when the example skill is in the user's space (~/.persona/skills, linked into
// the assistant's directory): skills are no longer inside personad (docs/operations/hub-update.md).
func TestGatedCommandOnlyWithTheSkill(t *testing.T) {
	user := t.TempDir()
	t.Setenv("PERSONA_SKILLS_DIR", user)
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	n, _ := testNode(t)
	n.dir = t.TempDir()
	n.logger = log.New(io.Discard, "", 0)
	n.setPolicy(olCfg(), time.Now())
	cwd := prepareAssistantForTest(t, n, ".persona/assistant", nil, nil)
	ex := filepath.Join(n.assistantBin(cwd), "ex")
	n.assistantLarkEnv(cwd, "")
	if _, err := os.Stat(ex); !os.IsNotExist(err) {
		t.Fatalf("ex without the example skill: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(user, "example", "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(user, "example", "SKILL.md"), []byte("---\nname: example\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(user, "example", "scripts", "ex.sh"), []byte("#!/bin/bash\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	n.assistantLarkEnv(cwd, "")
	if _, err := os.Stat(ex); err != nil {
		t.Fatalf("no ex with the skill: %v", err)
	}
	if st, err := os.Lstat(filepath.Join(cwd, ".claude", "skills", "example")); err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the skill is not linked into the assistant's directory: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(user, "example")); err != nil {
		t.Fatal(err)
	}
	n.assistantLarkEnv(cwd, "")
	if _, err := os.Stat(ex); !os.IsNotExist(err) {
		t.Fatal("ex stayed after the skill was removed")
	}
	// The wrapper an older node wrote for its one gated command goes as well; a file of the user's stays.
	old, mine := filepath.Join(n.assistantBin(cwd), "ol"), filepath.Join(n.assistantBin(cwd), "mine")
	_ = os.WriteFile(old, []byte("#!/bin/sh\n# The helper (the skill), on the assistant's PATH (node/larkgate.go).\nexec bash x \"$@\"\n"), 0o755)
	_ = os.WriteFile(mine, []byte("#!/bin/sh\necho hi\n"), 0o755)
	n.assistantLarkEnv(cwd, "")
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("the older node's wrapper stayed")
	}
	if _, err := os.Stat(mine); err != nil {
		t.Fatalf("a file of the user's went: %v", err)
	}
}

// zsh precommand modifiers must not hide a gated call, and emulate -c is opaque when its code names a gate.
func TestLarkGateZshPrecommandModifiersAndCodeBuiltins(t *testing.T) {
	gates := olGate("")
	for _, tc := range []struct {
		name, command string
		method        string
		unknown       bool
	}{
		{"noglob read", `noglob ex GET /links/open`, "GET", false},
		{"nocorrect read", `nocorrect ex GET /links/open`, "GET", false},
		{"dash read", `- ex GET /links/open`, "GET", false},
		{"noglob write", `noglob ex POST /conversations/7123/messages '{"text":"hi"}'`, "POST", false},
		{"nocorrect write", `nocorrect ex POST /messages/99/recall`, "POST", false},
		{"dash write", `- ex POST /conversations/7123/messages '{"text":"hi"}'`, "POST", false},
		{"emulate read", `emulate zsh -c 'ex GET /links/open'`, "", true},
		{"emulate write", `emulate sh -c 'ex POST /conversations/7123/messages'`, "", true},
		{"emulate -- read", `emulate -- zsh -c 'ex GET /links/open'`, "", true},
		{"emulate -- write", `emulate -- sh -c 'ex POST /messages/99/recall'`, "", true},
		{"trap read", `trap 'ex GET /links/open' ZERR`, "", true},
		{"trap write", `trap 'ex POST /messages/99/recall' ZERR`, "", true},
		{"trap shell action", `trap 'sh -c "ex POST /messages/99/recall"' EXIT`, "", true},
		{"trap -- action", `trap -- 'ex POST /messages/99/recall' EXIT`, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := classifyLark(tc.command, gates, "", nil)
			if tc.unknown {
				if !v.Other || !v.Unknown || len(v.Calls) != 0 || v.Deny != "" {
					t.Fatalf("%s: got %+v, want an opaque whole command", tc.command, v)
				}
				return
			}
			if v.Other || v.Unknown || v.Unparsed || v.Unsure || v.Deny != "" || len(v.Calls) != 1 {
				t.Fatalf("%s: got %+v, want one classified call", tc.command, v)
			}
			if v.Calls[0].Method != tc.method {
				t.Fatalf("%s: method %q, want %q", tc.command, v.Calls[0].Method, tc.method)
			}
			if got := larkDecision(olCfg(), v.Calls[0]); got != "confirm" {
				t.Fatalf("%s: decision %q, want confirm", tc.command, got)
			}
			if tc.method == "POST" {
				if _, write := gateWrite(gates, tc.command); !write {
					t.Fatalf("%s: write was not classified as a write", tc.command)
				}
			}
		})
	}
}

// Every ex write is confirmed: followed ones by their calls, the rest whole through olWriteRe.
func TestGatedWriteInComplexCommands(t *testing.T) {
	for cmd, want := range map[string]bool{
		`for i in 1 2; do ex POST /messages/$i/recall; done`:               true,
		`X=$(date); ex post /conversations/1/messages "{\"text\":\"$X\"}"`: true,
		`bash ~/.claude/skills/example/scripts/ex.sh DELETE /x`:            true,
		`M=POST; ex "$M" /x`:                         true,
		`for i in 1 2; do ex GET /messages/$i; done`: false,
		`echo hello`:                                 false,
		`cat tool.go | grep "ex POST"`:               false,
	} {
		v := classifyLark(cmd, olGate(""), "", nil)
		_, write := gateWrite(olGate(""), cmd)
		got := v.Other && write // followed or not, a write is confirmed
		for _, c := range v.Calls {
			if !v.Other && larkDecision(olCfg(), c) == "confirm" {
				got = true
			}
		}
		if got != want {
			t.Errorf("%s: write caught %v, want %v (other %v)", cmd, got, want, v.Other)
		}
	}
}

// Every assistant process learns its conversation's space from its trusted directory, so a command meant for the
// health space alone need not trust its working directory, which a `cd` changes (#6003).
func TestAssistantProcessKnowsItsSpace(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	n := &Node{dir: t.TempDir(), logger: log.New(io.Discard, "", 0)}
	n.setPolicy(olCfg(), time.Now())
	state := filepath.Join(t.TempDir(), ".persona")
	for dir, want := range map[string]string{
		filepath.Join(state, identity.SpaceHealth):                "health",
		filepath.Join(state, identity.HealthDirName("m-1a2b")):    "health", // another manager's health space
		filepath.Join(state, identity.AssistantDirName("")):       "main",
		filepath.Join(state, identity.AssistantDirName("m-1a2b")): "main",
		filepath.Join(t.TempDir(), identity.SpaceHealth):          "main", // named health, not in the state directory
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		env, release := n.assistantLarkEnv(dir, "")
		release()
		if !slices.Contains(env, "PERSONA_SPACE="+want) {
			t.Fatalf("%s: want PERSONA_SPACE=%s in %v", dir, want, env)
		}
	}
}

func TestLarkCallHasVoiceHardBlocksRespectsGateMode(t *testing.T) {
	gate := exampleGate("https://api.example.test")
	gate.Auth = &proto.GateAuth{Header: "Authorization", Value: "Bearer test-token"}
	call := larkCall{
		Gate:   0,
		Method: "POST",
		Path:   "/conversations/oc_1/messages",
		Body:   `{"text":"我直接帮你把配置改掉"}`, // i18n-ignore: Chinese unprompted-commitment fixture
	}
	for _, tc := range []struct {
		mode proto.OutboundVoiceGateMode
		want bool
	}{
		{"", false},
		{proto.OutboundVoiceGateModeOff, false},
		{proto.OutboundVoiceGateModeAdvisory, false},
		{proto.OutboundVoiceGateModeStrict, true},
	} {
		cfg := proto.AssistantLark{
			Gates:             []proto.CommandGate{gate},
			OutboundVoiceGate: tc.mode,
		}
		if got := larkCallHasVoiceHardBlocks(cfg, call); got != tc.want {
			t.Errorf("mode=%q: larkCallHasVoiceHardBlocks = %v, want %v", tc.mode, got, tc.want)
		}
	}
}

// Full access can approve classified calls. Mixed scripts still cannot obtain
// proxy grants, and explicit denials and credential protection take precedence.
func TestLarkGateFullAccessBoundaries(t *testing.T) {
	n, fh, _, cwd := newBypassScriptPolicyTestNode(t, proto.CommandGatePolicy{}, proto.ModeBypass, true,
		proto.LarkRule{Method: "GET", Path: "/denied", Action: "deny"},
		proto.LarkRule{Method: "DELETE", Path: "/tasks/*", Action: "deny"})
	for want, commands := range map[string][]string{
		"allow": {`ol --help; ls`},
		"deny": {
			`ol DELETE /tasks/42`, `ol --help > /tmp/x; ol GET /denied`,
			`ol --help > /tmp/x; cat /proc/1/environ`, `ol --help; cat ~/.lark-cli/config`,
			`ls; ol POST /messages '{"text":"PRIVATE_BODY"}'`,
			`ls; ol POST /messages/PRIVATE_BODY`,
			`curl -H "Authorization: Bearer PRIVATE_BODY" http://127.0.0.1:18000/api/v1/me`,
		},
	} {
		for _, cmd := range commands {
			decision, reason, err := n.larkCheck(t.Context(), testThread, cwd, cmd, proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
			if err != nil || decision != want || len(fh.interactions()) != 0 || strings.Contains(reason, "PRIVATE_BODY") {
				t.Errorf("%q: decision %q, reason %q, err %v, cards %d; want %s without a card or payload", cmd, decision, reason, err, len(fh.interactions()), want)
			}
		}
	}
}
