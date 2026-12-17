package readonlyguard

import "testing"

func TestCheckGitGrepFalsePositives(t *testing.T) {
	allowSafe := func(s string) bool { return s != ".env" && s != "secret" }
	allowContent := func(arg, _ string, _ bool) bool { return arg != ".env" && arg != "secret" }

	allowed := [][]string{
		{"-a", "needle"},
		{"--text", "needle"},
		{"-r", "needle"},
		{"--recursive", "--exclude-standard", "needle"},
		{"--no-recursive", "--no-textconv", "needle"},
		{"--no-line-number", "--no-column", "--no-heading", "--no-break", "--no-full-name", "--no-function-context", "needle"},
		{"--max-depth", "-1", "needle"},
		{"--max-depth=-1", "needle"},
		{"-3", "needle"},
		{"-n", "-e", "foo", "--and", "-e", "bar", "HEAD", "--", "src"},
	}
	for _, args := range allowed {
		if !CheckGitGrep(args, "/work", allowSafe, allowSafe, allowContent) {
			t.Errorf("CheckGitGrep(%q) = false, want true", args)
		}
	}

	refused := [][]string{
		{"--text=1", "needle"},
		{"--recursive=1", "needle"},
		{"--no-recursive=1", "needle"},
		{"--exclude-standard=1", "needle"},
		{"--no-textconv=1", "needle"},
		{"--no-line-number=1", "needle"},
		{"--max-depth", "-2", "needle"},
		{"--max-depth=-2", "needle"},
		{"--no-index", "needle"},
		{"--textconv", "needle"},
		{"--open-files-in-pager", "needle"},
		{"-O", "needle"},
		{"-f", "patterns.txt"},
		{"-a", "needle", "--", ".env"},
		{"needle", "--text"},
		{"needle", "-3"},
	}
	for _, args := range refused {
		if CheckGitGrep(args, "/work", allowSafe, allowSafe, allowContent) {
			t.Errorf("CheckGitGrep(%q) = true, want false", args)
		}
	}
	if CheckGitGrep([]string{"needle"}, "/work", nil, allowSafe, allowContent) ||
		CheckGitGrep([]string{"needle"}, "/work", allowSafe, nil, allowContent) ||
		CheckGitGrep([]string{"needle"}, "/work", allowSafe, allowSafe, nil) {
		t.Fatal("nil callbacks must fail closed")
	}
}
