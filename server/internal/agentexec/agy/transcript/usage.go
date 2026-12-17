package transcript

import (
	"math"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy/agyfulltext"
	"github.com/nwverse/persona/server/internal/agentexec/agy/agyplan"
	"github.com/nwverse/persona/server/internal/agentexec/agy/promptnotice"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func firstPositive64(vals ...int64) int64 {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}

func firstPositiveInt(vals ...int) int {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}

func clampInt64ToInt(v int64) int {
	if v <= 0 {
		return 0
	}
	if v > math.MaxInt {
		return math.MaxInt
	}
	return int(v)
}

func addSaturatingInt(a int, b int64) int {
	if b <= 0 {
		return a
	}
	if b > math.MaxInt-int64(a) {
		return math.MaxInt
	}
	return a + int(b)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func isBracketedModel(id string) bool {
	return strings.HasPrefix(id, "<") && strings.HasSuffix(id, ">")
}

// NormalizedModel trims and drops bracketed placeholder model ids.
func (s AgyStep) NormalizedModel() string {
	m := strings.TrimSpace(s.model)
	if m == "" || isBracketedModel(m) {
		return ""
	}
	return m
}

// TokenUsage extracts per-request token counts and an optional context window.
// agy reports input_tokens exclusive of cache_read_tokens, matching proto.TokenUsage.Input.
func (s AgyStep) TokenUsage() (usage proto.TokenUsage, contextTokens int, contextWindow int, ok bool) {
	var u AgyStepUsage
	if s.usage != nil {
		u = *s.usage
	}
	in := firstPositive64(s.inputTokens, u.inputTokens)
	out := firstPositive64(s.outputTokens, u.outputTokens)
	cacheRead := firstPositive64(s.cacheReadTokens, s.cacheReadInputTokens, u.cacheReadTokens, u.cacheReadInputTokens)
	cacheWrite := firstPositive64(s.cacheWriteTokens, s.cacheCreationInputTokens, u.cacheWriteTokens, u.cacheCreationInputTokens)
	cacheWrite1h := firstPositive64(s.cacheWrite1hTokens, u.cacheWrite1hTokens)
	if cacheWrite1h > cacheWrite {
		cacheWrite = cacheWrite1h
	}
	contextWindow = firstPositiveInt(s.contextWindow, s.modelContextWindow, u.contextWindow, u.modelContextWindow)
	if in == 0 && out == 0 && cacheRead == 0 && cacheWrite == 0 {
		return proto.TokenUsage{}, 0, contextWindow, false
	}
	usage = proto.TokenUsage{
		Model:        s.NormalizedModel(),
		Input:        in,
		Output:       out,
		CacheRead:    cacheRead,
		CacheWrite:   cacheWrite,
		CacheWrite1h: cacheWrite1h,
	}
	contextTokens = clampInt64ToInt(in + cacheRead + cacheWrite)
	return usage, contextTokens, contextWindow, true
}

func (u *AgyTranscriptUsage) ObserveCheckpoint() {
	u.compactions++
	u.contextTokens = 0
	u.compacted = true
	u.contextStats.ResetCompacted()
}

func (u *AgyTranscriptUsage) ObserveContextStep(step AgyStep) {
	switch step.typ {
	case "SYSTEM_MESSAGE", "CORTEX_STEP_TYPE_SYSTEM_MESSAGE":
		u.contextStats.SystemBytes += transcript.SampleContextBytes(step.content)
	case "USER_INPUT", "PLANNER_RESPONSE":
		u.contextStats.ConversationBytes += transcript.SampleContextBytes(step.content) + transcript.SampleContextBytes(step.thinking)
		for _, call := range step.toolCalls {
			if call != nil {
				u.contextStats.ToolsBytes += transcript.SampleContextBytes(call.name) + transcript.SampleContextBytes(call.args)
			}
		}
	case "GENERIC":
		u.contextStats.ToolOutputBytes += transcript.SampleContextBytes(firstNonEmpty(step.error, step.content))
	}
}

func (u *AgyTranscriptUsage) ObservePlanner(step AgyStep) (proto.TokenUsage, bool) {
	model := step.NormalizedModel()
	if model != "" {
		if u.model != "" && !strings.EqualFold(u.model, model) {
			u.contextWindow = 0
		}
		u.model = model
	}
	usage, ctxTokens, win, ok := step.TokenUsage()
	if win > 0 {
		u.contextWindow = win
	}
	if !ok {
		return proto.TokenUsage{}, false
	}
	u.hasUsage = true
	if ctxTokens > 0 {
		u.contextTokens = ctxTokens
		u.compacted = false
	}
	if usage.Output > 0 {
		u.outputTokens = addSaturatingInt(u.outputTokens, usage.Output)
	}
	return usage, true
}

// ExtractUsage summarizes session-level and per-step token usage without building items,
// keeping the first user text plus workspace/subagent metadata for Desktop rows.
func ExtractUsage(steps []AgyStep) AgyTranscriptUsage {
	var u AgyTranscriptUsage
	var pairing agyplan.StepPairing
	explicitCompact := false
	for _, step := range steps {
		if step.typ == "PLANNER_RESPONSE" && promptnotice.PlannerFailure(step.status, step.error, step.content).Kind() != "" {
			pairing.ObserveType(step.typ)
			continue
		}
		u.ObserveContextStep(step)
		pairing.ObserveType(step.typ)
		switch step.typ {
		case "USER_INPUT":
			if step.source == "" || step.source == "USER_EXPLICIT" {
				if u.cwd == "" {
					u.cwd = agytext.WorkspaceCwd(step.content)
				}
				text := cleanUserText(step.content)
				explicitCompact = agytext.IsCompactCommand(text)
				if explicitCompact {
					break
				}
				u.lastInput = step.key
				if !step.steered {
					u.turns++
				}
				if u.first == "" {
					u.first = text
				}
			}
		case "SYSTEM_MESSAGE", "CORTEX_STEP_TYPE_SYSTEM_MESSAGE":
			if u.turns == 0 && (u.parentID == "" || u.systemPrompt == "") {
				parentID, prompt := agytext.SystemMessageMeta(step.content)
				if u.parentID == "" {
					u.parentID = parentID
				}
				if u.systemPrompt == "" {
					u.systemPrompt = prompt
				}
			}
		case "CHECKPOINT":
			u.ObserveCheckpoint()
			u.checkpoints = append(u.checkpoints, AgyCheckpoint{key: step.key, afterInput: u.lastInput, explicit: explicitCompact})
			explicitCompact = false
		case "PLANNER_RESPONSE":
			u.ObservePlanner(step)
			if len(step.toolCalls) > 0 {
				at, _ := time.Parse(time.RFC3339Nano, step.createdAt)
				pairing.StartPlanner(step.seq, step.index, len(step.toolCalls))
				for k, call := range step.toolCalls {
					if call != nil {
						pairing.Record(k, "c", call.name, call.args, at)
					}
				}
			}
		case "GENERIC":
			at, _ := time.Parse(time.RFC3339Nano, step.createdAt)
			pairing.Resolve(step.seq, step.index, "", step.error, step.status, firstNonEmpty(step.error, agytext.ToolOutput(step.content)), at)
		}
	}
	u.plan = pairing.Plan()
	return u
}
