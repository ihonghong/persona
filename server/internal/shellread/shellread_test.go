package shellread

import (
	"encoding/json"
	"testing"
)

func TestFixedLoopSyntax(t *testing.T) {
	for line, want := range map[string]bool{`for f in a b; do cat "$f"; done`: true, `for f in a; do cat ${f:-b}; done`: false, `for f in a; do cat $f > out; done`: false, `for f in a; do cat $(id); done`: false, `for f in a; do cat "$f"; done &`: false} {
		if Command(line) != want {
			t.Errorf("unexpected verdict for %s", line)
		}
	}
}

func TestCommandReadOnly(t *testing.T) {
	for _, line := range []string{
		// An Agent's inspection, exactly as run: a pipeline and a sequence, a glob under a home-relative directory.
		`find ~/persona-test-hub -maxdepth 3 -not -path '*/.*' | sort | head -100; echo "---"; du -sh ~/persona-test-hub/*`,
		"ls -la ~/some-dir",
		"ls -la ~/some-dir && wc -l notes.txt || echo none",
		"cat notes.txt | grep -n TODO | sort -u | uniq -c | head -20",
		"ls\npwd\nwhoami",
		"cd ~/project && ls -la",
		"find . -name '*.go' -type f | wc -l",
		"find . -type f 2>/dev/null | sort -k2 -t, | tail -n 5",
		"grep -rn 'func main' . 2>&1 | head",
		"du -sh ~/example-hub/* >/dev/null 2>&1",
		"ls &>/dev/null",
		"wc -l < notes.txt",
		"ls |& head",
		"LC_ALL=C sort notes.txt",
		`echo "a \"quoted\" word" 'and $literal'`,
		"echo \\$HOME",
		"ls src/*.ts ./*.md",
		"ls notes.txt~ src/**/*.go",
		"stat -c %s notes.txt; date +%s; date -u -Iseconds; uname -a; id; whoami",
		"command -v jq; env; printenv HOME",
		"jq '.items[] | .name' data.json",
		"rg -n --glob '*.go' 'TODO' .",
		"hostname -s",
		"tree -L 2 -I node_modules",
		"file -b notes.txt",
		"uniq -c -f 1 notes.txt",
		"sort -rn -k 2 notes.txt",
		"printf '%s\\n' a b",
		"! grep -q x notes.txt",
		"diff -u a.txt b.txt; cmp a.bin b.bin; comm -12 a b",
		"ls # a comment",
	} {
		if !Command(line) {
			t.Errorf("Command(%q) = false, want read-only", line)
		}
	}
}

func TestCommandNotReadOnly(t *testing.T) {
	for _, line := range []string{
		// Deletes, writes or runs something.
		"find . -delete",
		`find . \-delete`,
		`find . -del\ete`,
		`find . "-delete"`,
		"find . -de''lete",
		`find . -exec rm {} \;`,
		"find . -execdir cat {} +",
		"find . -ok rm {} ;",
		"find . -fprint out.txt",
		"find . -fls out.txt",
		"ls > out.txt",
		"ls >> out.txt",
		"ls 2>err.txt",
		"ls >&out.txt",
		"ls >| out.txt",
		"cat a <> b",
		"cat a | tee b",
		"sort -o f x",
		"sort -ro f x",
		"sort --output=f x",
		"sort --out f x",
		"sort --compress-program=gzip x",
		"du -sh x; rm y",
		"ls && rm -rf build",
		"ls || mv a b",
		"ls | xargs rm",
		"uniq a b",
		"tree -o out.txt",
		"tree -R -H .",
		"file -C -m magic",
		"rg --pre cat x .",
		"rg --pre=cat x .",
		"printf -v PATH /tmp/x",
		"date -s 2020-01-01",
		"date 0101000020",
		"hostname example",
		"env rm x",
		"command rm x",
		"git status",
		"tee out.txt",
		"touch x",
		// Substitutes or evaluates.
		"echo $(rm -rf x)",
		"echo `rm -rf x`",
		`echo "$(rm -rf x)"`,
		"cat <(rm x)",
		"ls $HOME",
		`ls "$HOME"`,
		"ls ${HOME}",
		"echo $((1+2))",
		"echo $'\\x2ddelete'",
		`echo $"text"`,
		"eval ls",
		"source ./env.sh",
		". ./env.sh",
		"exec ls",
		"bash -c 'ls'",
		"sh -c ls",
		"zsh -c ls",
		// Assigns or changes what later commands run.
		"PATH=/tmp/x ls",
		"LD_PRELOAD=/tmp/x.so ls",
		"X=1",
		"PATH=/tmp/x; ls",
		"LC_ALL=$X sort a",
		"export PATH=/tmp",
		"f() { rm x; }; ls",
		"alias ls=rm; ls",
		// Background, subshells, groups and other compound commands.
		"ls &",
		"(ls)",
		"{ ls; }",
		"if true; then ls; fi",
		"for f in a; do cat $other; done",
		"while true; do ls; done",
		"[[ -f x ]] && ls",
		// Globs that could expand to an option, braces, here-documents, paths to programs.
		"ls *",
		"wc -l *.go",
		"find * -print",
		"sort -* x",
		"ls ''*",
		"find ^keep -print", // zsh EXTENDED_GLOB: every name but keep
		"sort ''#x",
		"ls x/{a,b}",
		"ls @(a|b)",
		"cat <<EOF\n$(rm x)\nEOF",
		"cat <<< text",
		"./ls",
		"/bin/ls",
		"l*",
		"cat < /dev/tcp/example.com/80",
		"ls {fd}>/dev/null",
		// Not a command, or not one the parser reads.
		"",
		"   ",
		"ls &&",
		"ls 'unterminated",
		"> out.txt",
	} {
		if Command(line) {
			t.Errorf("Command(%q) = true, want not proven", line)
		}
	}
}

func TestToolInput(t *testing.T) {
	read := `find ~/example-hub -maxdepth 3 | sort | head -100; du -sh ~/example-hub/*`
	for _, tc := range []struct {
		input string
		want  bool
	}{
		{`{"command":` + quote(read) + `,"description":"List files"}`, true}, // Claude Code Bash
		{`{"cmd":` + quote(read) + `,"workdir":"/home/example"}`, true},      // exec_command
		{`{"command":["bash","-lc",` + quote(read) + `]}`, true},             // a shell argv
		{`{"command":["/bin/zsh","-c","ls -la"]}`, true},
		{`{"command":["ls","-la","*"]}`, true},                                                            // no shell: the * is a name, not a pattern
		{`{"title":"Would you like to run the following command?","command":"ls -la","detail":""}`, true}, // a card read off the Codex screen
		{`{"command":["find",".","-delete"]}`, false},
		{`{"command":["/bin/ls"]}`, false},
		{`{"command":["bash","-lc","ls > out.txt"]}`, false},
		{`{"command":["python3","-c","print(1)"]}`, false},
		{`{"command":"ls","cmd":"ls"}`, false},
		{`{"command":"ls","env":{"PATH":"/tmp"}}`, false},
		{`{"cmd":"ls","shell":"/bin/sh"}`, false},
		{`{"command":[]}`, false},
		{`{"command":42}`, false},
		{`{}`, false},
		{`not json`, false},
	} {
		if got := ToolInput(json.RawMessage(tc.input)); got != tc.want {
			t.Errorf("ToolInput(%s) = %v, want %v", tc.input, got, tc.want)
		}
	}
}

func TestCommandBounds(t *testing.T) {
	long := "ls"
	for len(long) <= maxCommandBytes {
		long += "; ls"
	}
	if Command(long) {
		t.Error("a command line over the size bound was proven")
	}
	if Command("ls \x00") {
		t.Error("a command line with NUL was proven")
	}
}

func quote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestCommandReadOnlyFalsePositives(t *testing.T) {
	for _, line := range []string{
		// Pure stdout readers missing from plainReaders.
		"tac notes.txt",
		"fmt -w 80 notes.txt",
		"nproc",
		"nproc --all",
		// uniq long and bundled value options with a single input operand.
		"uniq --skip-fields 1 notes.txt",
		"uniq --skip-chars 2 notes.txt",
		"uniq --check-chars 5 notes.txt",
		"uniq -cf 1 notes.txt",
		"uniq -cs 2 notes.txt",
		"uniq -cw 5 notes.txt",
		// End-of-options -- and rg -e / --regexp pattern arguments.
		"rg -- --pre notes.txt",
		"rg -- --hostname-bin notes.txt",
		"rg -e --pre notes.txt",
		"rg --regexp --pre notes.txt",
		"rg -ne --pre notes.txt",
		"sort -- -output.txt",
		"sort -- --output",
		"sort -- --compress-program",
		"file -- -C",
		"file -- --compile",
		"tree -- -o",
		"tree -- -R",
		"tree -- --output",
		// Read-only hostname and space-separated date --rfc-3339 forms.
		"hostname -d",
		"hostname -i",
		"hostname -I",
		"hostname --domain",
		"hostname --ip-address",
		"hostname --all-ip-addresses",
		"date --rfc-3339 seconds",
		"date --rfc-3339 date",
		"date --rfc-3339 ns",
	} {
		if !Command(line) {
			t.Errorf("Command(%q) = false, want read-only", line)
		}
	}

	// Ensure write/exec forms remain rejected.
	for _, line := range []string{
		"uniq --skip-fields 1 in.txt out.txt",
		"uniq --skip-chars 2 in.txt out.txt",
		"uniq --check-chars 5 in.txt out.txt",
		"uniq --skip-fields",
		"uniq -cf 1 in.txt out.txt",
		"uniq -cf1 in.txt out.txt",
		"rg -e --pre --pre cat .",
		"rg -e -- --pre cat .",
		"rg -fe --pre cat .",
		"rg -g -- --pre cat .",
		"rg --glob -- --pre cat .",
		"rg -A -e --pre cat .",
		"rg --glob -e --pre cat .",
		"rg --pre cat -- notes.txt",
		"sort -o out.txt -- notes.txt",
		"sort --output=out.txt -- notes.txt",
		"sort -T -- -o out.txt in.txt",
		"sort --temporary-directory -- -o out.txt in.txt",
		"file -C -- magic",
		"file -m -- -C magic",
		"tree -o out.txt -- .",
		"tree -I -- -o out.txt .",
		"hostname -F /etc/hostname",
		"hostname newname",
		"date --rfc-3339 2020-01-01",
		"date --rfc-3339",
	} {
		if Command(line) {
			t.Errorf("Command(%q) = true, want not proven", line)
		}
	}
}

func TestCommandReadOnlyMoreFalsePositives(t *testing.T) {
	for _, line := range []string{
		// POSIX command lookup flag combinations.
		"command -p -v jq",
		"command -p -V jq",
		"command -pv jq",
		"command -pV jq",
		"command -vp jq",
		"command -Vp jq",
		"command -v -p jq",
		"command -V -p jq",
		"command -v -- jq",
		"command -p -v -- jq",
		"command -pv -- -v",
		// Long boolean flags before -- or rg -e/--regexp, and rg -e with dash-prefixed pattern before --/-e.
		"rg --fixed-strings -- --pre notes.txt",
		"rg --ignore-case -- --hostname-bin notes.txt",
		"rg --line-number -e --pre notes.txt",
		"rg --smart-case --regexp --pre notes.txt",
		"rg --fixed-strings -ne --pre notes.txt",
		"rg -e --foo -- --pre notes.txt",
		"rg -e --foo -e --pre notes.txt",
		"sort --reverse -- -o",
		"sort --unique -- --output",
		"sort --numeric-sort -- --compress-program",
		"file --brief -- -C",
		"file --mime -- --compile",
		"tree --dirsfirst -- -o",
		"tree --noreport -- -R",
		"tree --noreport -- --output",
		// tree attached short value options (-L, -P, -I).
		"tree -Inode_modules",
		"tree -PREADME",
		"tree -aInode_modules",
		"tree -L2 -Ivendor",
		// Read-only GNU date --rfc-2822.
		"date --rfc-2822",
		"date -u --rfc-2822",
	} {
		if !Command(line) {
			t.Errorf("Command(%q) = false, want read-only", line)
		}
	}

	// Ensure write/exec/unknown forms remain rejected.
	for _, line := range []string{
		"command -p rm x",
		"command -p -- rm x",
		"command -- rm x",
		"command -v",
		"command -p -v",
		"command -x -v jq",
		"rg --glob -- --pre cat .",
		"rg --glob -e --pre cat .",
		"rg --fixed-strings -e -- --pre cat .",
		"rg -e -- --pre cat .",
		"sort --key -- --output=out.txt in.txt",
		"sort --field-separator -- -o out.txt in.txt",
		"file --magic-file -- -C magic",
		"tree --sort -- -o out.txt .",
		"tree -oI foo .",
		"tree -RI foo .",
		"tree -aR .",
		"tree -ao out.txt .",
	} {
		if Command(line) {
			t.Errorf("Command(%q) = true, want not proven", line)
		}
	}
}

func TestReadOnlySharedInspections(t *testing.T) {
	for line, want := range map[string]bool{"gh pr checks 12": true, "gh run view 23": true, "docker ps": true, "ps -ef": true, "gh pr merge 1": false, "docker ps > output": false, "gh pr checks $ID": false, "ps e": false} {
		if Command(line) != want {
			t.Error(line)
		}
	}
}

func TestCommandReadOnlyFileQueriesAndFd(t *testing.T) {
	for _, line := range []string{
		// Read-only sed/awk/yq with file operands.
		"sed -n '1,20p' README.md",
		"sed -n '1,20p' a.txt b.txt",
		"sed -e 's/foo/bar/g' README.md",
		"sed -n -e '1,5p' -e '10,15p' README.md",
		"sed -n '1,20p' -- -weird.txt",
		"sed -n -- '1,20p' README.md",
		"sed -n '1,20p' -",
		"awk '{print $1}' report.txt",
		"awk -F: '{print $1, $2}' /etc/hosts",
		"awk -F ',' '{print $1, $NF}' a.csv b.csv",
		"awk '{print $1}' -- -report.txt",
		"awk -- '{print $1}' report.txt",
		"yq '.version' config.yaml",
		"yq eval '.items[0].name' a.yaml b.yaml",
		"yq e '.metadata.name' deploy.yaml",
		"yq '.version' -- -config.yaml",
		// Read-only fd / fdfind invocations.
		"fd -e go",
		"fd -H -d 2 --type f README src/",
		"fd --extension=ts --exclude node_modules src",
		"fdfind -t f --max-depth 3 .",
		"fd -- -x src",
	} {
		if !Command(line) {
			t.Errorf("Command(%q) = false, want read-only", line)
		}
	}

	// Ensure write, in-place, script-file, variable-assignment, and exec forms remain rejected.
	for _, line := range []string{
		"sed -i 's/a/b/' README.md",
		"sed -i '' 's/a/b/' README.md",
		"sed 's/a/b/' -i README.md",
		"sed -e '1,5p' README.md -i",
		"sed -f script.sed README.md",
		"sed 's/a/b/w out.txt' README.md",
		"awk '{print $1}' -i inplace report.txt",
		"awk '{print $1}' -f evil.awk report.txt",
		"awk '{print $1}' OFS=x report.txt",
		"awk '{print $1}' -- OFS=x report.txt",
		"awk '{system(\"id\")}' report.txt",
		"awk '{print $1 > \"out.txt\"}' report.txt",
		"yq -i '.version = \"2\"' config.yaml",
		"yq '.version' -i config.yaml",
		"yq '.version' --inplace config.yaml",
		"fd -x rm",
		"fd -X rm",
		"fd --exec rm",
		"fd --exec-batch rm",
		"fd -H -x cat",
		"fd --unknown src",
		"fd -e",
		"fd --type",
	} {
		if Command(line) {
			t.Errorf("Command(%q) = true, want not proven", line)
		}
	}

	// StreamFilter and YqQuery remain strictly stdin-only for existing callers.
	for _, words := range [][]string{
		{"sed", "-n", "1,20p", "README.md"},
		{"awk", "{print $1}", "report.txt"},
	} {
		if StreamFilter(words) {
			t.Errorf("StreamFilter(%q) = true, want stdin-only false", words)
		}
	}
	if YqQuery([]string{"yq", ".version", "config.yaml"}) {
		t.Error("YqQuery with file operand = true, want stdin-only false")
	}
}

func TestAttachedShortOptionValuesAndSedQuitStatus(t *testing.T) {
	for _, line := range []string{
		"rg -g'*.go' -ne --pre notes.txt",
		"rg -ng'*.go' -- --pre notes.txt",
		"rg -tgo -e --pre notes.txt",
		"rg -A2 -- --pre notes.txt",
		"rg -e--pre -- --pre=cat notes.txt",
		"sort -t: -- --output",
		"tree -L2 -- --output",
		"file -F: -- --compile",
		"sed -n '1Q2' README.md",
		"sed -n '1Q 2' README.md",
		"sed -n '1q2' README.md",
		"sed -n '1q 2;p' README.md",
		"cat README.md | sed -n '1Q2'",
	} {
		if !Command(line) {
			t.Errorf("Command(%q) = false, want read-only", line)
		}
	}

	for _, line := range []string{
		"rg -ng -ne --pre=cat pattern notes.txt",
		"rg -g -ne --pre=cat pattern notes.txt",
		"rg -g -- --pre=cat pattern notes.txt",
		"rg -Z -e --pre=cat notes.txt",
		"sort -t -- --output=x file.txt",
		"tree -L -- --output=x .",
		"file -F -- --compile a.txt",
		"sed -n '1q2w out.txt' README.md",
		"sed -n '1Q -1' README.md",
		"cat README.md | sed -n '1q2w out.txt'",
	} {
		if Command(line) {
			t.Errorf("Command(%q) = true, want refused", line)
		}
	}
}

func TestGitHubQuerySpaceSeparatedLongValueFlags(t *testing.T) {
	for _, line := range []string{
		"gh pr list --search '-review:approved'",
		"gh issue list --search '-no:assignee'",
		"gh pr list --search '-org:acme'",
		"gh pr view 42 --json body --template '- {{.body}}'",
		"gh pr list --json number --jq '- .[].owner'",
		"gh issue list --label '-wontfix'",
		"gh pr list --head '-worktree-fix'",
		"gh pr diff 42 --exclude '-old/*'",
		"gh run list --workflow '-owner-ci.yml'",
		"gh label list --search '-wontfix'",
		"gh repo list --topic '-workflow'",
		"gh search prs fix --label '-wontfix' --template '- {{.author.login}}'",
		"gh search issues bug --milestone '-ongoing'",
		"gh search code query --filename '-work.go'",
		"gh search commits fix --author-name '-owen'",
		"gh search repos persona --topic '-workflow'",
		"gh workflow view ci.yml --ref '-work'",
		"gh pr list --json",
	} {
		if !Command(line) {
			t.Errorf("Command(%q) = false, want read-only", line)
		}
	}

	for _, line := range []string{
		"gh pr list --draft --web",
		"gh pr list --draft -w",
		"gh pr checks 42 --required --watch",
		"gh pr checks 42 --fail-fast --web",
		"gh run view 42 --log --web",
		"gh run view 42 --verbose -w",
		"gh pr view 42 --comments -w",
		"gh issue view 42 --comments --web",
		"gh pr diff 42 --name-only --web",
		"gh pr diff 42 --patch -w",
		"gh repo list --archived --web",
		"gh search issues bug --no-assignee --web",
		"gh search prs fix --merged -w",
		"gh search commits fix --merge --web",
		"gh workflow view ci.yml --yaml --web",
		"gh pr list --search '-review:approved' --web",
		"gh pr list --search='-review:approved' --web",
		"gh pr list --search='-review:approved' -w",
		"gh run list --workflow '-owner-ci.yml' --web",
		"gh pr diff 42 --json --web",
		"gh workflow view ci.yml --template --web",
		"gh repo view --repo --web",
		"gh search repos persona --repo --web",
		"gh pr list --unknown --web",
		"gh pr list --template '- {{.author.login}}' --output out.txt",
	} {
		if Command(line) {
			t.Errorf("Command(%q) = true, want refused", line)
		}
	}
}

func TestLoopFileOptions(t *testing.T) {
	for _, body := range []string{`head -c 400 "$f"`, `head -n 5 $f`, `tail -n 2 $f`, `jq -r '.name' "$f"`, `jq -ceS '.' "$f"`, `grep -n name "$f"`, `rg -iF name "$f"`, `wc -lc "$f"`} {
		if !Command("for f in a b; do " + body + "; done") {
			t.Errorf("refused %s", body)
		}
	}
	for _, body := range []string{`head -c "$f" a`, `tail -n -2 "$f"`, `jq -r "$f" a`, `jq --slurpfile a b . "$f"`, `rg --pre cat a "$f"`, `grep -n "$f" a`, `head -n 5 --flag "$f"`, `head -c $(id) "$f"`} {
		if Command("for f in 1 2; do " + body + "; done") {
			t.Errorf("accepted %s", body)
		}
	}
	for _, name := range []string{"fpath", "path", "cdpath", "manpath", "mailpath", "module_path", "argv", "watch", "signals", "histchars", "prompt", "psvar"} {
		if Command("for " + name + " in a; do cat $" + name + "; done") {
			t.Errorf("allowed special variable %s", name)
		}
	}
}

func TestRgPassthruBeforeEndOfOptions(t *testing.T) {
	for _, cmd := range []string{
		`rg --passthru -- --pre foo .`,
		`rg --no-follow -- --pre foo .`,
		`rg --no-column -e --pre foo .`,
		`rg --no-crlf -- --pre foo .`,
		`rg --stop-on-nonmatch -- --pre foo .`,
		`rg --no-stats -- --pre foo .`,
		`rg --no-ignore-messages -- --pre foo .`,
		`rg --no-ignore-files -e --pre foo .`,
		`rg --no-ignore-exclude -- --pre foo .`,
		`rg --type-list -- --pre`,
		`rg --unicode -- --pre foo .`,
	} {
		if !Command(cmd) {
			t.Errorf("Command(%q) = false, want true", cmd)
		}
	}
	for _, cmd := range []string{
		`rg --passthru --pre cat foo .`,
		`rg --no-follow --pre cat foo .`,
		`rg --no-column --hostname-bin evil foo .`,
	} {
		if Command(cmd) {
			t.Errorf("Command(%q) = true, want false", cmd)
		}
	}
}

func TestDateLongFlagFalsePositives(t *testing.T) {
	for _, cmd := range []string{
		`date --date=yesterday +%Y-%m-%d`,
		`date --date "2026-12-11" -u +%s`,
		`date --date "-1 hour" +%s`,
		`date -v-1d +%Y-%m-%d`,
		`date -v -1s +%Y-%m-%d`,
		`date -v-1s +%Y-%m-%d`,
		`date -v 1d +%Y-%m-%d`,
		`date -j -u +%s`,
		`date -ju +%s`,
		`date -jv-1d +%s`,
	} {
		if !Command(cmd) {
			t.Errorf("Command(%q) = false, want true", cmd)
		}
	}
	for _, cmd := range []string{
		`date --date= +%s`,
		`date --date`,
		`date --set=2026-01-01`,
		`date -v`,
		`date -v '' +%s`,
		`date -s 2026-01-01`,
		`date -js 2026-01-01`,
		`date -v-1d 202612170000`,
	} {
		if Command(cmd) {
			t.Errorf("Command(%q) = true, want false", cmd)
		}
	}
}

func TestChecksumAndFreePlainReadersFalsePositives(t *testing.T) {
	for _, cmd := range []string{
		`sha224sum README.md`,
		`sha384sum README.md`,
		`b2sum -l 256 README.md`,
		`free -h`,
		`free -m`,
	} {
		if !Command(cmd) {
			t.Errorf("Command(%q) = false, want true", cmd)
		}
	}
}
