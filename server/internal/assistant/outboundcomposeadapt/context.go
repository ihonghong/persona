package outboundcomposeadapt

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/larkfamily"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

const (
	coldStartLookbackDays = 14
	maxChatSinceBytes     = 16 << 10
	maxTodoNotesScanBytes = 16 << 10
	maxContextProjects    = 4
	maxProjectMemoryRead  = 12
	maxProjectLogLines    = 10
	maxSummaryParagraphs  = 4
)

type sentAsUserReader interface {
	SentAsUsersForArchive(ctx context.Context, connector string, since, until time.Time) ([]connectorwire.SentAsUser, error)
}

// ContextRequest is an immutable input to local zero-RPC Context Pack assembly.
type ContextRequest struct {
	machine          string
	session          string
	todoID           string
	channel          string
	target           string
	accountScope     string
	targetScope      visiblewrite.PrivacyScope
	chatTitle        string
	draft            string
	ask              string
	incomingContext  string
	entityLabels     []string
	recipientCount   int
	isGroup          bool
	explicitSnippets []outboundcompose.ContextSnippet
}

// ContextRequestOption configures optional fields on ContextRequest.
type ContextRequestOption func(*ContextRequest)

func WithTodoID(id string) ContextRequestOption {
	return func(r *ContextRequest) { r.todoID = strings.TrimSpace(id) }
}

func WithAccountScope(scope string) ContextRequestOption {
	return func(r *ContextRequest) { r.accountScope = strings.TrimSpace(scope) }
}

func WithChatTitle(title string) ContextRequestOption {
	return func(r *ContextRequest) { r.chatTitle = strings.TrimSpace(title) }
}

func WithAskText(ask string) ContextRequestOption {
	return func(r *ContextRequest) { r.ask = strings.TrimSpace(ask) }
}

func WithIncomingContext(text string) ContextRequestOption {
	return func(r *ContextRequest) { r.incomingContext = strings.TrimSpace(text) }
}

func WithEntityLabels(labels []string) ContextRequestOption {
	return func(r *ContextRequest) { r.entityLabels = slices.Clone(labels) }
}

func WithConversationShape(recipientCount int, isGroup bool) ContextRequestOption {
	return func(r *ContextRequest) {
		r.recipientCount = recipientCount
		r.isGroup = isGroup
	}
}

func WithExplicitSnippets(snippets []outboundcompose.ContextSnippet) ContextRequestOption {
	return func(r *ContextRequest) { r.explicitSnippets = slices.Clone(snippets) }
}

// NewContextRequest constructs an immutable ContextRequest for local zero-RPC context assembly.
func NewContextRequest(
	machine, session, channel, target string,
	targetScope visiblewrite.PrivacyScope,
	draft string,
	opts ...ContextRequestOption,
) ContextRequest {
	req := ContextRequest{
		machine:     strings.TrimSpace(machine),
		session:     strings.TrimSpace(session),
		channel:     strings.TrimSpace(channel),
		target:      strings.TrimSpace(target),
		targetScope: targetScope,
		draft:       draft,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&req)
		}
	}
	return req
}

func (r ContextRequest) Machine() string                        { return r.machine }
func (r ContextRequest) Session() string                        { return r.session }
func (r ContextRequest) TodoID() string                         { return r.todoID }
func (r ContextRequest) Channel() string                        { return r.channel }
func (r ContextRequest) Target() string                         { return r.target }
func (r ContextRequest) AccountScope() string                   { return r.accountScope }
func (r ContextRequest) TargetScope() visiblewrite.PrivacyScope { return r.targetScope }
func (r ContextRequest) ChatTitle() string                      { return r.chatTitle }
func (r ContextRequest) Draft() string                          { return r.draft }
func (r ContextRequest) Ask() string                            { return r.ask }
func (r ContextRequest) IncomingContext() string                { return r.incomingContext }
func (r ContextRequest) EntityLabels() []string                 { return slices.Clone(r.entityLabels) }
func (r ContextRequest) RecipientCount() int                    { return r.recipientCount }
func (r ContextRequest) IsGroup() bool                          { return r.isGroup }

// ResolveAudienceRegister resolves Engineer (default) vs Executive register from explicit
// conversation/ask signals without calling a model.
func ResolveAudienceRegister(chatTitle, ask string) visiblewrite.AudienceRegister {
	combined := strings.ToLower(strings.TrimSpace(chatTitle + " " + ask))
	if combined == "" {
		return visiblewrite.RegisterEngineer
	}
	for _, cue := range []string{
		"executive", "leadership", "management", "board", "steerco",
		// i18n-ignore: matched against incoming Chinese chat titles and asks
		"管理层", "高管", "老板", "总监", "汇报", "周报汇报", "月报汇报",
	} {
		if strings.Contains(combined, cue) {
			return visiblewrite.RegisterExecutive
		}
	}
	for _, token := range strings.FieldsFunc(combined, func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'))
	}) {
		switch token {
		case "exec", "vp", "svp", "evp", "ceo", "cto", "cfo", "coo", "gm", "director":
			return visiblewrite.RegisterExecutive
		}
	}
	return visiblewrite.RegisterEngineer
}

// AssembleContextPack builds a PrivacyScope-filtered ContextPack using strictly local runtime state
// (ZERO network RPCs, NEVER reads people/*/summary.md, NEVER reads other chats).
func (c *Component) AssembleContextPack(ctx context.Context, req ContextRequest) outboundcompose.ContextPack {
	pack, _ := c.assembleContextPackWithCorpus(ctx, req)
	return pack
}

func (c *Component) assembleContextPackWithCorpus(ctx context.Context, req ContextRequest) (outboundcompose.ContextPack, []string) {
	now := c.now()
	rawSnippets := make([]outboundcompose.ContextSnippet, 0, len(req.explicitSnippets)+16)
	rawSnippets = append(rawSnippets, req.explicitSnippets...)

	var humanCorpus []string
	if req.incomingContext != "" {
		humanCorpus = append(humanCorpus, req.incomingContext)
		rawSnippets = append(rawSnippets, outboundcompose.NewContextSnippet(
			outboundcompose.SourceThreadHistory,
			req.incomingContext,
			req.targetScope,
			req.accountScope,
			visiblewrite.ProvenanceHuman,
		))
	}

	var projectSlugs []string
	addProjectSlug := func(slug string) {
		slug = strings.TrimSpace(slug)
		if slug == "" || len(projectSlugs) >= maxContextProjects || slices.Contains(projectSlugs, slug) {
			return
		}
		projectSlugs = append(projectSlugs, slug)
	}

	// 1. Active Todo notes (fail-closed to PrivacyOwnerPrivate when restricted/personal/health).
	// Workspace-level todo notes carry no account ownership tag ("") so account-scoped multi-account
	// sends fail closed instead of forging req.accountScope onto workspace notes.
	if c.host != nil {
		if todoCtx, ok := c.host.ActiveTodoContext(ctx, req.machine, req.session, req.todoID); ok {
			todoScope := visiblewrite.PrivacyInternalWorkspace
			if todoCtx.Restricted() {
				todoScope = visiblewrite.PrivacyOwnerPrivate
			}
			for _, chunk := range splitTodoNoteChunks(todoCtx.Title(), todoCtx.Notes()) {
				rawSnippets = append(rawSnippets, outboundcompose.NewContextSnippet(
					outboundcompose.SourceTodoNotes,
					chunk,
					todoScope,
					"",
					visiblewrite.ProvenanceAgent,
				))
			}
			if !todoCtx.Restricted() {
				addProjectSlug(todoCtx.ProjectSlug())
			}
		}
	}

	// 2. Local KB: same-chat 14-day human history (minus Agent sends) + linked project memory/summary/log.
	// Strictly NEVER reads people/*/summary.md or unrelated chats.
	isGroup := req.isGroup
	recipientCount := req.recipientCount
	chatTitle := req.chatTitle
	if c.host != nil {
		if eng, _ := c.host.Knowledge(); eng != nil && eng.Store != nil {
			chat := lookupSameChatLocal(eng.Store, req.channel, req.target)
			if chat != nil {
				if chatTitle == "" {
					chatTitle = chat.Name
				}
				if chat.Kind == "group" {
					isGroup = true
				}
				if recipientCount == 0 && len(chat.People) > 0 {
					recipientCount = len(chat.People)
				}
				since := now.Add(-coldStartLookbackDays * 24 * time.Hour)
				agentSent := c.loadAgentSentTexts(ctx, chat.Connector, chat.Source, since, now)
				if rawHistory := eng.Store.Since(chat.ID, since, maxChatSinceBytes); rawHistory != "" {
					humanCorpus = append(humanCorpus, extractHumanChatMessages(rawHistory, agentSent)...)
				}
				for _, slug := range chat.Projects {
					addProjectSlug(slug)
				}
			}
			for _, slug := range projectSlugs {
				rawSnippets = append(rawSnippets, collectProjectSnippets(eng, slug)...)
			}
		}
	}

	register := ResolveAudienceRegister(chatTitle, req.ask)
	pack := outboundcompose.BuildContextPack(
		req.draft,
		req.targetScope,
		req.accountScope,
		rawSnippets,
		humanCorpus,
		req.entityLabels,
		outboundcompose.WithRecipientCount(recipientCount),
		outboundcompose.WithIsGroup(isGroup),
		outboundcompose.WithContextAudienceRegister(register),
	)
	return pack, humanCorpus
}

// lookupSameChatLocal resolves the same chat by exact direct key lookup only (zero full-disk
// st.Chats() scans), matching Lark-family connector aliases via larkfamily.
func lookupSameChatLocal(st *kb.Store, channel, target string) *kb.Chat {
	trimmedTarget := strings.TrimSpace(target)
	if st == nil || trimmedTarget == "" {
		return nil
	}
	candidates := []string{trimmedTarget}
	if chat := larkfamily.Chat(trimmedTarget); chat != "" && chat != trimmedTarget {
		candidates = append(candidates, chat)
	}
	chNorm := strings.ToLower(strings.TrimSpace(channel))
	if larkfamily.IsSource(chNorm) || chNorm == "feishu" {
		for _, src := range larkfamily.Connectors() {
			for _, cand := range candidates {
				if c, ok := st.Chat(kb.ChatID(src, cand)); ok {
					return c
				}
			}
		}
	} else if source := canonicalKBSource(chNorm); source != "" {
		for _, cand := range candidates {
			if c, ok := st.Chat(kb.ChatID(source, cand)); ok {
				return c
			}
		}
	}
	for _, cand := range candidates {
		if c, ok := st.Chat(cand); ok {
			return c
		}
	}
	return nil
}

func canonicalKBSource(channel string) string {
	switch strings.ToLower(strings.TrimSpace(channel)) {
	case "larkcli", "lark", "larksync", "feishu":
		return "lark"
	case "mail", "email":
		return "mail"
	case "imessage":
		return "imessage"
	default:
		return strings.ToLower(strings.TrimSpace(channel))
	}
}

func (c *Component) loadAgentSentTexts(ctx context.Context, connector, source string, since, until time.Time) map[string]struct{} {
	if c.host == nil {
		return nil
	}
	st := c.host.Store()
	if st == nil {
		return nil
	}
	reader, ok := st.(sentAsUserReader)
	if !ok {
		return nil
	}
	var connectors []string
	if larkfamily.IsSource(connector) || larkfamily.IsSource(source) {
		connectors = larkfamily.Connectors()
	} else {
		conn := strings.TrimSpace(connector)
		if conn == "" {
			conn = strings.TrimSpace(source)
		}
		if conn == "" {
			return nil
		}
		connectors = []string{conn}
	}
	var out map[string]struct{}
	for _, conn := range connectors {
		rows, err := reader.SentAsUsersForArchive(ctx, conn, since.Add(-time.Hour), until.Add(time.Hour))
		if err != nil || len(rows) == 0 {
			continue
		}
		for _, r := range rows {
			// Preserve owner-authored sends in human corpus H; exclude only agent/model-authored rows.
			if outboundvoice.LedgerAuthored(r) == proto.SentAuthoredOwner {
				continue
			}
			if norm := normalizeMsgKey(r.Text); norm != "" {
				if out == nil {
					out = make(map[string]struct{}, len(rows))
				}
				out[norm] = struct{}{}
			}
		}
	}
	return out
}

func extractHumanChatMessages(raw string, agentSent map[string]struct{}) []string {
	var out []string
	var cur strings.Builder
	flush := func() {
		text := strings.TrimSpace(cur.String())
		cur.Reset()
		if text == "" {
			return
		}
		if _, isAgent := agentSent[normalizeMsgKey(text)]; isAgent {
			return
		}
		out = append(out, text)
	}
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(line, "## ") || strings.TrimSpace(line) == "…" {
			flush()
			continue
		}
		if strings.HasPrefix(line, "- ") {
			flush()
			body := strings.TrimSpace(line[2:])
			// Strip leading "HH:MM " timestamp if present.
			if len(body) >= 6 && body[2] == ':' && body[5] == ' ' {
				body = strings.TrimSpace(body[6:])
			}
			// Strip "Sender: " prefix when present (measure sender width in runes, not bytes).
			if idx := strings.Index(body, ":"); idx > 0 && utf8.RuneCountInString(body[:idx]) <= 48 {
				sender := strings.ToLower(strings.TrimSpace(body[:idx]))
				if isBotSenderName(sender) {
					continue
				}
				body = strings.TrimSpace(body[idx+1:])
			}
			cur.WriteString(body)
			continue
		}
		if cur.Len() > 0 && strings.TrimSpace(line) != "" {
			cur.WriteByte(' ')
			cur.WriteString(strings.TrimSpace(line))
		}
	}
	flush()
	return out
}

func isBotSenderName(lowerSender string) bool {
	if lowerSender == "bot" || lowerSender == "assistant" || lowerSender == "persona" {
		return true
	}
	// i18n-ignore: matched against Chinese bot sender suffixes in stored chat logs
	for _, suffix := range []string{" bot", "_bot", "-bot", "(bot)", "[bot]", "机器人"} {
		if strings.HasSuffix(lowerSender, suffix) {
			return true
		}
	}
	for _, prefix := range []string{"bot ", "bot_", "bot-"} {
		if strings.HasPrefix(lowerSender, prefix) {
			return true
		}
	}
	return false
}

func collectProjectSnippets(eng *kb.Engine, slug string) []outboundcompose.ContextSnippet {
	if eng == nil || eng.Store == nil || strings.TrimSpace(slug) == "" {
		return nil
	}
	var out []outboundcompose.ContextSnippet
	records := eng.ProjectMemory(slug, maxProjectMemoryRead)
	superseded := make(map[string]struct{}, len(records))
	for _, rec := range records {
		if rec.SupersedesID != "" {
			superseded[rec.SupersedesID] = struct{}{}
		}
	}
	for _, rec := range records {
		if rec.ID != "" {
			if _, gone := superseded[rec.ID]; gone {
				continue
			}
		}
		text := formatProjectMemorySnippet(rec)
		if text == "" {
			continue
		}
		origin := visiblewrite.ProvenanceAgent
		if rec.Origin == kb.OriginHuman || (rec.Origin == "" && rec.Verification == kb.ProjectMemoryOwner) {
			origin = visiblewrite.ProvenanceHuman
		}
		// Workspace-owned project memory carries no forged account tag ("") so multi-account scoped sends fail closed.
		out = append(out, outboundcompose.NewContextSnippet(
			outboundcompose.SourceProjectMemory,
			text,
			visiblewrite.PrivacyInternalWorkspace,
			"",
			origin,
		))
	}
	if proj, ok := eng.Store.Project(slug); ok {
		origin := visiblewrite.ProvenanceAgent
		if proj.SummaryOrigin == kb.OriginHuman {
			origin = visiblewrite.ProvenanceHuman
		}
		if sum := strings.TrimSpace(eng.Store.Summary(kb.KindProject, slug)); sum != "" {
			for _, para := range splitParagraphs(sum, maxSummaryParagraphs) {
				out = append(out, outboundcompose.NewContextSnippet(
					outboundcompose.SourceProjectSummary,
					para,
					visiblewrite.PrivacyInternalWorkspace,
					"",
					origin,
				))
			}
		}
	}
	for _, logLine := range eng.Store.Log(slug, maxProjectLogLines) {
		trimmed := strings.TrimSpace(strings.TrimPrefix(logLine, "- "))
		if trimmed == "" {
			continue
		}
		out = append(out, outboundcompose.NewContextSnippet(
			outboundcompose.SourceProjectSummary,
			trimmed,
			visiblewrite.PrivacyInternalWorkspace,
			"",
			visiblewrite.ProvenanceAgent,
		))
	}
	return out
}

func formatProjectMemorySnippet(rec kb.ProjectMemoryRecord) string {
	switch rec.Type {
	case kb.ProjectMemoryDecision:
		if rec.Question != "" && rec.Decision != "" {
			if rec.Reason != "" {
				return rec.Question + " -> " + rec.Decision + " (" + rec.Reason + ")"
			}
			return rec.Question + " -> " + rec.Decision
		}
		return strings.TrimSpace(rec.Decision)
	case kb.ProjectMemoryLessonRetired:
		return ""
	default:
		return strings.TrimSpace(rec.Conclusion)
	}
}

func splitTodoNoteChunks(title, notes string) []string {
	var chunks []string
	if t := strings.TrimSpace(title); t != "" {
		chunks = append(chunks, t)
	}
	if notes == "" || len(chunks) >= 8 {
		return chunks
	}
	rem := notes
	if len(rem) > maxTodoNotesScanBytes {
		rem = rem[:maxTodoNotesScanBytes]
		for len(rem) > 0 && !utf8.ValidString(rem) {
			rem = rem[:len(rem)-1]
		}
	}
	for len(rem) > 0 && len(chunks) < 8 {
		var rawLine string
		if idx := strings.IndexByte(rem, '\n'); idx >= 0 {
			rawLine = rem[:idx]
			rem = rem[idx+1:]
		} else {
			rawLine = rem
			rem = ""
		}
		rawLine = strings.TrimSuffix(rawLine, "\r")
		line := strings.TrimSpace(strings.TrimLeft(rawLine, "-*# "))
		if line == "" {
			continue
		}
		chunks = append(chunks, line)
	}
	return chunks
}

func splitParagraphs(md string, limit int) []string {
	var out []string
	for _, block := range strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n\n") {
		clean := strings.TrimSpace(strings.TrimLeft(block, "# "))
		if clean == "" || utf8.RuneCountInString(clean) < 4 {
			continue
		}
		out = append(out, clean)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func normalizeMsgKey(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}
