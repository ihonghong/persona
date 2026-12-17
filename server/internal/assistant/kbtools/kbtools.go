package kbtools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/meetingtools"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

// The tools on the knowledge base, which is the assistant's own (kb_*, internal/assistant/knowledge): kb_search,
// kb_list, kb_get and kb_update. The arguments, the rules and what the model reads are here.

// ---- kb_* (prompts/mcp/kb) ----

// Tool runs the kb tool name (kb_search, kb_list, kb_get or kb_update) with args, and is what the model reads of it.
func (c *Component) Tool(ctx context.Context, name string, args json.RawMessage) (string, error) {
	e, err := c.host.Knowledge(ctx)
	if err != nil {
		return "", err
	}
	switch name {
	case "kb_search":
		a := struct {
			Query    string `json:"query"`
			Kind     string `json:"kind"`
			Messages *bool  `json:"messages"`
			Limit    int    `json:"limit"`
		}{}
		_ = json.Unmarshal(args, &a)
		if a.Limit <= 0 {
			a.Limit = 40
		}
		messages, limit := a.Messages == nil || *a.Messages, min(a.Limit, 200)
		var skipPath func(rel string) bool
		if c.host.OutwardReader(ctx) {
			skipPath = knowledge.DocSkipPath(e, knowledge.DocSensitive)
		}
		if meetingtools.IsRoomScope(ctx) {
			skipPath = meetingtools.SkipKBPath(e, skipPath)
		}
		if a.Kind != "" && !knowledge.RPCKind(a.Kind) {
			return "", fmt.Errorf("kind %q: one of projects, chats, people, docs, meetings, events, recordings, topics", a.Kind)
		}
		out, total, ids, truncated := e.SearchCoverageText(a.Query, a.Kind, messages, limit, skipPath, c.profileSkip(ctx)...)
		if out == "" {
			l := c.host.Lang(ctx)
			if strings.TrimSpace(a.Query) == "" {
				out = i18n.T(l, "assistant-kb_tools.search_empty_no_query")
			} else {
				out = i18n.T(l, "assistant-kb_tools.search_empty", i18n.Args{"query": a.Query})
			}
		}
		header, err := json.Marshal(map[string]any{"total_candidates": total, "matched_bodyless": ids, "truncated_by_limit": truncated, "index_ready": kb.SearchIndexed && e.Store.SearchIndexReady(), "sync_warnings": c.warnings(ctx)})
		if err != nil {
			return "", fmt.Errorf("encode search coverage: %w", err)
		}
		out = string(header) + "\n" + out
		return out, nil
	case "kb_list":
		var a struct {
			Kind, Tag         string
			IncludeProvenance bool     `json:"include_provenance,omitempty"`
			BodyState         []string `json:"body_state,omitempty"`
			IncludeUntitled   bool     `json:"include_untitled,omitempty"`
			Limit             int
		}
		if err := json.Unmarshal(args, &a); err != nil || !kbwire.ValidBodyFilter(a.BodyState) {
			return "", fmt.Errorf("invalid kb_list parameters")
		}
		if a.Limit <= 0 {
			a.Limit = 30
		}
		items := e.ListForTool(a.Kind, a.Tag, a.IncludeUntitled, a.BodyState, a.IncludeProvenance)
		if a.Kind == kb.KindDoc && c.host.OutwardReader(ctx) {
			filtered := items[:0]
			for _, it := range items {
				if !knowledge.DocSensitive(it.Sensitive, it.Category) {
					filtered = append(filtered, it)
				}
			}
			items = filtered
		}
		if meetingtools.IsRoomScope(ctx) {
			items = meetingtools.FilterRoomKBItems(e, a.Kind, items)
		}
		var recordingInfo map[string]string
		if a.Kind == kb.KindRecording {
			recordingInfo = make(map[string]string)
			items = c.recordingLines(ctx, e, items, a.Limit, recordingInfo)
		}
		if len(items) > a.Limit {
			items = items[:a.Limit]
		}
		if a.Kind == kb.KindMeeting || a.Kind == kb.KindEvent { // when it is (or was), so "last week's" can be told
			loc := c.host.Location(ctx)
			for i, x := range items {
				if !x.Updated.IsZero() {
					items[i].Extra = strings.TrimSpace(x.Updated.In(loc).Format("2006-01-02 15:04") + " " + x.Extra)
				}
			}
		}
		if len(items) == 0 {
			return i18n.T(c.host.Lang(ctx), "assistant-kb_tools.list_empty"), nil
		}
		var b strings.Builder
		lang := c.host.Lang(ctx)
		for _, x := range items {
			var rank string
			if (a.Kind != kb.KindTopic && a.Kind != kb.KindPerson) || x.Importance != "" || x.Relevance != 0 {
				rank = c.host.ListRank(x.Importance, x.Relevance)
			}
			writeListRow(&b, lang, x, rank, recordingInfo[x.ID], a.IncludeProvenance)
		}
		return b.String(), nil
	case "kb_get":
		var a struct {
			Kind        string `json:"kind"`
			ID          string `json:"id"`
			Section     string `json:"section"`
			From        string `json:"from"`
			To          string `json:"to"`
			RecentChars *int   `json:"recent_chars"`
			Limit       int    `json:"limit"`
			MaxBytes    int    `json:"max_bytes"`
			Offset      int    `json:"offset"`
		}
		_ = json.Unmarshal(args, &a)
		outward := c.host.OutwardReader(ctx) || meetingtools.IsRoomScope(ctx)
		allowEntity := meetingtools.KBEntityAllow(ctx, e, a.Kind, outward, knowledge.DocSensitive)
		return knowledge.RenderKBGetTool(
			e, a.Kind, a.ID, a.Section, a.From, a.To, a.RecentChars,
			a.Limit, a.MaxBytes, a.Offset, outward, allowEntity, c.host.Location(ctx), c.host.Lang(ctx),
			func(id string, m *kb.Minutes) string { return c.host.MinutesActionLines(ctx, id, m) },
			func(id string, rc *kb.DayRecap) string { return c.host.RecapActionLines(ctx, id, rc) },
			func(kind, id string) string { return c.recordingsAt(ctx, e, kind, id) },
		)
	case "kb_update":
		if e.Store.ReadOnly() {
			return "", kb.ErrReadOnly
		}
		var a struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
			kb.UserUpdate
		}
		if err := knowledge.DecodeParams(name, args, &a); err != nil {
			return "", err
		}
		if err := kb.ValidateTimelineAckPayload(args); err != nil {
			return "", err
		}
		if a.AckTimelineThrough == nil && a.LockLists == nil { // a removal keeps out just that link; locking a whole list is the user's choice in the app
			a.LockLists = new(false)
		}
		if err := c.host.CheckWrite(ctx, args); err != nil {
			return "", err
		}
		retireRequested := len(a.RetireMemory) > 0
		retireReport := ""
		if retireRequested {
			retireReport, err = c.retireMemory(ctx, e, a.Kind, a.ID, a.UserUpdate)
			if err != nil {
				return "", err
			}
		}
		a.RetireMemory = nil // the tombstones are written above; ApplyUser handles entity fields only
		if retireRequested && !kbUpdateHasOtherFields(args) {
			return retireReport, nil
		}
		ignored := kb.UserUnsupported(a.Kind, a.UserUpdate)
		var undo *kb.UserUpdate
		if a.Kind == kb.KindProject {
			undo = e.TreeUndo(a.ID, a.UserUpdate)
		}
		id, err := e.ApplyUser(a.Kind, a.ID, a.UserUpdate)
		if err != nil {
			return "", err
		}
		if a.Unmerge {
			return "Unmerged " + a.Kind + "/" + id + ".", nil
		}
		out := "Saved " + a.Kind + "/" + id + "."
		if retireReport != "" {
			out = retireReport + "\n" + out
		}
		for _, f := range ignored { // said, so the model does not take a dropped field for written
			out += "\nNot saved: " + f.Field + " (" + f.Reason + ")."
		}
		if a.Kind == kb.KindProject && (a.Parent != nil || a.Milestones != nil || a.Milestone != nil) {
			out += knowledge.ProjectTreeSaved(e, id, undo)
		}
		return out, nil
	}
	return "", fmt.Errorf("unknown tool %s", name)
}

// kbUpdateHasOtherFields reports whether the kb_update payload carries any field besides kind, id and
// retire_memory, so a retire-only call does not also run the empty entity update.
func kbUpdateHasOtherFields(args json.RawMessage) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(args, &fields) != nil {
		return true // let the strict decoder report the malformed payload
	}
	for key := range fields {
		if key != "kind" && key != "id" && key != "retire_memory" {
			return true
		}
	}
	return false
}

const retireMemoryMaxItems = 10

// retireMemory appends memory_retired tombstones for the requested project records. Authorization is checked once
// before any write; per-id failures are listed as "Not retired" so a batch can retire the records that exist.
func (c *Component) retireMemory(ctx context.Context, e *kb.Engine, kind, id string, u kb.UserUpdate) (string, error) {
	if kind != kb.KindProject {
		return "", errors.New("retire_memory applies only to kind=projects")
	}
	if len(u.RetireMemory) > retireMemoryMaxItems {
		return "", fmt.Errorf("retire_memory accepts at most %d records per call", retireMemoryMaxItems)
	}
	project := e.FindProject(id)
	if project == nil {
		return "", fmt.Errorf("%s: %w", id, kb.ErrNotFound)
	}
	authority, ok := c.host.(CallerAuthority)
	if !ok {
		return "", ErrRetireForbidden
	}
	facts, err := authority.RetireCallerFacts(ctx)
	if err != nil {
		return "", err
	}
	by, err := AuthorizeRetire(project.Slug, facts)
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	var retired, notRetired []string
	for _, item := range u.RetireMemory {
		id := strings.TrimSpace(item.ID)
		if id == "" {
			notRetired = append(notRetired, "(empty id): no record named")
			continue
		}
		tomb, err := e.RetireProjectMemory(project.Slug, id, item.Reason, by, now)
		if err != nil {
			notRetired = append(notRetired, fmt.Sprintf("- %s: %v", id, err))
			continue
		}
		line := fmt.Sprintf("- %s -> tombstone %s", id, tomb.ID)
		if text := clipRetireReceiptText(tomb.Conclusion); text != "" {
			line += ": " + text
		}
		retired = append(retired, line)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Retired %d project memory record(s) in project %q; they no longer reach snapshots or dispatches.",
		len(retired), project.Slug)
	for _, line := range retired {
		b.WriteByte('\n')
		b.WriteString(line)
	}
	if len(notRetired) > 0 {
		b.WriteString("\nNot retired:")
		for _, line := range notRetired {
			b.WriteByte('\n')
			if strings.HasPrefix(line, "- ") {
				b.WriteString(line)
			} else {
				b.WriteString("- ")
				b.WriteString(line)
			}
		}
	}
	return b.String(), nil
}

func clipRetireReceiptText(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	if len(runes) <= 160 {
		return text
	}
	return string(runes[:160]) + "…"
}

func prefix(p, s string) string {
	if s == "" {
		return ""
	}
	return p + s
}

// recordingsAt is what kb_get adds to calendar item kind/id (meetings or events, id as stored): the recordings matched
// to it (kb.Engine.RecordingsAt: by time, as their calendar item or their imported meeting, #8872, or one of its other
// join entries, #28748), which hold its minutes; "" when there are none.
func (c *Component) recordingsAt(ctx context.Context, e *kb.Engine, kind, id string) string {
	var at []kb.Entry
	for _, r := range e.RecordingsAt(kind, id) {
		if meetingtools.IsRoomScope(ctx) && !meetingtools.RoomRecordingAllowed(e, string(r.ID)) {
			continue
		}
		at = append(at, kb.Entry{Kind: kb.KindRecording, ID: string(r.ID), Name: r.Name, Updated: r.StartedAt})
	}
	if len(at) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\nRecorded at it (kb_get kind=recordings for the minutes and the transcript):\n")
	format := knowledge.RecordingFormatter(e, c.host.OutwardReader(ctx) || meetingtools.IsRoomScope(ctx))
	for _, x := range c.recordingLines(ctx, e, at, 10, nil) {
		if d, err := e.Get(kb.KindRecording, x.ID, 0); err == nil {
			x.Extra += " " + format(d)
		}
		fmt.Fprintf(&b, "- %s · %s %s\n", x.ID, x.Name, x.Extra)
	}
	return b.String()
}

// recordingLines is kb_list's first limit recordings newest first (what "the meeting just now" asks for), each saying
// when it started, for how long, and whether it has minutes.
func (c *Component) recordingLines(ctx context.Context, e *kb.Engine, items []kb.Entry, limit int, info map[string]string) []kb.Entry {
	loc := c.host.Location(ctx)
	sort.SliceStable(items, func(i, j int) bool { return items[i].Updated.After(items[j].Updated) })
	items = items[:min(limit, len(items))]
	for i, x := range items {
		r, ok := e.Store.Recording(x.ID)
		if !ok {
			continue
		}
		extra := r.StartedAt.In(loc).Format("2006-01-02 15:04") + " " + strconv.Itoa(int(r.Duration/60)) + "min " + r.Device
		switch r.MinutesState {
		case kb.MinutesReady:
			extra += " minutes"
		case kb.MinutesPending:
			extra += " minutes-pending"
		case kb.MinutesFailed:
			extra += " minutes-failed"
		}
		if r.Kind == kb.RecordingDay { // an all-day recording (kb_day.go): its recap, not minutes
			extra += " all-day"
			if r.RecapState != "" {
				extra += " recap-" + string(r.RecapState)
			}
		}
		if r.Trimmed() {
			extra += " transcript-expired"
		}
		if info != nil {
			info[x.ID] = knowledge.RecordingListInfo(e, r, x.Paused)
		}
		items[i].Extra = extra
	}
	return items
}

// profileSkip is what kb_search passes over for the conversation of ctx: the lines of the private parts of
// profiles for one that writes to other people, so they do not take up its limit; nothing for the others.
func (c *Component) profileSkip(ctx context.Context) []func(string) bool {
	if c.host.OutwardReader(ctx) {
		return []func(string) bool{kb.PrivateProfileLine}
	}
	return nil
}
