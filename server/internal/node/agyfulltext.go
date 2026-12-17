package node

import (
	"slices"

	agytext "github.com/nwverse/persona/server/internal/agentexec/agy/agyfulltext"
)

func agyTruncatedText(s *agyStep, field string) (string, bool) {
	switch field {
	case "content":
		return s.Content(), true
	case "thinking":
		return s.Thinking(), true
	case "error":
		return s.Error(), true
	default:
		return "", false
	}
}

// setAgyTruncatedText writes one of the text fields that can hold restored full output.
func setAgyTruncatedText(s *agyStep, field, value string) {
	switch field {
	case "content":
		s.SetContent(value)
	case "thinking":
		s.SetThinking(value)
	case "error":
		s.SetError(value)
	}
}

func agyNeedsFullText(step agyStep) bool {
	switch step.Type() {
	case "USER_INPUT", "PLANNER_RESPONSE", "GENERIC", "ERROR_MESSAGE", "CHECKPOINT":
	default:
		return false
	}
	for _, field := range step.TruncatedFields() {
		if field == "tool_calls" && len(step.ToolCalls()) > 0 {
			return true
		}
		if text, ok := agyTruncatedText(&step, field); ok && (agytext.HasTruncation(text) || agytext.HasTailTruncation(text)) {
			return true
		}
	}
	return false
}

func agyTextCalls(calls []*agyToolCall) []agytext.ToolCall {
	out := make([]agytext.ToolCall, len(calls))
	for i, c := range calls {
		if c != nil {
			out[i] = agytext.NewToolCall(c.Name(), c.Args())
		}
	}
	return out
}

// The compact export owns the sequence, identities, and branch. The full export
// can lag behind a rewind, so verify the record identity, both retained ends,
// and the omitted byte count before replacing text.
func restoreAgyFullText(steps, full []agyStep, memos []agyStepMemo) bool {
	restored := false
	for i, j := 0, 0; i < len(steps) && j < len(full); i++ {
		step := &steps[i]
		if !agyNeedsFullText(*step) {
			continue
		}
		for j < len(full) && full[j].Seq() < step.Seq() {
			j++
		}
		if j == len(full) {
			break
		}
		record := &full[j]
		if step.Seq() != record.Seq() || step.CreatedAt() == "" || step.CreatedAt() != record.CreatedAt() || step.Type() != record.Type() ||
			step.Source() != record.Source() || step.Status() != record.Status() || (step.ClientMsgID() != "" && record.ClientMsgID() != "" && step.ClientMsgID() != record.ClientMsgID()) {
			continue
		}
		count := len(step.TruncatedFields())
		step.SetTruncatedFields(slices.DeleteFunc(step.TruncatedFields(), func(field string) bool {
			if slices.Contains(record.TruncatedFields(), field) {
				return false
			}
			if field == "tool_calls" {
				if !agytext.MatchingFullToolCalls(agyTextCalls(step.ToolCalls()), agyTextCalls(record.ToolCalls())) {
					return false
				}
				step.SetToolCalls(slices.Clone(record.ToolCalls()))
				return true
			}
			preview, previewOK := agyTruncatedText(step, field)
			full, fullOK := agyTruncatedText(record, field)
			if !previewOK || !fullOK || !(agytext.MatchingFullText(preview, full) || agytext.MatchingTailTruncation(preview, full)) {
				return false
			}
			setAgyTruncatedText(step, field, full)
			return true
		}))
		if len(step.TruncatedFields()) < count {
			restored = true
			step.SetRendered(step.RenderedHash())
			memos[i].SetRendered(step.Rendered())
		}
	}
	return restored
}
