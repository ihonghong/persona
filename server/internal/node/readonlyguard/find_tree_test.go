package readonlyguard

import (
	"strings"
	"testing"
)

func TestCheckFindFalsePositives(t *testing.T) {
	allow := func(arg, _ string, _ bool) bool {
		return !strings.Contains(arg, ".env") && !strings.Contains(arg, "/etc/")
	}

	allowed := [][]string{
		{".", "-newermt", "2026-01-01", "-type", "f"},
		{".", "-newerat", "2026-01-01", "-newerct", "2026-01-01", "-newerBt", "2026-01-01"},
		{".", "-nogroup", "-or", "-nouser"},
		{".", "-fstype", "apfs", "-used", "-7"},
		{"-P", ".", "-newer", "ref.txt", "-name", "*.go"},
		{"-E", ".", "-regex", `.*\.(go|ts)`},
		{"-O2", "-maxdepth", "2", "-type", "f"},
	}
	for _, args := range allowed {
		if !CheckFind(args, "/ws", allow) {
			t.Errorf("CheckFind(%q) = false, want true", args)
		}
	}

	refused := [][]string{
		{"-L", ".", "-name", "*.go"},
		{"-H", ".", "-name", "*.go"},
		{".", "-newermt"},
		{".", "-fstype"},
		{".", "-used"},
		{".", "-newer", ".env"},
		{".", "-samefile", "/etc/passwd"},
		{".", "-newermt", "2026-01-01", "-delete"},
		{".", "-newermt", "2026-01-01", "-exec", "rm", "{}", ";"},
		{".", "-fprintf", "out.txt", "%p\n"},
	}
	for _, args := range refused {
		if CheckFind(args, "/ws", allow) {
			t.Errorf("CheckFind(%q) = true, want false", args)
		}
	}
	if CheckFind([]string{"."}, "/ws", nil) {
		t.Error("CheckFind with nil allowPath = true, want false")
	}
}

func TestCheckTreeFalsePositives(t *testing.T) {
	allow := func(arg, _ string, _ bool) bool {
		return !strings.Contains(arg, ".env")
	}

	allowed := [][]string{
		{"--filesfirst", "--si", "--nolinks", "-L", "2", "src"},
		{"--dirsfirst", "--gitignore", "--prune", "--du", "--inodes", "--device", "."},
	}
	for _, args := range allowed {
		if !CheckTree(args, "/ws", allow) {
			t.Errorf("CheckTree(%q) = false, want true", args)
		}
	}

	refused := [][]string{
		{"--filesfirst=true", "src"},
		{"--si=1", "src"},
		{"--nolinks=true", "src"},
		{"--filesfirst", "-o", "out.txt", "src"},
		{"--filesfirst", ".env"},
		{"--fromfile", "list.txt"},
	}
	for _, args := range refused {
		if CheckTree(args, "/ws", allow) {
			t.Errorf("CheckTree(%q) = true, want false", args)
		}
	}
	if CheckTree([]string{"."}, "/ws", nil) {
		t.Error("CheckTree with nil allowPath = true, want false")
	}
}
