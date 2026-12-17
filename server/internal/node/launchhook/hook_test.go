package launchhook

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func setTestOS(t *testing.T, goos string) {
	t.Helper()
	old := hookGOOS
	t.Cleanup(func() { hookGOOS = old })
	hookGOOS = goos
	t.Setenv(EnvVar, "")
	t.Setenv(TimeoutEnvVar, "")
}

func writeHook(t *testing.T, dir, name, body string, perm os.FileMode) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), perm); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, perm); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestApplyDefaultOff(t *testing.T) {
	for _, goos := range []string{"linux", "darwin", "windows"} {
		for _, val := range []string{"", "off", "OFF", "0", "false", "no"} {
			t.Run(goos+"/"+val, func(t *testing.T) {
				setTestOS(t, goos)
				if val != "" {
					t.Setenv(EnvVar, val)
				}
				argv := []string{"claude", "--model", "m"}
				env := []string{"PATH=/usr/bin:/bin", "KEEP=1"}
				exe, gotArgv, gotEnv, wrapped, err := Apply(context.Background(), "launch", "claude", "work", "/opt/bin/claude", argv, env, "/tmp", "/home/u", "/home/u/.persona")
				if err != nil {
					t.Fatalf("default off returned error: %v", err)
				}
				if wrapped || exe != "/opt/bin/claude" || !slices.Equal(gotArgv, argv) || !slices.Equal(gotEnv, env) {
					t.Fatalf("default off modified launch: wrapped=%v exe=%q argv=%q env=%q", wrapped, exe, gotArgv, gotEnv)
				}
				if prefix := CommandPrefix(func(s string) string { return s }); prefix != "" {
					t.Fatalf("CommandPrefix when off = %q, want empty", prefix)
				}
			})
		}
	}
}

func TestApplyWrapAndPassthrough(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell hook test")
	}
	setTestOS(t, "linux")
	hookDir := t.TempDir()
	_ = os.Chmod(hookDir, 0o700)
	reqCapture := filepath.Join(hookDir, "req.json")
	wrapHook := writeHook(t, hookDir, "wrap.sh", `
cat > "`+reqCapture+`"
cat <<'JSON'
{
  "action": "wrap",
  "exe": "/usr/bin/bwrap",
  "argv": [
    "/usr/bin/bwrap",
    "--dev-bind", "/", "/",
    "--unshare-pid", "--proc", "/proc", "--die-with-parent",
    "--tmpfs", "/controlled/repo", "--remount-ro", "/controlled/repo",
    "--ro-bind", "/dev/null", "/controlled/cred",
    "--tmpfs", "/run/kernel", "--ro-bind", "/run/kernel/l1.sock", "/run/kernel/l1.sock", "--remount-ro", "/run/kernel",
    "--", "/opt/bin/claude", "--model", "m"
  ],
  "env_set": {
    "KERNEL_L1_SOCKET": "/run/kernel/l1.sock"
  },
  "env_unset": [
    "CONTROLLED_SECRET"
  ]
}
JSON
`, 0o700)

	inArgv := []string{"claude", "--model", "m"}
	inEnv := []string{
		"PATH=/usr/bin:/bin",
		"HOME=/home/u",
		"PERSONA_HOME=/home/u/.persona",
		"CONTROLLED_SECRET=top-secret",
		EnvVar + "=" + wrapHook,
		TimeoutEnvVar + "=5s",
	}
	exe, gotArgv, gotEnv, wrapped, err := Apply(context.Background(), "launch", "claude", "ext-claude", "/opt/bin/claude", inArgv, inEnv, "/work", "/home/u", "/home/u/.persona")
	if err != nil {
		t.Fatalf("wrap failed: %v", err)
	}
	if !wrapped || exe != "/usr/bin/bwrap" || len(gotArgv) == 0 || gotArgv[0] != "/usr/bin/bwrap" {
		t.Fatalf("unexpected wrapped output: wrapped=%v exe=%q argv=%q", wrapped, exe, gotArgv)
	}
	if slices.Contains(gotEnv, "CONTROLLED_SECRET=top-secret") {
		t.Errorf("controlled secret not unset: %q", gotEnv)
	}
	if !slices.Contains(gotEnv, "KERNEL_L1_SOCKET=/run/kernel/l1.sock") {
		t.Errorf("kernel socket env missing: %q", gotEnv)
	}
	if !slices.Contains(gotEnv, "PERSONA_HOME=/home/u/.persona") || !slices.Contains(gotEnv, "PATH=/usr/bin:/bin") {
		t.Errorf("host/Persona receipt env not preserved: %q", gotEnv)
	}
	for _, kv := range gotEnv {
		if strings.HasPrefix(kv, EnvVar+"=") || strings.HasPrefix(kv, TimeoutEnvVar+"=") {
			t.Errorf("hook env leaked to child: %q", kv)
		}
	}

	rawReq, err := os.ReadFile(reqCapture)
	if err != nil {
		t.Fatal(err)
	}
	var req hookRequest
	if err := json.Unmarshal(rawReq, &req); err != nil {
		t.Fatal(err)
	}
	if req.Version != 1 || req.Where != "launch" || req.Agent != "claude" || req.Launcher != "ext-claude" || req.Exe != "/opt/bin/claude" || req.OS != "linux" {
		t.Errorf("unexpected request metadata: %+v", req)
	}
	if !slices.Equal(req.Argv, inArgv) || req.Env["CONTROLLED_SECRET"] != "top-secret" {
		t.Errorf("unexpected request argv/env: %+v", req)
	}

	fullEnvHook := writeHook(t, hookDir, "fullenv.sh", `
cat >/dev/null
printf '{"action":"wrap","exe":"/usr/bin/bwrap","argv":["/usr/bin/bwrap","--","/opt/bin/claude"],"env":{"PATH":"/usr/bin","KERNEL_L1_SOCKET":"/run/k/l1.sock","PERSONA_LAUNCH_EXEC_HOOK":"/strip"}}\n'
`, 0o700)
	_, _, replacedEnv, wrapped, err := Apply(context.Background(), "launch", "claude", "ext-claude", "/opt/bin/claude", inArgv, []string{
		"DROP_ME=1",
		EnvVar + "=" + fullEnvHook,
	}, "/work", "/home/u", "/home/u/.persona")
	if err != nil || !wrapped {
		t.Fatalf("full env wrap failed: wrapped=%v err=%v", wrapped, err)
	}
	if want := []string{"KERNEL_L1_SOCKET=/run/k/l1.sock", "PATH=/usr/bin"}; !slices.Equal(replacedEnv, want) {
		t.Fatalf("replaced env = %q, want %q", replacedEnv, want)
	}

	passHook := writeHook(t, hookDir, "pass.sh", `
cat >/dev/null
printf '{"action":"passthrough"}\n'
`, 0o700)
	pExe, pArgv, pEnv, pWrapped, err := Apply(context.Background(), "launch", "claude", "l2-internal", "/opt/bin/claude", inArgv, []string{
		"KEEP=yes",
		EnvVar + "=" + passHook,
	}, "/work", "/home/u", "/home/u/.persona")
	if err != nil || pWrapped || pExe != "/opt/bin/claude" || !slices.Equal(pArgv, inArgv) || !slices.Contains(pEnv, "KEEP=yes") {
		t.Fatalf("passthrough altered launch: wrapped=%v exe=%q argv=%q env=%q err=%v", pWrapped, pExe, pArgv, pEnv, err)
	}
}

func TestApplyFailClosed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell hook test")
	}
	setTestOS(t, "linux")
	hookDir := t.TempDir()
	_ = os.Chmod(hookDir, 0o700)
	nonZero := writeHook(t, hookDir, "fail.sh", `echo "boom" >&2; exit 2`, 0o700)
	slow := writeHook(t, hookDir, "slow.sh", `sleep 5`, 0o700)
	badJSON := writeHook(t, hookDir, "badjson.sh", `printf '{not json'`, 0o700)
	unknownField := writeHook(t, hookDir, "unknown.sh", `printf '{"action":"passthrough","extra":1}\n'`, 0o700)
	trailing := writeHook(t, hookDir, "trailing.sh", `printf '{"action":"passthrough"}{"action":"passthrough"}\n'`, 0o700)
	deny := writeHook(t, hookDir, "deny.sh", `printf '{"action":"deny","reason":"controlled cwd"}\n'`, 0o700)
	badAction := writeHook(t, hookDir, "badaction.sh", `printf '{"action":"allow"}\n'`, 0o700)
	badPass := writeHook(t, hookDir, "badpass.sh", `printf '{"action":"passthrough","exe":"/bin/true"}\n'`, 0o700)
	relExe := writeHook(t, hookDir, "relexe.sh", `printf '{"action":"wrap","exe":"bwrap","argv":["bwrap"]}\n'`, 0o700)
	emptyArgv := writeHook(t, hookDir, "emptyargv.sh", `printf '{"action":"wrap","exe":"/usr/bin/bwrap","argv":[]}\n'`, 0o700)
	mixedEnv := writeHook(t, hookDir, "mixedenv.sh", `printf '{"action":"wrap","exe":"/usr/bin/bwrap","argv":["/usr/bin/bwrap"],"env":{"A":"1"},"env_set":{"B":"2"}}\n'`, 0o700)
	badEnvKey := writeHook(t, hookDir, "badenvkey.sh", `printf '{"action":"wrap","exe":"/usr/bin/bwrap","argv":["/usr/bin/bwrap"],"env_set":{"BAD-KEY":"1"}}\n'`, 0o700)
	notExec := writeHook(t, hookDir, "notexec.sh", `printf '{"action":"passthrough"}\n'`, 0o600)
	worldWritable := writeHook(t, hookDir, "world.sh", `printf '{"action":"passthrough"}\n'`, 0o777)

	symlinkPath := filepath.Join(hookDir, "link.sh")
	if err := os.Symlink(deny, symlinkPath); err != nil {
		t.Fatal(err)
	}
	unsafeDir := filepath.Join(t.TempDir(), "unsafe")
	if err := os.MkdirAll(unsafeDir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(unsafeDir, 0o777); err != nil {
		t.Fatal(err)
	}
	inUnsafeDir := writeHook(t, unsafeDir, "ok.sh", `printf '{"action":"passthrough"}\n'`, 0o700)

	cases := []struct {
		name    string
		hook    string
		timeout string
		wantErr string
	}{
		{"relative path", "relative/hook.sh", "", "absolute path"},
		{"missing file", filepath.Join(hookDir, "missing.sh"), "", "unavailable"},
		{"symlink rejected", symlinkPath, "", "regular executable file"},
		{"not executable", notExec, "", "not executable"},
		{"world writable file", worldWritable, "", "group- or world-writable"},
		{"world writable parent", inUnsafeDir, "", "writable by other users"},
		{"invalid timeout", deny, "bogus", "positive duration"},
		{"timeout exceeds cap", deny, "90s", "positive duration"},
		{"non-zero exit", nonZero, "", "boom"},
		{"timeout kills hook", slow, "150ms", "timed out"},
		{"malformed JSON", badJSON, "", "invalid JSON"},
		{"unknown JSON field", unknownField, "", "invalid JSON"},
		{"trailing JSON data", trailing, "", "trailing data"},
		{"explicit deny", deny, "", "controlled cwd"},
		{"unknown action", badAction, "", "unsupported action"},
		{"passthrough with exe", badPass, "", "must not set"},
		{"relative wrap exe", relExe, "", "absolute exe"},
		{"empty wrap argv", emptyArgv, "", "non-empty argv"},
		{"mixed env and env_set", mixedEnv, "", "cannot combine"},
		{"invalid env key", badEnvKey, "", "invalid environment key"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := []string{EnvVar + "=" + tc.hook}
			if tc.timeout != "" {
				env = append(env, TimeoutEnvVar+"="+tc.timeout)
			}
			start := time.Now()
			_, _, _, _, err := Apply(context.Background(), "launch", "claude", "work", "/opt/bin/claude", []string{"claude"}, env, "/work", "/home/u", "/home/u/.persona")
			if err == nil {
				t.Fatalf("expected fail-closed error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %q, want substring %q", err.Error(), tc.wantErr)
			}
			if tc.name == "timeout kills hook" && time.Since(start) > 2*time.Second {
				t.Errorf("timed-out hook did not exit promptly: %s", time.Since(start))
			}
		})
	}
}

func TestPlatformBoundary(t *testing.T) {
	for _, goos := range []string{"darwin", "windows"} {
		t.Run(goos+"/off stays unbricked", func(t *testing.T) {
			setTestOS(t, goos)
			exe, argv, env, wrapped, err := Apply(context.Background(), "launch", "claude", "work", "/opt/bin/claude", []string{"claude"}, []string{"K=v"}, "/work", "/home/u", "/home/u/.persona")
			if err != nil || wrapped || exe != "/opt/bin/claude" || !slices.Equal(argv, []string{"claude"}) || !slices.Equal(env, []string{"K=v"}) {
				t.Fatalf("off on %s changed launch: wrapped=%v exe=%q argv=%q env=%q err=%v", goos, wrapped, exe, argv, env, err)
			}
		})
		t.Run(goos+"/configured fails closed", func(t *testing.T) {
			setTestOS(t, goos)
			_, _, _, _, err := Apply(context.Background(), "launch", "claude", "work", "/opt/bin/claude", []string{"claude"}, []string{
				EnvVar + "=/opt/hooks/launch-hook",
			}, "/work", "/home/u", "/home/u/.persona")
			if err == nil || !strings.Contains(err.Error(), "requires linux") || !strings.Contains(err.Error(), goos) {
				t.Fatalf("expected clear non-Linux fail-closed error, got: %v", err)
			}
		})
	}
}

func TestCommandPrefixAndRefuseBareResumeArgv(t *testing.T) {
	setTestOS(t, "linux")
	t.Setenv(EnvVar, "/opt/hooks/launch-hook")
	t.Setenv(TimeoutEnvVar, "15s")
	prefix := CommandPrefix(func(s string) string { return `"` + s + `"` })
	want := `PERSONA_LAUNCH_EXEC_HOOK="/opt/hooks/launch-hook" PERSONA_LAUNCH_EXEC_HOOK_TIMEOUT="15s" `
	if prefix != want {
		t.Fatalf("CommandPrefix = %q, want %q", prefix, want)
	}
	argv := RefuseBareResumeArgv()
	if len(argv) != 2 || argv[0] != "eval" || strings.Contains(argv[1], "'") || !strings.Contains(argv[1], EnvVar) {
		t.Fatalf("unexpected RefuseBareResumeArgv: %q", argv)
	}
}
