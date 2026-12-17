package readonlyguard

import "testing"

func TestCheckGitPlumbingFalsePositives(t *testing.T) {
	allowSafe := func(s string) bool { return s != ".env" && s != "secret" }

	t.Run("blame", func(t *testing.T) {
		allowed := [][]string{
			{"-M20", "README.md"},
			{"-M90%", "README.md"},
			{"-C50", "README.md"},
			{"-C50%", "README.md"},
			{"-CC", "README.md"},
			{"-CCC", "README.md"},
			{"-CC50", "README.md"},
			{"-CC50%", "README.md"},
			{"-wM20", "--no-progress", "README.md"},
			{"--progress", "README.md"},
			{"-MC", "README.md"},
			{"--diff-algorithm=default", "README.md"},
			{"--diff-algorithm=histogram", "README.md"},
			{"--diff-algorithm", "patience", "README.md"},
			{"--since=1.year", "--until", "now", "README.md"},
			{"--after", "2026-01-01", "--before=2026-12-31", "README.md"},
			{"--no-abbrev", "--no-color-lines", "--no-color-by-age", "README.md"},
			{"--no-show-email", "--no-show-name", "--no-show-number", "--no-show-stats", "--no-root", "--no-porcelain", "--no-line-porcelain", "--no-incremental", "--no-score-debug", "README.md"},
		}
		for _, args := range allowed {
			if !CheckGitBlame(args, allowSafe, allowSafe, allowSafe) {
				t.Errorf("CheckGitBlame(%q) = false, want true", args)
			}
		}
		refused := [][]string{
			{"-M20x", "README.md"},
			{"-M90%%", "README.md"},
			{"-M%", "README.md"},
			{"-C5a", "README.md"},
			{"--no-progress=1", "README.md"},
			{"--progress=1", "README.md"},
			{"--diff-algorithm=bogus", "README.md"},
			{"--diff-algorithm"},
			{"--since"},
			{"--no-abbrev=1", "README.md"},
			{"--no-color-lines=1", "README.md"},
			{"--contents", ".env", "README.md"},
			{"-M20", ".env"},
			{"-M20", "--", ".env"},
		}
		for _, args := range refused {
			if CheckGitBlame(args, allowSafe, allowSafe, allowSafe) {
				t.Errorf("CheckGitBlame(%q) = true, want false", args)
			}
		}
		if CheckGitBlame([]string{"README.md"}, nil, allowSafe, allowSafe) ||
			CheckGitBlame([]string{"README.md"}, allowSafe, nil, allowSafe) ||
			CheckGitBlame([]string{"README.md"}, allowSafe, allowSafe, nil) {
			t.Fatal("CheckGitBlame with nil callback must fail closed")
		}
	})

	t.Run("ls-files", func(t *testing.T) {
		if !CheckGitLsFiles([]string{"--error-unmatch", "README.md"}, allowSafe) {
			t.Fatal("CheckGitLsFiles(--error-unmatch README.md) = false, want true")
		}
		for _, args := range [][]string{
			{"--error-unmatch=1", "README.md"},
			{"--error-unmatch", ".env"},
		} {
			if CheckGitLsFiles(args, allowSafe) {
				t.Errorf("CheckGitLsFiles(%q) = true, want false", args)
			}
		}
		if CheckGitLsFiles([]string{"README.md"}, nil) {
			t.Fatal("CheckGitLsFiles with nil callback must fail closed")
		}
	})

	t.Run("cat-file and ls-tree nil guards", func(t *testing.T) {
		if !CheckGitCatFile([]string{"-p", "HEAD"}, allowSafe) || CheckGitCatFile([]string{"-p", "HEAD"}, nil) {
			t.Fatal("CheckGitCatFile unexpected result")
		}
		if !CheckGitLsTree([]string{"-r", "HEAD"}, allowSafe, allowSafe) ||
			!CheckGitLsTree([]string{"--no-abbrev", "HEAD"}, allowSafe, allowSafe) ||
			CheckGitLsTree([]string{"--no-abbrev=1", "HEAD"}, allowSafe, allowSafe) ||
			CheckGitLsTree([]string{"-r", "HEAD"}, nil, allowSafe) ||
			CheckGitLsTree([]string{"-r", "HEAD"}, allowSafe, nil) {
			t.Fatal("CheckGitLsTree unexpected result")
		}
	})

	t.Run("plumbing flags", func(t *testing.T) {
		allowed := []struct {
			sub  string
			args []string
		}{
			{"rev-parse", []string{"--exclude=refs/tags/tmp", "--branches"}},
			{"rev-parse", []string{"--path-format=relative", "--git-dir"}},
			{"rev-parse", []string{"--path-format=absolute", "--git-dir"}},
			{"rev-parse", []string{"--show-ref-format"}},
			{"rev-list", []string{"-n", "5", "--grep=fix", "-i", "-E", "-F", "HEAD"}},
			{"rev-list", []string{"--grep=fix", "--regexp-ignore-case", "--extended-regexp", "--fixed-strings", "--invert-grep", "--all-match", "HEAD"}},
			{"rev-list", []string{"--no-min-parents", "--no-max-parents", "HEAD"}},
			{"rev-list", []string{"--exclude", "refs/tags/tmp", "--date", "short", "--format=%cd", "--all"}},
			{"rev-list", []string{"--exclude=refs/tags/tmp", "--date=iso", "HEAD"}},
			{"for-each-ref", []string{"--exclude", "refs/tags/tmp", "--count=5"}},
			{"for-each-ref", []string{"--exclude=refs/tags/tmp", "--count=5"}},
		}
		for _, tc := range allowed {
			if !CheckGitReadOnlyPlumbing(tc.sub, tc.args, allowSafe, allowSafe) {
				t.Errorf("CheckGitReadOnlyPlumbing(%q, %q) = false, want true", tc.sub, tc.args)
			}
		}
		refused := []struct {
			sub  string
			args []string
		}{
			{"rev-parse", []string{"--exclude", "refs/tags/tmp", "--branches"}},
			{"rev-parse", []string{"--exclude=", "--branches"}},
			{"rev-parse", []string{"--path-format=bogus", "--git-dir"}},
			{"rev-parse", []string{"--path-format", "relative", "--git-dir"}},
			{"rev-parse", []string{"--show-ref-format=1"}},
			{"rev-list", []string{"--no-min-parents=1", "HEAD"}},
			{"rev-list", []string{"--regexp-ignore-case=1", "HEAD"}},
			{"rev-list", []string{"--exclude"}},
			{"rev-list", []string{"--date"}},
			{"rev-list", []string{"HEAD", "--", ".env"}},
			{"for-each-ref", []string{"--exclude"}},
		}
		for _, tc := range refused {
			if CheckGitReadOnlyPlumbing(tc.sub, tc.args, allowSafe, allowSafe) {
				t.Errorf("CheckGitReadOnlyPlumbing(%q, %q) = true, want false", tc.sub, tc.args)
			}
		}
		if CheckGitReadOnlyPlumbing("rev-parse", []string{"HEAD"}, nil, allowSafe) ||
			CheckGitReadOnlyPlumbing("rev-parse", []string{"HEAD"}, allowSafe, nil) {
			t.Fatal("CheckGitReadOnlyPlumbing with nil callback must fail closed")
		}
	})
}
