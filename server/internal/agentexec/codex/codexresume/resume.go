package codexresume

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// ResumeLauncher selects the launcher a thread started outside Persona is
// resumed with: the caller's when it runs Codex in this machine's own Codex
// home, else plain codex. An empty or "claude" pick means plain codex; an
// unresolvable launcher, one on another app-server (--remote) or one that sets
// CODEX_HOME would look for the thread elsewhere.
func ResumeLauncher(launcher string, argv []string, found, remote bool) string {
	if launcher == "" || launcher == "claude" {
		return "codex"
	}
	if !found || remote {
		return "codex"
	}
	for _, w := range argv {
		if strings.HasPrefix(w, "CODEX_HOME=") {
			return "codex"
		}
	}
	return launcher
}

// HoldsBasePath reports whether any open rollout path has the same base name as
// path. The node compares base names because the same rollout may be reached by
// different symlinked spellings.
func HoldsBasePath(rollouts map[int][]string, path string) bool {
	base := filepath.Base(path)
	for _, paths := range rollouts {
		for _, p := range paths {
			if filepath.Base(p) == base {
				return true
			}
		}
	}
	return false
}

// OriginBlocks reports whether a rollout origin makes the thread non-resumable
// from the phone: a one-shot program run, a subagent, a parent-linked thread or
// a guardian review.
func OriginBlocks(exec, sub, guardian bool, parent string) bool {
	return exec || sub || parent != "" || guardian
}

// SharedAppOwned reports whether a shared app-server stamp corroborated by the
// sidebar marks the thread App-owned. Only an explicit desktop origin becomes
// eligible for terminal recovery after the App and every writer have stopped.
func SharedAppOwned(sharedAppStamp, listed bool) bool {
	return sharedAppStamp && listed
}

// Eligible is the final source-level gate: a non-subagent thread with a known
// cwd and no writer lock held.
func Eligible(metaSub, hasCwd, writerLockHeld bool) bool {
	return !metaSub && hasCwd && !writerLockHeld
}

// RelocatedPath returns moved when resolving path failed with NotExist and a
// relocated rollout was found, otherwise path.
func RelocatedPath(resolveErr error, path, moved string) string {
	if errors.Is(resolveErr, os.ErrNotExist) && moved != "" {
		return moved
	}
	return path
}
