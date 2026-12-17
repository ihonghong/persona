package readonlyguard

import "testing"

func TestCheckGrepRGFalsePositives(t *testing.T) {
	allowNonSecret := func(arg, _ string, _ bool) bool {
		return arg != ".env" && arg != "secret"
	}

	t.Run("grep read-only flags", func(t *testing.T) {
		allowed := [][]string{
			{"-C", "2", "--no-group-separator", "func", "a.go"},
			{"-C", "2", "--group-separator", "---", "func", "a.go"},
			{"-C", "2", "--group-separator=---", "func", "a.go"},
			{"--no-ignore-case", "Foo", "a.go"},
			{"-U", "foo", "a.bin"},
			{"--binary", "foo", "a.bin"},
		}
		for _, args := range allowed {
			if !CheckGrep(args, "/work", allowNonSecret, allowNonSecret) {
				t.Errorf("CheckGrep(%q) = false, want true", args)
			}
		}
		refused := [][]string{
			{"--no-group-separator=1", "func", "a.go"},
			{"--no-ignore-case=1", "func", "a.go"},
			{"--binary=1", "func", "a.go"},
			{"--group-separator"},
			{"-U", "func", ".env"},
			{"-C", "2", "--group-separator", "---", "func", ".env"},
			{"-f", ".env", "a.go"},
			{"func", "a.go", "--no-group-separator"},
		}
		for _, args := range refused {
			if CheckGrep(args, "/work", allowNonSecret, allowNonSecret) {
				t.Errorf("CheckGrep(%q) = true, want false", args)
			}
		}
	})

	t.Run("rg read-only flags", func(t *testing.T) {
		allowed := [][]string{
			{"--unrestricted", "func", "src"},
			{"--no-follow", "func", "src"},
			{"--no-column", "--no-unicode", "func", "src"},
			{"--crlf", "func", "src"},
			{"--no-crlf", "--stop-on-nonmatch", "func", "src"},
			{"--no-mmap", "--no-stats", "func", "src"},
			{"--no-ignore-messages", "--no-ignore-files", "--no-ignore-exclude", "func", "src"},
		}
		for _, args := range allowed {
			if !CheckRG(args, "/work", false, allowNonSecret, allowNonSecret) {
				t.Errorf("CheckRG(%q) = false, want true", args)
			}
		}
		refused := [][]string{
			{"--unrestricted=1", "func", "src"},
			{"--no-follow=1", "func", "src"},
			{"--crlf=1", "func", "src"},
			{"--unrestricted", "func", ".env"},
			{"--follow", "func", "src"},
			{"-L", "func", "src"},
			{"--pre", "cat", "func", "src"},
			{"--ignore-file", ".env", "func", "src"},
			{"func", "src", "--no-follow"},
		}
		for _, args := range refused {
			if CheckRG(args, "/work", false, allowNonSecret, allowNonSecret) {
				t.Errorf("CheckRG(%q) = true, want false", args)
			}
		}
	})
}
