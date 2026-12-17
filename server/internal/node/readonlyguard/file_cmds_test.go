package readonlyguard

import (
	"strings"
	"testing"
)

func TestCheckFileCommandsFalsePositives(t *testing.T) {
	allowSafe := func(arg, _ string, _ bool) bool { return arg != ".env" && arg != "secret" }

	t.Run("head and tail", func(t *testing.T) {
		for _, args := range [][]string{
			{"-c", "4KiB", "README.md"},
			{"--bytes=2MiB", "README.md"},
			{"-n", "10", "README.md"},
			{"-v", "-z", "-c4K", "README.md"},
		} {
			if !CheckHead(args, "/work", allowSafe) {
				t.Errorf("CheckHead(%q) = false, want true", args)
			}
		}
		for _, args := range [][]string{
			{"-r", "README.md"},
			{"-c", "4KiBB", "README.md"},
			{"-c", "4KiB", ".env"},
		} {
			if CheckHead(args, "/work", allowSafe) {
				t.Errorf("CheckHead(%q) = true, want false", args)
			}
		}
		for _, args := range [][]string{
			{"-r", "README.md"},
			{"-rn", "20", "README.md"},
			{"-c", "4KiB", "README.md"},
			{"--bytes=+1MiB", "README.md"},
		} {
			if !CheckTail(args, "/work", allowSafe) {
				t.Errorf("CheckTail(%q) = false, want true", args)
			}
		}
		for _, args := range [][]string{
			{"-f", "README.md"},
			{"-rf", "README.md"},
			{"-r", ".env"},
			{"--bytes=4KiBB", "README.md"},
		} {
			if CheckTail(args, "/work", allowSafe) {
				t.Errorf("CheckTail(%q) = true, want false", args)
			}
		}
		if CheckHead([]string{"README.md"}, "/work", nil) || CheckTail([]string{"README.md"}, "/work", nil) {
			t.Fatal("CheckHead/CheckTail with nil callback must fail closed")
		}
	})

	t.Run("df", func(t *testing.T) {
		for _, args := range [][]string{
			{"-g", "."},
			{"-Y", "."},
			{"-hY", "src"},
			{"--output"},
			{"--output", "src"},
			{"--output=source,pcent", "src"},
			{"-t", "apfs", "."},
		} {
			if !CheckDF(args, "/work", allowSafe) {
				t.Errorf("CheckDF(%q) = false, want true", args)
			}
		}
		for _, args := range [][]string{
			{"--output=", "src"},
			{"--output", ".env"},
			{"-Y", ".env"},
			{"-g", ".env"},
			{"--type"},
		} {
			if CheckDF(args, "/work", allowSafe) {
				t.Errorf("CheckDF(%q) = true, want false", args)
			}
		}
		if CheckDF([]string{"-h"}, "/work", nil) {
			t.Fatal("CheckDF with nil callback must fail closed")
		}
	})

	t.Run("shasum, readlink, strings, go doc", func(t *testing.T) {
		for _, args := range [][]string{
			{"-U", "README.md"},
			{"-0", "README.md"},
			{"--UNIVERSAL", "-a", "256", "README.md"},
			{"--01", "README.md"},
		} {
			if !CheckChecksum("shasum", args, "/work", allowSafe) {
				t.Errorf("CheckChecksum(shasum, %q) = false, want true", args)
			}
		}
		for _, args := range [][]string{
			{"-U", "README.md"},
			{"-0", "README.md"},
			{"--UNIVERSAL", "README.md"},
		} {
			if CheckChecksum("sha256sum", args, "/work", allowSafe) {
				t.Errorf("CheckChecksum(sha256sum, %q) = true, want false", args)
			}
		}
		if CheckChecksum("shasum", []string{"-U", ".env"}, "/work", allowSafe) || CheckChecksum("shasum", []string{"-c", "sums.txt"}, "/work", allowSafe) {
			t.Fatal("CheckChecksum must still block secret paths and -c")
		}

		if !CheckRealpathReadlink("readlink", []string{"-v", "README.md"}, "/work", allowSafe) ||
			!CheckRealpathReadlink("readlink", []string{"--verbose", "README.md"}, "/work", allowSafe) {
			t.Fatal("CheckRealpathReadlink must allow readlink -v/--verbose")
		}
		if CheckRealpathReadlink("realpath", []string{"-v", "README.md"}, "/work", allowSafe) ||
			CheckRealpathReadlink("realpath", []string{"--verbose", "README.md"}, "/work", allowSafe) ||
			CheckRealpathReadlink("readlink", []string{"--verbose=1", "README.md"}, "/work", allowSafe) ||
			CheckRealpathReadlink("readlink", []string{"-v", ".env"}, "/work", allowSafe) {
			t.Fatal("CheckRealpathReadlink accepted unexpected verbose flag or secret path")
		}

		if !CheckStrings([]string{"-d", "bin/app"}, "/work", allowSafe) ||
			!CheckStrings([]string{"--data", "bin/app"}, "/work", allowSafe) {
			t.Fatal("CheckStrings must allow -d/--data")
		}
		if CheckStrings([]string{"--data=1", "bin/app"}, "/work", allowSafe) ||
			CheckStrings([]string{"-d", ".env"}, "/work", allowSafe) ||
			CheckStrings([]string{"-d", "@args.txt"}, "/work", allowSafe) {
			t.Fatal("CheckStrings accepted invalid --data, secret path, or @response file")
		}

		if !CheckGo([]string{"doc", "--short", "--src", "strings.Cut"}, "/work", allowSafe) ||
			!CheckGo([]string{"doc", "--all", "--u", "--c", "--cmd", "fmt"}, "/work", allowSafe) {
			t.Fatal("CheckGo must allow double-dash go doc flags")
		}
		if CheckGo([]string{"doc", "--http=:6060"}, "/work", allowSafe) ||
			CheckGo([]string{"doc", "--src", "../secret"}, "/work", allowSafe) ||
			CheckGo([]string{"doc", "--src", "fmt"}, "/work", nil) {
			t.Fatal("CheckGo accepted unsafe flag, traversal, or nil callback")
		}
	})
}

func TestCheckChecksumExtraVariants(t *testing.T) {
	allowSafe := func(arg, _ string, _ bool) bool {
		return arg != "" && arg != ".env" && !strings.Contains(arg, "..")
	}
	for _, tc := range []struct {
		cmd  string
		args []string
		want bool
	}{
		{"sha224sum", []string{"README.md"}, true},
		{"sha384sum", []string{"--tag", "README.md"}, true},
		{"b2sum", []string{"README.md"}, true},
		{"b2sum", []string{"-l", "256", "README.md"}, true},
		{"b2sum", []string{"--length=256", "README.md"}, true},
		{"md5", []string{"README.md"}, true},
		{"md5", []string{"-qr", "README.md"}, true},
		{"md5", []string{"-s", "hello"}, true},
		{"md5", []string{"-p"}, true},
		{"b2sum", []string{"-c", "sums.txt"}, false},
		{"b2sum", []string{"-l"}, false},
		{"b2sum", []string{"-l", "256", ".env"}, false},
		{"sha256sum", []string{"-l", "256", "README.md"}, false},
		{"md5", []string{"-q", ".env"}, false},
		{"md5", []string{"-s", "hello", ".env"}, false},
		{"md5", []string{"-s"}, false},
		{"md5", []string{"-c", "sums.txt"}, false},
		{"md5", []string{"--tag", "README.md"}, false},
	} {
		if got := CheckChecksum(tc.cmd, tc.args, "/work", allowSafe); got != tc.want {
			t.Errorf("CheckChecksum(%q, %q) = %v, want %v", tc.cmd, tc.args, got, tc.want)
		}
	}
}
