package transcript

import (
	"crypto/sha256"
	"encoding/json"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// TurnResumeReason says why an owner turn may or may not be resumed. It is a string alias, not a
// new named primitive, because the verdict is a closed set of diagnostics shared across packages.
type TurnResumeReason = string

const (
	TurnResumeEligible        TurnResumeReason = ""
	TurnResumeNoOwner         TurnResumeReason = "owner input is not present in the readable transcript scope"
	TurnResumeTruncated       TurnResumeReason = "the turn page is truncated"
	TurnResumeStopped         TurnResumeReason = "the turn was stopped or interrupted"
	TurnResumeNewInput        TurnResumeReason = "a newer message from the owner followed the owner turn"
	TurnResumeDanglingTool    TurnResumeReason = "a tool call has no complete result"
	TurnResumeUnsafeTool      TurnResumeReason = "a tool may have side effects or is not proven read-only"
	TurnResumeAlreadyAnswered TurnResumeReason = "the owner turn already has a final answer"
	TurnResumeBadBoundary     TurnResumeReason = "the transcript boundary cannot be verified"
)

// danglingToolSummaryCap bounds how much of an unknown-result call's input is quoted in the
// continuation prompt. The full input already lives in the transcript; only a short identification
// is needed so the model can judge whether the call may have taken effect.
const danglingToolSummaryCap = 160

// TurnResumeBoundary is the verified end of the owner's latest unfinished turn. Fields stay
// unexported: transcript is a frozen application package and the verdict leaves it only through
// accessors.
type TurnResumeBoundary struct {
	ownerSeq       int
	ownerItemID    string
	lastSeq        int
	lastItemID     string
	toolCalls      int
	dangling       []TurnResumeDanglingCall
	hasFinalAnswer bool
}

func (b TurnResumeBoundary) OwnerSeq() int        { return b.ownerSeq }
func (b TurnResumeBoundary) OwnerItemID() string  { return b.ownerItemID }
func (b TurnResumeBoundary) LastSeq() int         { return b.lastSeq }
func (b TurnResumeBoundary) LastItemID() string   { return b.lastItemID }
func (b TurnResumeBoundary) ToolCalls() int       { return b.toolCalls }
func (b TurnResumeBoundary) HasFinalAnswer() bool { return b.hasFinalAnswer }

// DanglingCalls returns the tool calls whose result is absent (killed while running). The resume
// prompt names them so the model can verify whether they took effect before repeating anything.
func (b TurnResumeBoundary) DanglingCalls() []TurnResumeDanglingCall {
	if len(b.dangling) == 0 {
		return nil
	}
	out := make([]TurnResumeDanglingCall, len(b.dangling))
	copy(out, b.dangling)
	return out
}

// AssessTurnResume inspects an unfolded page containing exactly the latest exchange(s).
// ownerID is the authenticated app message identity. The owner must be the first
// ordinary input and no later ordinary input, wake or injected round may follow.
// AssessTurnResume inspects a page that contains the owner's input and everything after it.
// ownerID is the authenticated app message identity. The durable control row is the authority
// that no newer owner message or Stop exists; this pass only re-checks the transcript shape.
// Persona-generated lines after the owner (supervisor reports, notices, snapshots, wakes) are not
// owner inputs and never block a resume.
func AssessTurnResume(items []proto.Item, hasMore bool, ownerID string, ownerHash ...[]byte) (TurnResumeBoundary, TurnResumeReason) {
	var hash []byte
	if len(ownerHash) > 0 {
		hash = ownerHash[0]
	}
	return assessTurnResume(items, ownerID, hash, false, 0)
}

// AssessTurnResumeSettled allows the single exact continuation prompt emitted by this feature
// after the original checkpoint. It is used only to observe the continuation's terminal state,
// never to dispatch another attempt.
func AssessTurnResumeSettled(items []proto.Item, ownerID string, checkpointSeq int, ownerHash []byte) (TurnResumeBoundary, TurnResumeReason) {
	return assessTurnResume(items, ownerID, ownerHash, true, checkpointSeq)
}

// TurnResumeDanglingCall identifies one tool_use whose result is absent. Fields stay
// unexported so the verdict adds no exported record to the frozen transcript package;
// the assistant layer reads it through the accessors.
type TurnResumeDanglingCall struct {
	name    string
	summary string
}

func (c TurnResumeDanglingCall) Name() string    { return c.name }
func (c TurnResumeDanglingCall) Summary() string { return c.summary }

// The scan phase separates the owner's own interrupted segment from Persona-generated rounds that
// may have been inserted after the kill and from the single fenced continuation prompt. Untyped
// constants avoid adding a named primitive to the frozen transcript package.
const (
	phaseOwner = iota
	phaseInserted
	phaseContinuation
)

func assessTurnResume(items []proto.Item, ownerID string, wantHash []byte, settled bool, checkpointSeq int) (TurnResumeBoundary, TurnResumeReason) {
	var out TurnResumeBoundary
	if len(items) == 0 || ownerID == "" {
		return out, TurnResumeTruncated
	}
	ownerIndex := -1
	for i, it := range items {
		if it.Role != "user" || it.Kind != proto.KindText {
			continue
		}
		if it.ClientMsgID == ownerID {
			ownerIndex = i
			break
		}
		if len(wantHash) == 32 && it.ClientMsgID == "" && it.FullSize == 0 {
			digest := sha256.Sum256([]byte(it.Text))
			if string(digest[:]) == string(wantHash) {
				ownerIndex = i
				break
			}
		}
	}
	if ownerIndex < 0 {
		return out, TurnResumeNoOwner
	}
	owner := items[ownerIndex]
	if owner.Queued || owner.Withdrawn || owner.From != "" || owner.Injected != nil ||
		prompts.ItemSource(owner) != nil || prompts.ParseInjected(owner.Text) != nil {
		return out, TurnResumeNoOwner
	}
	out.ownerSeq, out.ownerItemID = owner.Seq, owner.ID
	// The checkpoint is the last durable item of the owner's own segment, initialized to the
	// owner input itself for a turn killed before any model output.
	out.lastSeq, out.lastItemID = owner.Seq, owner.ID
	uses := make(map[string]proto.Item)
	results := make(map[string]proto.Item)
	phase := phaseOwner
	inOwnerOpening := true
	continuationPrompts := 0
	ownerAnswered := false
	continuationAnswered := false
	for _, it := range items[ownerIndex+1:] {
		if it.Kind == proto.KindNotice && it.Text == InterruptedNotice {
			// Only the normalized user-Stop notice is terminal here. API/network
			// errors may quote "interrupted" and are exactly the killed-request
			// case this feature resumes; the durable Stop generation is separate.
			return out, TurnResumeStopped
		}
		if it.Role == "user" && it.ToolUseID == "" && (it.Kind == proto.KindText || it.Kind == proto.KindImage) {
			injected := prompts.ParseInjected(it.Text)
			if injected != nil && injected.State == "answer_again" && it.Seq > checkpointSeq &&
				it.ClientMsgID == "" && !it.Queued {
				inOwnerOpening = false
				if !settled {
					// A continuation prompt already exists but this is the pre-dispatch
					// assessment: the budget must not send a second one.
					return out, TurnResumeNewInput
				}
				continuationPrompts++
				if continuationPrompts > 1 {
					return out, TurnResumeNewInput
				}
				phase = phaseContinuation
				continue
			}
			// A different authenticated owner delivery is the one transcript-level
			// preemption. The durable control row is the primary fence; this is the
			// matching in-transcript check.
			if it.ClientMsgID != "" && it.ClientMsgID != ownerID {
				return out, TurnResumeNewInput
			}
			if phase == phaseOwner && inOwnerOpening && isSameOwnerPromptPart(owner, it) {
				out.lastSeq, out.lastItemID = it.Seq, it.ID
				continue
			}
			inOwnerOpening = false
			// Any other user line (supervisor report, system notice, context snapshot,
			// wake or unattested text) is Persona/automation, not the owner: it starts an
			// inserted round that must not move the owner checkpoint or count as the
			// owner's answer.
			if phase == phaseOwner {
				phase = phaseInserted
			}
			continue
		}
		inOwnerOpening = false
		switch phase {
		case phaseOwner:
			switch it.Kind {
			case proto.KindToolUse:
				if it.ToolUseID == "" {
					return out, TurnResumeBadBoundary
				}
				if _, duplicate := uses[it.ToolUseID]; duplicate {
					return out, TurnResumeBadBoundary
				}
				uses[it.ToolUseID] = it
			case proto.KindToolResult:
				if it.ToolUseID == "" {
					return out, TurnResumeBadBoundary
				}
				if _, duplicate := results[it.ToolUseID]; duplicate {
					return out, TurnResumeBadBoundary
				}
				results[it.ToolUseID] = it
			}
			out.lastSeq, out.lastItemID = it.Seq, it.ID
			if isFinalResumeAnswer(it) {
				ownerAnswered = true
			}
		case phaseContinuation:
			if it.Kind == proto.KindToolUse && settled && it.Seq > checkpointSeq {
				// The fenced continuation runs with every tool denied; a new tool call after
				// the checkpoint means the fence was bypassed.
				return out, TurnResumeUnsafeTool
			}
			if isFinalResumeAnswer(it) {
				continuationAnswered = true
			}
		}
	}
	if ownerAnswered || continuationAnswered {
		out.hasFinalAnswer = true
		return out, TurnResumeAlreadyAnswered
	}
	// Every call with a durable result is complete: --resume keeps its result in the history
	// and the continuation never re-executes it. Tool names are not an eligibility gate.
	var dangling []TurnResumeDanglingCall
	for id, use := range uses {
		result, ok := results[id]
		if !ok || result.Seq < use.Seq {
			dangling = append(dangling, TurnResumeDanglingCall{
				name:    canonicalAutoResumeToolName(use.ToolName),
				summary: summarizeToolInput(use.ToolInput),
			})
		}
	}
	sort.Slice(dangling, func(i, j int) bool {
		if dangling[i].name != dangling[j].name {
			return dangling[i].name < dangling[j].name
		}
		return dangling[i].summary < dangling[j].summary
	})
	out.toolCalls = len(uses)
	out.dangling = dangling
	return out, TurnResumeEligible
}

func isSameOwnerPromptPart(owner, it proto.Item) bool {
	if it.Queued || it.Withdrawn || it.Wake || it.From != "" || it.Injected != nil ||
		prompts.ItemSource(it) != nil || prompts.ParseInjected(it.Text) != nil {
		return false
	}
	if owner.ClientMsgID != "" && it.ClientMsgID != owner.ClientMsgID &&
		!(it.Kind == proto.KindImage && it.ClientMsgID == "") {
		return false
	}
	pp, cp := settledInputPrefix(owner.ID), settledInputPrefix(it.ID)
	if pp != "" && cp != "" && pp != cp {
		return false
	}
	if owner.Seq > 0 || it.Seq > 0 {
		return it.Seq > 0 && it.Seq == owner.Seq
	}
	return pp != "" && pp == cp && it.ID != owner.ID
}

func isFinalResumeAnswer(it proto.Item) bool {
	if it.Role != "assistant" || it.Kind != proto.KindText || it.Narration ||
		it.IsError || it.ModelRefusal != nil || it.CodexHeartbeatQuiet || assistantwire.CutOff(it.Text) {
		return false
	}
	if it.FullSize > 0 {
		return true
	}
	return strings.TrimSpace(it.Text) != "" && !isPlaceholderText(it.Text)
}

func summarizeToolInput(raw json.RawMessage) string {
	compact := strings.TrimSpace(string(raw))
	if compact == "" || compact == "null" {
		return ""
	}
	var v any
	if err := json.Unmarshal(raw, &v); err == nil {
		if b, err := json.Marshal(v); err == nil {
			compact = string(b)
		}
	}
	compact = strings.Join(strings.Fields(compact), " ")
	r := []rune(compact)
	if len(r) > danglingToolSummaryCap {
		return string(r[:danglingToolSummaryCap]) + "…"
	}
	return compact
}

func canonicalAutoResumeToolName(name string) string {
	name = strings.TrimSpace(name)
	if i := strings.LastIndex(name, "__"); i >= 0 && strings.HasPrefix(name, "mcp__") {
		// The server may be renamed by configuration; the tool suffix remains the same.
		if strings.Contains(name, "persona") {
			return "mcp__persona__" + name[i+2:]
		}
	}
	return name
}

func isPlaceholderText(text string) bool {
	trimmed := strings.TrimSpace(text)
	return trimmed == "" || trimmed == "..." || trimmed == "…" || trimmed == "No response requested."
}
