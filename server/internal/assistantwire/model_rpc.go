package assistantwire

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/buswire"
)

// Model calls by extensions (#6102, docs/extensions/extensions.md "Model calls"): an extension granted the models scope calls
// model.complete; the manager hands it to the assistant with the extension's id (ExtensionComplete), and the
// assistant answers it on the extension's own purpose extension.<id> in Settings › Models (inheriting "Knowledge
// base"'s until the user picks another). The extension never sees a key. No budget and no cap:
// what a call spent comes back in its usage.
const (
	// MethodExtensionIdentity probes the authenticated assistant's stable extension ownership support.
	MethodExtensionIdentity = "extensions.identity"
	// MethodModelComplete is the extension-facing method (schema/extension/models.schema.json).
	MethodModelComplete = "model.complete"
	// MethodModelsExtensionComplete is how the manager hands the assistant an extension's model.complete:
	// ExtensionComplete → ModelCompleteResult. Not on the extensions' allowlist.
	MethodModelsExtensionComplete = "models.extension_complete"
	// MethodModelsPurposeComplete is how the manager makes a model call of its own on one of the built-in purposes
	// it may use (PurposeSubscriptionRecipe): PurposeComplete → ModelCompleteResult, with model.complete's checks and
	// errors. Not on the extensions' allowlist.
	MethodModelsPurposeComplete = "models.purpose_complete"
	// PluginsModels: {} → {extensions: [ModelExtension]}, the extensions switched on that are granted the models
	// scope: each has a purpose extension.<id> in Settings › Models.
	PluginsModels = "plugins.models"
)

var (
	ExtensionIdentityMethod       = buswire.Method[buswire.None, ExtensionIdentityResult]{Name: MethodExtensionIdentity}
	ModelsExtensionCompleteMethod = buswire.Method[ExtensionComplete, ModelCompleteResult]{Name: MethodModelsExtensionComplete}
	ModelsPurposeCompleteMethod   = buswire.Method[PurposeComplete, ModelCompleteResult]{Name: MethodModelsPurposeComplete}
)

// ExtensionIdentityResult reports support for stable extension ownership.
type ExtensionIdentityResult struct {
	Supported bool `json:"supported"`
}

// Error codes of model.complete besides permission_denied, invalid_params and assistant_offline.
const (
	// CodeModelUnavailable: the extension's purpose has nothing it can call (no connection with an address, a model
	// and a key); the user sets one up in Settings › Models.
	CodeModelUnavailable = "model_unavailable"
	// CodeModelPaused: the connection is held (quota used up or busy, ai.IsPaused); data ModelPause. Nothing was
	// sent: try again after until.
	CodeModelPaused = "model_paused"
	// CodeModelFailed: the upstream failed the request (its message says why): an error status, a dropped
	// connection. A declined request is CodeModelRefused instead.
	CodeModelFailed = "model_failed"
	// CodeModelRefused: the model declined to answer this input (a refusal, a content filter); data ModelRefusal.
	// Sending it again unchanged gets the same answer: split it, drop a part or report it instead.
	CodeModelRefused = "model_refused"
	// CodeInvalidOutput: with json_schema, the reply was still not JSON matching it after one more try; data
	// ModelInvalidOutput.
	CodeInvalidOutput = "invalid_output"
	// CodeModelTimeout: the call ran past its timeout_seconds.
	CodeModelTimeout = "timeout"
	// CodeModelCandidatesFailed: with two or more candidates, every one failed; data ModelCandidatesFailed names how
	// each did. A single candidate that fails answers with its own code and data instead.
	CodeModelCandidatesFailed = "model_candidates_failed"
	// CodeImageInputUnsupported: the selected model or launcher does not accept image input (provider metadata marks
	// image_input: false, launcher CLI mode has no image channel, or the upstream rejected image parts); data
	// ModelImageInputUnsupported. Retry without images or pick a vision-capable model.
	CodeImageInputUnsupported = "image_input_unsupported"
)

// ModelCandidatesMost is how many candidate models one call may name.
const ModelCandidatesMost = 8

// PurposeSubscriptionRecipe drafts a source subscription's recipe (#2040, docs/extensions/subscriptions.md "Drafting
// with a model"): an API purpose under Information processing (kb), following it until the user picks another.
const PurposeSubscriptionRecipe = "subscription.recipe"

// PurposeOwnerWordsTriage sorts the owner's own words into their tasks (docs/assistant/owner-utterances.md "Triage",
// #22829): an API purpose under Sorting (inbox.triage), following its model until it is given its own.
const PurposeOwnerWordsTriage = "owner_words.triage"

// PurposeOwnerWordsProgress is the progress conversation (docs/assistant/owner-utterances.md "Progress", #22923): a
// launcher purpose under the main chat (assistant), on its model until it is given its own.
const PurposeOwnerWordsProgress = "owner_words.progress"

// PurposeOwnerWordsProgressRead reads one task's Agent sessions for a progress run (#22923): an API purpose under
// Information processing (kb), a mid-tier model, following it until it is given its own.
const PurposeOwnerWordsProgressRead = "owner_words.progress_read"

// PurposeOutboundCompose rewrites outbound engineering drafts into clear human-facing messages using a stateless,
// tool-free API call: an API purpose under Processing (kb), following it until it is given its own.
const PurposeOutboundCompose = "outbound.compose"

// Sorting's operations (docs/assistant/model-config.md "Sorting's operations"): background calls that ran and were
// counted as Sorting (inbox.triage) itself. Each is an API purpose under Sorting with its own record, so its model can
// be set apart and its calls are counted on their own; with nothing saved it follows Sorting's model, fallbacks and
// effort. Those PurposeCanDisable names can also be switched off on their own.
const (
	// PurposeInboxTriageItem sorts one Inbox item: its tier, summary and reason.
	PurposeInboxTriageItem = "inbox.triage.item"
	// PurposeInboxTriageGroup relates a conversation's new messages to its events (up to a few calls a batch).
	PurposeInboxTriageGroup = "inbox.triage.group"
	// PurposeInboxTriageRecheck rechecks an open "Needs you" event against what came after it (handled elsewhere).
	PurposeInboxTriageRecheck = "inbox.triage.recheck"
	// PurposeInboxTriagePromise judges whether the owner's own reply promised a follow-up.
	PurposeInboxTriagePromise = "inbox.triage.promise"
	// PurposeInboxTriageTitle names an Inbox row merged from several.
	PurposeInboxTriageTitle = "inbox.triage.title"
	// PurposeInboxTriageRoute routes external updates to the Inbox and to the Agents watching them.
	PurposeInboxTriageRoute = "inbox.triage.route"
	// PurposeAgentNaming names an Agent session from its dialogue.
	PurposeAgentNaming = "agent.naming"
)

// TriageOperations are Sorting's operations, in the order the catalog lists them.
var TriageOperations = []string{PurposeInboxTriageItem, PurposeInboxTriageGroup, PurposeInboxTriageRecheck,
	PurposeInboxTriagePromise, PurposeInboxTriageTitle, PurposeInboxTriageRoute, PurposeAgentNaming}

// PurposeCanDisable says whether the owner may switch purpose off on its own. Only operations whose callers already
// have a path without a model qualify: grouping falls back to the connector's own grouping (or one event a batch), a
// recheck leaves the event open, a follow-up the model would have confirmed is not raised, a merged row keeps its
// title and an Agent session keeps its name. Sorting one item and routing external updates cannot: the first is what
// the Inbox is for (a connector's item with no rule fallback would wait for a model on every round), and without the
// second external updates wait to be routed and never reach the Inbox or the Agents watching them.
func PurposeCanDisable(purpose string) bool {
	switch purpose {
	case PurposeInboxTriageGroup, PurposeInboxTriageRecheck, PurposeInboxTriagePromise, PurposeInboxTriageTitle,
		PurposeAgentNaming:
		return true
	}
	return false
}

// PurposeComplete is a model call the manager makes itself, on a built-in purpose.
type PurposeComplete struct {
	Purpose string              `json:"purpose"`
	Params  ModelCompleteParams `json:"params"`
}

// ExtensionPurposePrefix and an extension's id is its model purpose.
const ExtensionPurposePrefix = "extension."

// ModelExtension is an extension with a model purpose of its own.
type ModelExtension struct {
	StorageID string `json:"storage_id,omitempty"`
	ID        string `json:"id"`
	Name      string `json:"name"`
}

// ExtensionComplete is an extension's model.complete params as it sent them, and who it is.
type ExtensionComplete struct {
	StorageID string          `json:"storage_id,omitempty"`
	Extension string          `json:"extension"`
	Params    json.RawMessage `json:"params"`
}

func (x ModelExtension) StorageKey() string {
	if x.StorageID != "" {
		return x.StorageID
	}
	return x.ID
}

func (x ExtensionComplete) StorageKey() string {
	if x.StorageID != "" {
		return x.StorageID
	}
	return x.Extension
}

// ModelContentPartType is the kind of a structured content block in a ModelMessage.
type ModelContentPartType string

const (
	ModelContentPartText  ModelContentPartType = "text"
	ModelContentPartImage ModelContentPartType = "image"
)

// ModelImageMimeType is the MIME type of an inline image part (image/jpeg, image/png, image/webp, or image/gif).
type ModelImageMimeType string

const (
	ModelImageMIMEJPEG ModelImageMimeType = "image/jpeg"
	ModelImageMIMEPNG  ModelImageMimeType = "image/png"
	ModelImageMIMEWebP ModelImageMimeType = "image/webp"
	ModelImageMIMEGIF  ModelImageMimeType = "image/gif"
)

// ModelContentPart is one structured content block of a ModelMessage: type "text" carries text; type "image" carries
// mime_type and base64-encoded image_base64 (user turns only; decoded bytes bounded by the hub).
type ModelContentPart struct {
	Type        ModelContentPartType `json:"type"`
	Text        string               `json:"text,omitempty"`
	MimeType    ModelImageMimeType   `json:"mime_type,omitempty"`
	ImageBase64 string               `json:"image_base64,omitempty"`
}

// ModelMessage is one turn: the user's (role user) or the model's earlier answer (role assistant).
// Provide Content (plain text), Parts (structured text/image blocks), or both.
type ModelMessage struct {
	Role    string             `json:"role"`
	Content string             `json:"content,omitempty"`
	Parts   []ModelContentPart `json:"parts,omitempty"`
}

// ModelEffort shares the closed effort vocabulary with the extension SDK.
type ModelEffort = wire.ModelEffort

// ModelCandidate is the same entry the extension SDK sends.
type ModelCandidate = wire.ModelCandidate

// ModelCompleteParams is model.complete's params.
type ModelCompleteParams struct {
	CacheSystem bool           `json:"cache_system,omitempty"`
	System      string         `json:"system,omitempty"`
	Messages    []ModelMessage `json:"messages"`
	// MaxTokens is the room for the answer (default 4096, at most 64000).
	MaxTokens int `json:"max_tokens,omitempty"`
	// JSONSchema asks for a JSON value matching this schema: the result's json has it.
	JSONSchema json.RawMessage `json:"json_schema,omitempty"`
	// TimeoutSeconds bounds the whole call, a second try for json_schema included (default 120, at most 600).
	TimeoutSeconds int `json:"timeout_seconds,omitempty"`
	// Label says what the call is for ("daily", "weekly"): it goes in the hub's log line with the usage.
	Label string `json:"label,omitempty"`
	// Models are candidate model ids tried in order (#10398): an error, a timeout, an empty reply or one not matching
	// json_schema moves to the next. Each runs on a provider the user configured that offers it; the user can switch
	// the list off or replace it in Settings › Model configuration. Empty: the purpose's model, as before.
	Models []string `json:"models,omitempty"`
	// Candidates replaces Models when a caller wants to set effort per model.
	Candidates []ModelCandidate `json:"candidates,omitempty"`
}

// UnmarshalJSON distinguishes a missing list from a present null. Keep the legacy
// empty models list equivalent to no list, including on the manager's own calls.
func (p *ModelCompleteParams) UnmarshalJSON(raw []byte) error {
	type params ModelCompleteParams
	var in struct {
		params
		CacheSystem json.RawMessage `json:"cache_system"`
		Models      json.RawMessage `json:"models"`
		Candidates  json.RawMessage `json:"candidates"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return err
	}
	if in.CacheSystem != nil {
		if string(in.CacheSystem) == "null" {
			return fmt.Errorf("cache_system must be a boolean")
		}
		if err := json.Unmarshal(in.CacheSystem, &in.params.CacheSystem); err != nil {
			return fmt.Errorf("cache_system: %w", err)
		}
	}
	switch {
	case in.Models != nil && in.Candidates != nil:
		return fmt.Errorf("models and candidates are mutually exclusive")
	case in.Models != nil:
		if err := json.Unmarshal(in.Models, &in.params.Models); err != nil {
			return fmt.Errorf("models: %w", err)
		}
	case in.Candidates != nil:
		var entries []json.RawMessage
		if err := json.Unmarshal(in.Candidates, &entries); err != nil {
			return fmt.Errorf("candidates: %w", err)
		}
		if len(entries) == 0 || len(entries) > ModelCandidatesMost {
			return fmt.Errorf("candidates must have 1 to %d entries", ModelCandidatesMost)
		}
		in.params.Candidates = make([]ModelCandidate, len(entries))
		for i, entry := range entries {
			// Check before decoding. Null and empty efforts would otherwise
			// both become indistinguishable from an omitted effort.
			if err := wire.ValidateJSON("ModelCandidate", entry); err != nil {
				return fmt.Errorf("candidates[%d]: %w", i, err)
			}
			if err := json.Unmarshal(entry, &in.params.Candidates[i]); err != nil {
				return fmt.Errorf("candidates[%d]: %w", i, err)
			}
		}
	}
	*p = ModelCompleteParams(in.params)
	return nil
}

// ModelAttempt is one candidate that did not answer: its model, the error code it failed with (one of model.complete's;
// a reply with no text is model_failed), what happened, how long it took and what it spent.
type ModelAttempt struct {
	Model   string      `json:"model"`
	Effort  ModelEffort `json:"effort,omitempty"`
	Code    string      `json:"code"`
	Message string      `json:"message"`
	// Until is model_paused's: when its connection lets go (RFC 3339).
	Until   string     `json:"until,omitempty"`
	Seconds float64    `json:"seconds"`
	Usage   ModelUsage `json:"usage"`
}

// ModelNotOffered is the data of model_unavailable for a candidate no configured provider offers.
type ModelNotOffered struct {
	Model string `json:"model"`
}

// ModelCandidatesFailed is the data of model_candidates_failed: every candidate's failure in order, and what they spent.
type ModelCandidatesFailed struct {
	Attempts []ModelAttempt `json:"attempts"`
	Usage    ModelUsage     `json:"usage"`
}

// ModelUsage is what a call spent, every request of it together (a second try for json_schema included).
type ModelUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens,omitempty"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens,omitempty"`
	Requests                 int `json:"requests"`
}

// ModelCompleteResult is model.complete's result.
type ModelCompleteResult struct {
	Text string `json:"text"`
	// JSON is the reply decoded, with json_schema only.
	JSON json.RawMessage `json:"json,omitempty"`
	// Model is the model that answered (as the upstream says).
	Model string `json:"model"`
	// StopReason is end_turn, or max_tokens when the answer was cut off.
	StopReason string     `json:"stop_reason"`
	Usage      ModelUsage `json:"usage"`
	// Candidate is the model selected from the effective list.
	Candidate string `json:"candidate,omitempty"`
	// Effort is the effective level only when the answering entry requested one.
	Effort ModelEffort `json:"effort,omitempty"`
	// Attempts are the candidates that failed before it, in order.
	Attempts []ModelAttempt `json:"attempts,omitempty"`
}

// ModelPause is the data of model_paused.
type ModelPause struct {
	Reason string `json:"reason"` // quota | busy
	Until  string `json:"until"`  // RFC 3339
}

// ModelInvalidOutput is the data of invalid_output: why the last reply did not match, and what was spent.
type ModelInvalidOutput struct {
	Problem string     `json:"problem"`
	Text    string     `json:"text"`
	Usage   ModelUsage `json:"usage"`
}

// ModelRefusal is the data of model_refused: what the upstream said and what the declined call spent.
type ModelRefusal struct {
	// StopReason is the upstream's reason: refusal or content_filter.
	StopReason string     `json:"stop_reason,omitempty"`
	Usage      ModelUsage `json:"usage"`
}

// ModelImageInputUnsupported is the data of image_input_unsupported: which model does not accept image input and why.
type ModelImageInputUnsupported struct {
	Model  string `json:"model"`
	Reason string `json:"reason,omitempty"`
}
