package node

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/prompts"
)

// The assistant's live snapshot (the time, agents waiting, unread chats, today's meetings…) goes at the start of each
// message, in a <persona-context> block, not into the system prompt (docs/assistant/assistant.md "Live snapshots and prefix caching"). The prompt cache
// is a prefix: the system prompt comes before the whole conversation, so a system prompt that differs from one start
// to the next would make every request after a restart write the entire history again. Claude Code (2.1.314) keeps a
// resumed conversation on the system prompt it was first started with instead, so the snapshot there was the one
// from the conversation's first day.
//
// Only what changed since the conversation last got it is sent (the time always): what it has seen is kept per
// conversation in memory and forgotten when it is compacted, which summarizes the old blocks away. A node restart
// forgets it too, and the next message carries the whole snapshot again.
//
// A changed section is sent whole unless its rows can be matched (rowIDs): of those only the rows that are new or
// changed go out, with the identities of the rows that are gone (#9078). One task's row changes on
// almost every message, and its siblings were most of what a conversation was told again.

// snapshotSection is one top-level line of the snapshot with the indented lines under it; key is what it is about
// (the "- Lark calendar" part of "- Lark calendar today next: ..." or "- Lark calendar: ...", in Chinese).
type snapshotSection struct{ key, text string }

func snapshotSections(text string) []snapshotSection {
	var out []snapshotSection
	for line := range strings.SplitSeq(text, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")) && len(out) > 0 {
			out[len(out)-1].text += "\n" + line
			continue
		}
		out = append(out, snapshotSection{key: sectionKey(line), text: line})
	}
	// Two sections about the same thing stay two: the later one is told apart by its place.
	count := map[string]int{}
	for i, s := range out {
		if count[s.key]++; count[s.key] > 1 {
			out[i].key = s.key + " #" + strconv.Itoa(count[s.key])
		}
	}
	return out
}

// sectionCount is a count a heading ends with (" 3 个", three of them, in "- Lark unread chats 3": in Chinese).
var sectionCount = lazyre.New(` \d+ 个$`)

// sectionKey is a line's subject: up to the first full-width colon or parenthesis, cut before the word "today" and
// without a count at its end, so a section is the same one whatever it says: "Lark calendar today next:" and "Lark
// calendar: no more meetings today", "Following (3):" and "Following: nothing", "Lark unread chats 3 (…)" and
// "Lark unread chats 4 (…)" (all in Chinese).
func sectionKey(line string) string {
	if head, _, ok := strings.Cut(line, ": "); ok && (head == "- Projects" || head == "- Space activity") {
		return head
	}
	if strings.HasPrefix(line, "- Memory (") {
		return "- Memory"
	}
	if strings.HasPrefix(line, englishTopicsSection+" (") {
		return englishTopicsSection
	}
	if strings.HasPrefix(line, englishLeaderDecisionsSection+" (") {
		return englishLeaderDecisionsSection
	}
	if strings.HasPrefix(line, quotaSection+" (") { // its header note may change wording; the subject does not
		return quotaSection
	}
	k, _, _ := strings.Cut(line, "：")
	k, _, _ = strings.Cut(k, "（")
	k, _, _ = strings.Cut(k, "今天")
	return sectionCount.ReplaceAllString(strings.TrimSpace(k), "")
}

const (
	timeSection                    = "- 现在"
	knowledgeSection               = "- 知识库"
	chineseTopicsSection           = "- 当前对话议题"
	englishTopicsSection           = "- Conversation topics"
	japaneseTopicsSection          = "- この会話のトピック"
	chineseLeaderDecisionsSection  = "- 本方向与全局的用户决定"
	englishLeaderDecisionsSection  = "- Active user decisions for this direction and global scope"
	japaneseLeaderDecisionsSection = "- この方向および共通のユーザー決定"
	quotaSection                   = "- Model allowances" // prompts/assistant/snapshot.md, #34143
	// listMark starts the snapshot's own sections; the lines before them say what the conversation is.
	listMark = "- "
)

// rowIDs identifies rows by their to-do ID, label, knowledge path, rendered topic text, or rendered decision text.
// TestSnapshotRowIDs exercises the templates that produce the section keys and rows.
var rowIDs = map[string]func(row string) string{
	"- 记忆":                         nodekit.MemoryRowID,
	"- Memory":                     nodekit.MemoryRowID,
	"- 記憶":                         nodekit.MemoryRowID,
	"- Agents":                     rowLabel,
	"- 优先显示的开放任务详情":                rowTodo,
	"- 这个对话派出或督办的任务":               rowTodo,
	"- 飞书未读会话":                     rowLabel,
	knowledgeSection:               rowKnowledge,
	chineseTopicsSection:           rowTopic,
	englishTopicsSection:           rowTopic,
	japaneseTopicsSection:          rowTopic,
	chineseLeaderDecisionsSection:  rowDecision,
	englishLeaderDecisionsSection:  rowDecision,
	japaneseLeaderDecisionsSection: rowDecision,
}

// rowTodoID reads the task ID after its title. The source conversation can contain its own full-width parentheses.
var rowTodoID = lazyre.New(`（(todo_[0-9A-Za-z_]+)(?:，链接 [^）\r\n]*)?(?:，来源对话：[^\r\n]*)?）：`)

func rowTodo(row string) string {
	row, _, _ = strings.Cut(row, "\n")
	if m := rowTodoID.FindStringSubmatch(row); m != nil {
		return m[1]
	}
	return ""
}

// rowLabel is the label a row starts with: "- Needs you: ..." is "Needs you", "- Done (24 hours): ..." is "Done".
func rowLabel(row string) string {
	label, ok := strings.CutPrefix(strings.TrimSpace(row), listMark)
	if !ok || !strings.Contains(label, "：") {
		return ""
	}
	label, _, _ = strings.Cut(label, "：")
	label, _, _ = strings.Cut(label, "（")
	return strings.TrimSpace(label)
}

var (
	knowledgeGroup = lazyre.New(`^  [^ -][^\r\n]*[（(][^()（）\r\n]+ ([a-z][a-z0-9_-]*)/[）)][：:]$`)
	knowledgePath  = lazyre.New(`^  - .+（([a-z][a-z0-9_-]*/[^()（）\s；]+)）$`)
	topicLine      = lazyre.New(`^\[(待处理|已交出|已了结|Needs action|Handed off|Resolved|対応が必要|引き継ぎ済み|解決済み)\] .+$`)
	topicTrailer   = lazyre.New(`^(（另有 [1-9][0-9]* 项未列出）|\(\+[1-9][0-9]* more omitted\)|（ほか [1-9][0-9]* 件省略）)$`)
)

// rowKnowledge reads an entity path from a row paired with its group heading. A mismatched group or malformed
// entity line has no ID.
func rowKnowledge(row string) string {
	group, line, _ := strings.Cut(row, "\n")
	kind := knowledgeGroup.FindStringSubmatch(group)
	path := knowledgePath.FindStringSubmatch(line)
	if kind == nil || path == nil || !strings.HasPrefix(path[1], kind[1]+"/") {
		return ""
	}
	return path[1]
}

const topicTrailerID = "omitted topics"

// rowTopic uses the complete rendered row because titles and details have no unambiguous boundary or visible ID.
// The optional count has its own identity so a new count replaces the old one.
func rowTopic(row string) string {
	line, ok := strings.CutPrefix(row, "  - ")
	if !ok {
		return ""
	}
	if topicTrailer.MatchString(line) {
		return topicTrailerID
	}
	_, body, _ := strings.Cut(line, "] ")
	if topicLine.MatchString(line) && strings.TrimSpace(body) != "" {
		return line
	}
	return ""
}

// rowDecision identifies each rendered user-decision row by its text so single-decision updates emit row-level deltas.
func rowDecision(row string) string {
	line, ok := strings.CutPrefix(row, "  - ")
	if !ok || strings.TrimSpace(line) == "" {
		return ""
	}
	return line
}

func isTopicsSection(key string) bool {
	return key == chineseTopicsSection || key == englishTopicsSection || key == japaneseTopicsSection
}

func isLeaderDecisionsSection(key string) bool {
	return key == chineseLeaderDecisionsSection || key == englishLeaderDecisionsSection || key == japaneseLeaderDecisionsSection
}

func sectionRows(text string) (string, []string) { return nodekit.SectionRows(text) }

// snapshotRowIDs pairs knowledge items with their group headings and validates the shape of knowledge and topic
// sections. Omitted sections, empty groups and incomplete or ambiguous lists must be sent whole.
func snapshotRowIDs(key, text string) (head string, rows, ids []string, ok bool) {
	id := rowIDs[key]
	if id == nil {
		return "", nil, nil, false
	}
	head, rows = sectionRows(text)
	if key == knowledgeSection {
		if !strings.HasSuffix(head, "：") {
			return "", nil, nil, false
		}
		var grouped []string
		group := ""
		emptyGroup := false
		for _, row := range rows {
			if strings.HasPrefix(row, "  - ") {
				if group == "" {
					return "", nil, nil, false
				}
				grouped = append(grouped, group+"\n"+row)
				emptyGroup = false
				continue
			}
			if emptyGroup || !knowledgeGroup.MatchString(row) {
				return "", nil, nil, false
			}
			group = row
			emptyGroup = true
		}
		if len(grouped) == 0 || emptyGroup {
			return "", nil, nil, false
		}
		rows = grouped
	}
	ids, ok = nodekit.RowIDs(rows, id)
	if ok && isTopicsSection(key) {
		trailer := slices.Index(ids, topicTrailerID)
		ok = len(rows) > 0 && (trailer == -1 || trailer > 0 && trailer == len(rows)-1)
	}
	return head, rows, ids, ok
}

// rowDelta is what changed in section key between the text a conversation has (old) and the snapshot's (text), row
// by row: the rows that are new or changed, the ids of those that are gone, and the rows' order when the reader
// could not tell it (prompts.TurnSection). ok is false when the section is not one to tell by rows: no rowIDs for
// it, or a row on either side without an id of its own.
func rowDelta(key, old, text string) (delta prompts.TurnSection, ok bool) {
	oldHead, oldRows, oldIDs, oldOK := snapshotRowIDs(key, old)
	head, rows, ids, newOK := snapshotRowIDs(key, text)
	if !oldOK || !newOK {
		return delta, false
	}
	delta = prompts.TurnSection{Partial: true, Name: key}
	if head != oldHead {
		delta.Text = head
	}
	had := make(map[string]string, len(oldRows))
	for i, k := range oldIDs {
		had[k] = oldRows[i]
	}
	has := make(map[string]bool, len(rows))
	var added []string
	lastGroup := ""
	for i, k := range ids {
		has[k] = true
		before, known := had[k]
		if !known {
			added = append(added, k)
		}
		if !known || before != rows[i] {
			row := rows[i]
			if key == knowledgeSection {
				group, line, _ := strings.Cut(row, "\n")
				if group != lastGroup {
					delta.Rows = append(delta.Rows, group)
					lastGroup = group
				}
				row = line
			}
			delta.Rows = append(delta.Rows, row)
		}
	}
	var kept []string // the order the reader has without being told: the rows it knew, then the new ones
	for i, k := range oldIDs {
		if has[k] {
			kept = append(kept, k)
		} else {
			if k == topicTrailerID {
				k = strings.TrimPrefix(oldRows[i], "  - ")
			}
			delta.Removed = append(delta.Removed, k)
		}
	}
	// These summaries are ranked again on each snapshot. Their rows communicate the relevant paths, statuses, and decisions.
	changed := delta.Text != "" || len(delta.Rows) != 0 || len(delta.Removed) != 0
	if changed && key != knowledgeSection && !isTopicsSection(key) && !isLeaderDecisionsSection(key) && !slices.Equal(append(kept, added...), ids) {
		delta.Order = ids
	}
	return delta, true
}

// inlineIDs are the sections whose items share the heading's line, joined by "；", each starting with an id of its
// own: the open to-do index ("todo_1「title」（link）；todo_2…", or only the ids when the snapshot is short of room).
// With 60 open to-dos it is hundreds of characters, and it changed on most messages (a title, a flag, the snapshot
// switching between ids only and ids with titles): it was told again whole each time. Of these only the items that
// came or went are told (inlineDelta); the count of all of them is a section of its own ("- 开放待办：共 N 件").
const openTodoIndexKey = "- 开放待办索引"

var inlineIDs = map[string]func(item string) string{
	openTodoIndexKey: inlineTodo,
}

// inlineTodoID is the id an index item starts with.
var inlineTodoID = lazyre.New(`^todo_[0-9A-Za-z_]+`)

func inlineTodo(item string) string { return inlineTodoID.FindString(item) }

// inlineItems are a one-line section's heading (up to its first "："), its items by id, their ids in order, and the
// text after them with no id (the index's "其余用 todo_list 查"). ok is false when an item between them has no id, or
// an id comes twice: a title holding "；" splits an item, and then the section is told whole.
func inlineItems(text string, id func(string) string) (head string, items map[string]string, ids []string, ok bool) {
	head, rest, found := strings.Cut(text, "：")
	if !found || strings.Contains(text, "\n") {
		return "", nil, nil, false
	}
	items = map[string]string{}
	parts := strings.Split(rest, "；")
	for i, p := range parts {
		k := id(p)
		if k == "" {
			if i == len(parts)-1 && i > 0 {
				break // the trailer
			}
			return "", nil, nil, false
		}
		if _, dup := items[k]; dup {
			return "", nil, nil, false
		}
		items[k] = p
		ids = append(ids, k)
	}
	return head, items, ids, true
}

// inlineDelta is what changed in a one-line section of items with ids (inlineIDs) between old and text: the items that
// are new, and while both are rendered the same way (the same heading) the ones whose text changed, with the ids of
// those gone. Which order they are in is not told: the index has none worth a list of every id. skip: nothing came,
// went or changed but the way it is rendered, which the conversation need not hear again. ok is false when either
// side cannot be read by its items.
func inlineDelta(key, old, text string) (delta prompts.TurnSection, skip, ok bool) {
	id := inlineIDs[key]
	if id == nil {
		return delta, false, false
	}
	oldHead, had, oldIDs, oldOK := inlineItems(old, id)
	head, has, ids, newOK := inlineItems(text, id)
	if !oldOK || !newOK {
		return delta, false, false
	}
	delta = prompts.TurnSection{Partial: true, Name: key}
	for _, k := range ids {
		if before, known := had[k]; !known || oldHead == head && before != has[k] {
			delta.Rows = append(delta.Rows, "  - "+has[k])
		}
	}
	for _, k := range oldIDs {
		if _, still := has[k]; !still {
			delta.Removed = append(delta.Removed, k)
		}
	}
	return delta, len(delta.Rows) == 0 && len(delta.Removed) == 0, true
}

// changedSection is how section s goes to a conversation that has old of it: by rows where that is shorter (the
// two are rendered to compare), else whole, which replaces all the conversation had of it. skip: it need not go at all
// (for example, when only a digest's ranking changed).
func changedSection(s snapshotSection, old string) (section prompts.TurnSection, skip bool) {
	whole := prompts.TurnSection{Text: s.text}
	delta, skip, ok := inlineDelta(s.key, old, s.text)
	if !ok {
		delta, ok = rowDelta(s.key, old, s.text)
		skip = delta.Text == "" && len(delta.Rows) == 0 && len(delta.Removed) == 0
	}
	if ok && (skip || turnSectionLen(delta) < turnSectionLen(whole)) {
		return delta, skip
	}
	return whole, false
}

func turnSectionLen(s prompts.TurnSection) int {
	return len(prompts.RenderTurnContext(prompts.TurnContext{Sections: []prompts.TurnSection{s}}))
}

// contextDelta is the block for a message and what the conversation will have seen once it is sent. A full block
// starts over, except that the open to-do index is omitted without a baseline and otherwise goes through inlineDelta:
// its count and todo_list guidance are already a section of their own. Other sections are sent whole; a block of
// changes keeps the existing row and inline deltas, the time always, and the names of sections that are gone.
func contextDelta(seen map[string]string, snapshot string) (string, map[string]string) {
	return contextDeltaMode(seen, seen == nil, snapshot)
}

// contextDeltaMode is contextDelta with full stated separately: after a compaction seen can hold only the last open
// to-do index, kept as a comparison baseline even though the model no longer has the old blocks. next always retains
// the raw index so a later block of changes can still be compared with it.
func contextDeltaMode(seen map[string]string, full bool, snapshot string) (string, map[string]string) {
	sections := snapshotSections(snapshot)
	if len(sections) == 0 {
		return "", seen
	}
	next := make(map[string]string, len(sections))
	c := prompts.TurnContext{Full: full}
	for _, s := range sections {
		old, known := seen[s.key]
		switch {
		case full && inlineIDs[s.key] != nil:
			// A restart has no baseline: do not call every current item new. With one, only actual changes go out.
			if known && old != s.text {
				if delta, skip, ok := inlineDelta(s.key, old, s.text); ok && !skip {
					c.Sections = append(c.Sections, delta)
				}
			}
		case full || !known:
			c.Sections = append(c.Sections, prompts.TurnSection{Text: s.text})
		case old != s.text:
			if section, skip := changedSection(s, old); !skip {
				c.Sections = append(c.Sections, section)
			} else if rowIDs[s.key] != nil {
				// A silent rerank leaves the reader in the previous order. Compare the next real edit against that order.
				s.text = old
			}
		case s.key == timeSection:
			c.Sections = append(c.Sections, prompts.TurnSection{Text: s.text})
		}
		next[s.key] = s.text
	}
	if !full {
		for k, v := range seen {
			if _, still := next[k]; still {
				continue
			}
			if name, listed := strings.CutPrefix(k, listMark); listed {
				c.Gone = append(c.Gone, name)
			} else {
				next[k] = v
			}
		}
	}
	slices.Sort(c.Gone)
	return prompts.RenderTurnContext(c), next
}

// turnContext is the context for conversation id's next message from the hub's answer (assistantContext): the
// <persona-context> block, then the <persona-view-errors> one when its last replies drew rich views that failed their
// check. commit, called once the message is on its way, records the snapshot as seen and acks the view errors (the
// hub keeps them until then: a message that fails to go out leaves them for the next one).
func (n *Node) turnContext(id string, c contextAnswer) (block string, commit func()) {
	// A snapshot may have been prefetched before idle-aware compaction completed.
	if st, ok := n.state.get(id); ok && st.RecoveryPending != "" && c.requested && st.RecoveryPending != c.requestedRecoveryID && n.peer != nil {
		c = n.assistantContext(id)
	}
	n.mu.Lock()
	seen := n.ctxSent[id]
	full := seen == nil
	history := seen
	if full && n.ctxOpenTodoIndex[id] != "" {
		history = map[string]string{openTodoIndexKey: n.ctxOpenTodoIndex[id]}
	}
	n.mu.Unlock()
	block, next := contextDeltaMode(history, full, c.Text)
	snapshot := block != ""
	st, _ := n.state.get(id)
	if c.RecoveryID == "" || st.RecoveryPending != c.RecoveryID {
		c.Recovery, c.RecoveryID = "", ""
	}
	if c.Recovery != "" {
		block = strings.TrimSpace(block + "\n\n" + c.Recovery)
	}
	if c.ViewErrors != "" {
		block = strings.TrimSpace(block + "\n" + c.ViewErrors)
	}
	return block, func() {
		n.state.update(id, func(v *sessionState) bool {
			changed := false
			if c.Recovery != "" && c.RecoveryID != "" && v.RecoveryPending == c.RecoveryID {
				v.RecoveryPending = ""
				changed = true
			}
			if !v.AwaitingFirstMessage {
				return changed
			}
			v.AwaitingFirstMessage = false
			return true
		})
		if len(c.Receipts) > 0 {
			n.ackViewErrors(id, c.Receipts)
		}
		if c.Revision > 0 {
			n.mu.Lock()
			if n.ctxRev == nil {
				n.ctxRev = map[string]int64{}
			}
			n.ctxRev[id] = c.Revision
			n.mu.Unlock()
		}
		if !snapshot {
			return
		}
		n.mu.Lock()
		if n.ctxSent == nil {
			n.ctxSent = map[string]map[string]string{}
		}
		n.ctxSent[id] = next
		if index := next[openTodoIndexKey]; index != "" {
			if n.ctxOpenTodoIndex == nil {
				n.ctxOpenTodoIndex = map[string]string{}
			}
			n.ctxOpenTodoIndex[id] = index
		} else {
			delete(n.ctxOpenTodoIndex, id)
		}
		n.mu.Unlock()
	}
}

// contextOlder says whether answer was read by the hub before the snapshot the last message to conversation id carried.
// Sends to one conversation overlap (each asks for its context before it waits for the conversation's turn), so the
// answer for the one that goes second can be the one read first: sent as it is, it would bring back what the first
// already took away (a notification aged out of the recently notified line) and the next message would remove it
// again. The caller asks the hub once more instead, which the hub numbers later than anything it answered before.
func (n *Node) contextOlder(id string, answer contextAnswer) bool {
	if answer.Revision <= 0 {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return answer.Revision < n.ctxRev[id]
}

// contextCompacted forgets what conversation id has seen: its old blocks were summarized away.
func (n *Node) contextCompacted(id string) {
	n.state.update(id, func(v *sessionState) bool {
		if v.RecoveryHookPending {
			v.RecoveryHookPending = false
			return true
		}
		v.RecoveryPending = newUUID()
		return true
	})
	n.mu.Lock()
	delete(n.ctxSent, id)
	// ctxOpenTodoIndex survives only to compare the next full block's index; it is not context the model still has.
	n.mu.Unlock()
	n.forgetFallback(id)     // the refused turns are summarized away: its own model again (#3788)
	n.clearModelRecovery(id) // the temporary switch ended with the refused turns (#7824)
}

// toolsAtStart notes the tools a conversation's process started with (claude's init) and says so when they differ
// from its last start: the tool definitions come before the history in every request, so a different set (a tool
// added or gone: a deploy, another phone's tools) writes the whole conversation again, like a different system
// prompt would. Measured 2026-11-01: one MCP tool fewer, 0 of 275K tokens read from the cache; the same tools with
// their schema keys in another order, all of it read.
func (n *Node) toolsAtStart(id string, tools []string) {
	tools = slices.Sorted(slices.Values(tools))
	n.mu.Lock()
	if n.ctxTools == nil {
		n.ctxTools = map[string][]string{}
	}
	before, known := n.ctxTools[id]
	n.ctxTools[id] = tools
	n.mu.Unlock()
	if !known || slices.Equal(before, tools) {
		return
	}
	var added, gone []string
	for _, t := range tools {
		if !slices.Contains(before, t) {
			added = append(added, t)
		}
	}
	for _, t := range before {
		if !slices.Contains(tools, t) {
			gone = append(gone, t)
		}
	}
	n.logger.Printf("assistant %s: tools changed since its last start (+%v -%v): its prompt cache starts over", short(id), added, gone)
}

// contextAnswer is the hub's assistant.context answer (assistantwire.ContextResult).
type contextAnswer struct {
	// Local request provenance: intentionally empty guest/public input must never trigger a context fetch.
	requested           bool
	requestedRecoveryID string
	RecoveryID          string                       `json:"recovery_id,omitempty"`
	Recovery            string                       `json:"recovery,omitempty"`
	CompactProfile      compaction.CompactionProfile `json:"compact_profile,omitzero"`
	CompactInstructions *string                      `json:"compact_instructions,omitempty"` // nil = omitted by an older/recovery hub
	Text                string                       `json:"text"`
	Revision            int64                        `json:"revision,omitempty"` // the hub's order of its snapshots (assistantwire.ContextResult)
	ViewErrors          string                       `json:"view_errors"`
	Receipts            json.RawMessage              `json:"view_error_receipts"`
}

// assistantContext asks the hub for the live snapshot (prompts.AssistantContext) and the view errors to report. The
// hub answers from what it read lately and waits only briefly for a new read, so this doesn't hold the message up.
func (n *Node) assistantContext(id string) contextAnswer {
	return n.assistantContextFor(id, "")
}

// assistantContextFor is assistantContext with the current turn's user text (capped to 4 KiB) so the hub can attach
// entity-triggered local memory for the main conversation without waiting on any model.
func (n *Node) assistantContextFor(id, query string) contextAnswer {
	return n.assistantContextForCwd(id, "", query)
}

// assistantContextForCwd is assistantContextFor with the conversation's launch directory cwd (falling back to persisted
// session state when cwd is empty) so a new space conversation gets its space context on the very first turn, before
// assistant.send returns or sessions.changed publishes the session (#17557).
func (n *Node) assistantContextForCwd(id, cwd, query string) contextAnswer {
	if n.peer == nil {
		return contextAnswer{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	st, _ := n.state.get(id)
	res := contextAnswer{requested: true, requestedRecoveryID: st.RecoveryPending}
	params := map[string]any{"session_id": id, "recovery_id": st.RecoveryPending, "prepare_recovery": true}
	if st.RecoveryPending != "" {
		params["checkpoint"] = compaction.Recovery(n.dir, id, st.CompactProfile, st.DiscussionLedger)
	}
	if dir := cmp.Or(strings.TrimSpace(cwd), strings.TrimSpace(st.Cwd)); dir != "" {
		params["cwd"] = dir
	}
	if q := strings.TrimSpace(query); q != "" {
		if len(q) > 4096 {
			q = q[:4096]
			for len(q) > 0 && !utf8.ValidString(q) {
				q = q[:len(q)-1]
			}
		}
		params["query"] = q
	}
	if err := n.peer.Call(ctx, "assistant.context", params, &res); err != nil {
		n.logger.Printf("assistant context: %v", err)
		return contextAnswer{requested: true, requestedRecoveryID: st.RecoveryPending}
	}
	if res.CompactInstructions != nil {
		n.state.update(id, func(v *sessionState) bool {
			if v.CompactProfile == res.CompactProfile && v.CompactInstructions == *res.CompactInstructions {
				return false
			}
			v.CompactProfile, v.CompactInstructions = res.CompactProfile, *res.CompactInstructions
			return true
		})
	}
	if string(res.Receipts) == "null" {
		res.Receipts = nil
	}
	return res
}

// ackViewErrors tells the hub the message carrying the view errors of receipts was delivered. The hub scopes it to
// this machine; a lost ack only means they are told again with the next message.
func (n *Node) ackViewErrors(id string, receipts json.RawMessage) {
	if n.peer == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := n.peer.Call(ctx, "assistant.context", map[string]any{"session_id": id, "ack": receipts}, nil); err != nil {
		n.logger.Printf("assistant view errors ack: %v", err)
	}
}
