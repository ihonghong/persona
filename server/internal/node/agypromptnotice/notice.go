// Package agypromptnotice persists and reads Antigravity turn failure notices
// and classifies planner response failures shared by the companion and node.
//
//persona:layer library
package agypromptnotice

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// FileName is the bounded receipt file kept in an Antigravity conversation's brain directory.
const FileName = ".persona-prompt-notices"

const (
	maxFileBytes = 64 << 10
	maxReceipts  = 64
	maxTextUnits = 16 << 10
	maxTS        = 64
	maxInput     = 1_000_000
	maxTime      = 8.64e15
)

const (
	FailureNone        = ""
	FailureError       = "error"
	FailureInterrupted = "interrupted"
	FailureCancelled   = "cancelled"
)

// Failure is the classified error of a PLANNER_RESPONSE step.
type Failure struct {
	kind string
	text string
}

// Kind returns the failure classification: FailureError, FailureInterrupted, FailureCancelled or FailureNone.
func (f Failure) Kind() string { return f.kind }

// Text returns the error wording for FailureError, or empty for other classifications.
func (f Failure) Text() string { return f.text }

// Error is the persisted TurnError fields of a prompt notice.
type Error struct {
	turnError          string
	turnErrorKind      string
	turnErrorCode      string
	turnErrorResetsAt  string
	turnErrorAfterWork bool
	turnErrorResumes   bool
}

// TurnError returns the persisted turn error text.
func (e *Error) TurnError() string { return e.turnError }

// TurnErrorKind returns the turn error classification.
func (e *Error) TurnErrorKind() string { return e.turnErrorKind }

// TurnErrorCode returns the turn error code.
func (e *Error) TurnErrorCode() string { return e.turnErrorCode }

// TurnErrorResetsAt returns the reset time text, if any.
func (e *Error) TurnErrorResetsAt() string { return e.turnErrorResetsAt }

// TurnErrorAfterWork reports whether the error happened after tool or reply activity.
func (e *Error) TurnErrorAfterWork() bool { return e.turnErrorAfterWork }

// TurnErrorResumes reports whether the error resumes automatically.
func (e *Error) TurnErrorResumes() bool { return e.turnErrorResumes }

type errorWire struct {
	TurnError          string `json:"turn_error"`
	TurnErrorKind      string `json:"turn_error_kind"`
	TurnErrorCode      string `json:"turn_error_code"`
	TurnErrorResetsAt  string `json:"turn_error_resets_at"`
	TurnErrorAfterWork bool   `json:"turn_error_after_work"`
	TurnErrorResumes   bool   `json:"turn_error_resumes"`
}

// MarshalJSON encodes the persisted error fields.
func (e Error) MarshalJSON() ([]byte, error) {
	return json.Marshal(errorWire{
		TurnError: e.turnError, TurnErrorKind: e.turnErrorKind, TurnErrorCode: e.turnErrorCode,
		TurnErrorResetsAt: e.turnErrorResetsAt, TurnErrorAfterWork: e.turnErrorAfterWork,
		TurnErrorResumes: e.turnErrorResumes,
	})
}

// UnmarshalJSON decodes the persisted error fields.
func (e *Error) UnmarshalJSON(data []byte) error {
	var wire errorWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*e = Error{
		turnError: wire.TurnError, turnErrorKind: wire.TurnErrorKind, turnErrorCode: wire.TurnErrorCode,
		turnErrorResetsAt: wire.TurnErrorResetsAt, turnErrorAfterWork: wire.TurnErrorAfterWork,
		turnErrorResumes: wire.TurnErrorResumes,
	}
	return nil
}

// Notice is one persisted turn failure or interrupt notice.
type Notice struct {
	text string
	ts   string
	err  *Error
}

// Text returns the notice wording shown in the transcript.
func (n *Notice) Text() string { return n.text }

// TS returns the notice timestamp text.
func (n *Notice) TS() string { return n.ts }

// Err returns the persisted turn error fields, if any.
func (n *Notice) Err() *Error { return n.err }

type noticeWire struct {
	Text  string `json:"text"`
	TS    string `json:"ts"`
	Error *Error `json:"error,omitempty"`
}

// MarshalJSON encodes the notice in the receipt wire shape.
func (n Notice) MarshalJSON() ([]byte, error) {
	return json.Marshal(noticeWire{Text: n.text, TS: n.ts, Error: n.err})
}

// UnmarshalJSON decodes the notice from the receipt wire shape.
func (n *Notice) UnmarshalJSON(data []byte) error {
	var wire noticeWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*n = Notice{text: wire.Text, ts: wire.TS, err: wire.Error}
	return nil
}

// Receipt ties a notice to the explicit input ordinal, start time and prompt digest it belongs to.
type Receipt struct {
	input     int
	startedAt float64
	textHash  string
	notice    Notice
}

var (
	interruptedError = lazyre.New(`(?is)^(?:api error:\s*)?the stream was interrupted\.?(?:\s+please continue\b.*)?$`)
	planPrefix       = lazyre.New(`^/plan(?:\s+|$)`)
	attachedImages   = lazyre.New(`<attached_images>[\s\S]*?</attached_images>`)
)

// InterruptedText reports the stream-interrupted wording Antigravity writes when a turn is stopped.
func InterruptedText(text string) bool {
	return interruptedError.MatchString(strings.TrimSpace(text))
}

func cancelledStatus(status string) bool {
	switch strings.ToUpper(strings.TrimSpace(status)) {
	case "CANCELLED", "CANCELED", "CORTEX_STEP_STATUS_CANCELLED", "CORTEX_STEP_STATUS_CANCELED":
		return true
	default:
		return false
	}
}

// CancelledErrorStep reports a cancelled ERROR_MESSAGE or PLANNER_RESPONSE step.
func CancelledErrorStep(stepType, status string) bool {
	if stepType != "ERROR_MESSAGE" && stepType != "PLANNER_RESPONSE" {
		return false
	}
	return cancelledStatus(status)
}

// InterruptedErrorStep reports an interrupted ERROR_MESSAGE step.
func InterruptedErrorStep(stepType, status, errorText, content string) bool {
	if stepType != "ERROR_MESSAGE" {
		return false
	}
	text := errorText
	if text == "" {
		text = content
	}
	return InterruptedText(text)
}

// RenderedStatus normalizes step statuses that alter transcript rendering
// (error and cancelled states) while collapsing non-rendered progress states
// such as RUNNING and DONE to the empty string.
func RenderedStatus(status string) string {
	upper := strings.ToUpper(strings.TrimSpace(status))
	switch {
	case upper == "ERROR" || upper == "CORTEX_STEP_STATUS_ERROR":
		return "ERROR"
	case cancelledStatus(upper):
		return "CANCELLED"
	default:
		return ""
	}
}

// PlannerFailure classifies a PLANNER_RESPONSE error step, mirroring map.js plannerFailure.
func PlannerFailure(status, errorText, content string) Failure {
	upper := strings.ToUpper(strings.TrimSpace(status))
	failed := upper == "ERROR" || upper == "CORTEX_STEP_STATUS_ERROR" || errorText != ""
	if !failed {
		return Failure{}
	}
	if cancelledStatus(upper) {
		return Failure{kind: FailureCancelled}
	}
	text := errorText
	if text == "" {
		text = content
	}
	if text == "" {
		text = "Error"
	}
	if InterruptedText(text) {
		return Failure{kind: FailureInterrupted}
	}
	return Failure{kind: FailureError, text: text}
}

// ComparableText mirrors map.js comparableInput after cleanUserText.
func ComparableText(text string) string {
	text = planPrefix.ReplaceAllString(text, "")
	for {
		next := attachedImages.ReplaceAllString(text, "")
		if next == text {
			break
		}
		text = next
	}
	return strings.TrimSpace(text)
}

// PromptTextHash returns the lowercase SHA-256 digest of a comparable prompt text.
func PromptTextHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func utf16Units(text string) int {
	units := 0
	for _, r := range text {
		if r > 0xFFFF {
			units += 2
		} else {
			units++
		}
	}
	return units
}

// MixStepHash mixes this notice into a step's rendered hash so a receipt-only change is visible to watchers.
func (n *Notice) MixStepHash(base [32]byte) [32]byte {
	h := sha256.New()
	_, _ = h.Write(base[:])
	if n != nil {
		if data, err := json.Marshal(n); err == nil {
			_, _ = h.Write(data)
		}
	}
	var out [32]byte
	h.Sum(out[:0])
	return out
}

// Index matches explicit inputs to persisted receipts in input order.
type Index struct {
	receipts map[int]Receipt
}

// NewIndex indexes receipts by input ordinal.
func NewIndex(receipts []Receipt) *Index {
	if len(receipts) == 0 {
		return nil
	}
	index := &Index{receipts: make(map[int]Receipt, len(receipts))}
	for _, receipt := range receipts {
		index.receipts[receipt.input] = receipt
	}
	return index
}

// Match returns the notice for an explicit input when its ordinal, time window and prompt digest all match.
func (idx *Index) Match(inputOrdinal int, createdAt, comparableText string) *Notice {
	if idx == nil {
		return nil
	}
	receipt, ok := idx.receipts[inputOrdinal]
	if !ok {
		return nil
	}
	at, err := time.Parse(time.RFC3339Nano, createdAt)
	if err != nil || at.IsZero() {
		return nil
	}
	atMs := float64(at.UnixMilli())
	bound := receipt.startedAt
	if math.Mod(atMs, 1000) == 0 {
		bound = math.Floor(bound/1000) * 1000
	}
	if atMs < bound {
		return nil
	}
	noticeAt, err := time.Parse(time.RFC3339Nano, receipt.notice.ts)
	if err != nil || noticeAt.IsZero() || atMs > float64(noticeAt.UnixMilli()) {
		return nil
	}
	if PromptTextHash(comparableText) != receipt.textHash {
		return nil
	}
	notice := receipt.notice
	return &notice
}

type noticeJSON struct {
	Input     *int        `json:"input"`
	StartedAt *float64    `json:"startedAt"`
	TextHash  string      `json:"textHash"`
	Notice    *noticeWire `json:"notice"`
}

// Stat returns the receipt file's regular-file info for cache invalidation, or nil when absent or unsafe.
func Stat(root *os.Root) os.FileInfo {
	if root == nil {
		return nil
	}
	info, err := root.Lstat(FileName)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	return info
}

// Read loads the bounded receipt file from an already-rooted conversation directory.
func Read(root *os.Root) []Receipt {
	if root == nil {
		return nil
	}
	info := Stat(root)
	if info == nil || info.Size() <= 0 || info.Size() > maxFileBytes {
		return nil
	}
	raw, err := root.ReadFile(FileName)
	if err != nil || len(raw) == 0 || len(raw) > maxFileBytes {
		return nil
	}
	var file struct {
		Version int               `json:"version"`
		Notices []json.RawMessage `json:"notices"`
	}
	if json.Unmarshal(raw, &file) != nil || file.Version != 1 || len(file.Notices) > maxReceipts {
		return nil
	}
	out := make([]Receipt, 0, len(file.Notices))
	for _, entry := range file.Notices {
		var parsed noticeJSON
		if json.Unmarshal(entry, &parsed) != nil || parsed.Input == nil || parsed.StartedAt == nil || parsed.Notice == nil {
			continue
		}
		if *parsed.Input <= 0 || *parsed.Input > maxInput || math.IsNaN(*parsed.StartedAt) || math.IsInf(*parsed.StartedAt, 0) ||
			*parsed.StartedAt < 0 || *parsed.StartedAt > maxTime {
			continue
		}
		hash := strings.ToLower(parsed.TextHash)
		if len(hash) != sha256.Size*2 {
			continue
		}
		if _, err := hex.DecodeString(hash); err != nil {
			continue
		}
		if strings.TrimSpace(parsed.Notice.Text) == "" || utf16Units(parsed.Notice.Text) > maxTextUnits ||
			parsed.Notice.TS == "" || len(parsed.Notice.TS) > maxTS {
			continue
		}
		if _, err := time.Parse(time.RFC3339Nano, parsed.Notice.TS); err != nil {
			continue
		}
		out = append(out, Receipt{input: *parsed.Input, startedAt: *parsed.StartedAt, textHash: hash,
			notice: Notice{text: parsed.Notice.Text, ts: parsed.Notice.TS, err: parsed.Notice.Error}})
	}
	return out
}
