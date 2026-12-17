package transcript

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/agentexec/agy/promptnotice"
)

// The exported read-model structs keep their field names in accessors but their
// fields are unexported, so encoding/json can no longer populate them directly.
// These wire DTOs carry the same JSON tags (and, for AgyStep, the same untagged
// bookkeeping fields the checkpoint cache serialized) and the custom JSON
// methods map between the wire shape and the unexported fields.

type agyStepUsageWire struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheReadTokens          int64 `json:"cache_read_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheWriteTokens         int64 `json:"cache_write_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheWrite1hTokens       int64 `json:"cache_write_1h_tokens"`
	ContextWindow            int   `json:"context_window"`
	ModelContextWindow       int   `json:"model_context_window"`
}

func (u AgyStepUsage) MarshalJSON() ([]byte, error) {
	return json.Marshal(agyStepUsageWire{
		InputTokens: u.inputTokens, OutputTokens: u.outputTokens, CacheReadTokens: u.cacheReadTokens,
		CacheReadInputTokens: u.cacheReadInputTokens, CacheWriteTokens: u.cacheWriteTokens,
		CacheCreationInputTokens: u.cacheCreationInputTokens, CacheWrite1hTokens: u.cacheWrite1hTokens,
		ContextWindow: u.contextWindow, ModelContextWindow: u.modelContextWindow,
	})
}

func (u *AgyStepUsage) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return nil
	}
	var w agyStepUsageWire
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	u.inputTokens = w.InputTokens
	u.outputTokens = w.OutputTokens
	u.cacheReadTokens = w.CacheReadTokens
	u.cacheReadInputTokens = w.CacheReadInputTokens
	u.cacheWriteTokens = w.CacheWriteTokens
	u.cacheCreationInputTokens = w.CacheCreationInputTokens
	u.cacheWrite1hTokens = w.CacheWrite1hTokens
	u.contextWindow = w.ContextWindow
	u.modelContextWindow = w.ModelContextWindow
	return nil
}

type agyToolCallWire struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

func (c AgyToolCall) MarshalJSON() ([]byte, error) {
	return json.Marshal(agyToolCallWire{Name: c.name, Args: c.args})
}

func (c *AgyToolCall) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return nil
	}
	var w agyToolCallWire
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	c.name = w.Name
	c.args = w.Args
	return nil
}

type agyStepTurnErrorWire struct {
	TurnError          string `json:"turn_error"`
	TurnErrorKind      string `json:"turn_error_kind"`
	TurnErrorCode      string `json:"turn_error_code"`
	TurnErrorResetsAt  string `json:"turn_error_resets_at"`
	TurnErrorAfterWork bool   `json:"turn_error_after_work"`
	TurnErrorResumes   bool   `json:"turn_error_resumes"`
}

func (e AgyStepTurnError) MarshalJSON() ([]byte, error) {
	return json.Marshal(agyStepTurnErrorWire{
		TurnError: e.turnError, TurnErrorKind: e.turnErrorKind, TurnErrorCode: e.turnErrorCode,
		TurnErrorResetsAt: e.turnErrorResetsAt, TurnErrorAfterWork: e.turnErrorAfterWork,
		TurnErrorResumes: e.turnErrorResumes,
	})
}

func (e *AgyStepTurnError) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return nil
	}
	var w agyStepTurnErrorWire
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	e.turnError = w.TurnError
	e.turnErrorKind = w.TurnErrorKind
	e.turnErrorCode = w.TurnErrorCode
	e.turnErrorResetsAt = w.TurnErrorResetsAt
	e.turnErrorAfterWork = w.TurnErrorAfterWork
	e.turnErrorResumes = w.TurnErrorResumes
	return nil
}

type agyMediaWire struct {
	Mime string `json:"mime_type"`
	URI  string `json:"uri"`
	Data string `json:"data"`
}

func (m AgyMedia) MarshalJSON() ([]byte, error) {
	return json.Marshal(agyMediaWire{Mime: m.mime, URI: m.uri, Data: m.data})
}

func (m *AgyMedia) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return nil
	}
	var w agyMediaWire
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	m.mime = w.Mime
	m.uri = w.URI
	m.data = w.Data
	return nil
}

// agyStepWire mirrors the original AgyStep JSON surface. The five bookkeeping
// values (sequence, key, branch, rendered hash and background start) are
// unexported on AgyStep and were never part of its JSON: before the accessor
// refactor they were unexported fields of agyStep, so encoding/json skipped
// them. The checkpoint cache persists them separately in agyCkptParsed.Meta
// (see node/agyread.go), which restores them after decoding. They must not be
// duplicated into every serialized step.
type agyStepWire struct {
	Index                    *int                  `json:"step_index"`
	Type                     string                `json:"type"`
	Source                   string                `json:"source"`
	Steered                  bool                  `json:"steered"`
	Status                   string                `json:"status"`
	CreatedAt                string                `json:"created_at"`
	UpdatedAt                string                `json:"updated_at"`
	Content                  string                `json:"content"`
	ClientMsgID              string                `json:"client_msg_id"`
	Thinking                 string                `json:"thinking"`
	Error                    string                `json:"error"`
	TurnError                *agyStepTurnErrorWire `json:"turn_error,omitempty"`
	PromptNotice             *promptnotice.Notice  `json:"prompt_notice,omitempty"`
	Model                    string                `json:"model"`
	InputTokens              int64                 `json:"input_tokens"`
	OutputTokens             int64                 `json:"output_tokens"`
	CacheReadTokens          int64                 `json:"cache_read_tokens"`
	CacheReadInputTokens     int64                 `json:"cache_read_input_tokens"`
	CacheWriteTokens         int64                 `json:"cache_write_tokens"`
	CacheCreationInputTokens int64                 `json:"cache_creation_input_tokens"`
	CacheWrite1hTokens       int64                 `json:"cache_write_1h_tokens"`
	ContextWindow            int                   `json:"context_window"`
	ModelContextWindow       int                   `json:"model_context_window"`
	Usage                    *agyStepUsageWire     `json:"usage"`
	TruncatedFields          []string              `json:"truncated_fields"`
	Media                    json.RawMessage       `json:"media"`
	ToolCalls                []*agyToolCallWire    `json:"tool_calls"`
}

func (s AgyStep) MarshalJSON() ([]byte, error) {
	w := agyStepWire{
		Index: s.index, Type: s.typ, Source: s.source, Steered: s.steered, Status: s.status,
		CreatedAt: s.createdAt, UpdatedAt: s.updatedAt, Content: s.content, ClientMsgID: s.clientMsgID,
		Thinking: s.thinking, Error: s.error, PromptNotice: s.promptNotice, Model: s.model,
		InputTokens: s.inputTokens, OutputTokens: s.outputTokens, CacheReadTokens: s.cacheReadTokens,
		CacheReadInputTokens: s.cacheReadInputTokens, CacheWriteTokens: s.cacheWriteTokens,
		CacheCreationInputTokens: s.cacheCreationInputTokens, CacheWrite1hTokens: s.cacheWrite1hTokens,
		ContextWindow: s.contextWindow, ModelContextWindow: s.modelContextWindow,
		TruncatedFields: s.truncatedFields, Media: s.media,
	}
	if s.turnError != nil {
		w.TurnError = &agyStepTurnErrorWire{
			TurnError: s.turnError.turnError, TurnErrorKind: s.turnError.turnErrorKind,
			TurnErrorCode: s.turnError.turnErrorCode, TurnErrorResetsAt: s.turnError.turnErrorResetsAt,
			TurnErrorAfterWork: s.turnError.turnErrorAfterWork, TurnErrorResumes: s.turnError.turnErrorResumes,
		}
	}
	if s.usage != nil {
		w.Usage = &agyStepUsageWire{
			InputTokens: s.usage.inputTokens, OutputTokens: s.usage.outputTokens,
			CacheReadTokens: s.usage.cacheReadTokens, CacheReadInputTokens: s.usage.cacheReadInputTokens,
			CacheWriteTokens: s.usage.cacheWriteTokens, CacheCreationInputTokens: s.usage.cacheCreationInputTokens,
			CacheWrite1hTokens: s.usage.cacheWrite1hTokens, ContextWindow: s.usage.contextWindow,
			ModelContextWindow: s.usage.modelContextWindow,
		}
	}
	if s.toolCalls != nil {
		w.ToolCalls = make([]*agyToolCallWire, len(s.toolCalls))
		for i, tc := range s.toolCalls {
			if tc == nil {
				continue
			}
			w.ToolCalls[i] = &agyToolCallWire{Name: tc.name, Args: tc.args}
		}
	}
	return json.Marshal(w)
}

func (s *AgyStep) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return nil
	}
	var w agyStepWire
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	s.index = w.Index
	s.typ = w.Type
	s.source = w.Source
	s.steered = w.Steered
	s.status = w.Status
	s.createdAt = w.CreatedAt
	s.updatedAt = w.UpdatedAt
	s.content = w.Content
	s.clientMsgID = w.ClientMsgID
	s.thinking = w.Thinking
	s.error = w.Error
	s.promptNotice = w.PromptNotice
	s.model = w.Model
	s.inputTokens = w.InputTokens
	s.outputTokens = w.OutputTokens
	s.cacheReadTokens = w.CacheReadTokens
	s.cacheReadInputTokens = w.CacheReadInputTokens
	s.cacheWriteTokens = w.CacheWriteTokens
	s.cacheCreationInputTokens = w.CacheCreationInputTokens
	s.cacheWrite1hTokens = w.CacheWrite1hTokens
	s.contextWindow = w.ContextWindow
	s.modelContextWindow = w.ModelContextWindow
	s.truncatedFields = w.TruncatedFields
	s.media = w.Media
	if w.TurnError != nil {
		s.turnError = &AgyStepTurnError{
			turnError: w.TurnError.TurnError, turnErrorKind: w.TurnError.TurnErrorKind,
			turnErrorCode: w.TurnError.TurnErrorCode, turnErrorResetsAt: w.TurnError.TurnErrorResetsAt,
			turnErrorAfterWork: w.TurnError.TurnErrorAfterWork, turnErrorResumes: w.TurnError.TurnErrorResumes,
		}
	}
	if w.Usage != nil {
		s.usage = &AgyStepUsage{
			inputTokens: w.Usage.InputTokens, outputTokens: w.Usage.OutputTokens,
			cacheReadTokens: w.Usage.CacheReadTokens, cacheReadInputTokens: w.Usage.CacheReadInputTokens,
			cacheWriteTokens: w.Usage.CacheWriteTokens, cacheCreationInputTokens: w.Usage.CacheCreationInputTokens,
			cacheWrite1hTokens: w.Usage.CacheWrite1hTokens, contextWindow: w.Usage.ContextWindow,
			modelContextWindow: w.Usage.ModelContextWindow,
		}
	}
	if w.ToolCalls != nil {
		s.toolCalls = make([]*AgyToolCall, len(w.ToolCalls))
		for i, tc := range w.ToolCalls {
			if tc == nil {
				continue
			}
			s.toolCalls[i] = &AgyToolCall{name: tc.Name, args: tc.Args}
		}
	}
	return nil
}
