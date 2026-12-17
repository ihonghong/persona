package node

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/transcript"
)

// statFile writes body at path (creating its directory) and returns its os.FileInfo, for tests that need a real
// file for claudeCandidateAllowed/claudeAgentEligible to stat or read.
func statFile(t *testing.T, path, body string) os.FileInfo {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// claudeCandidateAllowed is scanOffline's first pass: this node's own assistant conversations always pass, another
// platform's run and a program's one-shot run are excluded unless the transcript is a fork, a runtime's own unlisted
// session, or the Claude Desktop app's sidebar already lists it.
func TestClaudeCandidateAllowed(t *testing.T) {
	t.Run("this node's own assistant conversation always passes", func(t *testing.T) {
		n, _ := claudeHome(t)
		const id = "aaaaaaaa-0000-0000-0000-000000000001"
		path := filepath.Join(t.TempDir(), "assistant-base", id+".jsonl")
		st := statFile(t, path, "{}\n")
		c := eligCtx{own: func() ownPersona { return ownPersona{projects: map[string]bool{"assistant-base": true}} }}
		assistant, ok := n.claudeCandidateAllowed(c, id, "assistant-base", path, st, false)
		if !assistant || !ok {
			t.Errorf("claudeCandidateAllowed = (%v, %v), want (true, true)", assistant, ok)
		}
	})

	t.Run("another platform's run is excluded", func(t *testing.T) {
		n, _ := claudeHome(t)
		n.setAgentFilters(platformFilters)
		t.Cleanup(func() { n.setAgentFilters(nil) })
		const id = "aaaaaaaa-0000-0000-0000-000000000002"
		dir := t.TempDir()
		writeClaudeTranscript(t, dir, id, "You are running as an agent in a bot workspace chat.\n\nChat ID: c1", nil, 0)
		path := filepath.Join(dir, id+".jsonl")
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		c := eligCtx{own: func() ownPersona { return ownPersona{} }, forked: map[string]bool{}, unlisted: map[string]bool{}}
		assistant, ok := n.claudeCandidateAllowed(c, id, "-src-app", path, st, false)
		if assistant || ok {
			t.Errorf("claudeCandidateAllowed = (%v, %v), want (false, false)", assistant, ok)
		}
	})

	t.Run("a fork is spared the platform filter", func(t *testing.T) {
		n, _ := claudeHome(t)
		n.setAgentFilters(platformFilters)
		t.Cleanup(func() { n.setAgentFilters(nil) })
		const id = "aaaaaaaa-0000-0000-0000-000000000003"
		dir := t.TempDir()
		writeClaudeTranscript(t, dir, id, "You are running as an agent in a bot workspace chat.\n\nChat ID: c1", nil, 0)
		path := filepath.Join(dir, id+".jsonl")
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		c := eligCtx{own: func() ownPersona { return ownPersona{} }, forked: map[string]bool{id: true}, unlisted: map[string]bool{}}
		assistant, ok := n.claudeCandidateAllowed(c, id, "-src-app", path, st, false)
		if assistant || !ok {
			t.Errorf("claudeCandidateAllowed = (%v, %v), want (false, true) for a fork", assistant, ok)
		}
	})

	t.Run("a program's one-shot run is excluded", func(t *testing.T) {
		n, _ := claudeHome(t)
		const id = "aaaaaaaa-0000-0000-0000-000000000004"
		projects := t.TempDir()
		writePersonaTranscript(t, projects, "-src-app", id, "/src/app", "sdk-cli")
		path := filepath.Join(projects, "-src-app", id+".jsonl")
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		c := eligCtx{own: func() ownPersona { return ownPersona{} }, forked: map[string]bool{}, unlisted: map[string]bool{}}
		assistant, ok := n.claudeCandidateAllowed(c, id, "-src-app", path, st, false)
		if assistant || ok {
			t.Errorf("claudeCandidateAllowed = (%v, %v), want (false, false) for a one-shot run", assistant, ok)
		}
	})

	t.Run("the desktop app's sidebar spares the one-shot filter", func(t *testing.T) {
		n, _ := claudeHome(t)
		const id = "aaaaaaaa-0000-0000-0000-000000000005"
		projects := t.TempDir()
		writePersonaTranscript(t, projects, "-src-app", id, "/src/app", "sdk-cli")
		path := filepath.Join(projects, "-src-app", id+".jsonl")
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		c := eligCtx{own: func() ownPersona { return ownPersona{} }, forked: map[string]bool{}, unlisted: map[string]bool{}}
		assistant, ok := n.claudeCandidateAllowed(c, id, "-src-app", path, st, true)
		if assistant || !ok {
			t.Errorf("claudeCandidateAllowed = (%v, %v), want (false, true) when the desktop app lists it", assistant, ok)
		}
	})

	t.Run("an ordinary terminal session passes", func(t *testing.T) {
		n, _ := claudeHome(t)
		const id = "aaaaaaaa-0000-0000-0000-000000000006"
		projects := t.TempDir()
		writePersonaTranscript(t, projects, "-src-app", id, "/src/app", "cli")
		path := filepath.Join(projects, "-src-app", id+".jsonl")
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		c := eligCtx{own: func() ownPersona { return ownPersona{} }, forked: map[string]bool{}, unlisted: map[string]bool{}}
		assistant, ok := n.claudeCandidateAllowed(c, id, "-src-app", path, st, false)
		if assistant || !ok {
			t.Errorf("claudeCandidateAllowed = (%v, %v), want (false, true) for an ordinary session", assistant, ok)
		}
	})
}

// claudeAgentEligible is scanOffline's second pass, once a candidate has a place among the newest counted: a launcher
// health check's run, a session deleted in the desktop app, a directory outside this node's scope or blocked, another
// Persona's assistant conversation and a probe that never produced output are all left out; an ordinary session
// passes with its title and directory.
func TestClaudeAgentEligible(t *testing.T) {
	t.Run("a launcher health check's run is excluded", func(t *testing.T) {
		n, _ := claudeHome(t)
		own := n.lazyOwnPersona()
		const id = "bbbbbbbb-0000-0000-0000-000000000001"
		dir := filepath.Join(t.TempDir(), "-tmp-persona-check-1001641372")
		path := filepath.Join(dir, id+".jsonl")
		st := statFile(t, path, "{}\n")
		m := quickMeta{start: ""} // unknown start: decided a check's until the head is read
		elig := eligCtx{own: own, keep: map[string]bool{}, forked: map[string]bool{}, desktop: claudeDesktopIndex{}}
		title, cwd, ok := n.claudeAgentEligible(elig, id, path, st, m, false, false)
		if ok || title != "" || cwd != "" {
			t.Errorf("claudeAgentEligible = (%q, %q, %v), want (\"\", \"\", false)", title, cwd, ok)
		}
	})

	t.Run("a session deleted in the desktop app is excluded", func(t *testing.T) {
		n, _ := claudeHome(t)
		own := n.lazyOwnPersona()
		const id = "bbbbbbbb-0000-0000-0000-000000000002"
		path := filepath.Join(t.TempDir(), "-src-app", id+".jsonl")
		st := statFile(t, path, "{}\n")
		m := quickMeta{surface: transcript.SurfaceDesktop, cwd: "/src/app"}
		elig := eligCtx{own: own, keep: map[string]bool{}, forked: map[string]bool{}, desktop: claudeDesktopIndex{Deleted: map[string]bool{id: true}}}
		_, _, ok := n.claudeAgentEligible(elig, id, path, st, m, false, false)
		if ok {
			t.Error("a session deleted in the desktop app is listed")
		}
	})

	t.Run("a directory outside this node's session scope is excluded", func(t *testing.T) {
		n, _ := claudeHome(t)
		own := n.lazyOwnPersona()
		n.sessionScope = &nodeSessionScope{dir: t.TempDir()}
		const id = "bbbbbbbb-0000-0000-0000-000000000003"
		path := filepath.Join(t.TempDir(), "-src-app", id+".jsonl")
		st := statFile(t, path, "{}\n")
		outside := filepath.Join(t.TempDir(), "elsewhere")
		m := quickMeta{cwd: outside, lastText: "hi"}
		elig := eligCtx{own: own, keep: map[string]bool{}, forked: map[string]bool{}, desktop: claudeDesktopIndex{}}
		title, cwd, ok := n.claudeAgentEligible(elig, id, path, st, m, false, false)
		if ok {
			t.Error("a directory outside the session scope is listed")
		}
		if title != "" || cwd != outside {
			t.Errorf("title/cwd still reported as (%q, %q)", title, cwd)
		}
	})

	t.Run("another Persona's assistant conversation is excluded", func(t *testing.T) {
		n, _ := claudeHome(t)
		own := n.lazyOwnPersona()
		other := filepath.Join(t.TempDir(), "dev-home", ".persona")
		const id = "bbbbbbbb-0000-0000-0000-000000000004"
		path := filepath.Join(t.TempDir(), "-src-app", id+".jsonl")
		st := statFile(t, path, "{}\n")
		m := quickMeta{cwd: filepath.Join(other, "assistant"), lastText: "hi"}
		elig := eligCtx{own: own, keep: map[string]bool{}, forked: map[string]bool{}, desktop: claudeDesktopIndex{}}
		_, _, ok := n.claudeAgentEligible(elig, id, path, st, m, false, false)
		if ok {
			t.Error("another Persona's assistant conversation is listed")
		}
	})

	t.Run("a blocked Agent folder is excluded", func(t *testing.T) {
		n, _ := claudeHome(t)
		own := n.lazyOwnPersona()
		blockedRoot := t.TempDir()
		n.setBlockedAgentDirs([]string{blockedRoot})
		const id = "bbbbbbbb-0000-0000-0000-000000000005"
		path := filepath.Join(t.TempDir(), "-src-app", id+".jsonl")
		st := statFile(t, path, "{}\n")
		m := quickMeta{cwd: filepath.Join(blockedRoot, "proj"), lastText: "hi"}
		elig := eligCtx{own: own, keep: map[string]bool{}, forked: map[string]bool{}, desktop: claudeDesktopIndex{}}
		_, _, ok := n.claudeAgentEligible(elig, id, path, st, m, false, false)
		if ok {
			t.Error("a session in a blocked Agent folder is listed")
		}
	})

	t.Run("a transcript that never produced output is excluded", func(t *testing.T) {
		n, _ := claudeHome(t)
		own := n.lazyOwnPersona()
		const id = "bbbbbbbb-0000-0000-0000-000000000006"
		path := filepath.Join(t.TempDir(), "-src-app", id+".jsonl")
		st := statFile(t, path, "{}") // tiny, read whole, no title and no words
		m := quickMeta{cwd: "/src/app"}
		elig := eligCtx{own: own, keep: map[string]bool{}, forked: map[string]bool{}, desktop: claudeDesktopIndex{}}
		_, _, ok := n.claudeAgentEligible(elig, id, path, st, m, false, false)
		if ok {
			t.Error("a hook probe with no output is listed")
		}
	})

	t.Run("the desktop app's own bucket spares the hook-probe check", func(t *testing.T) {
		n, _ := claudeHome(t)
		own := n.lazyOwnPersona()
		const id = "bbbbbbbb-0000-0000-0000-000000000007"
		path := filepath.Join(t.TempDir(), "-src-app", id+".jsonl")
		st := statFile(t, path, "{}") // tiny and silent, but counted in the desktop app's own bucket
		m := quickMeta{}
		elig := eligCtx{own: own, keep: map[string]bool{}, forked: map[string]bool{},
			desktop: claudeDesktopIndex{About: map[string]claudeDesktopAbout{id: {Title: "Desktop Title", Cwd: "/d/c"}}}}
		title, cwd, ok := n.claudeAgentEligible(elig, id, path, st, m, false, true)
		if !ok || title != "Desktop Title" || cwd != "/d/c" {
			t.Errorf("claudeAgentEligible = (%q, %q, %v), want (\"Desktop Title\", \"/d/c\", true)", title, cwd, ok)
		}
	})

	t.Run("an ordinary session passes with its title and directory", func(t *testing.T) {
		n, _ := claudeHome(t)
		own := n.lazyOwnPersona()
		const id = "bbbbbbbb-0000-0000-0000-000000000008"
		path := filepath.Join(t.TempDir(), "-src-app", id+".jsonl")
		st := statFile(t, path, "{}\n")
		m := quickMeta{cwd: "/src/app", title: "Fix the bug", lastText: "done"}
		elig := eligCtx{own: own, keep: map[string]bool{}, forked: map[string]bool{}, desktop: claudeDesktopIndex{}}
		title, cwd, ok := n.claudeAgentEligible(elig, id, path, st, m, false, false)
		if !ok || title != "Fix the bug" || cwd != "/src/app" {
			t.Errorf("claudeAgentEligible = (%q, %q, %v), want (\"Fix the bug\", \"/src/app\", true)", title, cwd, ok)
		}
	})

	t.Run("an assistant conversation without a directory resolves to this node's assistant directory", func(t *testing.T) {
		n, _ := claudeHome(t)
		own := n.lazyOwnPersona()
		base := n.assistantProject()
		const id = "bbbbbbbb-0000-0000-0000-000000000009"
		path := filepath.Join(t.TempDir(), base, id+".jsonl")
		st := statFile(t, path, "{}\n")
		m := quickMeta{lastText: "hi"} // no cwd of its own yet
		elig := eligCtx{own: own, keep: map[string]bool{}, forked: map[string]bool{}, desktop: claudeDesktopIndex{}}
		_, cwd, ok := n.claudeAgentEligible(elig, id, path, st, m, true, false)
		if !ok || cwd != identity.AssistantDir(n.home) {
			t.Errorf("claudeAgentEligible cwd = %q, ok = %v, want %q, true", cwd, ok, identity.AssistantDir(n.home))
		}
	})
}

// codexAgentEligible is the check codexSessionsIn runs once a Codex thread resolves to a working directory: another
// platform's run is excluded unless the session is kept, and the assistant's own directory or one outside this
// node's session scope is excluded; an ordinary thread passes.
func TestCodexAgentEligible(t *testing.T) {
	t.Run("another platform's run is excluded", func(t *testing.T) {
		n, _ := claudeHome(t)
		n.setAgentFilters(platformFilters)
		t.Cleanup(func() { n.setAgentFilters(nil) })
		path := filepath.Join(t.TempDir(), "rollout-filtered.jsonl")
		statFile(t, path, `{"type":"session_meta","payload":{"originator":"codex-bot","source":"vscode","cwd":"/home/me"}}`+"\n")
		if n.codexAgentEligible("codex-id-1", path, "/home/me", map[string]bool{}) {
			t.Error("another platform's Codex run is eligible")
		}
	})

	t.Run("a kept session is spared the platform filter", func(t *testing.T) {
		n, _ := claudeHome(t)
		n.setAgentFilters(platformFilters)
		t.Cleanup(func() { n.setAgentFilters(nil) })
		path := filepath.Join(t.TempDir(), "rollout-kept.jsonl")
		statFile(t, path, `{"type":"session_meta","payload":{"originator":"codex-bot","source":"vscode","cwd":"/home/me"}}`+"\n")
		if !n.codexAgentEligible("codex-id-2", path, "/home/me", map[string]bool{"codex-id-2": true}) {
			t.Error("a kept Codex session is not eligible")
		}
	})

	t.Run("a directory outside this node's session scope is excluded", func(t *testing.T) {
		n, _ := claudeHome(t)
		n.sessionScope = &nodeSessionScope{dir: t.TempDir()}
		if n.codexAgentEligible("codex-id-3", "", filepath.Join(t.TempDir(), "elsewhere"), map[string]bool{}) {
			t.Error("a directory outside the session scope is eligible")
		}
	})

	t.Run("the assistant's own directory is excluded", func(t *testing.T) {
		n, _ := claudeHome(t)
		if n.codexAgentEligible("codex-id-4", "", identity.AssistantDir(n.home), map[string]bool{}) {
			t.Error("the assistant's own directory is eligible as a Codex thread")
		}
	})

	t.Run("an ordinary thread passes", func(t *testing.T) {
		n, _ := claudeHome(t)
		if !n.codexAgentEligible("codex-id-5", "", "/work/app", map[string]bool{}) {
			t.Error("an ordinary Codex thread is not eligible")
		}
	})
}
