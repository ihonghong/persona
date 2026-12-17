package transcript

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// ReplyPlaceholder reports a known whole-reply stand-in emitted by a runtime.
func ReplyPlaceholder(text string) bool {
	switch strings.TrimRight(strings.ToLower(strings.TrimSpace(text)), ".。!！ ") {
	case "no response requested", "(no content)", "no content", "[no content]":
		return true
	}
	return false
}

// FoldBackgroundPlaceholders displays a background turn's placeholder as folded work. Keep the item ID so
// a previously loaded reply is replaced by the projection. The native transcript is still the source of truth.
func (f *File) FoldBackgroundPlaceholders(items []proto.Item) []proto.Item {
	return f.FoldBackgroundPlaceholdersWith(items, nil)
}

// FoldBackgroundPlaceholdersWith is FoldBackgroundPlaceholders with an optional echo tagger applied to
// preceding transcript items read from f so echo-matched ClientMsgID and Source identity are preserved
// on coalesced lines during both full-page and incremental reply-only reads.
func (f *File) FoldBackgroundPlaceholdersWith(items []proto.Item, tag func([]proto.Item) []proto.Item) []proto.Item {
	var out []proto.Item
	for i, item := range items {
		if item.Seq <= 0 || item.Role != "assistant" || item.Kind != proto.KindText || item.Narration ||
			item.FullSize != 0 || !ReplyPlaceholder(item.Text) {
			continue
		}
		// An incremental watch or a page can start inside the round. Read the actual preceding input.
		before, _, _ := f.PageTurns(item.Seq, 1, 2000)
		if tag != nil {
			before = tag(before)
		}
		before = overlayEchoIdentity(before, items[:i])
		if _, _, background := lastBackgroundInputGroup(before); background {
			if out == nil {
				out = slices.Clone(items)
			}
			out[i].Kind = proto.KindThinking
		}
	}
	if out == nil {
		return items
	}
	return out
}

func overlayEchoIdentity(before, tagged []proto.Item) []proto.Item {
	if len(before) == 0 || len(tagged) == 0 {
		return before
	}
	var byID map[string]proto.Item
	for _, it := range tagged {
		if it.ID == "" || (it.ClientMsgID == "" && it.Source == nil) {
			continue
		}
		if byID == nil {
			byID = make(map[string]proto.Item)
		}
		byID[it.ID] = it
	}
	if len(byID) == 0 {
		return before
	}
	var out []proto.Item
	for i, it := range before {
		src, ok := byID[it.ID]
		if !ok {
			continue
		}
		changed := false
		if it.ClientMsgID == "" && src.ClientMsgID != "" {
			it.ClientMsgID = src.ClientMsgID
			changed = true
		}
		if it.Source == nil && src.Source != nil {
			it.Source = src.Source
			changed = true
		}
		if changed {
			if out == nil {
				out = slices.Clone(before)
			}
			out[i] = it
		}
	}
	if out == nil {
		return before
	}
	return out
}

func trailingInputUnanswered(opening, after []proto.Item) bool {
	for _, it := range after {
		if it.TurnDuration != nil && it.TurnDuration.UserItemID != "" && !supervisionRoundMatchesUserItemID(opening, it.TurnDuration.UserItemID) {
			continue
		}
		return false
	}
	return true
}

// BackgroundReplyMissing checks the latest verified background input and its final text. A projected placeholder
// can already be folded as thinking, which carries the same words. A normal answer overrides earlier work.
func BackgroundReplyMissing(items []proto.Item) bool {
	items, start, end, background := quietBackgroundInput(items)
	if !background {
		return false
	}
	if trailingInputUnanswered(items[start:end], items[end:]) {
		if previous, _, previousBackground := lastBackgroundInputGroup(items[:start]); previous >= 0 && !previousBackground {
			// A trailing input with no output yet belongs to the next turn. It must not silence the completed
			// non-background exchange above it; an earlier background turn keeps the missing-reply behavior.
			return false
		}
	}
	for i := len(items) - 1; i >= end; i-- {
		item := items[i]
		if item.Role != "assistant" || item.Narration {
			continue
		}
		if item.Kind == proto.KindText && strings.TrimSpace(item.Text) != "" {
			return item.FullSize == 0 && ReplyPlaceholder(item.Text)
		}
		if item.Kind == proto.KindThinking && item.FullSize == 0 && ReplyPlaceholder(item.Text) {
			return true
		}
	}
	return true // a known background run with no written answer
}

// RoutineConversationReply identifies a completed relay with a substantive answer and no explicit owner action.
// A missing, interrupted or unrecognizable answer cannot authorize silencing another runtime's finished alert.
func RoutineConversationReply(items []proto.Item) bool {
	items, start, end, background := quietBackgroundInput(items)
	if !background {
		return false
	}
	source, _ := backgroundGroupSource(items[start:end])
	if source == nil || source.Kind != proto.SourceConversation {
		return false
	}
	reply := items[end:]
	for i := len(reply) - 1; i >= 0; i-- {
		it := reply[i]
		if it.IsError || it.Wake || it.Kind == proto.KindToolUse || it.Kind == proto.KindThinking || it.Kind == proto.KindFold {
			return false
		}
		if it.Role == "assistant" && it.Kind == proto.KindText && strings.TrimSpace(it.Text) != "" {
			return !it.Narration && !it.CodexHeartbeatQuiet && (it.FullSize > 0 || !ReplyPlaceholder(it.Text))
		}
	}
	return false
}

// A new relay can arrive between a completion and its delayed push. Skip its preliminary work until it has
// an outcome. Only a background round without a failure or an explicit action for the owner may go quiet.
func quietBackgroundInput(items []proto.Item) ([]proto.Item, int, int, bool) {
	for {
		start, end, background := lastBackgroundInputGroup(items)
		if !background {
			return items, start, end, false
		}
		turn := items[start:]
		for _, it := range turn {
			promoted := it.SupervisionUser || it.Fold != nil && it.Fold.SupervisionUser
			failedNotice := it.Kind == proto.KindNotice && (it.IsError || it.Text == InterruptedNotice || strings.HasPrefix(it.Text, APIErrorPrefix))
			failedAnswer := it.Role == "assistant" && it.Kind == proto.KindText && !it.Narration && (it.IsError || assistantwire.CutOff(it.Text))
			if promoted || failedNotice || failedAnswer || it.ModelRefusal != nil {
				return items, start, end, false
			}
		}
		if HasUserVisibleAction(turn) {
			return items, start, end, false
		}
		opening := items[start:end]
		source, _ := backgroundGroupSource(opening)
		if start == 0 || source == nil || source.Kind != proto.SourceConversation || relayOutcomeIn(opening, items[end:]) {
			return items, start, end, background
		}
		items = items[:start]
	}
}

// The runtime can acknowledge completion before it supplies the text. A duration for the previous input
// can arrive late and cannot establish that the new relay finished.
func relayOutcomeIn(opening, after []proto.Item) bool {
	for _, it := range after {
		if it.TurnDuration != nil && it.TurnDuration.UserItemID != "" && supervisionRoundMatchesUserItemID(opening, it.TurnDuration.UserItemID) {
			return true
		}
		if it.Role == "assistant" && !it.Narration && !it.CodexHeartbeatQuiet && (it.Kind == proto.KindText && strings.TrimSpace(it.Text) != "" ||
			it.Kind == proto.KindThinking && it.FullSize == 0 && ReplyPlaceholder(it.Text)) {
			return true
		}
	}
	return false
}

func backgroundGroupSource(group []proto.Item) (*proto.MessageSource, *proto.Item) {
	for i := range group {
		if group[i].Kind != proto.KindText {
			continue
		}
		if src := prompts.ItemSource(group[i]); src != nil {
			return src, &group[i]
		}
	}
	return nil, nil
}

func isBackgroundInputGroup(group []proto.Item) bool {
	for _, it := range group {
		if it.ClientMsgID != "" || it.Queued || it.Wake {
			return false
		}
	}
	source, item := backgroundGroupSource(group)
	if source == nil || source.OwnerQuoted || source.Kind == proto.SourceNotice && source.OwnerSubscribed {
		return false
	}
	switch source.Kind {
	case proto.SourceSupervision, proto.SourcePatrol, proto.SourceScheduledTask, proto.SourceConversation, proto.SourceNotice:
		return true
	case proto.SourceFollowup:
		// A scheduled follow-up has its own title. A wake or usage-limit continuation can be the owner's turn.
		in := item.Injected
		if in == nil {
			in = prompts.ParseInjected(item.Text)
		}
		return strings.TrimSpace(source.Title) != "" && !prompts.ContinuesOwnWork(in)
	}
	return false
}

// lastBackgroundInputGroup returns the [start, end) slice of the last user input group or wake and reports
// whether it is a background input. Tool results are part of the input's turn.
func lastBackgroundInputGroup(items []proto.Item) (int, int, bool) {
	for i := len(items) - 1; i >= 0; i-- {
		item := items[i]
		if item.Wake {
			return i, i + 1, false
		}
		if item.Role != "user" || item.ToolUseID != "" {
			continue
		}
		if item.Kind != proto.KindText && item.Kind != proto.KindImage {
			continue
		}
		baseStart := i
		for baseStart > 0 && sameSupervisionInputBase(items[baseStart-1], items[baseStart]) {
			baseStart--
		}
		start, end := i, i+1
		for pos := baseStart; pos <= i; {
			next := supervisionRoundOpeningEnd(items, pos)
			if next <= pos {
				break
			}
			if i < next {
				start, end = pos, next
				break
			}
			pos = next
		}
		return start, end, isBackgroundInputGroup(items[start:end])
	}
	return -1, -1, false
}
