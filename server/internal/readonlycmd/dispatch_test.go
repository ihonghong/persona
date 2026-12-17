package readonlycmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
)

func TestDispatchReadScope(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	alias := filepath.Join(base, "alias")
	for _, dir := range []string{root, filepath.Join(base, "shared")} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "source.go"), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, ".env"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{alias: root, filepath.Join(root, "hidden"): filepath.Join(root, ".env"), filepath.Join(root, "loop"): "loop"} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	check := func(cwd, cmd string, dispatch, card bool) {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if got := SafeForDispatch(raw, cwd); got != dispatch {
			t.Errorf("dispatch %q = %v", cmd, got)
		}
		if got := Safe(raw, cwd); got != card {
			t.Errorf("card %q = %v", cmd, got)
		}
	}
	check(root, "cat source.go", true, true)
	check(alias, "cat '"+root+"/source.go'", true, false)
	check(root, "cat '"+alias+"/source.go'", true, false)
	for _, cmd := range []string{
		"git -C DIR status",
		"git diff -- DIR/source.go",
		"stat DIR/source.go",
		"sort DIR/source.go",
		"diff DIR/source.go source.go",
		"stat DIR/missing",
	} {
		check(root, strings.ReplaceAll(cmd, "DIR", "'"+alias+"'"), true, false)
		check(alias, strings.ReplaceAll(cmd, "DIR", "'"+root+"'"), true, false)
	}
	check(root, "cat ../shared/missing", true, false)
	for _, cmd := range []string{
		"git --version",
		"git version",
		"git --help",
		"rg --help",
		"grep --version",
		"git status 2>&1 | head",
		"ls >/dev/null",
		"grep x source.go 2>/dev/null",
	} {
		check(root, cmd, true, true)
	}
	for _, cmd := range []string{"find . '(' -name '*.go' -o -name '*.md' ')'", "find . ! -name '*.env'", "find . 2>/dev/null"} {
		check(root, cmd, true, true)
	}
	for _, cmd := range []string{
		"git status --help",
		"git diff --help",
		"git branch --help",
		"git --help checkout",
		"git --exec-path",
		"git --exec-path=/tmp --version",
		"git -c core.pager='touch out' --version",
		"git -c core.fsmonitor='touch out' status",
		"find . ')'",
		"find . '(' -print",
		"find . -execdir touch out ';'",
		"find . -okdir touch out ';'",
		"find . -fprint0 out",
		"find . -fprintf out '%p'",
		"find -H .",
		"find . -name -exec",
		"rg --pre-glob '*.txt' pat .",
		"rg --hostname-bin evil pat .",
		"ls 2>out",
		"cat <out",
		"ls >/dev/null.old",
		"ls >/dev/null\u00a0",
	} {
		check(root, cmd, false, false)
	}
	for _, dir := range []string{filepath.Join(base, "shared"), "../shared"} {
		for _, cmd := range []string{
			"ls -la 'DIR'",
			"grep -rn needle 'DIR'",
			"rg -n needle 'DIR'",
			"rg --files 'DIR'",
			"find 'DIR' -maxdepth 2 -type f -name '*.go' -print",
			"cat 'DIR/source.go' | head -n 2",
		} {
			check(root, strings.ReplaceAll(cmd, "DIR", dir), true, false)
		}
		check(root, "git -C '"+dir+"' status", true, false)
		check(root, "cat '"+dir+"/.env'", false, false)
	}
	for _, arg := range []string{"hidden", "loop", "../shared/.env"} {
		raw, _ := json.Marshal(map[string]string{"command": "cat " + arg})
		if SafeForDispatch(raw, root) {
			t.Errorf("allowed %q", arg)
		}
	}
}

func TestDispatchProtectedPaths(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	home := filepath.Join(base, "home")
	state := filepath.Join(base, "runtime", "custom")
	t.Setenv("HOME", home)
	for _, dir := range []string{root, home, state, filepath.Join(base, "keys", ".ssh")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	ssh := filepath.Join(base, "keys", ".ssh")
	if err := os.WriteFile(filepath.Join(ssh, "config"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	for name, dest := range map[string]string{"link": ssh, "hidden": filepath.Join(ssh, "config"), "device": "/dev/zero", "outside": home, "state": state} {
		if err := os.Symlink(dest, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	deny := func(cwd, cmd string) {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if SafeForDispatch(raw, cwd, state) {
			t.Errorf("allowed %q in %q", cmd, cwd)
		}
	}
	for _, cwd := range []string{"", "relative"} {
		deny(cwd, "cat '"+home+"/file'")
		deny(cwd, "git status")
	}
	for _, cmd := range []string{"find -print", "rg needle", "ls -R", "grep -r needle"} {
		deny(home, cmd)
	}
	for _, name := range []string{
		"link/config",
		"link/missing",
		"link/sub/missing",
		"hidden",
		"state/missing",
		"device",
		"~/.ssh/id_rsa",
		"~/.aws/credentials",
		".persona/hub.json",
		"/proc/self/environ",
		"/etc/passwd",
		"/private/etc/passwd",
		"/dev/zero",
		"/sys/kernel",
		"../home/.config/op/token",
		"../home/.bash_history",
		"../home/.zsh_history",
		"../home/Library/Keychains/login",
	} {
		deny(root, "cat "+name)
	}
	for _, cmd := range []string{
		"sort hidden",
		"uniq hidden",
		"cut -b 1 hidden",
		"nl hidden",
		"tac hidden",
		"rev hidden",
		"diff hidden hidden",
		"cmp hidden hidden",
		"paste hidden",
		"comm hidden hidden",
		"fold hidden",
		"fmt hidden",
		"expand hidden",
		"unexpand hidden",
		"stat hidden",
		"file hidden",
		"shasum hidden",
		"sha1sum hidden",
		"sha256sum hidden",
		"sha512sum hidden",
		"md5sum hidden",
		"git diff -- hidden",
		"git -C outside status",
		"stat outside/missing",
		"sort link/missing",
	} {
		deny(root, cmd)
	}
	deny(root, "ls ../keys -R")
	for _, dir := range []string{"/", "../home", "../keys", "../runtime", "../.."} {
		for _, cmd := range []string{
			"grep -rn '' ",
			"grep --recursive needle ",
			"grep -d recurse needle ",
			"grep --directories=recurse needle ",
			"rg -n needle ",
			"find ",
			"ls -laR ",
			"ls --recursive ",
			"ls --ignore -- -R ",
			"ls -I -- -R ",
		} {
			deny(root, cmd+dir)
		}
	}
	for _, file := range []string{
		"hub.json",
		"credentials.json",
		"auth.json",
		"secrets.json",
		"cert.pem",
		"private.key",
		"id_rsa.pub",
		".env",
		".aws/credentials",
		".persona/data",
		"safe.txt",
	} {
		dir := t.TempDir()
		target := filepath.Join(dir, "nested", file)
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			t.Fatal(err)
		}
		if file == "safe.txt" {
			if err := os.Symlink(ssh, target); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(target, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if file == "safe.txt" {
			deny(root, "cat '"+target+"/config'")
		}
		for _, cmd := range []string{"grep -rS needle ", "grep -rn needle ", "grep -d recurse needle ", "rg -n needle ", "find ", "ls -laR "} {
			deny(root, cmd+"'"+dir+"'")
		}
	}
}

func TestDispatchCustomSpaces(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(base, "plain")
	a, b := filepath.Join(base, "first", "a"), filepath.Join(base, "second", "b")
	for _, dir := range []string{plain, a, b} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "notes"), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	identity.SetTrackDirs(base, map[string]string{a: "qa-first", b: "qa-second"})
	t.Cleanup(func() { identity.SetTrackDirs(base, nil) })
	check := func(cwd, cmd string, want bool) {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if got := SafeForDispatch(raw, cwd); got != want {
			t.Errorf("dispatch %q in %q = %v, want %v", cmd, cwd, got, want)
		}
	}
	for _, cmd := range []string{"cat notes", "ls .", "git status", "rg text .", "find .. -print"} {
		check(a, cmd, true)
	}
	check(base, "rg text .", false)
	check(plain, "cat ../first/a/notes", false)
	check(plain, "find ../first -print", false)
	for _, cwd := range []string{plain, a} {
		for _, cmd := range []string{"cat 'DIR/b/notes'", "rg text 'DIR/b'", "grep -r text 'DIR'", "find 'DIR' -print"} {
			check(cwd, strings.ReplaceAll(cmd, "DIR", filepath.Dir(b)), false)
		}
	}
	if err := os.WriteFile(filepath.Join(a, ".env"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(b, filepath.Join(a, "other")); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"cat .env", "cat other/notes", "rg text other", "find other -print"} {
		check(a, cmd, false)
	}
	check(a, "cat notes", true)
}

func TestReadonlyPersonaToolCLI(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	shared := filepath.Join(base, "shared")
	for _, dir := range []string{root, shared} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "report.json"), []byte(`{"kind":"done","text":"ok"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("SECRET=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shared, "outside.json"), []byte(`{"kind":"done","text":"out"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, ".env"), filepath.Join(root, "hidden.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(shared, "outside.json"), filepath.Join(root, "escape.json")); err != nil {
		t.Fatal(err)
	}

	check := func(cmd string, want bool) {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if got := SafeForDispatch(raw, root); got != want {
			t.Errorf("SafeForDispatch(%q) = %v, want %v", cmd, got, want)
		}
		if got := Safe(raw, root); got != want {
			t.Errorf("Safe(%q) = %v, want %v", cmd, got, want)
		}
	}

	for _, cmd := range []string{
		`personad tool report_to_supervisor '{"kind":"done","text":"Audit complete"}'`,
		`personad tool report_to_supervisor "{\"kind\":\"progress\",\"text\":\"Checking logs\"}"`,
		`personad tool report_to_supervisor -`,
		`echo '{"kind":"done","text":"Audit complete"}' | personad tool report_to_supervisor -`,
		`printf '%s' '{"kind":"done","text":"Audit complete"}' | personad tool report_to_supervisor -`,
		`personad tool report_to_supervisor --schema`,
		`personad tool --schema report_to_supervisor`,
		`personad tool report_to_supervisor --example`,
		`personad tool --example report_to_supervisor`,
		`personad tool report_to_supervisor`,
		`personad tool report_to_supervisor --json-file -`,
		`personad tool report_to_supervisor --json-file=-`,
		`personad tool report_to_supervisor --json-file report.json`,
		`personad tool report_to_supervisor --json-file=report.json`,
		`personad tool a2a_report '{"text":"summary"}'`,
		`personad tool a2a_get '{"id":"msg_1"}'`,
		`personad tool expand_event '{"id":"ev_1"}'`,
		`personad tool report_to_supervisor '{"kind":"done","text":"ok"}' 2>/dev/null`,
	} {
		check(cmd, true)
	}

	for _, cmd := range []string{
		`personad`,
		`personad node`,
		`personad manager`,
		`personad mcp`,
		`personad tool`,
		`personad tool task_plan '{"tasks":[]}'`,
		`personad tool agent_start '{"prompt":"edit"}'`,
		`personad tool agent_send '{"text":"edit"}'`,
		`personad tool todo_decision_add '{"choice":"approve"}'`,
		`personad tool mail_send '{"to":"a@example.com"}'`,
		`personad tool secret_store --from-file -`,
		`personad tool --cli telegram send hi`,
		`personad tool --schema task_plan`,
		`personad tool --example agent_start`,
		`/tmp/personad tool report_to_supervisor '{"kind":"done","text":"ok"}'`,
		`./personad tool report_to_supervisor '{"kind":"done","text":"ok"}'`,
		`PATH=/tmp personad tool report_to_supervisor '{"kind":"done","text":"ok"}'`,
		`env personad tool report_to_supervisor '{"kind":"done","text":"ok"}'`,
		`personad tool report_to_supervisor "$(cat .env)"`,
		`personad tool report_to_supervisor "$PAYLOAD"`,
		`personad tool report_to_supervisor '{"kind":"done","text":"ok"}' > out.txt`,
		`personad tool report_to_supervisor - < /etc/passwd`,
		`personad tool report_to_supervisor '{"kind":"done","text":"ok"}' ; touch pwned`,
		`personad tool report_to_supervisor --json-file /etc/passwd`,
		`personad tool report_to_supervisor --json-file .env`,
		`personad tool report_to_supervisor --json-file ../shared/outside.json`,
		`personad tool report_to_supervisor --json-file=~/.ssh/id_rsa`,
		`personad tool report_to_supervisor 'not-json'`,
		`personad tool report_to_supervisor '[]'`,
		`personad tool report_to_supervisor 'null'`,
		`personad tool report_to_supervisor --tag work '{"kind":"done"}'`,
		`personad tool report_to_supervisor '{"kind":"done"}' extra`,
		`personad tool report_to_supervisor --json-file`,
	} {
		check(cmd, false)
	}

	// Symlinks to credentials or outside workspace must fail SafeForDispatch even when named *.json inside workspace.
	for _, cmd := range []string{
		`personad tool report_to_supervisor --json-file hidden.json`,
		`personad tool report_to_supervisor --json-file escape.json`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if SafeForDispatch(raw, root) {
			t.Errorf("SafeForDispatch(%q) = true, want false for symlink escape", cmd)
		}
	}
}

func TestReadonlyFindFalsePositives(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	outside := filepath.Join(base, "outside")
	for _, dir := range []string{root, outside} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "ref.txt"), []byte("ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("SECRET=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "ext.txt"), []byte("ext\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, ".env"), filepath.Join(root, "env-link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "ext.txt"), filepath.Join(root, "ext-link.txt")); err != nil {
		t.Fatal(err)
	}

	check := func(cmd string, want bool) {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if got := Safe(raw, root); got != want {
			t.Errorf("Safe(%q) = %v, want %v", cmd, got, want)
		}
		if got := SafeForDispatch(raw, root); got != want {
			t.Errorf("SafeForDispatch(%q) = %v, want %v", cmd, got, want)
		}
	}

	for _, cmd := range []string{
		`find . -mtime -7 -type f`,
		`find . -mmin -30 -and -not -path '*/vendor/*'`,
		`find . -atime +30 -or -ctime -1`,
		`find . -amin -15 -cmin +5`,
		`find . -size +1M -size -100M`,
		`find . -size -10k -ls`,
		`find . -perm -0111 -type f`,
		`find . -perm /u+x -type f`,
		`find . -perm u=rw,go=r`,
		`find . -perm -o= -type f`,
		`find . -perm u=,go=`,
		`find . -perm =`,
		`find . -newermt '2026-01-01' -type f`,
		`find . -newermt '-1 hour' -type f`,
		`find . -newerat '-2 days' -newerct '-30 minutes' -newerBt '-1 day'`,
		`find . -newerat '2026-01-01' -newerct '2026-01-01'`,
		`find . -newer ref.txt -type f`,
		`find . -anewer ref.txt -cnewer ref.txt -samefile ref.txt`,
		`find . -wholename '*src*' -iwholename '*GO*'`,
		`find . -regex '.*\.go' -iregex '.*\.md'`,
		`find . -regextype posix-extended -regex '.*\.(go|ts)'`,
		`find . -lname '*.go' -ilname '*.md' -xtype f`,
		`find . -links +1 -inum 12345 -uid 0 -gid 0 -used -7`,
		`find . -user root -group wheel -fstype apfs`,
		`find . -maxdepth 2 -depth -xdev -mount -readable -writable -executable`,
		`find . -nogroup -or -nouser`,
		`find . -daystart -noleaf -nowarn -ignore_readdir_race -true -print -quit`,
		`find . -printf '%T+ %p\n'`,
		`find -P . -name '*.go'`,
		`find -E . -regex '.*\.(go|ts)'`,
		`find -O2 . -name '*.go'`,
		`find -P -maxdepth 1 -type f`,
	} {
		check(cmd, true)
	}

	for _, cmd := range []string{
		`find -L . -name '*.go'`,
		`find -H . -name '*.go'`,
		`find -O9 . -name '*.go'`,
		`find . -P -name '*.go'`,
		`find . -mtime -exec`,
		`find . -size -exec`,
		`find . -perm -exec`,
		`find . -perm -`,
		`find . -maxdepth -1`,
		`find . -newermt`,
		`find . -newermt ""`,
		`find . -newermt '-1 hour' -delete`,
		`find . -printf -exec`,
		`find . -newer .env`,
		`find . -newer ../.env`,
		`find . -samefile /etc/passwd`,
		`find . -anewer ~/.ssh/id_rsa`,
		`find . -fprintf out.txt '%p\n'`,
		`find . -fls out.txt`,
		`find . -files0-from list.txt`,
		`find . -mtime -7 -delete`,
		`find . -mtime -7 -exec rm {} ';'`,
	} {
		check(cmd, false)
	}

	for _, cmd := range []string{
		`find . -newer env-link.txt`,
		`find . -samefile env-link.txt`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if SafeForDispatch(raw, root) {
			t.Errorf("SafeForDispatch(%q) = true, want false for credential symlink", cmd)
		}
	}
	sshDir := filepath.Join(root, ".ssh")
	if err := os.Mkdir(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	rawImplicit, _ := json.Marshal(map[string]string{"command": `find -P -maxdepth 1 -type f`})
	if Safe(rawImplicit, sshDir) || SafeForDispatch(rawImplicit, sshDir) {
		t.Error("expected find -P without explicit path inside guarded .ssh dir to be blocked")
	}
}
