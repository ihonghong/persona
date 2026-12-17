package readonlycmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestUnifiedDispatch(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, ".claude", "worktrees", "demo", "src")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	for want, lines := range map[bool][]string{
		true: {"git status",
			"git diff -- source.go",
			"git -h",
			"git status -h",
			"git ls-remote origin",
			"git config --get core.bare",
			"git config --get user.name",
			"LC_ALL=C grep -n foo source.go | sed -n '1,10p'",
			"rg foo | awk '{print $1}'",
			"cat source.go",
			"find . -name '*.go'",
			"tree -L 2 .",
			"yq '.a' data.yaml",
			"jq '.items[] | .name' data.json",
			"which git",
			"type git",
			"command -V git",
			"docker logs --tail 5 app",
			"docker compose ps",
			"kubectl get pods -A",
			"lsof -nP -iTCP:80 -sTCP:LISTEN",
			"personad version",
			"personad node doctor",
			"gh api /repos/o/r/issues",
			"gh api -X GET repos/o/r",
			"gh api --method=HEAD https://api.github.com/repos/o/r",
		},
		false: {"git status --help",
			"git help checkout",
			"git -c core.pager=x --version",
			"git config --file ../outside --list",
			"git config --file .env --list",
			"git -C ~/.ssh status",
			"git -C ~/.persona log",
			"cat .env",
			"cat .claude/config",
			"cat ../other",
			"cat ../../other/file",
			"cat ~/.claude/credentials.json",
			"tool --help && rm -rf /",
			"sed -i s/a/b/ f",
			"sed -n '1w out' f",
			"sed -n '1e sh'",
			"awk 'BEGIN{system(1)}'",
			"awk '{print > out}'",
			"awk '{getline}'",
			"jq --rawfile k .env .",
			"jq env",
			"yq -i '.a=1' f",
			"yq 'load(x)'",
			"ps auxe",
			"docker rm app",
			"docker exec app id",
			"docker run app",
			"docker cp app x",
			"docker build .",
			"docker logs --follow app",
			"kubectl get pods,sec",
			"kubectl get secrets",
			"kubectl get pods --kubeconfig .kube/config",
			"lsof -r",
			"tree -R",
			"tree --output out",
			"git status | tool --help",
			"cat data | jq . other",
			"gh api /x --field a=b",
			"gh api /x --raw-field a=b",
			"gh api /x --method POST",
			"awk -f script",
			"sed -n 1r",
			"yq env",
			"docker logs -f app",
			"kubectl get secret -o yaml",
			"kubectl get pods,secrets",
			"kubectl get sec/a",
			"kubectl get --raw /api",
			"kubectl logs -f pod",
			"kubectl --kubeconfig ~/.kube/prod get pods",
			"tree -l",
			"tree -o out",
			"lsof -r",
			"personad node doctor --fix",
			"gh api /repos/o/r -f title=x",
			"gh api /x -F body=@file",
			"gh api /x --input data",
			"gh api -X DELETE /x",
			"gh api https://example.com/x",
		},
	} {
		for _, line := range lines {
			raw, _ := json.Marshal(map[string]string{"command": line})
			v := EvaluateForDispatch(raw, root, nil)
			if v.Allowed != want {
				t.Errorf("%s: %+v", line, v)
			}
		}
	}
}

func TestExternalScanBudget(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	for i := 0; i < 5001; i++ {
		if err := os.WriteFile(filepath.Join(other, strconv.Itoa(i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	raw, _ := json.Marshal(map[string]string{"command": "rg needle '" + other + "'"})
	if !SafeForDispatch(raw, root) {
		t.Fatal("rejected ordinary external tree")
	}
	if err := os.WriteFile(filepath.Join(other, ".env"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if SafeForDispatch(raw, root) {
		t.Fatal("accepted tree with credentials")
	}
}

func TestWorktreeRootBoundary(t *testing.T) {
	parent := filepath.Join(t.TempDir(), ".claude", "worktrees")
	root := filepath.Join(parent, "one")
	other := filepath.Join(parent, "two")
	for _, dir := range []string{root, other} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, arg := range []string{root + "/source.go", other + "/source.go", root + "/.claude/config", root + "/.env"} {
		raw, _ := json.Marshal(map[string]string{"command": "cat '" + arg + "'"})
		want := arg == root+"/source.go"
		if SafeForDispatch(raw, root) != want || Safe(raw, root) != want {
			t.Errorf("boundary for %s", arg)
		}
	}
}

func TestWorktreeRootBoundarySymlinkedParent(t *testing.T) {
	base := t.TempDir()
	realBase := filepath.Join(base, "real")
	aliasBase := filepath.Join(base, "alias")
	realParent := filepath.Join(realBase, ".claude", "worktrees")
	realRoot := filepath.Join(realParent, "one")
	realOther := filepath.Join(realParent, "two")
	for _, dir := range []string{realRoot, realOther} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(realBase, aliasBase); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realRoot, "source.go"), []byte("package main\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realOther, "secret.go"), []byte("package other\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(realOther, "secret.go"), filepath.Join(realRoot, "escape_link.go")); err != nil {
		t.Fatal(err)
	}

	aliasRoot := filepath.Join(aliasBase, ".claude", "worktrees", "one")
	aliasOther := filepath.Join(aliasBase, ".claude", "worktrees", "two")

	cases := []struct {
		name string
		arg  string
		want bool
	}{
		{"lexical_file", filepath.Join(aliasRoot, "source.go"), true},
		{"physical_file", filepath.Join(realRoot, "source.go"), true},
		{"relative_file", "source.go", true},
		{"sibling_worktree_lexical", filepath.Join(aliasOther, "secret.go"), false},
		{"sibling_worktree_physical", filepath.Join(realOther, "secret.go"), false},
		{"symlink_to_sibling_worktree", filepath.Join(aliasRoot, "escape_link.go"), false},
		{"nested_claude_dir", filepath.Join(aliasRoot, ".claude", "config"), false},
		{"dotenv_file", filepath.Join(aliasRoot, ".env"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"command": "cat '" + tc.arg + "'"})
			if got := SafeForDispatch(raw, aliasRoot); got != tc.want {
				t.Errorf("SafeForDispatch(%q, %q) = %v, want %v", tc.arg, aliasRoot, got, tc.want)
			}
		})
	}
}

func TestInspectionBoundaries(t *testing.T) {
	root := t.TempDir()
	for want, lines := range map[bool][]string{
		true: {
			"example --help", "example --version", "gh pr view --help", "kubectl get -h", "docker help ps", "personad -V",
			"git config --get user.email", "git config --get core.ignorecase", "git config --get init.defaultbranch",
			"git status | sort -k 2", "ps aux | cut -d ' ' -f 1", "cat file | cut -d : -f 1", "cat file | cut -f 1",
			"git log | uniq -w 10", "cat file | nl -b a", "cat file | expand -t 4", "cat file | unexpand -t 8",
			"grep -rn word .", "rg -S word .", "docker stats --no-stream", "docker inspect --format '{{.Image}}' app",
		},
		false: {
			"rmdir d1 -h", "script out1 -h", "mkfifo pipe1 -h", "sqlite3 help VACUUM", "pbcopy help", "pbpaste --version",
			"example -h", "example help delete", "example target --help", "example -V", "rmdir --help", "script --version",
			"grep -rS word .", "grep -rO word .", "grep -rp word .", "grep --dereference word .", "grep --dereference-recursive word .",
			"git config --list", "git config --get http.extraheader", "git config --get remote.origin.url", "git config --get credential.helper",
			"git config --get core.sshcommand", "git config --get core.fsmonitor", "git config --get core.askpass", "git config --get url.foo.insteadOf",
			"docker inspect app", "docker inspect --format '{{.Config.Env}}' app", "docker stats", "kubectl get pods,ExternalSecrets",
			"gh api ~/.ssh/id_rsa", "cat file | sort -k 2 .env", "cat file | sort -o out", "cat file | cut -f 1 other",
			"cat file | uniq -w 10 other", "cat file | nl -b a other", "cat file | expand -t 4 other", "cat file | unexpand -t 8 other",
		},
	} {
		for _, line := range lines {
			raw, _ := json.Marshal(map[string]string{"command": line})
			if v := EvaluateForDispatch(raw, root, nil); v.Allowed != want {
				t.Errorf("%s: %+v, want %t", line, v, want)
			}
			if Safe(raw, root) != want {
				t.Errorf("card %s: want %t", line, want)
			}
		}
	}
}

func TestLinkedTreeAndGitDirectoryBoundaries(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "work")
	tree := filepath.Join(base, "tree")
	state := filepath.Join(base, "runtime", "state")
	for _, dir := range []string{root, tree, state, filepath.Join(base, ".ssh")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{filepath.Join(tree, "source"), filepath.Join(base, ".ssh", "id_rsa")} {
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(line string, want bool) {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"command": line})
		if v := EvaluateForDispatch(raw, root, nil, state); v.Allowed != want {
			t.Errorf("%s: %+v, want %t", line, v, want)
		}
	}
	check("git -C / status", false)
	check("git -C ../runtime status", false)
	check("git -C ../tree status", true)
	check("git -C ../tree config --list", false)
	for _, tc := range []struct {
		target string
		want   bool
	}{
		{"source", true}, {"../.ssh/id_rsa", false}, {"../runtime/state", false}, {"../work", false},
	} {
		link := filepath.Join(tree, "link")
		if err := os.Symlink(tc.target, link); err != nil {
			t.Fatal(err)
		}
		check("grep -rn word ../tree", tc.want)
		check("rg word ../tree", tc.want)
		check("grep -rS word ../tree", false)
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReadOnlyStreamFiltersFindTreeDuDf(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "work")
	secretDir := filepath.Join(base, "secret")
	for _, d := range []string{root, secretDir} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "source.go"), []byte("package main\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secretDir, ".env"), []byte("KEY=1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	allowed := []string{
		"git status | tail -n +2 | awk '{print $NF}'",
		"git log --oneline | grep -o 'fix' | wc -l -w",
		"git diff | grep -C 2 'func' | head -c 200",
		"git diff | sed 's/foo/bar/g'",
		"cat source.go | sed -n '/package/p'",
		"cat source.go | awk -F: '{print $1}'",
		"sed 's/foo/bar/g' source.go",
		"sed -n '/package/p' source.go",
		"awk -F: '{print $1}' source.go",
		"find . -path '*/node_modules' -prune -o -name '*.go' -print",
		"find . -not -name '*.bak' -type f",
		"tree -L 2 -I node_modules --dirsfirst --noreport .",
		"tree -P '*.go' --gitignore --prune .",
		"du -hs .",
		"du -d 1 -h .",
		"du --max-depth=1 -h .",
		"du -shc .",
		"df -hT",
		"df -P",
	}
	for _, line := range allowed {
		raw, _ := json.Marshal(map[string]string{"command": line})
		if v := EvaluateForDispatch(raw, root, nil); !v.Allowed {
			t.Errorf("dispatch %q = %+v, want allowed", line, v)
		}
		if !Safe(raw, root) {
			t.Errorf("card %q = false, want true", line)
		}
	}

	refused := []string{
		"cat source.go | sed -n '/package/p' .env",
		"cat source.go | awk -F: '{print $1}' .env",
		"sed 's/foo/bar/g' .env",
		"sed -i 's/foo/bar/g' source.go",
		"awk -F: '{print $1}' .env",
		"tree -I node_modules ../secret",
		"tree -o out.txt .",
		"du -L -h .",
		"du --dereference .",
		"du -d -1 .",
		"du -hs ../secret",
		"find . -not -name '*.bak' -delete",
	}
	for _, line := range refused {
		raw, _ := json.Marshal(map[string]string{"command": line})
		if v := EvaluateForDispatch(raw, root, nil); v.Allowed {
			t.Errorf("dispatch %q = allowed, want denied", line)
		}
	}
	for _, line := range []string{"tree -I node_modules ..", "du -hs .."} {
		raw, _ := json.Marshal(map[string]string{"command": line})
		if Safe(raw, root) {
			t.Errorf("card %q = true, want false", line)
		}
	}
}

func TestReadOnlyPsDockerPipedStagesAndDuDfFalsePositives(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "work")
	secretDir := filepath.Join(base, "secret")
	for _, d := range []string{root, secretDir} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "source.go"), []byte("package main\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secretDir, ".env"), []byte("KEY=1\n"), 0600); err != nil {
		t.Fatal(err)
	}

	allowed := []string{
		"ps -eo pid,comm --no-headers",
		"ps -axo pid,command",
		"ps auxww",
		"ps --pid=1234 --format=pid,comm",
		"docker ps -aq",
		"docker logs -t -n 50 app",
		"docker compose ps -aq",
		"git log --oneline | tac",
		"cat source.go | fold -s -w 80",
		"cat source.go | fmt -w 80",
		"du -sb .",
		"du -sg .",
		"df -hl",
		"df -g",
	}
	for _, line := range allowed {
		raw, _ := json.Marshal(map[string]string{"command": line})
		if v := EvaluateForDispatch(raw, root, nil); !v.Allowed {
			t.Errorf("dispatch %q = %+v, want allowed", line, v)
		}
		if !Safe(raw, root) {
			t.Errorf("card %q = false, want true", line)
		}
	}

	refused := []string{
		"ps auxe",
		"ps -E",
		"ps -eE",
		"docker logs -f app",
		"docker logs -ft app",
		"git log --oneline | tac source.go",
		"cat source.go | fold -w 80 source.go",
		"cat source.go | fmt -w 80 ../secret/.env",
		"du -sb ../secret",
		"df -hl ../secret/.env",
	}
	for _, line := range refused {
		raw, _ := json.Marshal(map[string]string{"command": line})
		if v := EvaluateForDispatch(raw, root, nil); v.Allowed {
			t.Errorf("dispatch %q = allowed, want denied", line)
		}
	}
	for _, line := range []string{"du -sb ..", "df -hl .."} {
		raw, _ := json.Marshal(map[string]string{"command": line})
		if Safe(raw, root) {
			t.Errorf("card %q = true, want false", line)
		}
	}
}

func TestReadOnlyRipgrepPasteStdinDuExplicitAndMultiFileFilterFalsePositives(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "work")
	sub := filepath.Join(root, "sub")
	if err := os.MkdirAll(sub, 0700); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		filepath.Join(root, "a.go"),
		filepath.Join(root, "b.go"),
		filepath.Join(root, "a.json"),
		filepath.Join(root, "b.json"),
		filepath.Join(root, "a.yaml"),
		filepath.Join(root, "b.yaml"),
		filepath.Join(sub, "item.txt"),
	} {
		if err := os.WriteFile(p, []byte("ok\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}

	allowed := []string{
		"git log --oneline | rg -S fix",
		"git log --oneline | rg --smart-case --no-line-number fix",
		"git log --oneline | rg --color never fix",
		"git diff | grep -a -P 'func'",
		"cat a.yaml | yq '.a'",
		"git log --oneline | paste -sd, -",
		"git log --oneline | paste -s -d ',' -",
		"git log --oneline | paste -s",
		"git log --oneline | paste -d ',' - -",
		"git log --oneline | sort -u -",
		"git log --oneline | cut -d ' ' -f 1 -",
		"cat a.go | nl -ba -",
		"cat a.go | uniq -c -",
		"sed -n '1,20p' a.go b.go",
		"sed -n '1,20p' -- a.go",
		"sed -e '1p' -e '2p' a.go b.go",
		"jq -r '.name' a.json b.json",
		"jq -r '.name' -- a.json b.json",
		"awk -F: '{print $1}' a.go b.go",
		"awk -F: '{print $1}' -- a.go",
		"yq '.a' a.yaml b.yaml",
		"yq '.a' -- a.yaml",
		"du -sh sub",
	}
	for _, line := range allowed {
		raw, _ := json.Marshal(map[string]string{"command": line})
		if v := EvaluateForDispatch(raw, root, nil); !v.Allowed {
			t.Errorf("dispatch %q = %+v, want allowed", line, v)
		}
		if !Safe(raw, root) {
			t.Errorf("card %q = false, want true", line)
		}
	}

	// When cwd is an ancestor of a runtime state directory, explicit `du -sh sub` must not
	// be blocked by an unnecessary recursive check of `.`, while `du -sh .`, `du -sh`, and
	// `du -sh state` remain denied.
	stateDir := filepath.Join(root, "runtime-state")
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		cmd  string
		want bool
	}{
		{"du -sh sub", true},
		{"du -sh .", false},
		{"du -sh", false},
		{"du -sh runtime-state", false},
	} {
		raw, _ := json.Marshal(map[string]string{"command": tc.cmd})
		if v := EvaluateForDispatch(raw, root, nil, stateDir); v.Allowed != tc.want {
			t.Errorf("dispatch with nested stateDir %q = %+v, want %t", tc.cmd, v, tc.want)
		}
	}

	refused := []string{
		"cat a.yaml | yq '.a' b.yaml",
		"cat a.go | paste -sd, - .env",
		"cat a.go | paste -sd, - b.go",
		"cat a.go | paste -- -",
		"cat a.go | sort -- -",
		"cat a.go | uniq -c - -",
		"sed -n '1,20p' a.go .env",
		"sed -n '1,20p' -- .env",
		"sed -n '1,20p' a.go -i",
		"sed -e '1p' -f script.sed a.go",
		"jq -r '.name' a.json .env",
		"jq -r '.name' --rawfile k .env",
		"awk -F: '{print $1}' a.go OFS=x",
		"awk -F: '{print $1}' -- OFS=x",
		"awk -F: '{print $1}' a.go .env",
		"yq '.a' a.yaml .env",
		"yq '.a' -i a.yaml",
	}
	for _, line := range refused {
		raw, _ := json.Marshal(map[string]string{"command": line})
		if v := EvaluateForDispatch(raw, root, nil); v.Allowed {
			t.Errorf("dispatch %q = allowed, want denied", line)
		}
		if Safe(raw, root) {
			t.Errorf("card %q = true, want false", line)
		}
	}
}

func TestReadOnlyJqBareStdinSedGrepRgFalsePositives(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a.go", "a.json", "a.txt", ".env"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("{}\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}

	allowed := []string{
		"cat a.json | jq",
		"cat a.json | jq -S",
		"cat a.json | jq --unbuffered",
		"cat a.json | jq --indent 2 .name",
		"jq --indent 2 .name a.json",
		"sed -z 's/a/b/g' a.txt",
		"sed --sandbox '1,5p' a.txt",
		"grep --context=2 '.env' a.go",
		"grep --group-separator '===' -C 2 '.env' a.go",
		"grep --no-group-separator -C 2 'func' a.go",
		"grep --no-ignore-case 'func' a.go",
		"cat a.go | rg --passthrough 'func'",
		"cat a.go | rg --no-column --no-unicode 'func'",
	}
	for _, line := range allowed {
		raw, _ := json.Marshal(map[string]string{"command": line})
		if v := EvaluateForDispatch(raw, root, nil); !v.Allowed {
			t.Errorf("dispatch %q = %+v, want allowed", line, v)
		}
		if !Safe(raw, root) {
			t.Errorf("card %q = false, want true", line)
		}
	}

	refused := []string{
		"jq -S 'env' a.json",
		"jq -S -- .name .env",
		"jq -S .name .env",
		"grep -e . --context .env",
		"grep --group-separator '===' 'func' .env",
		"sed -z '1p' .env",
		"sed -z 's/a/b/e' a.txt",
	}
	for _, line := range refused {
		raw, _ := json.Marshal(map[string]string{"command": line})
		if v := EvaluateForDispatch(raw, root, nil); v.Allowed {
			t.Errorf("dispatch %q = allowed, want denied", line)
		}
		if Safe(raw, root) {
			t.Errorf("card %q = true, want false", line)
		}
	}
}

func TestReadOnlyGHTreeValuedLongFlagsFalsePositives(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "work")
	secretDir := filepath.Join(base, "secret")
	for _, d := range []string{filepath.Join(root, "src"), secretDir} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(secretDir, ".env"), []byte("KEY=1\n"), 0600); err != nil {
		t.Fatal(err)
	}

	allowed := []string{
		"tree --sort mtime src",
		"tree --sort=size src",
		"tree --filelimit 50 src",
		"tree --filelimit=50 src",
		"tree --charset ascii src",
		"tree --timefmt %Y-%m-%d src",
		"gh auth status",
		"gh gist list -L 10",
		"gh project list --owner @me --format json",
		"gh ruleset list -o nwverse",
		"gh cache list -R owner/repo",
		"gh alias list",
		"gh extension list",
		"gh api repos/o/r/pulls/1 -H 'Accept: application/vnd.github.diff'",
	}
	for _, line := range allowed {
		raw, _ := json.Marshal(map[string]string{"command": line})
		if v := EvaluateForDispatch(raw, root, nil); !v.Allowed {
			t.Errorf("dispatch %q = %+v, want allowed", line, v)
		}
		if !Safe(raw, root) {
			t.Errorf("card %q = false, want true", line)
		}
	}

	refused := []string{
		"tree --sort mtime ../secret",
		"tree --filelimit 50 ../secret",
		"gh auth status --show-token",
		"gh auth status -t",
		"gh api repos/o/r -H 'Authorization: Bearer secret'",
		"gh ruleset list --web",
	}
	for _, line := range refused {
		raw, _ := json.Marshal(map[string]string{"command": line})
		if v := EvaluateForDispatch(raw, root, nil); v.Allowed {
			t.Errorf("dispatch %q = allowed, want denied", line)
		}
		if Safe(raw, root) {
			t.Errorf("card %q = true, want false", line)
		}
	}
}
