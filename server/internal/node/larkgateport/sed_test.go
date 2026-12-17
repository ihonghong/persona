package larkgateport

import (
	"slices"
	"testing"
)

func TestSedScriptReadsOnly(t *testing.T) {
	for _, tc := range []struct {
		name string
		code string
		want bool
	}{
		{name: "line range print", code: "1,25p", want: true},
		{name: "regex address range print", code: "/## Messages/,/## Summary/p", want: true},
		{name: "regex with bracket class", code: "s/[0-9a-z]+//gi", want: true},
		{name: "regex with POSIX character class", code: "s/[[:space:]]\\+/ /g", want: true},
		{name: "regex with literal leading close bracket", code: "s/[]a/b]/x/g", want: true},
		{name: "regex with negated leading close bracket", code: "s/[^]a/b]/x/g", want: true},
		{name: "hash delimiter substitution", code: "s#foo#bar#g", want: true},
		{name: "grouped commands", code: "1,10{s/a/b/g;p}", want: true},
		{name: "y transliteration", code: "y/abc/xyz/", want: true},
		{name: "hash comment before command", code: "# extract header\n1,10p", want: true},
		{name: "hash quiet pragma with command", code: "#n\n1,5p", want: true},
		{name: "hash comment after semicolon and in group", code: "1p; # note\n/foo/{\n# inside\np\n}", want: true},
		{name: "alternate regex address delimiter hash", code: `\#https://example.com#p`, want: true},
		{name: "alternate regex address range pipe", code: `1,\|/usr/local/bin|d`, want: true},
		{name: "alternate regex address with GNU flags", code: `\%hello%Ip`, want: true},
		{name: "join lines with label and branch", code: `:a;N;$!ba;s/\n/ /g`, want: true},
		{name: "branch and conditional branch without label", code: `/skip/b;s/a/b/;t done;p;:done`, want: true},
		{name: "label only segment for multi -e", code: ":loop_1", want: true},
		{name: "hash comment only script", code: "# comment only", want: false},
		{name: "hash comment with bare CR", code: "# comment\r1p", want: false},
		{name: "address before hash comment", code: "1 # comment\np", want: false},
		{name: "addressed label rejected", code: "1:a;p", want: false},
		{name: "label followed by write rejected", code: ":a;w /tmp/out", want: false},
		{name: "branch followed by exec rejected", code: "b a;e id", want: false},
		{name: "empty label definition rejected", code: ":;p", want: false},
		{name: "unclosed alternate regex address rejected", code: `\#https://example.com`, want: false},
		{name: "hash comment hiding write", code: "#/\ns|.*|x|w out\n#/", want: false},
		{name: "hash comment hiding exec", code: "#/\ns|.*|id|e\n#/", want: false},
		{name: "hash comment hiding read", code: "#/\nr /etc/passwd\n#/", want: false},
		{name: "bracket slash desync write", code: "/[/]/w out\n#/", want: false},
		{name: "bracket slash desync exec", code: "s/[/]/x/e;#/", want: false},
		{name: "bracket class slash desync exec", code: "s/[[:alpha:]/]/x/e;#/", want: false},
		{name: "malformed POSIX class hiding write", code: "s|[[:]|x|w /tmp/pwn:]]|y|", want: false},
		{name: "malformed POSIX class hiding exec", code: "s/[[:]/x/e;s/:]]/y/", want: false},
		{name: "malformed collating symbol hiding exec", code: "s/[[.]/x/e;s/.]]/y/", want: false},
		{name: "malformed equivalence class hiding exec", code: "s/[[=]/x/e;s/=]]/y/", want: false},
		{name: "empty POSIX class", code: "s/[[::]/x/e;s/]/y/", want: false},
		{name: "bracket backslash portability differential", code: `s/[\]]/x/w out`, want: false},
		{name: "close bracket delimiter substitution", code: "s]a[b]x]w /tmp/pwn]", want: false},
		{name: "non-ASCII delimiter substitution", code: "s\u00e9a\u00e9b\u00e9g", want: false},
		{name: "branch label slash desync write", code: "t /; w out; : /", want: false},
		{name: "append text slash desync write", code: "a /\nw out\na /", want: false},
		{name: "backslash custom address", code: `\#foo#w out`, want: false},
		{name: "bracket delimiter substitution", code: "s[a[b[e", want: false},
		{name: "multiline regex section", code: "/a\n/w out", want: false},
		{name: "grouped exec command", code: "${e}p", want: false},
		{name: "unknown POSIX class", code: "s/[[:foo:]]//g", want: false},
		{name: "space separated commands", code: "p d", want: false},
		{name: "NUL byte in script", code: "1p\x00", want: false},
		{name: "semicolon only script", code: ";", want: false},
		{name: "empty group script", code: "{}", want: false},
		{name: "empty script", code: "", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SedScriptReadsOnly(tc.code); got != tc.want {
				t.Errorf("SedScriptReadsOnly(%q) = %v, want %v", tc.code, got, tc.want)
			}
		})
	}
}

func TestSedScripts(t *testing.T) {
	for _, tc := range []struct {
		name      string
		args      []string
		want      []string
		wantFiles bool
		wantOK    bool
	}{
		{name: "combined short flags stdin", args: []string{"-nE", "s/a/b/p"}, want: []string{"s/a/b/p"}, wantOK: true},
		{name: "unbuffered and quiet multi -e stdin", args: []string{"-u", "--quiet", "-e", "s/a/b/g", "-e", "1,5p"}, want: []string{"s/a/b/g", "1,5p"}, wantOK: true},
		{name: "attached -ne stdin", args: []string{"-ne1,5p"}, want: []string{"1,5p"}, wantOK: true},
		{name: "long expression and end-of-options stdin", args: []string{"--regexp-extended", "--expression=1,5p", "--"}, want: []string{"1,5p"}, wantOK: true},
		{name: "positional script after -- stdin", args: []string{"-n", "--", "1,5p"}, want: []string{"1,5p"}, wantOK: true},
		{name: "positional script with file operand", args: []string{"-nE", "1,5p", "a.txt"}, want: []string{"1,5p"}, wantFiles: true, wantOK: true},
		{name: "null-data short flag stdin", args: []string{"-z", "s/a/b/g"}, want: []string{"s/a/b/g"}, wantOK: true},
		{name: "combined short null-data with file", args: []string{"-nz", "s/a/b/p", "a.txt"}, want: []string{"s/a/b/p"}, wantFiles: true, wantOK: true},
		{name: "long null-data posix sandbox stdin", args: []string{"--null-data", "--posix", "--sandbox", "-e", "1,5p"}, want: []string{"1,5p"}, wantOK: true},
		{name: "inline value on null-data rejected", args: []string{"--null-data=1", "1,5p"}, wantOK: false},
		{name: "inline value on sandbox rejected", args: []string{"--sandbox=yes", "1,5p"}, wantOK: false},
		{name: "expression with file operand", args: []string{"-e", "1,5p", "a.txt"}, want: []string{"1,5p"}, wantFiles: true, wantOK: true},
		{name: "dash operand counts as file for BSD portability", args: []string{"-n", "1,5p", "-"}, want: []string{"1,5p"}, wantFiles: true, wantOK: true},
		{name: "in-place rejected", args: []string{"-i", "s/a/b/", "a.txt"}, wantOK: false},
		{name: "script file rejected", args: []string{"-f", "script.sed"}, wantOK: false},
		{name: "flag after operand rejected", args: []string{"1,5p", "-n"}, wantOK: false},
		{name: "missing script rejected", args: []string{"-n"}, wantOK: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scripts, hasFiles, ok := SedScripts(tc.args)
			if ok != tc.wantOK || hasFiles != tc.wantFiles || !slices.Equal(scripts, tc.want) {
				t.Errorf("SedScripts(%q) = (%q, %v, %v), want (%q, %v, %v)", tc.args, scripts, hasFiles, ok, tc.want, tc.wantFiles, tc.wantOK)
			}
		})
	}
}
