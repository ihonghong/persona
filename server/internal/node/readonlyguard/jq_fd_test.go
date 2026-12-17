package readonlyguard

import "testing"

func TestCheckJQFDFalsePositives(t *testing.T) {
	allowNonSecret := func(arg, _ string, _ bool) bool {
		return arg != ".env" && arg != "secret"
	}
	disallowEnv := func(filter string) bool {
		return filter == "env" || filter == "$ENV"
	}
	resolveDir := func(val, base string) (string, bool) {
		if val == "sub" {
			return base + "/sub", true
		}
		return "", false
	}

	t.Run("piped bare jq without explicit filter", func(t *testing.T) {
		allowedPiped := [][]string{
			nil,
			{"-S"},
			{"-c", "-S"},
			{"--compact-output", "--sort-keys"},
			{"--unbuffered", "--indent", "2"},
			{"--stream-errors"},
			{"--stream-errors", "."},
			{"--"},
			{"--rawfile", "data", "a.txt"},
		}
		for _, args := range allowedPiped {
			if !CheckJQ(args, "/work", true, disallowEnv, allowNonSecret) {
				t.Errorf("CheckJQ(%q, pipedIn=true) = false, want true", args)
			}
		}
		// Unpiped filterless jq remains refused.
		for _, args := range [][]string{nil, {"-S"}, {"--"}} {
			if CheckJQ(args, "/work", false, disallowEnv, allowNonSecret) {
				t.Errorf("CheckJQ(%q, pipedIn=false) = true, want false", args)
			}
		}
		// Secret files and env filters remain refused even when piped.
		refusedPiped := [][]string{
			{"--rawfile", "s", ".env"},
			{"--slurpfile", "s", "secret"},
			{"--argfile", "s", ".env"},
			{"env"},
			{"--", ".", ".env"},
			{"--stream-errors=1", "."},
			{"--stream-errors", "env"},
			{"--stream-errors", ".", ".env"},
			{"-f", "script.jq"},
			{"--from-file", "script.jq"},
		}
		for _, args := range refusedPiped {
			if CheckJQ(args, "/work", true, disallowEnv, allowNonSecret) {
				t.Errorf("CheckJQ(%q, pipedIn=true) = true, want false", args)
			}
		}
		if !CheckJQ([]string{"--stream-errors", ".name", "data.json"}, "/work", false, disallowEnv, allowNonSecret) {
			t.Error(`CheckJQ(["--stream-errors", ".name", "data.json"], pipedIn=false) = false, want true`)
		}
	})

	t.Run("fd read-only flags", func(t *testing.T) {
		allowed := [][]string{
			{"--regex", "^foo", "src"},
			{"--strip-cwd-prefix", "foo"},
			{"--strip-cwd-prefix=auto", "foo"},
			{"--strip-cwd-prefix=always", "foo"},
			{"--strip-cwd-prefix=never", "foo"},
			{"--ignore-contain", ".nobackup", "foo", "src"},
			{"--ignore-contain=.git", "foo", "src"},
			{"--max-buffer-time", "100", "foo", "src"},
			{"--max-buffer-time=100", "foo", "src"},
			{"--base-directory", "sub", "--regex", "--strip-cwd-prefix=always", "foo"},
		}
		for _, args := range allowed {
			if !CheckFD(args, "/work", allowNonSecret, resolveDir) {
				t.Errorf("CheckFD(%q) = false, want true", args)
			}
		}
		refused := [][]string{
			{"--regex=1", "foo"},
			{"--strip-cwd-prefix=bogus", "foo"},
			{"--strip-cwd-prefix=", "foo"},
			{"--ignore-contain"},
			{"--ignore-contain=", "foo"},
			{"--max-buffer-time"},
			{"--max-buffer-time=", "foo"},
			{"--regex", "foo", ".env"},
			{"--exec", "cat"},
			{"-x", "cat"},
			{"-X", "cat"},
		}
		for _, args := range refused {
			if CheckFD(args, "/work", allowNonSecret, resolveDir) {
				t.Errorf("CheckFD(%q) = true, want false", args)
			}
		}
	})
}
