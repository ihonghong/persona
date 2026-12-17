package readonlyguard

import "testing"

func TestCheckDiffLSSedFalsePositives(t *testing.T) {
	allowNonSecret := func(arg, _ string, _ bool) bool {
		return arg != ".env" && arg != "secret"
	}
	safeScript := func(code string) bool {
		return code != "s/a/b/e" && code != "1w out"
	}

	t.Run("diff read-only flags", func(t *testing.T) {
		allowed := [][]string{
			{"-u", "-F", "^func", "a.go", "b.go"},
			{"--show-function-line=^func", "a.go", "b.go"},
			{"--strip-trailing-cr", "a.txt", "b.txt"},
			{"--normal", "--ignore-file-name-case", "--speed-large-files", "a.txt", "b.txt"},
			{"--no-ignore-file-name-case", "--unidirectional-new-file", "--horizon-lines", "10", "a.txt", "b.txt"},
			{"--horizon-lines=5", "a.txt", "b.txt"},
		}
		for _, args := range allowed {
			if !CheckDiff(args, "/work", allowNonSecret, allowNonSecret) {
				t.Errorf("CheckDiff(%q) = false, want true", args)
			}
		}
		refused := [][]string{
			{"-F", "^func", "a.go", ".env"},
			{"-F"},
			{"--strip-trailing-cr=1", "a.txt", "b.txt"},
			{"--paginate", "a.txt", "b.txt"},
			{"-l", "a.txt", "b.txt"},
			{"a.txt", "b.txt", "-F", "^func"},
		}
		for _, args := range refused {
			if CheckDiff(args, "/work", allowNonSecret, allowNonSecret) {
				t.Errorf("CheckDiff(%q) = true, want false", args)
			}
		}
	})

	t.Run("ls read-only flags", func(t *testing.T) {
		allowed := [][]string{
			{"-f", "src"},
			{"-lf", "src"},
			{"-N", "src"},
			{"--literal", "src"},
			{"--classify=auto", "src"},
			{"--classify=always", "src"},
			{"--classify", "src"},
			{"--zero", "--escape", "--hide-control-chars", "--quote-name", "--author", "src"},
		}
		for _, args := range allowed {
			if !CheckLS(args, "/work", allowNonSecret) {
				t.Errorf("CheckLS(%q) = false, want true", args)
			}
		}
		refused := [][]string{
			{"-f", ".env"},
			{"-L", "src"},
			{"-H", "src"},
			{"-I", "src"},
			{"--classify=", "src"},
			{"--literal=1", "src"},
			{"src", "-f"},
		}
		for _, args := range refused {
			if CheckLS(args, "/work", allowNonSecret) {
				t.Errorf("CheckLS(%q) = true, want false", args)
			}
		}
	})

	t.Run("sed read-only flags", func(t *testing.T) {
		allowed := [][]string{
			{"-z", "s/\\n/ /g", "a.txt"},
			{"--null-data", "s/a/b/g", "a.txt"},
			{"--posix", "1,5p", "a.txt"},
			{"--sandbox", "-n", "1,5p", "a.txt"},
		}
		for _, args := range allowed {
			if !CheckSed(args, "/work", safeScript, allowNonSecret) {
				t.Errorf("CheckSed(%q) = false, want true", args)
			}
		}
		refused := [][]string{
			{"-z", "s/a/b/e", "a.txt"},
			{"-z", "1p", ".env"},
			{"-i", "s/a/b/g", "a.txt"},
			{"--sandbox=1", "1p", "a.txt"},
			{"1p", "a.txt", "-z"},
		}
		for _, args := range refused {
			if CheckSed(args, "/work", safeScript, allowNonSecret) {
				t.Errorf("CheckSed(%q) = true, want false", args)
			}
		}
	})
}
