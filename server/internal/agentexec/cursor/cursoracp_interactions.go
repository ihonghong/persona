package cursor

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/nwverse/persona/server/internal/agentjson"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

const cursorACPAskQuestionSkipID = "__ask_question_skip__"

type cursorACPToolCall struct {
	ToolCallID string
	Title      string
	Kind       string
	Status     string
	RawInput   json.RawMessage
	Locations  []acpLocation
	ItemIndex  int
}

func cleanCursorACPToolCallID(raw string) string {
	s := strings.ReplaceAll(raw, "\r", "")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.TrimSpace(s)
	if len(s) > 128 {
		sum := sha256.Sum256([]byte(raw))
		return "call_" + hex.EncodeToString(sum[:12])
	}
	return s
}

func cursorACPCardID(prefix, sessionID, toolCallID string, seq int64) string {
	h := sha256.New()
	_, _ = h.Write([]byte(prefix))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(sessionID))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(toolCallID))
	if toolCallID == "" {
		_, _ = fmt.Fprintf(h, "\x00%d", seq)
	}
	return "cursor-acp-" + prefix + "-" + hex.EncodeToString(h.Sum(nil))[:16]
}

func cursorACPAlwaysKeys(toolName string, toolInput json.RawMessage, cwd, home, origin string) []string {
	toolName = strings.TrimSpace(toolName)
	if toolName == "" {
		return nil
	}
	switch strings.ToLower(toolName) {
	case "bash":
		if origin == originInbox {
			return nil
		}
		var in struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(toolInput, &in) != nil {
			return nil
		}
		cmd := strings.TrimSpace(in.Command)
		if cmd == "" || truncatedCommandNoteRe.MatchString(cmd) {
			return nil
		}
		cmd = strings.TrimSpace(unwrapShell(cmd))
		if cmd == "" {
			return nil
		}
		return []string{"tool:Bash"}
	case "edit", "write", "multiedit", "notebookedit":
		scope := cursorACPFileRuleScope(toolInput, cwd, home)
		if scope == "" {
			return nil
		}
		return []string{"tool:Edit(" + scope + ")"}
	case "delete":
		scope := cursorACPFileRuleScope(toolInput, cwd, home)
		if scope == "" {
			return nil
		}
		return []string{"tool:Delete(" + scope + ")"}
	case "read":
		scope := cursorACPFileRuleScope(toolInput, cwd, home)
		if scope == "" {
			return nil
		}
		return []string{"tool:Read(" + scope + ")"}
	default:
		if isKnownUnscopedAlwaysTool(toolName) || strings.EqualFold(toolName, "Search") {
			return []string{"tool:" + toolName}
		}
		if hasPathOrCommandInput(toolInput) {
			return nil
		}
		return []string{"tool:" + toolName}
	}
}

func cursorACPInputPath(raw json.RawMessage) string {
	var in struct {
		FilePath string `json:"file_path"`
		Path     string `json:"path"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return ""
	}
	p := strings.TrimSpace(cmp.Or(in.FilePath, in.Path))
	if p == "" || truncatedCommandNoteRe.MatchString(p) {
		return ""
	}
	if filepath.IsAbs(p) {
		p = filepath.Clean(p)
	}
	return p
}

func cursorACPMapTool(tc acpPermissionToolCall, cached *cursorACPToolCall) (toolName string, toolInput json.RawMessage, summary, alwaysLabel string) {
	kind := strings.ToLower(strings.TrimSpace(tc.Kind))
	title := strings.TrimSpace(tc.Title)
	var rawInput json.RawMessage
	rawInputFromTC := false
	var locs []acpLocation
	if cached != nil {
		if kind == "" {
			kind = strings.ToLower(strings.TrimSpace(cached.Kind))
		}
		if title == "" || (cursorACPIsGenericToolTitle(title) && strings.TrimSpace(cached.Title) != "" && !cursorACPIsGenericToolTitle(cached.Title)) {
			title = strings.TrimSpace(cached.Title)
		}
		if cursorACPHasMeaningfulInput(cached.RawInput) {
			rawInput = cached.RawInput
		} else if len(cached.RawInput) > 0 {
			rawInput = cached.RawInput
		}
		locs = cached.Locations
	}
	if cursorACPHasMeaningfulInput(tc.RawInput) {
		rawInput = tc.RawInput
		rawInputFromTC = true
	} else if len(rawInput) == 0 && len(tc.RawInput) > 0 {
		rawInput = tc.RawInput
	}
	if len(tc.Locations) > 0 {
		locs = tc.Locations
	}
	// Cursor ACP emits kind:"edit" in session/request_permission for Delete calls even when the
	// preceding tool_call had kind:"delete" and title "Delete `<path>`". Preserve delete so
	// acceptEdits mode and Edit AlwaysKeys never auto-approve file deletion.
	if kind == "edit" && ((cached != nil && strings.EqualFold(strings.TrimSpace(cached.Kind), "delete")) || strings.HasPrefix(title, "Delete ")) {
		kind = "delete"
	}

	switch kind {
	case "execute":
		cmd := cursorACPResolveCommand(rawInput, rawInputFromTC, title, tc.Content)
		toolName = "Bash"
		if cmd != "" {
			toolInput, _ = json.Marshal(map[string]string{"command": cmd})
			summary = cmd
			alwaysLabel = "Always allow Bash in this session"
		} else {
			toolInput = rawInputOrEmpty(rawInput)
			summary = title
		}
	case "edit":
		p := cursorACPExtractPath(rawInput, locs, tc.Content, title)
		toolName = "Edit"
		for _, c := range tc.Content {
			if c.Type == "diff" && c.OldText == nil {
				toolName = "Write"
				break
			}
		}
		if p != "" {
			toolInput, _ = json.Marshal(map[string]string{"file_path": p})
			summary = p
			alwaysLabel = "Always allow editing files in this directory"
		} else {
			toolInput = rawInputOrEmpty(rawInput)
			summary = title
		}
	case "delete":
		p := cursorACPExtractPath(rawInput, locs, tc.Content, title)
		toolName = "Delete"
		if p != "" {
			toolInput, _ = json.Marshal(map[string]string{"file_path": p})
			summary = p
			alwaysLabel = "Always allow deleting files in this directory"
		} else {
			toolInput = rawInputOrEmpty(rawInput)
			summary = title
		}
	case "read":
		p := cursorACPExtractPath(rawInput, locs, tc.Content, title)
		toolName = "Read"
		if p != "" {
			toolInput, _ = json.Marshal(map[string]string{"file_path": p})
			summary = p
			alwaysLabel = "Always allow reading files in this directory"
		} else {
			toolInput = rawInputOrEmpty(rawInput)
			summary = title
		}
	case "search":
		toolName = "Search"
		toolInput = rawInputOrEmpty(rawInput)
		summary = title
		alwaysLabel = "Always allow Search in this session"
	case "fetch":
		toolName = "WebFetch"
		toolInput = rawInputOrEmpty(rawInput)
		summary = title
		alwaysLabel = "Always allow WebFetch in this session"
	default:
		toolName = cursorACPInferToolName(title, kind)
		toolInput = rawInputOrEmpty(rawInput)
		summary = title
		if toolName != "" {
			alwaysLabel = "Always allow " + toolName + " in this session"
		}
	}
	return toolName, toolInput, summary, alwaysLabel
}

func rawInputOrEmpty(raw json.RawMessage) json.RawMessage {
	if len(raw) > 0 && json.Valid(raw) {
		return raw
	}
	return json.RawMessage(`{}`)
}

func cursorACPHasMeaningfulInput(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("{}")) {
		return false
	}
	var m agentjson.Object
	if json.Unmarshal(trimmed, &m) == nil {
		for _, v := range m {
			switch x := v.(type) {
			case nil:
			case string:
				if strings.TrimSpace(x) != "" {
					return true
				}
			case []any:
				if len(x) > 0 {
					return true
				}
			case agentjson.Object:
				if len(x) > 0 {
					return true
				}
			default:
				return true
			}
		}
		return false
	}
	return json.Valid(trimmed)
}

func cursorACPExpectsToolInput(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "execute", "edit", "delete", "read", "search", "fetch":
		return true
	default:
		return false
	}
}

func cursorACPIsGenericToolTitle(title string) bool {
	switch strings.TrimSpace(title) {
	case "Terminal", "Shell", "Bash", "Read File", "Edit File", "Delete File", "Codebase Search", "grep", "Find", "Fetch":
		return true
	default:
		return false
	}
}

func cursorACPResolveCommand(rawInput json.RawMessage, rawInputFromTC bool, title string, content []acpContentBlock) string {
	rawCmd := cursorACPExtractCommandFromRawInput(rawInput)
	titleCmd := cursorACPExtractCommandFromTitle(title)
	if rawInputFromTC && rawCmd != "" {
		return rawCmd
	}
	if rawCmd != "" {
		// In session/request_permission, rawInput comes only from cached partialToolCall
		// metadata while title carries formatOperation's exact finalized command. Prefer
		// title when it extends a partial streamed prefix from cached rawInput.
		if !rawInputFromTC && titleCmd != "" && len(titleCmd) > len(rawCmd) && strings.HasPrefix(titleCmd, rawCmd) {
			return titleCmd
		}
		return rawCmd
	}
	if titleCmd != "" {
		return titleCmd
	}
	return cursorACPExtractCommandFromContent(content)
}

func cursorACPExtractCommand(rawInput json.RawMessage, title string, content []acpContentBlock) string {
	return cursorACPResolveCommand(rawInput, true, title, content)
}

func cursorACPExtractCommandFromRawInput(rawInput json.RawMessage) string {
	if len(rawInput) == 0 {
		return ""
	}
	var m agentjson.Object
	if json.Unmarshal(rawInput, &m) == nil {
		for _, k := range []string{"command", "cmd", "script", "commandLine", "shellCommand"} {
			if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
	}
	return ""
}

func cursorACPExtractCommandFromTitle(title string) string {
	t := strings.TrimSpace(title)
	if t == "" || cursorACPIsGenericToolTitle(t) {
		return ""
	}
	if len(t) >= 6 && strings.HasPrefix(t, "```") && strings.HasSuffix(t, "```") {
		inner := strings.TrimPrefix(t, "```")
		inner = strings.TrimSuffix(inner, "```")
		if nl := strings.IndexByte(inner, '\n'); nl >= 0 && !strings.ContainsAny(inner[:nl], " \t") {
			inner = inner[nl+1:]
		}
		if s := strings.TrimSpace(inner); s != "" {
			return s
		}
	}
	// Unquote backticked title like "`rm -rf /tmp/foo`".
	if len(t) >= 2 && strings.HasPrefix(t, "`") && strings.HasSuffix(t, "`") {
		inner := t[1 : len(t)-1]
		inner = strings.ReplaceAll(inner, "\\`", "`")
		if s := strings.TrimSpace(inner); s != "" {
			return s
		}
	}
	return ""
}

func cursorACPExtractCommandFromContent(content []acpContentBlock) string {
	for _, c := range content {
		txt := cursorACPBlockText(c)
		if rest, ok := strings.CutPrefix(txt, "Not in allowlist:"); ok {
			if cmd := strings.TrimSpace(rest); cmd != "" {
				return cmd
			}
		}
	}
	return ""
}

func cursorACPExtractPath(rawInput json.RawMessage, locs []acpLocation, content []acpContentBlock, title string) string {
	if len(rawInput) > 0 {
		var m agentjson.Object
		if json.Unmarshal(rawInput, &m) == nil {
			for _, k := range []string{"file_path", "path", "target_file", "filename"} {
				if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
					return strings.TrimSpace(v)
				}
			}
		}
	}
	for _, c := range content {
		if c.Type == "diff" && strings.TrimSpace(c.Path) != "" {
			return strings.TrimSpace(c.Path)
		}
	}
	for _, loc := range locs {
		if strings.TrimSpace(loc.Path) != "" {
			return strings.TrimSpace(loc.Path)
		}
	}
	for _, prefix := range []string{"Write ", "Edit ", "Delete ", "Read ", "Modify ", "Create "} {
		if rest, ok := strings.CutPrefix(title, prefix); ok {
			p := strings.Trim(strings.TrimSpace(rest), "`'\"")
			if p != "" {
				return p
			}
		}
	}
	return ""
}

func cursorACPBlockText(c acpContentBlock) string {
	if c.Text != "" {
		return strings.TrimSpace(c.Text)
	}
	if c.Content != nil && c.Content.Text != "" {
		return strings.TrimSpace(c.Content.Text)
	}
	return ""
}

func cursorACPInferToolName(title, kind string) string {
	if kind != "" && kind != "other" {
		return strings.ToUpper(kind[:1]) + kind[1:]
	}
	t := strings.TrimSpace(title)
	if t == "" {
		return "CursorTool"
	}
	if i := strings.IndexAny(t, " \t:("); i > 0 {
		t = t[:i]
	}
	if len(t) > 48 {
		t = t[:48]
	}
	return cmp.Or(t, "CursorTool")
}

func (b *cursorACPBridge) handleACPRequest(ctx context.Context, s *cursorACPSession, method string, params json.RawMessage) (any, *acpRPCError) {
	switch method {
	case "session/request_permission":
		return b.handleACPPermission(ctx, s, params)
	case "_cursor/ask_question", "cursor/ask_question":
		return b.handleACPAskQuestion(ctx, s, params)
	case "_cursor/create_plan", "cursor/create_plan":
		return b.handleACPCreatePlan(ctx, s, params)
	default:
		return nil, &acpRPCError{Code: -32601, Message: "Method not found: " + method}
	}
}

func (b *cursorACPBridge) handleACPPermission(ctx context.Context, s *cursorACPSession, params json.RawMessage) (any, *acpRPCError) {
	var p acpRequestPermissionParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &acpRPCError{Code: -32602, Message: "invalid request_permission params: " + err.Error()}
	}

	// Fallback path for ask_question when Cursor ACP falls back to request_permission
	// with a synthetic `__ask_question_skip__` reject_once option.
	if isAskQuestionFallback(p.Options) {
		return b.handleACPAskQuestionFallback(ctx, s, p)
	}

	allowOnceID := findACPOptionID(p.Options, "allow-once", "allow_once")
	rejectOnceID := findACPOptionID(p.Options, "reject-once", "reject_once")

	var toPush []proto.Item
	var toUpdate []proto.Item
	var clearDelta bool
	var history string

	s.mu.Lock()
	mode := s.mode
	cwd := s.cwd
	cached := s.lookupToolCallLocked(p.ToolCall.ToolCallID)
	toolName, toolInput, summary, alwaysLabel := cursorACPMapTool(p.ToolCall, cached)
	if tc := s.getToolCallLocked(p.ToolCall.ToolCallID); tc != nil {
		if strings.TrimSpace(p.ToolCall.Title) != "" && (!cursorACPIsGenericToolTitle(p.ToolCall.Title) || strings.TrimSpace(tc.Title) == "") {
			tc.Title = p.ToolCall.Title
		}
		if cursorACPHasMeaningfulInput(toolInput) {
			tc.RawInput = slices.Clone(toolInput)
		}
		if !s.loading {
			hadText := s.curText.Len() > 0
			flushed, item, updated, appended := s.syncToolCallItemLocked(tc, p.ToolCall, true)
			if len(flushed) > 0 {
				toPush = append(toPush, flushed...)
			}
			if appended {
				toPush = append(toPush, item)
			}
			if updated {
				toUpdate = append(toUpdate, item)
			}
			if hadText && s.curText.Len() == 0 {
				clearDelta = true
			}
			history = s.historyTokenLocked()
		}
	}
	s.mu.Unlock()

	for _, it := range toUpdate {
		b.pushItemUpdate(s.id, it, history)
	}
	if len(toPush) > 0 {
		b.pushItems(s.id, toPush, history)
	}
	if clearDelta {
		b.pushDelta(s.id, "")
	}

	// Auto-approve with allow-once (NEVER allow-always so ~/.cursor/cli-config.json is never mutated)
	// when allowed by permission mode, user's read-only ~/.cursor/cli-config.json rules, or safe read-only defaults.
	if allowOnceID != "" && cursorACPAutoApprove(mode, toolName, toolInput, cwd, b.home) {
		return acpPermissionSelected(allowOnceID), nil
	}

	cleanID := cleanCursorACPToolCallID(p.ToolCall.ToolCallID)
	cardID := cursorACPCardID("perm", s.id, p.ToolCall.ToolCallID, b.nextCardSeq.Add(1))
	req := agentjson.Object{
		"id":           cardID,
		"kind":         proto.IxPermission,
		"session_id":   s.id,
		"cwd":          cwd,
		"tool_name":    toolName,
		"tool_input":   toolInput,
		"tool_use_id":  cleanID,
		"summary":      summary,
		"always_label": alwaysLabel,
	}

	res, err := b.askPermissionCard(ctx, s, req, cardID, toolName, toolInput, cwd)
	if err != nil {
		return acpPermissionCancelled(), nil
	}
	if res.Allow != nil && *res.Allow {
		// CRITICAL: Always send allow-once to Cursor ACP regardless of res.Always / res.Remembered.
		// Hub-side AlwaysKeys handles session-level "Always allow" without ever mutating ~/.cursor/cli-config.json.
		if allowOnceID != "" {
			return acpPermissionSelected(allowOnceID), nil
		}
		return acpPermissionCancelled(), nil
	}
	if res.Allow != nil && !*res.Allow {
		if reason := strings.TrimSpace(cmp.Or(res.Message, res.Feedback)); reason != "" {
			s.noteRefusal(reason)
		}
		if rejectOnceID != "" {
			return acpPermissionSelected(rejectOnceID), nil
		}
		return acpPermissionCancelled(), nil
	}
	// Dismissed / cancelled / expired.
	return acpPermissionCancelled(), nil
}

func isAskQuestionFallback(options []acpPermissionOption) bool {
	for _, opt := range options {
		if opt.OptionID == cursorACPAskQuestionSkipID {
			return true
		}
	}
	return false
}

func (b *cursorACPBridge) handleACPAskQuestionFallback(ctx context.Context, s *cursorACPSession, p acpRequestPermissionParams) (any, *acpRPCError) {
	questionText := ""
	for _, c := range p.ToolCall.Content {
		if txt := cursorACPBlockText(c); txt != "" {
			questionText = txt
			break
		}
	}
	if questionText == "" {
		questionText = strings.TrimSpace(p.ToolCall.Title)
	}
	if questionText == "" {
		questionText = "Please choose an option"
	}
	header := strings.TrimSpace(p.ToolCall.Title)
	if header == questionText {
		header = ""
	}

	opts := make([]proto.QuestionOption, 0, len(p.Options))
	byLabel := make(map[string]string, len(p.Options))
	for _, opt := range p.Options {
		if opt.OptionID == cursorACPAskQuestionSkipID {
			continue
		}
		label := strings.TrimSpace(cmp.Or(opt.Name, opt.OptionID))
		opts = append(opts, proto.QuestionOption{Label: label})
		byLabel[label] = opt.OptionID
	}

	s.mu.Lock()
	cwd := s.cwd
	s.mu.Unlock()

	cleanID := cleanCursorACPToolCallID(p.ToolCall.ToolCallID)
	cardID := cursorACPCardID("askfb", s.id, p.ToolCall.ToolCallID, b.nextCardSeq.Add(1))
	req := agentjson.Object{
		"id":          cardID,
		"kind":        proto.IxQuestion,
		"session_id":  s.id,
		"cwd":         cwd,
		"tool_name":   "AskQuestion",
		"tool_use_id": cleanID,
		"can_cancel":  true,
		"questions": []proto.Question{{
			Header:   header,
			Question: questionText,
			Options:  opts,
		}},
	}
	res, err := b.askCard(ctx, s, req)
	if err != nil || res.Cancel || res.Dismiss {
		return acpPermissionCancelled(), nil
	}
	picked := strings.TrimSpace(res.Answers[questionText])
	if picked == "" {
		for _, v := range res.Answers {
			if strings.TrimSpace(v) != "" {
				picked = strings.TrimSpace(v)
				break
			}
		}
	}
	if picked == "" {
		return acpPermissionSelected(cursorACPAskQuestionSkipID), nil
	}
	if optID, ok := byLabel[picked]; ok {
		return acpPermissionSelected(optID), nil
	}
	// Match case-insensitively or by raw optionId.
	for _, opt := range p.Options {
		if opt.OptionID == cursorACPAskQuestionSkipID {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(opt.Name), picked) || opt.OptionID == picked {
			return acpPermissionSelected(opt.OptionID), nil
		}
	}
	return acpPermissionSelected(cursorACPAskQuestionSkipID), nil
}

func (b *cursorACPBridge) handleACPAskQuestion(ctx context.Context, s *cursorACPSession, params json.RawMessage) (any, *acpRPCError) {
	var p acpAskQuestionParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &acpRPCError{Code: -32602, Message: "invalid ask_question params: " + err.Error()}
	}
	if len(p.Questions) == 0 {
		return agentjson.Object{"outcome": agentjson.Object{"outcome": "skipped", "reason": "No questions provided"}}, nil
	}

	questions := make([]proto.Question, 0, len(p.Questions))
	promptKeys := make([]string, len(p.Questions))
	seenPrompts := make(map[string]int, len(p.Questions))
	for i, q := range p.Questions {
		prompt := strings.TrimSpace(cmp.Or(q.Prompt, q.ID))
		if seenPrompts[prompt] > 0 {
			prompt = fmt.Sprintf("%s (%d)", prompt, seenPrompts[prompt]+1)
		}
		seenPrompts[prompt]++
		promptKeys[i] = prompt

		opts := make([]proto.QuestionOption, 0, len(q.Options))
		for _, opt := range q.Options {
			opts = append(opts, proto.QuestionOption{Label: strings.TrimSpace(cmp.Or(opt.Label, opt.ID))})
		}
		header := ""
		if i == 0 {
			header = strings.TrimSpace(p.Title)
		}
		questions = append(questions, proto.Question{
			Header:      header,
			Question:    prompt,
			Options:     opts,
			MultiSelect: q.AllowMultiple,
		})
	}

	s.mu.Lock()
	cwd := s.cwd
	s.mu.Unlock()

	cleanID := cleanCursorACPToolCallID(p.ToolCallID)
	cardID := cursorACPCardID("ask", s.id, p.ToolCallID, b.nextCardSeq.Add(1))
	req := agentjson.Object{
		"id":          cardID,
		"kind":        proto.IxQuestion,
		"session_id":  s.id,
		"cwd":         cwd,
		"tool_name":   "AskQuestion",
		"tool_use_id": cleanID,
		"can_cancel":  true,
		"questions":   questions,
	}
	res, err := b.askCard(ctx, s, req)
	if err != nil || res.Cancel || res.Dismiss {
		return agentjson.Object{"outcome": agentjson.Object{"outcome": "cancelled"}}, nil
	}

	answers := make([]agentjson.Object, 0, len(p.Questions))
	for i, q := range p.Questions {
		rawAns := strings.TrimSpace(res.Answers[promptKeys[i]])
		if rawAns == "" {
			rawAns = strings.TrimSpace(res.Answers[q.Prompt])
		}
		if rawAns == "" {
			continue
		}
		selectedIDs := matchAskQuestionOptions(q, rawAns)
		if len(selectedIDs) > 0 {
			answers = append(answers, agentjson.Object{
				"questionId":        q.ID,
				"selectedOptionIds": selectedIDs,
			})
		}
	}
	if len(answers) == 0 {
		return agentjson.Object{
			"outcome": agentjson.Object{
				"outcome": "skipped",
				"reason":  "User skipped questions",
			},
		}, nil
	}
	return agentjson.Object{
		"outcome": agentjson.Object{
			"outcome": "answered",
			"answers": answers,
		},
	}, nil
}

func matchAskQuestionOptions(q acpAskQuestion, answer string) []string {
	var parts []string
	if q.AllowMultiple {
		for _, tok := range strings.Split(answer, ",") {
			if t := strings.TrimSpace(tok); t != "" {
				parts = append(parts, t)
			}
		}
	} else {
		parts = []string{strings.TrimSpace(answer)}
	}
	out := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, part := range parts {
		if part == "" {
			continue
		}
		matched := ""
		for _, opt := range q.Options {
			lbl := strings.TrimSpace(cmp.Or(opt.Label, opt.ID))
			if part == lbl || part == opt.ID || strings.EqualFold(part, lbl) {
				matched = opt.ID
				break
			}
		}
		if matched == "" {
			// Pass free-text answer through if user typed a custom answer.
			matched = part
		}
		if _, dup := seen[matched]; !dup {
			seen[matched] = struct{}{}
			out = append(out, matched)
		}
	}
	return out
}

func (b *cursorACPBridge) handleACPCreatePlan(ctx context.Context, s *cursorACPSession, params json.RawMessage) (any, *acpRPCError) {
	var p acpCreatePlanParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &acpRPCError{Code: -32602, Message: "invalid create_plan params: " + err.Error()}
	}
	planText := formatCursorACPPlan(p)

	s.mu.Lock()
	cwd := s.cwd
	prevMode := s.mode
	s.mu.Unlock()

	cleanID := cleanCursorACPToolCallID(p.ToolCallID)
	cardID := cursorACPCardID("plan", s.id, p.ToolCallID, b.nextCardSeq.Add(1))
	req := agentjson.Object{
		"id":          cardID,
		"kind":        proto.IxPlan,
		"session_id":  s.id,
		"cwd":         cwd,
		"tool_name":   "CreatePlan",
		"tool_use_id": cleanID,
		"plan":        planText,
	}
	res, err := b.askCard(ctx, s, req)
	if err != nil || res.Cancel || res.Dismiss {
		return agentjson.Object{"outcome": agentjson.Object{"outcome": "cancelled"}}, nil
	}
	approved := (res.Approve != nil && *res.Approve) || (res.Allow != nil && *res.Allow)
	if approved {
		// If the user approved the plan with a target execution mode, switch out of plan mode.
		nextMode := strings.TrimSpace(res.Mode)
		if nextMode == "" && prevMode == proto.ModePlan {
			nextMode = proto.ModeDefault
		}
		if nextMode != "" && nextMode != prevMode {
			_ = b.applySessionMode(ctx, s, nextMode)
			_ = b.peer.Notify(proto.EventModeSet, proto.ModeSetEvent{
				SessionID: s.id,
				From:      prevMode,
				To:        nextMode,
				Actor:     res.ModeActor,
			})
		}
		return agentjson.Object{"outcome": agentjson.Object{"outcome": "accepted"}}, nil
	}
	reason := strings.TrimSpace(cmp.Or(res.Feedback, res.Message))
	if reason == "" {
		reason = "User rejected plan"
	}
	return agentjson.Object{
		"outcome": agentjson.Object{
			"outcome": "rejected",
			"reason":  reason,
		},
	}, nil
}

func formatCursorACPPlan(p acpCreatePlanParams) string {
	var sb strings.Builder
	name := strings.TrimSpace(p.Name)
	overview := strings.TrimSpace(p.Overview)
	body := strings.TrimSpace(p.Plan)
	if name != "" && !strings.Contains(body, name) {
		sb.WriteString("# ")
		sb.WriteString(name)
		sb.WriteString("\n\n")
	}
	if overview != "" && !strings.Contains(body, overview) {
		sb.WriteString(overview)
		sb.WriteString("\n\n")
	}
	if body != "" {
		sb.WriteString(body)
	}
	if len(p.Todos) > 0 && body == "" {
		for _, td := range p.Todos {
			mark := " "
			if strings.EqualFold(td.Status, "completed") {
				mark = "x"
			}
			sb.WriteString(fmt.Sprintf("- [%s] %s\n", mark, strings.TrimSpace(td.Content)))
		}
	}
	return strings.TrimSpace(sb.String())
}

func findACPOptionID(options []acpPermissionOption, preferredID, kind string) string {
	for _, opt := range options {
		if opt.OptionID == preferredID {
			return opt.OptionID
		}
	}
	for _, opt := range options {
		if opt.Kind == kind {
			return opt.OptionID
		}
	}
	return ""
}

func acpPermissionSelected(optionID string) agentjson.Object {
	return agentjson.Object{
		"outcome": agentjson.Object{
			"outcome":  "selected",
			"optionId": optionID,
		},
	}
}

func acpPermissionCancelled() agentjson.Object {
	return agentjson.Object{
		"outcome": agentjson.Object{
			"outcome": "cancelled",
		},
	}
}
