package readonlyguard

import "testing"

func TestCheckGitStatusBranchTagCountObjectsSubmodule(t *testing.T) {
	allowSafe := func(s string) bool { return s != ".env" && s != "../.env" }

	t.Run("status", func(t *testing.T) {
		for _, args := range [][]string{
			{"-s"},
			{"-M"},
			{"-M50"},
			{"-M50%"},
			{"-sM50%", "--no-branch", "--no-show-stash"},
			{"--find-renames"},
			{"--find-renames=75%"},
			{"--", "src/main.go"},
		} {
			if !CheckGitStatus(args, allowSafe) {
				t.Fatalf("CheckGitStatus(%q) = false, want true", args)
			}
		}
		for _, args := range [][]string{
			{"-Mbad"},
			{"--find-renames="},
			{"--find-renames=bad"},
			{"--no-branch=1"},
			{"--no-show-stash=1"},
			{"--", ".env"},
		} {
			if CheckGitStatus(args, allowSafe) {
				t.Fatalf("CheckGitStatus(%q) = true, want false", args)
			}
		}
		if CheckGitStatus([]string{"-s"}, nil) {
			t.Fatal("CheckGitStatus with nil callback must fail closed")
		}
	})

	t.Run("branch and tag", func(t *testing.T) {
		for _, args := range [][]string{{"-q"}, {"--quiet", "-a"}, {"--quiet", "--list", "feat/*"}} {
			if !CheckGitBranch(args) {
				t.Fatalf("CheckGitBranch(%q) = false, want true", args)
			}
		}
		for _, args := range [][]string{{"-q", "new-branch"}, {"--quiet=1"}} {
			if CheckGitBranch(args) {
				t.Fatalf("CheckGitBranch(%q) = true, want false", args)
			}
		}
		for _, args := range [][]string{{"--omit-empty"}, {"--omit-empty", "-l", "v*"}} {
			if !CheckGitTag(args) {
				t.Fatalf("CheckGitTag(%q) = false, want true", args)
			}
		}
		for _, args := range [][]string{{"--omit-empty=1"}, {"-q"}, {"--omit-empty", "v1.0"}} {
			if CheckGitTag(args) {
				t.Fatalf("CheckGitTag(%q) = true, want false", args)
			}
		}
	})

	t.Run("count-objects", func(t *testing.T) {
		for _, args := range [][]string{nil, {"-v"}, {"-H"}, {"-vH"}, {"--verbose", "--human-readable"}, {"--"}} {
			if !CheckGitCountObjects(args) {
				t.Fatalf("CheckGitCountObjects(%q) = false, want true", args)
			}
		}
		for _, args := range [][]string{{"extra"}, {"--", "extra"}, {"--unknown"}, {"-x"}, {"--verbose=1"}} {
			if CheckGitCountObjects(args) {
				t.Fatalf("CheckGitCountObjects(%q) = true, want false", args)
			}
		}
	})

	t.Run("submodule", func(t *testing.T) {
		for _, args := range [][]string{
			{"status"},
			{"--quiet", "status", "--cached", "--recursive"},
			{"status", "--", "sub/mod"},
			{"summary"},
			{"summary", "--cached"},
			{"summary", "--files", "-n", "5"},
			{"summary", "-qn5", "HEAD"},
			{"summary", "--summary-limit=10", "HEAD", "--", "sub/mod"},
			{"summary", "--summary-limit", "10", "--", "sub/mod"},
		} {
			if !CheckGitSubmodule(args, allowSafe, allowSafe) {
				t.Fatalf("CheckGitSubmodule(%q) = false, want true", args)
			}
		}
		for _, args := range [][]string{
			nil,
			{"--quiet"},
			{"update", "--init"},
			{"foreach", "echo hi"},
			{"status", "--unknown"},
			{"status", "../.env"},
			{"summary", "--files=1"},
			{"summary", "--summary-limit"},
			{"summary", "--summary-limit=bad"},
			{"summary", "-n"},
			{"summary", "-nbad"},
			{"summary", ".env"},
			{"summary", "--", ".env"},
		} {
			if CheckGitSubmodule(args, allowSafe, allowSafe) {
				t.Fatalf("CheckGitSubmodule(%q) = true, want false", args)
			}
		}
		if CheckGitSubmodule([]string{"status"}, nil, allowSafe) || CheckGitSubmodule([]string{"summary"}, allowSafe, nil) {
			t.Fatal("CheckGitSubmodule with nil callback must fail closed")
		}
	})
}
