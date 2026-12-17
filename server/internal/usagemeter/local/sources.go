package local

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/codexrewrite"
	"github.com/nwverse/persona/server/internal/tokenuse"
	"github.com/nwverse/persona/server/internal/tokenuse/usageparse"
)

// UsageSource describes one agent's files. Each file gets its own parser.
type UsageSource interface {
	Agent() string
	Paths(since time.Time) []string
	Session(path string) string
	Parser() tokenuse.Parser
	StartDir(path string, headCwd func(string) string) string
}

// Sources fixes the read order for both the local scan and the live meter. The first
// copy of a request wins. A scoped node supplies scoped Claude and rollout paths.
func Sources(home string, scoped bool, projects, codexHomes func() []string, traexHome string, recent func(string) []string, agyRoots func() []string) []UsageSource {
	return []UsageSource{
		Claude{projects},
		Codex{homes: codexHomes, recent: recent},
		Codex{traex: true, homes: func() []string { return []string{traexHome} }, recent: recent},
		piUsageFiles{tokenuse.Pi, home, scoped},
		piUsageFiles{tokenuse.Omp, home, scoped},
		Agy{agyRoots, scoped},
	}
}

// Claude: Claude Code's transcripts in every config directory, their subagents' and their workflow runs' agents'
// (projectTranscripts).
type Claude struct{ projects func() []string }

func (Claude) Agent() string                { return tokenuse.Claude }
func (c Claude) Paths(_ time.Time) []string { return c.projects() }
func (Claude) Parser() tokenuse.Parser      { return usageparse.ClaudeParser() }
func (Claude) Session(path string) string   { return claudeUsageSession(path) }

// StartDir: the session's own transcript's first directory for a subagent's or a workflow agent's file too (theirs
// is where the session was when it started them); the file's own when that transcript is gone.
func (Claude) StartDir(path string, headCwd func(string) string) string {
	session := claudeUsageSession(path)
	for dir := filepath.Dir(path); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if filepath.Base(dir) == session {
			if cwd := headCwd(filepath.Join(filepath.Dir(dir), session+".jsonl")); cwd != "" {
				return cwd
			}
			break
		}
	}
	return headCwd(path)
}

// claudeUsageSession is a Claude Code transcript's session: its name (<id>.jsonl), the session folder over a
// subagent's (<id>/subagents/agent-….jsonl) or a workflow run's agent's (<id>/subagents/workflows/<run>/agent-….jsonl).
func claudeUsageSession(path string) string {
	if dir := filepath.Dir(path); filepath.Base(dir) == "subagents" {
		return filepath.Base(filepath.Dir(dir))
	}
	if runs := filepath.Dir(filepath.Dir(path)); filepath.Base(runs) == "workflows" && filepath.Base(filepath.Dir(runs)) == "subagents" {
		return filepath.Base(filepath.Dir(filepath.Dir(runs)))
	}
	return strings.TrimSuffix(filepath.Base(path), ".jsonl")
}

// Codex: the rollouts of Codex (every Codex home: the default and the registered ones) or of a CLI that writes
// Codex's (traex), every file: each segment of a continued thread (rolloutSegments; the session list follows a
// thread's newest), and for a backfill reaching further back than the session list's two weeks every rollout on disk.
type Codex struct {
	traex  bool
	homes  func() []string
	recent func(string) []string
}

func (c Codex) Agent() string {
	if c.traex {
		return tokenuse.Traex
	}
	return tokenuse.Codex
}
func (c Codex) Parser() tokenuse.Parser { return usageparse.CodexParser(c.Agent()) }

// StartDir: the rollout's session_meta's cwd.
func (Codex) StartDir(path string, headCwd func(string) string) string { return headCwd(path) }

func (c Codex) Paths(since time.Time) []string {
	var out []string
	seen, homes := map[string]bool{}, map[string]bool{}
	for _, home := range c.homes() {
		key := home
		if real, err := filepath.EvalSymlinks(home); err == nil {
			key = real // a registered home that is another's under a link: read once
		}
		if homes[key] {
			continue
		}
		homes[key] = true
		var paths []string
		if time.Since(since) > CodexWindow-time.Hour {
			paths = allRolloutPaths(home)
		} else {
			paths = c.recent(home)
		}
		for _, p := range paths {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	return out
}

// session is a rollout's thread: the id its name ends with, before a continued segment's own (rolloutID).
func (Codex) Session(path string) string {
	if id := codexrewrite.RolloutID(path); id != "" {
		return id
	}
	return strings.TrimSuffix(strings.TrimSuffix(filepath.Base(path), ".zst"), ".jsonl")
}

// piUsageFiles: the sessions of pi or of omp (the same format) under the agent's directory,
// <dir>/sessions/<cwd>/<time>_<id>.jsonl. A node bound to a session scope reads none.
type piUsageFiles struct {
	name   string
	home   string
	scoped bool
}

func (p piUsageFiles) Agent() string           { return p.name }
func (p piUsageFiles) Parser() tokenuse.Parser { return usageparse.PiParser(p.name) }

// StartDir: the session header's cwd.
func (piUsageFiles) StartDir(path string, headCwd func(string) string) string { return headCwd(path) }

func (p piUsageFiles) Paths(_ time.Time) []string {
	if p.scoped {
		return nil
	}
	paths, _ := filepath.Glob(filepath.Join(PiAgentDir(p.home, p.name), "sessions", "*", "*.jsonl"))
	return paths
}

// session is a session file's id: its name after the last "_".
func (piUsageFiles) Session(path string) string {
	name := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	if i := strings.LastIndexByte(name, '_'); i >= 0 {
		return name[i+1:]
	}
	return name
}

// PiAgentDir returns the shared override or the agent's default directory.
func PiAgentDir(home, agent string) string {
	if d := strings.TrimSpace(os.Getenv("PI_CODING_AGENT_DIR")); d != "" {
		return d
	}
	return filepath.Join(home, "."+agent, "agent")
}

const (
	agyAgent              = "agy"
	AgyTranscriptPath     = ".system_generated/logs/transcript.jsonl"
	AgyFullTranscriptPath = ".system_generated/logs/transcript_full.jsonl"
)

// Agy: Antigravity (agy) conversation transcripts under each known data root
// (<root>/brain/<conversation>/.system_generated/logs/transcript.jsonl, falling back to transcript_full.jsonl).
// A node bound to a session scope reads none.
type Agy struct {
	roots  func() []string
	scoped bool
}

func (Agy) Agent() string           { return agyAgent }
func (Agy) Parser() tokenuse.Parser { return usageparse.NewAgyParser() }

// AgyRoots keeps the default, T3 profiles and learned roots in that order, once per real directory.
func AgyRoots(def, t3Home string, extra []string, budget time.Duration, readable func(string, time.Time) (string, bool)) []string {
	deadline := time.Now().Add(budget)
	roots := append([]string{def}, agyT3ProfileRoots(t3Home, deadline, readable)...)
	var out []string
	seen := map[string]bool{}
	for _, root := range append(roots, extra...) {
		if root == "" {
			continue
		}
		real, ok := readable(root, deadline)
		if !ok {
			continue
		}
		if seen[real] {
			continue
		}
		seen[real] = true
		out = append(out, root)
	}
	return out
}

// agyT3ProfileRoots are the agy data roots of the profiles T3 Code keeps for its Antigravity instances (#27436):
// <T3 home>/userdata/providers/antigravity/<profile>/antigravity-acp, where agy started by T3 writes its conversations
// (brain/<id>/...), as T3 Code's own usage reader finds them. One listing of the profiles directory, after a bounded
// probe of it, and nothing deeper; AgyRoots checks each root.
func agyT3ProfileRoots(home string, deadline time.Time, readable func(string, time.Time) (string, bool)) []string {
	if home == "" {
		return nil
	}
	profiles := filepath.Join(home, "userdata", "providers", "antigravity")
	if _, ok := readable(profiles, deadline); !ok {
		return nil
	}
	entries, err := os.ReadDir(profiles)
	if err != nil {
		return nil
	}
	var out []string
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || !entry.IsDir() && entry.Type()&os.ModeSymlink == 0 {
			continue
		}
		out = append(out, filepath.Join(profiles, name, "antigravity-acp"))
	}
	return out
}

func (a Agy) Paths(_ time.Time) []string {
	if a.scoped {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	compactRel := filepath.FromSlash(AgyTranscriptPath)
	fullRel := filepath.FromSlash(AgyFullTranscriptPath)
	for _, root := range a.roots() {
		brainDir := filepath.Join(root, "brain")
		entries, err := os.ReadDir(brainDir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			name := entry.Name()
			if !entry.IsDir() || strings.HasPrefix(name, ".") {
				continue
			}
			convDir := filepath.Join(brainDir, name)
			candidate := filepath.Join(convDir, compactRel)
			if st, err := os.Stat(candidate); err != nil || !st.Mode().IsRegular() {
				candidate = filepath.Join(convDir, fullRel)
				if st, err := os.Stat(candidate); err != nil || !st.Mode().IsRegular() {
					continue
				}
			}
			if !seen[candidate] {
				seen[candidate] = true
				out = append(out, candidate)
			}
		}
	}
	return out
}

// agyUsageConvDir returns the conversation directory (<root>/brain/<id>) for a transcript path.
func agyUsageConvDir(path string) string {
	logs := filepath.Dir(path)
	if filepath.Base(logs) != "logs" {
		return ""
	}
	sysgen := filepath.Dir(logs)
	if filepath.Base(sysgen) != ".system_generated" {
		return ""
	}
	convDir := filepath.Dir(sysgen)
	if filepath.Base(filepath.Dir(convDir)) != "brain" {
		return ""
	}
	return convDir
}

// session returns the Persona session id ("agy-<conversation>") so launcher and start-dir state lookups match.
func (Agy) Session(path string) string {
	convDir := agyUsageConvDir(path)
	if convDir == "" {
		return ""
	}
	return agyAgent + "-" + filepath.Base(convDir)
}

// StartDir reads the conversation's .persona-session.json cwd when present.
func (Agy) StartDir(path string, headCwd func(string) string) string {
	convDir := agyUsageConvDir(path)
	if convDir == "" {
		return ""
	}
	return headCwd(filepath.Join(convDir, ".persona-session.json"))
}
