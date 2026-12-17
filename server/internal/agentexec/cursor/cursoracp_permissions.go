package cursor

import (
	"encoding/json"
	"github.com/nwverse/persona/server/internal/agentjson"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
	"mvdan.cc/sh/v3/syntax"
)

type cursorCLIConfigPermissions struct {
	ApprovalMode        string
	AutoAcceptWebSearch bool
	Allow               []string
	Deny                []string
}

func loadCursorCLIConfigPermissions(home, cwd string) cursorCLIConfigPermissions {
	var out cursorCLIConfigPermissions
	var paths []string
	if home != "" {
		paths = append(paths, filepath.Join(cursorRoot(home), "cli-config.json"))
	}
	if cwd != "" {
		paths = append(paths, filepath.Join(cwd, ".cursor", "cli.json"))
	}
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil || len(raw) == 0 {
			continue
		}
		var cfg struct {
			ApprovalMode        string `json:"approvalMode"`
			AutoAcceptWebSearch bool   `json:"autoAcceptWebSearch"`
			Permissions         struct {
				Allow []string `json:"allow"`
				Deny  []string `json:"deny"`
			} `json:"permissions"`
		}
		if json.Unmarshal(raw, &cfg) != nil {
			continue
		}
		if strings.TrimSpace(cfg.ApprovalMode) != "" {
			out.ApprovalMode = strings.TrimSpace(cfg.ApprovalMode)
		}
		if cfg.AutoAcceptWebSearch {
			out.AutoAcceptWebSearch = true
		}
		out.Allow = append(out.Allow, cfg.Permissions.Allow...)
		out.Deny = append(out.Deny, cfg.Permissions.Deny...)
	}
	return out
}

func cursorACPAutoApprove(mode, toolName string, toolInput json.RawMessage, cwd, home string) bool {
	mode = normalizeCursorACPMode(mode)
	// 1. bypassPermissions (Allow all): approve every request with allow-once.
	if mode == proto.ModeBypass {
		return true
	}

	// 2. Read-only evaluation of user's ~/.cursor/cli-config.json (and workspace .cursor/cli.json).
	cfg := loadCursorCLIConfigPermissions(home, cwd)
	if cursorCLIRulesMatch(cfg.Deny, toolName, toolInput, cwd, home, false) {
		// Explicit deny rules always win over allow rules and built-in read-only defaults.
		return false
	}
	if mode != proto.ModePlan {
		if cursorCLIRulesMatch(cfg.Allow, toolName, toolInput, cwd, home, true) {
			return true
		}
		if cfg.AutoAcceptWebSearch && strings.EqualFold(toolName, "WebSearch") {
			return true
		}
	}

	// 3. acceptEdits mode auto-approves file edits/writes (never Delete).
	if mode == "acceptEdits" {
		switch strings.ToLower(strings.TrimSpace(toolName)) {
		case "edit", "write", "multiedit", "notebookedit":
			return true
		}
	}

	// 4. Safe read-only operations in default / plan / acceptEdits modes:
	//    - Read inside session cwd (non-credential, non-space, non-escaping)
	//    - Search / Grep / Glob inside session cwd (or without an escaping path)
	//    - Strictly read-only local Bash commands verified by the 4-layer AST allowlist
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "read":
		return cursorACPReadInWorkspaceSafe(toolInput, cwd, home)
	case "search", "grep", "glob":
		return cursorACPSearchInWorkspaceSafe(toolInput, cwd, home)
	case "bash":
		cmd := cursorACPExtractBashCommand(toolInput)
		if cmd == "" {
			return false
		}
		return cursorACPReadOnlyBash(unwrapShell(cmd), cwd, home)
	}
	return false
}

func cursorACPReadOnlyBash(cmd, cwd, home string) bool {
	if localBashReadOnly(home, cmd, cwd, cwd) {
		return true
	}
	if len(cmd) == 0 || len(cmd) > inboxReadOnlyMaxBytes || truncatedCommandNoteRe.MatchString(cmd) {
		return false
	}
	tree, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(cmd), "")
	if err != nil || len(tree.Stmts) == 0 {
		return false
	}
	astSafe := true
	var calls []*syntax.CallExpr
	pipedCalls := make(map[*syntax.CallExpr]bool)
	syntax.Walk(tree, func(node syntax.Node) bool {
		if !astSafe || node == nil {
			return false
		}
		switch x := node.(type) {
		case *syntax.File, *syntax.Word, *syntax.Lit:
		case *syntax.SglQuoted:
			if x.Dollar {
				astSafe = false
				return false
			}
		case *syntax.DblQuoted:
			if x.Dollar {
				astSafe = false
				return false
			}
		case *syntax.Stmt:
			if x.Background || x.Coprocess || x.Negated || x.Cmd == nil {
				astSafe = false
				return false
			}
			for _, r := range x.Redirs {
				if !inboxReadOnlyRedirAllowed(r) {
					astSafe = false
					return false
				}
			}
		case *syntax.BinaryCmd:
			if x.Op != syntax.Pipe && x.Op != syntax.PipeAll && x.Op != syntax.AndStmt && x.Op != syntax.OrStmt {
				astSafe = false
				return false
			}
			if (x.Op == syntax.Pipe || x.Op == syntax.PipeAll) && x.Y != nil {
				if c, ok := x.Y.Cmd.(*syntax.CallExpr); ok {
					pipedCalls[c] = true
				}
			}
		case *syntax.CallExpr:
			if len(x.Assigns) != 0 || len(x.Args) == 0 {
				astSafe = false
				return false
			}
			calls = append(calls, x)
		case *syntax.Redirect:
		default:
			astSafe = false
			return false
		}
		return astSafe
	})
	if !astSafe || len(calls) == 0 || len(calls) > inboxReadOnlyMaxCmds {
		return false
	}

	effCwd := cwd
	for _, call := range calls {
		words, ok := literalOnlyWords(call.Args)
		if !ok || len(words) == 0 {
			return false
		}
		if words[0] == "timeout" {
			if len(words) < 3 || !timeoutArg.MatchString(words[1]) {
				return false
			}
			words = words[2:]
		}
		switch words[0] {
		case "cd":
			if len(words) != 2 || strings.TrimSpace(cwd) == "" {
				return false
			}
			target := resolveCursorACPPath(words[1], effCwd, home)
			if target == "" || !pathStrictlyWithinDir(target, cwd) || identity.InSpace(target) {
				return false
			}
			if !pathAllowed(home, target, cwd, false) {
				return false
			}
			effCwd = target
		case "echo", "printf":
			// All arguments are already proven literal-only with no expansions or write redirects.
		default:
			if !localCommandAllowed(home, words[0], words[1:], effCwd, pipedCalls[call]) {
				return false
			}
		}
	}
	return true
}

func cursorACPExtractBashCommand(toolInput json.RawMessage) string {
	var in struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(toolInput, &in) != nil {
		return ""
	}
	return strings.TrimSpace(in.Command)
}

func cursorACPReadInWorkspaceSafe(toolInput json.RawMessage, cwd, home string) bool {
	if strings.TrimSpace(cwd) == "" {
		return false
	}
	rawPath := cursorACPInputPath(toolInput)
	if rawPath == "" {
		return false
	}
	absPath := resolveCursorACPPath(rawPath, cwd, home)
	if absPath == "" {
		return false
	}
	if !pathStrictlyWithinDir(absPath, cwd) {
		return false
	}
	if identity.InSpace(absPath) {
		return false
	}
	return pathAllowed(home, absPath, cwd, false)
}

func cursorACPSearchInWorkspaceSafe(toolInput json.RawMessage, cwd, home string) bool {
	if strings.TrimSpace(cwd) == "" {
		return false
	}
	rawPath := cursorACPInputPath(toolInput)
	if rawPath == "" {
		return pathAllowed(home, cwd, cwd, true)
	}
	absPath := resolveCursorACPPath(rawPath, cwd, home)
	if absPath == "" || !pathStrictlyWithinDir(absPath, cwd) || identity.InSpace(absPath) {
		return false
	}
	return pathAllowed(home, absPath, cwd, true)
}

func resolveCursorACPPath(rawPath, cwd, home string) string {
	p := strings.TrimSpace(rawPath)
	if p == "" || truncatedCommandNoteRe.MatchString(p) || shellcmd.HostMisreads(p) { // Windows: /c/Users is not under cwd
		return ""
	}
	p = proto.ExpandHome(p, home)
	if !filepath.IsAbs(p) {
		if strings.TrimSpace(cwd) == "" {
			return ""
		}
		p = filepath.Join(cwd, p)
	}
	return filepath.Clean(p)
}

func pathStrictlyWithinDir(target, dir string) bool {
	if target == "" || dir == "" {
		return false
	}
	cleanTarget := filepath.Clean(target)
	cleanDir := filepath.Clean(dir)
	rel, err := filepath.Rel(cleanDir, cleanTarget)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	// Also check symlink-resolved targets when both exist on disk.
	realDir, err1 := filepath.EvalSymlinks(cleanDir)
	realTarget, err2 := filepath.EvalSymlinks(cleanTarget)
	if err1 == nil && err2 == nil {
		r, rerr := filepath.Rel(realDir, realTarget)
		if rerr != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) || filepath.IsAbs(r) {
			return false
		}
	}
	return true
}

func cursorCLIRulesMatch(rules []string, toolName string, toolInput json.RawMessage, cwd, home string, requireAllSegments bool) bool {
	if len(rules) == 0 {
		return false
	}
	lowerTool := strings.ToLower(strings.TrimSpace(toolName))
	if lowerTool == "bash" {
		cmd := cursorACPExtractBashCommand(toolInput)
		if cmd == "" {
			return false
		}
		return cursorCLIShellRulesMatch(rules, unwrapShell(cmd), requireAllSegments)
	}

	for _, rawRule := range rules {
		kind, arg, ok := parseCursorCLIRule(rawRule)
		if !ok {
			continue
		}
		switch kind {
		case "read":
			if lowerTool != "read" && lowerTool != "search" && lowerTool != "grep" && lowerTool != "glob" {
				continue
			}
			p := resolveCursorACPPath(cursorACPInputPath(toolInput), cwd, home)
			if p != "" && cursorCLIPathPatternMatch(arg, p, cwd, home) {
				return true
			}
		case "write", "edit":
			if lowerTool != "edit" && lowerTool != "write" && lowerTool != "multiedit" && lowerTool != "notebookedit" && lowerTool != "delete" {
				continue
			}
			p := resolveCursorACPPath(cursorACPInputPath(toolInput), cwd, home)
			if p != "" && cursorCLIPathPatternMatch(arg, p, cwd, home) {
				return true
			}
		case "webfetch":
			if lowerTool != "webfetch" {
				continue
			}
			if arg == "*" || cursorCLIWebPatternMatch(arg, toolInput) {
				return true
			}
		case "websearch":
			if lowerTool != "websearch" {
				continue
			}
			if arg == "*" || cursorCLIWebPatternMatch(arg, toolInput) {
				return true
			}
		case "mcp":
			if !strings.HasPrefix(lowerTool, "mcp__") && lowerTool != "mcp" {
				continue
			}
			if arg == "*" || strings.EqualFold(arg, toolName) || strings.EqualFold(arg, strings.TrimPrefix(toolName, "mcp__")) {
				return true
			}
		}
	}
	return false
}

func cursorCLIShellRulesMatch(rules []string, cmd string, requireAllSegments bool) bool {
	var patterns []string
	for _, rawRule := range rules {
		kind, arg, ok := parseCursorCLIRule(rawRule)
		if ok && kind == "shell" && arg != "" {
			patterns = append(patterns, arg)
		}
	}
	if len(patterns) == 0 {
		return false
	}
	segs, ok := shellcmd.Split(cmd)
	if !ok || len(segs) == 0 {
		if !requireAllSegments {
			// For deny rules, fall back to direct text match even on complex syntax.
			for _, pat := range patterns {
				if cursorCLIShellPatternMatch(pat, strings.TrimSpace(cmd)) {
					return true
				}
			}
		}
		return false
	}
	for _, seg := range segs {
		if requireAllSegments {
			if len(seg.Words) == 0 || seg.Subst || seg.ArgSubst || len(seg.Nested) > 0 || strings.TrimSpace(seg.Redirect) != "" {
				return false
			}
			if shellcmd.CommandIndex(seg.Words, map[string]string{}) != 0 {
				return false
			}
		}
		segText := strings.TrimSpace(strings.Join(seg.Words, " "))
		matched := false
		for _, pat := range patterns {
			if cursorCLIShellPatternMatch(pat, segText) {
				matched = true
				break
			}
		}
		if requireAllSegments && !matched {
			return false
		}
		if !requireAllSegments && matched {
			return true
		}
	}
	return requireAllSegments
}

func parseCursorCLIRule(raw string) (kind, arg string, ok bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", false
	}
	open := strings.IndexByte(s, '(')
	if open <= 0 || !strings.HasSuffix(s, ")") {
		return "", "", false
	}
	kind = strings.ToLower(strings.TrimSpace(s[:open]))
	arg = strings.TrimSpace(s[open+1 : len(s)-1])
	if kind == "" || arg == "" {
		return "", "", false
	}
	return kind, arg, true
}

func cursorCLIShellPatternMatch(pattern, segText string) bool {
	pat := strings.TrimSpace(pattern)
	seg := strings.TrimSpace(segText)
	if pat == "" || seg == "" {
		return false
	}
	if pat == "*" {
		return true
	}
	// Normalize Claude/Cursor wildcard forms like "git:*" or "git *".
	if prefix, ok := strings.CutSuffix(pat, ":*"); ok {
		prefix = strings.TrimSpace(prefix)
		return seg == prefix || strings.HasPrefix(seg, prefix+" ")
	}
	if prefix, ok := strings.CutSuffix(pat, " *"); ok {
		prefix = strings.TrimSpace(prefix)
		return seg == prefix || strings.HasPrefix(seg, prefix+" ")
	}
	if strings.ContainsAny(pat, "*?") {
		matched, err := path.Match(pat, seg)
		return err == nil && matched
	}
	// Exact command or command-prefix token match: "ls" matches "ls" and "ls -la", NOT "lsof".
	return seg == pat || strings.HasPrefix(seg, pat+" ")
}

func cursorCLIPathPatternMatch(pattern, absPath, cwd, home string) bool {
	pat := strings.TrimSpace(pattern)
	if pat == "" || absPath == "" {
		return false
	}
	if pat == "*" || pat == "**" {
		return true
	}
	pat = proto.ExpandHome(pat, home)
	if !filepath.IsAbs(pat) && cwd != "" {
		pat = filepath.Join(cwd, pat)
	}
	slashPath := filepath.ToSlash(filepath.Clean(absPath))
	slashPat := filepath.ToSlash(pat)
	if strings.HasSuffix(slashPat, "/**") {
		base := strings.TrimSuffix(slashPat, "/**")
		return slashPath == base || strings.HasPrefix(slashPath, base+"/")
	}
	if strings.HasSuffix(slashPat, "/*") {
		base := strings.TrimSuffix(slashPat, "/*")
		return path.Dir(slashPath) == base
	}
	if strings.ContainsAny(slashPat, "*?") {
		matched, err := path.Match(slashPat, slashPath)
		return err == nil && matched
	}
	return slashPath == filepath.ToSlash(filepath.Clean(pat))
}

func cursorCLIWebPatternMatch(pattern string, toolInput json.RawMessage) bool {
	var m agentjson.Object
	if json.Unmarshal(toolInput, &m) != nil {
		return false
	}
	target := ""
	for _, k := range []string{"url", "domain", "query"} {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			target = strings.TrimSpace(v)
			break
		}
	}
	if target == "" {
		return false
	}
	pat := strings.TrimSpace(pattern)
	if rest, ok := strings.CutPrefix(strings.ToLower(pat), "domain:"); ok {
		return strings.Contains(strings.ToLower(target), strings.TrimSpace(rest))
	}
	if strings.ContainsAny(pat, "*?") {
		matched, err := path.Match(strings.ToLower(pat), strings.ToLower(target))
		return err == nil && matched
	}
	return strings.EqualFold(pat, target) || strings.Contains(strings.ToLower(target), strings.ToLower(pat))
}

func cursorACPFileRuleScope(toolInput json.RawMessage, cwd, home string) string {
	rawPath := cursorACPInputPath(toolInput)
	if rawPath == "" {
		return ""
	}
	absPath := resolveCursorACPPath(rawPath, cwd, home)
	if absPath == "" {
		return ""
	}
	normalized, err := json.Marshal(map[string]string{"file_path": absPath})
	if err != nil {
		return ""
	}
	return runtimeFileRuleScope(normalized, home)
}
