package node

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/node/agyfilelinks"
	"github.com/nwverse/persona/server/internal/node/agyfulltext"
	"github.com/nwverse/persona/server/internal/node/agyinput"
	"github.com/nwverse/persona/server/internal/node/agyplan"
	"github.com/nwverse/persona/server/internal/node/agypromptnotice"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	usagemeterlocal "github.com/nwverse/persona/server/internal/usagemeter/local"
)

const agyTranscriptPath = usagemeterlocal.AgyTranscriptPath
const agyFullTranscriptPath = usagemeterlocal.AgyFullTranscriptPath
const agyWakeReceipts = ".persona-observed-wakes"

type agyStepUsage struct {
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

type agyToolCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

type agyStepTurnError struct {
	TurnError          string `json:"turn_error"`
	TurnErrorKind      string `json:"turn_error_kind"`
	TurnErrorCode      string `json:"turn_error_code"`
	TurnErrorResetsAt  string `json:"turn_error_resets_at"`
	TurnErrorAfterWork bool   `json:"turn_error_after_work"`
	TurnErrorResumes   bool   `json:"turn_error_resumes"`
}

type agyStep struct {
	Index                    *int                    `json:"step_index"`
	Type                     string                  `json:"type"`
	Source                   string                  `json:"source"`
	Steered                  bool                    `json:"steered"`
	Status                   string                  `json:"status"`
	CreatedAt                string                  `json:"created_at"`
	UpdatedAt                string                  `json:"updated_at"`
	Content                  string                  `json:"content"`
	ClientMsgID              string                  `json:"client_msg_id"`
	Thinking                 string                  `json:"thinking"`
	Error                    string                  `json:"error"`
	TurnError                *agyStepTurnError       `json:"turn_error,omitempty"`
	PromptNotice             *agypromptnotice.Notice `json:"prompt_notice,omitempty"`
	Model                    string                  `json:"model"`
	InputTokens              int64                   `json:"input_tokens"`
	OutputTokens             int64                   `json:"output_tokens"`
	CacheReadTokens          int64                   `json:"cache_read_tokens"`
	CacheReadInputTokens     int64                   `json:"cache_read_input_tokens"`
	CacheWriteTokens         int64                   `json:"cache_write_tokens"`
	CacheCreationInputTokens int64                   `json:"cache_creation_input_tokens"`
	CacheWrite1hTokens       int64                   `json:"cache_write_1h_tokens"`
	ContextWindow            int                     `json:"context_window"`
	ModelContextWindow       int                     `json:"model_context_window"`
	Usage                    *agyStepUsage           `json:"usage"`
	TruncatedFields          []string                `json:"truncated_fields"`
	Media                    json.RawMessage         `json:"media"`
	ToolCalls                []*agyToolCall          `json:"tool_calls"`
	seq                      int
	key                      string
	branch                   string
	rendered                 [32]byte
	backgroundStart          string
}

type agyStepMemo struct {
	seq      int
	key      string
	rendered [32]byte
	running  bool
}

type agyTranscriptUsage struct {
	model         string
	contextTokens int
	contextWindow int
	outputTokens  int
	compactions   int
	checkpoints   []agyCheckpoint // folded transcript identities, populated by extractAgyUsage
	lastInput     string          // last ordinary user input's step key, populated by extractAgyUsage
	turns         int
	compacted     bool
	hasUsage      bool
	contextStats  transcript.ContextStats
	first         string // the first message the user typed, as shown (agyUserText): an untitled pane's title (agytitle.go)
	cwd           string // workspace directory from leading persona-context:///workspace.txt (agydesktop.go)
	parentID      string // parent conversation UUID from a subagent's opening SYSTEM_MESSAGE envelope (agydesktop.go)
	systemPrompt  string // task prompt from a subagent's opening SYSTEM_MESSAGE envelope (agydesktop.go)
	turn          agyTurnEvidence
	modTime       time.Time       // transcript file mtime in UTC, used as fallback UpdatedAt for herdr agy panes
	size          int64           // transcript file size in bytes: a herdr agy pane row's Rev (proto.Session.Rev)
	plan          *proto.PlanInfo // latest confirmed update_steps checklist (agyplan)
}

type agyHistory struct {
	token                string
	observedWakeRevision string
	seq                  int
	items                []proto.Item
	usage                agyTranscriptUsage
	// A compact export can leave full tool output in its step directory.
	outputs             map[string]int
	media               map[string]agyMedia
	stepHashes          map[int][32]byte
	checkpointSummary   string
	checkpointSeq       int
	checkpointSeqLatest bool
}

type agyRevision struct {
	length                  int
	hash                    [32]byte
	branch, native, rewrite string
	steps                   []agyStepMemo
	full                    os.FileInfo // snapshot that supplied restored text
}

func isAgyStepRunning(status string) bool {
	switch strings.ToUpper(strings.TrimSpace(status)) {
	case "RUNNING", "PENDING", "IN_PROGRESS", "QUEUED":
		return true
	default:
		return false
	}
}

// renderedHash hashes only the fields projected into transcript items so
// status-only transitions (such as RUNNING -> DONE) or unrendered metadata
// changes do not masquerade as history rewrites.
func (s agyStep) renderedHash() [32]byte {
	h := sha256.New()
	var lenBuf [8]byte
	writeLen := func(n int) {
		binary.LittleEndian.PutUint64(lenBuf[:], uint64(n))
		_, _ = h.Write(lenBuf[:])
	}
	write := func(v string) {
		writeLen(len(v))
		_, _ = io.WriteString(h, v)
	}
	writeBytes := func(v []byte) {
		writeLen(len(v))
		_, _ = h.Write(v)
	}
	write(s.Type)
	write(s.Source)
	if s.Steered {
		write("1")
	} else {
		write("")
	}
	write(s.Content)
	write(s.ClientMsgID)
	write(s.Thinking)
	write(s.Error)
	write(agypromptnotice.RenderedStatus(s.Status))
	if len(s.TruncatedFields) == 0 {
		writeLen(0)
	} else {
		n := len(s.TruncatedFields) - 1
		for _, f := range s.TruncatedFields {
			n += len(f)
		}
		writeLen(n)
		for i, f := range s.TruncatedFields {
			if i > 0 {
				_, _ = h.Write([]byte{0})
			}
			_, _ = io.WriteString(h, f)
		}
	}
	writeBytes(bytes.TrimSpace(s.Media))
	for _, tc := range s.ToolCalls {
		if tc == nil {
			write("")
			continue
		}
		write(tc.Name)
		writeBytes(bytes.TrimSpace(tc.Args))
	}
	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}

// agyStepsRewritten reports whether a prefix change or file truncation altered
// settled history, rather than normal RUNNING -> DONE progress or non-rendered
// metadata updates.
func agyStepsRewritten(oldSteps, newSteps []agyStepMemo) bool {
	if len(newSteps) < len(oldSteps) {
		return true
	}
	bySeq := make(map[int]agyStepMemo, len(newSteps))
	for _, s := range newSteps {
		bySeq[s.seq] = s
	}
	for _, prev := range oldSteps {
		cur, ok := bySeq[prev.seq]
		if !ok {
			return true
		}
		if cur.key != prev.key {
			return true
		}
		if cur.rendered != prev.rendered && !prev.running {
			return true
		}
	}
	return false
}

func agyDigest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return fmt.Sprintf("%x", sum[:10])
}

// agyBrain opens exactly the conversation directory. The directory entry must be
// a real directory, and subsequent reads stay inside it even through symlinks.
func agyBrain(dir, id string) (*os.Root, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	path := filepath.Join("brain", id)
	entry, err := root.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !entry.IsDir() {
		return nil, os.ErrNotExist
	}
	brain, err := root.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	info, err := brain.Stat(".")
	if err != nil || !os.SameFile(entry, info) {
		brain.Close()
		return nil, os.ErrNotExist
	}
	return brain, nil
}

func agyReadFile(brain *os.Root, path string) ([]byte, error) {
	info, err := brain.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, os.ErrNotExist
	}
	return brain.ReadFile(path)
}

// parseAgySteps follows the native export rules in integrations/antigravity/lib/map.js.
// A same-step completion replaces its earlier record. A rewind invalidates the
// abandoned tail and gives replacement steps a new identity.
func parseAgySteps(raw []byte, conversation string) ([]agyStep, agyRevision) {
	f := agyFold{conversation: conversation}
	f.add(raw)
	return f.steps, f.revision(len(raw), sha256.Sum256(raw))
}

// parseAgyStepsMeta parses steps for metadata/usage/subagent inspection without full hashes or revision digests.
func parseAgyStepsMeta(raw []byte, conversation string) []agyStep {
	f := agyFold{conversation: conversation}
	f.addWithMode(raw, true)
	return f.steps
}

// agyFold is parseAgySteps' state after the complete lines it has read: the steps kept and the branch and native
// revisions so far. Each line folds in on its own, so lines appended later go on from it (agyParse, agypane.go).
type agyFold struct {
	conversation   string
	steps          []agyStep
	branch, native string
}

// add folds raw's lines in, raw starting at a line.
func (f *agyFold) add(raw []byte) {
	f.addWithMode(raw, false)
}

func (f *agyFold) addWithMode(raw []byte, metaOnly bool) {
	steps, rev := f.steps, agyRevision{branch: f.branch, native: f.native}
	conversation := f.conversation
	defer func() { f.steps, f.branch, f.native = steps, rev.branch, rev.native }()
	for line := range bytes.SplitSeq(raw, []byte{'\n'}) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var step agyStep
		if json.Unmarshal(line, &step) != nil {
			continue
		}
		if !metaOnly {
			step.rendered = step.renderedHash()
		}
		if step.Index != nil && *step.Index >= 0 {
			step.seq = *step.Index + 1
		} else if len(steps) > 0 {
			step.seq = steps[len(steps)-1].seq + 1
		} else {
			step.seq = 1
		}
		at := len(steps)
		if len(steps) > 0 && step.seq <= steps[len(steps)-1].seq {
			last := steps[len(steps)-1]
			// A step whose sequence nothing retained has is a late arrival, not a rewind: parallel tool calls are
			// exported as they finish, so a call that fails at once lands before its sibling's result. It takes its
			// place in order, keeps the branch (every item ID) and marks the content as changed.
			floor := len(steps) - 1
			for floor >= 0 && steps[floor].seq > step.seq {
				floor--
			}
			updatesRunning := false
			if floor >= 0 {
				prev := steps[floor]
				if prev.seq == step.seq && step.Type == prev.Type && prev.CreatedAt == step.CreatedAt {
					updatesRunning = isAgyStepRunning(prev.Status)
					if prev.Type == "GENERIC" {
						step.backgroundStart = prev.backgroundStart
						if step.backgroundStart == "" && updatesRunning && agyBackgroundNotice(prev.Content) != "" {
							step.backgroundStart = prev.Content
						}
					}
				}
			}
			if step.seq < last.seq && (floor < 0 || steps[floor].seq != step.seq) {
				at = floor + 1
				if !metaOnly {
					sum := sha256.Sum256(line)
					rev.native = fmt.Sprintf("%x", sum[:10])
				}
			} else if step.seq < last.seq && (updatesRunning || step.backgroundStart != "") {
				// An earlier RUNNING step (such as a background tool call) finished after later steps were logged.
				// Update it in place without treating it as a branch rewind or discarding later steps.
				step.branch = steps[floor].branch
				step.key = steps[floor].key
				steps[floor] = step
				continue
			} else {
				if step.seq < last.seq || step.Type != last.Type || step.CreatedAt != last.CreatedAt {
					rev.branch = agyDigest(rev.branch + "\n" + string(line))
					rev.native = ""
				} else if !metaOnly && !isAgyStepRunning(last.Status) && step.rendered != last.rendered {
					sum := sha256.Sum256(line)
					rev.native = fmt.Sprintf("%x", sum[:10])
				}
				for len(steps) > 0 && steps[len(steps)-1].seq >= step.seq {
					steps = steps[:len(steps)-1]
				}
				at = len(steps)
			}
		}
		// Pane item IDs mix in the conversation to isolate pane switches; suffixes survive completions.
		step.branch = rev.branch
		if !metaOnly || step.Type == "USER_INPUT" || step.Type == "CHECKPOINT" || (step.Type == "PLANNER_RESPONSE" && slices.ContainsFunc(step.ToolCalls, func(tc *agyToolCall) bool {
			return tc != nil && strings.TrimPrefix(strings.TrimSpace(tc.Name), "default_api:") == "invoke_subagent"
		})) {
			step.key = strconv.Itoa(step.seq) + "@" + agyDigest(conversation+"\n"+step.CreatedAt+"\n"+rev.branch)
		}
		steps = slices.Insert(steps, at, step)
	}
}

// revision is the fold's agyRevision for the length bytes it read, whose SHA-256 is hash.
func (f *agyFold) revision(length int, hash [32]byte) agyRevision {
	rev := agyRevision{length: length, hash: hash, branch: f.branch, native: f.native, steps: make([]agyStepMemo, len(f.steps))}
	for i, s := range f.steps {
		rev.steps[i] = agyStepMemo{
			seq:      s.seq,
			key:      s.key,
			rendered: s.rendered,
			running:  isAgyStepRunning(s.Status),
		}
	}
	return rev
}

func trimAgySpace(s string) string { return agytext.TrimJSSpace(s) }

func containsFileScheme(s string) bool         { return agyfilelinks.ContainsFileScheme(s) }
func agyImagePath(ref string) string           { return agytext.ImagePath(ref) }
func agyLocalFileURLToPath(dest string) string { return agyfilelinks.LocalFileURLToPath(dest) }

func isAgyInterruptedStep(step agyStep) bool {
	return agypromptnotice.InterruptedErrorStep(step.Type, step.Status, step.Error, step.Content)
}

func isAgyCancelledErrorStep(step agyStep) bool {
	return agypromptnotice.CancelledErrorStep(step.Type, step.Status)
}

func isAgyCompactCommand(text string) bool { return agytext.IsCompactCommand(text) }

func agyWorkspaceCwd(raw string) string { return agytext.WorkspaceCwd(raw) }

func agySystemMessageMeta(raw string) (parentID, prompt string) {
	return agytext.SystemMessageMeta(raw)
}

func agyUserText(text string) string {
	return compat.CleanAgyUserText(text)
}

func agyToolOutput(text string) string { return agytext.ToolOutput(text) }

func agyAssistantText(raw string) string { return agytext.AssistantText(raw) }

// Match the opaque, branch-specific native step identities written by the AGY companion.
func (s agyStep) wakeKey() string {
	index, identity, fallback := "", "", ""
	if s.Index != nil {
		index = strconv.Itoa(*s.Index)
	}
	if s.CreatedAt != "" || s.branch != "" {
		identity = agyDigest(s.CreatedAt + "\n" + s.branch)
	}
	if s.CreatedAt == "" {
		fallback = s.Content
	}
	return agyDigest(strings.Join([]string{index, s.Type, identity, fallback}, "\n"))
}

func agyExportedWork(step agyStep) bool {
	if step.Type == "GENERIC" || step.Type == "CHECKPOINT" || len(step.ToolCalls) > 0 {
		return true
	}
	return step.Type == "PLANNER_RESPONSE" && strings.TrimSpace(step.Content) != ""
}

// agyPrepareInputs marks steered explicit inputs and hides automatic-retry duplicate USER_INPUT steps, matching the
// companion's withoutRetriedInputs/steeredInputFor projection so notice ordinals and turn boundaries stay aligned.
func agyPrepareInputs(steps []agyStep, steered *agyinput.Steered) []agyStep {
	out := make([]agyStep, 0, len(steps))
	ordinal := 0
	ownerText, ownerID := "", ""
	hasOwner, work, changed := false, true, false
	for _, step := range steps {
		if step.Type == "USER_INPUT" && (step.Source == "" || step.Source == "USER_EXPLICIT") {
			raw := agyUserText(step.Content)
			compact := isAgyCompactCommand(raw)
			cmp := agypromptnotice.ComparableText(raw)
			ordinal++
			marked := step.Steered || !compact && steered.Matches(ordinal, cmp, step.ClientMsgID)
			if !compact && !marked && hasOwner && !work && cmp == ownerText &&
				(ownerID == "" || step.ClientMsgID == "" || step.ClientMsgID == ownerID) {
				ordinal--
				changed = true
				continue
			}
			if !marked {
				if compact {
					hasOwner, work = false, true
				} else {
					hasOwner, ownerText, ownerID, work = true, cmp, step.ClientMsgID, false
				}
			} else if !step.Steered {
				step.Steered = true
				step.rendered = step.renderedHash()
				changed = true
			}
			out = append(out, step)
			continue
		}
		if agyExportedWork(step) {
			work = true
		}
		out = append(out, step)
	}
	if !changed && len(out) == len(steps) {
		return steps
	}
	return out
}

func mapAgySteps(steps []agyStep, fallback time.Time, receipts map[string]bool) agyHistory {
	var history agyHistory
	if len(steps) > 0 {
		history.stepHashes = make(map[int][32]byte, len(steps))
	}
	var pairing agyplan.StepPairing
	if fallback.IsZero() {
		fallback = time.Now()
	}
	fallback = fallback.UTC()
	var delivered, priorWakeKey string
	var matchedWakes []string
	var notified bool
	var pendingNoticeKey string
	var pendingNotice *agypromptnotice.Notice
	var lastSeq int
	flushPendingNotice := func(seq int) {
		if pendingNotice == nil {
			return
		}
		if base, ok := history.stepHashes[seq]; ok {
			history.stepHashes[seq] = pendingNotice.MixStepHash(base)
		}
		ts := fallback
		if parsed, err := time.Parse(time.RFC3339Nano, pendingNotice.TS()); err == nil && !parsed.IsZero() {
			ts = parsed
		}
		history.items = append(history.items, proto.Item{ID: pendingNoticeKey + "#1", Seq: seq, TS: ts,
			Role: "system", Kind: proto.KindNotice, Text: pendingNotice.Text()})
		pendingNotice = nil
	}
	for _, step := range steps {
		history.seq = step.seq
		history.stepHashes[step.seq] = step.rendered
		at, err := time.Parse(time.RFC3339Nano, step.CreatedAt)
		if err != nil || at.IsZero() {
			at = fallback
		}
		add := func(suffix, role, kind, text string) *proto.Item {
			history.items = append(history.items, proto.Item{ID: step.key + "#" + suffix, Seq: step.seq,
				Role: role, Kind: kind, TS: at, Text: text})
			return &history.items[len(history.items)-1]
		}
		addMedia := func(role, toolUseID, clientMsgID string, attached map[string]bool) {
			var entries []json.RawMessage
			if len(step.Media) == 0 || json.Unmarshal(step.Media, &entries) != nil {
				return
			}
			for index, entry := range entries {
				var media agyMedia
				if json.Unmarshal(entry, &media) != nil || !media.isImage() || attached[agyImagePath(media.URI)] {
					continue
				}
				image := add("media"+strconv.Itoa(index), role, proto.KindImage, "")
				image.ToolUseID, image.ClientMsgID = toolUseID, clientMsgID
				image.Image = &proto.Image{Mime: media.Mime, Lazy: true}
				if history.media == nil {
					history.media = make(map[string]agyMedia)
				}
				history.media[image.ID] = media
			}
		}
		// Per the companion projection, a system message starts a new exchange only once work resumes.
		// Block -1 precedes that work at its sequence, even if a watch already passed the notification.
		plannerWork := step.Type == "PLANNER_RESPONSE" && (strings.TrimSpace(step.Content) != "" ||
			strings.TrimSpace(step.Thinking) != "" || len(step.ToolCalls) != 0)
		if plannerWork || step.Type == "GENERIC" || (step.Type == "ERROR_MESSAGE" && !isAgyInterruptedStep(step)) {
			observed := false
			if delivered != "" && len(receipts) > 0 {
				link := priorWakeKey + " " + step.wakeKey()
				if receipts[link] {
					observed = true
					matchedWakes = append(matchedWakes, link)
				}
			}
			if delivered != "" && (notified || observed) {
				history.items = append(history.items, proto.Item{ID: delivered + "#-1", Seq: step.seq, TS: at,
					Role: "system", Kind: proto.KindNotice, Wake: true, Text: transcript.BackgroundTaskUpdate})
			}
			delivered, notified = "", false
			if step.Type == "PLANNER_RESPONSE" && step.Status == "DONE" && step.Error == "" && strings.TrimSpace(step.Content) != "" && len(step.ToolCalls) == 0 {
				delivered = step.key
				if len(receipts) > 0 {
					priorWakeKey = step.wakeKey()
				}
			}
		}
		// A call's result follows its planner step. One that never came (interrupted, dropped) must not stay queued
		// to take the next result, which would shift every later result onto the wrong call.
		pairing.ObserveType(step.Type)
		switch step.Type {
		case "SYSTEM_MESSAGE":
			notified = delivered != ""
		case "USER_INPUT":
			if step.Source == "" || step.Source == "USER_EXPLICIT" {
				rawText := agyUserText(step.Content)
				compact := isAgyCompactCommand(rawText)
				steered := step.Steered && !compact
				if !steered {
					flushPendingNotice(lastSeq)
					delivered, notified = "", false
				}
				if compact {
					add("0", "system", proto.KindNotice, transcript.CompactNotice).ClientMsgID = step.ClientMsgID
					break
				}
				if !steered {
					history.usage.turns++
				}
				text := rawText
				if visible := transcript.StripAutomaticPromptContext(text); visible != text {
					text = trimAgySpace(visible)
				}
				if text != "" {
					it := add("0", "user", proto.KindText, text)
					it.ClientMsgID, it.Queued = step.ClientMsgID, steered
				}
				beforeMedia := len(history.items)
				addMedia("user", "", step.ClientMsgID, agyAttachedImagePaths(text))
				if steered {
					for i := beforeMedia; i < len(history.items); i++ {
						history.items[i].Queued = true
					}
				}
				if step.PromptNotice != nil {
					pendingNoticeKey, pendingNotice = step.key, step.PromptNotice
				}
			}
		case "CHECKPOINT":
			pre := history.usage.contextTokens
			if _, stepCtx, _, ok := step.tokenUsage(); ok && stepCtx > 0 {
				pre = stepCtx
			}
			history.usage.observeCheckpoint()
			if summary := strings.TrimSpace(step.Content); summary != "" {
				history.checkpointSummary = summary
				history.checkpointSeq = step.seq
				history.checkpointSeqLatest = true
			} else {
				history.checkpointSeqLatest = false
			}
			it := add("0", "system", proto.KindNotice, transcript.CompactedNotice)
			if pre > 0 {
				it.Compact = &proto.Compact{PreTokens: pre}
			}
		case "PLANNER_RESPONSE":
			if failure := agypromptnotice.PlannerFailure(step.Status, step.Error, step.Content); failure.Kind() != "" {
				if failure.Kind() == agypromptnotice.FailureError {
					text := failure.Text()
					if !strings.HasPrefix(text, "API Error:") {
						text = "API Error: " + text
					}
					add("0", "assistant", proto.KindText, text)
				}
				break
			}
			stepModel := step.normalizedModel()
			stepUsage, hasUsage := history.usage.observePlanner(step)
			firstIdx := len(history.items)
			for _, part := range []struct{ kind, text string }{{proto.KindThinking, step.Thinking}, {proto.KindText, step.Content}} {
				if text := strings.TrimSpace(part.text); text != "" {
					if part.kind == proto.KindText {
						clean, vizRefs := transcript.SplitVisualizations(agyAssistantText(text))
						if clean != "" || len(vizRefs) == 0 {
							it := add(part.kind, "assistant", part.kind, clean)
							it.Model = stepModel
						}
						for k, ref := range vizRefs {
							v := add("viz"+strconv.Itoa(k), "assistant", proto.KindVisualization, "")
							v.Model = stepModel
							v.Visualization = &proto.Visualization{Path: ref.Path, Mode: ref.Mode, Title: ref.Title}
						}
						continue
					}
					it := add(part.kind, "assistant", part.kind, text)
					it.Model = stepModel
				}
			}
			truncatedCalls := slices.Contains(step.TruncatedFields, "tool_calls")
			pairing.StartPlanner(step.seq, step.Index, len(step.ToolCalls))
			for k, call := range step.ToolCalls {
				if call == nil {
					continue
				}
				name, input := agyToolInput(call.Name, call.Args, truncatedCalls)
				callID := fmt.Sprintf("call_%s_%d", step.key, k)
				it := add("tool"+strconv.Itoa(k), "assistant", proto.KindToolUse, "")
				it.Model = stepModel
				it.ToolName, it.ToolInput, it.ToolUseID = name, input, callID
				pairing.Record(k, callID, call.Name, call.Args, at)
			}
			if hasUsage && len(history.items) > firstIdx {
				history.items[firstIdx].Usage = []proto.TokenUsage{stepUsage}
			}
		case "GENERIC":
			text := agyToolOutput(step.Content)
			if step.Error != "" {
				text = step.Error
			}
			callID, planSnap := pairing.Resolve(step.seq, step.Index, "call_"+step.key+"_0", step.Error, step.Status, text, at)
			it := add("0", "user", proto.KindToolResult, text)
			it.ToolUseID, it.IsError, it.PlanSnapshot = callID, step.Error != "" || step.Status == "ERROR", planSnap
			if step.Error == "" && (slices.Contains(step.TruncatedFields, "content") || transcript.IsAntigravityExternalOutputNotice(text)) {
				if history.outputs == nil {
					history.outputs = make(map[string]int)
				}
				history.outputs[it.ID] = step.seq - 1
			}
			addMedia("assistant", callID, "", nil)
		case "ERROR_MESSAGE":
			if isAgyInterruptedStep(step) {
				break
			}
			text := step.Error
			if text == "" {
				text = step.Content
			}
			if text == "" {
				text = "Error"
			}
			if !strings.HasPrefix(text, "API Error:") {
				text = "API Error: " + text
			}
			add("0", "assistant", proto.KindText, text)
		}
		lastSeq = step.seq
	}
	flushPendingNotice(lastSeq)
	history.usage.plan = pairing.Plan()
	if len(matchedWakes) > 0 {
		history.observedWakeRevision = agyDigest(strings.Join(matchedWakes, "\n"))
	}
	return history
}

func agyAttachedImagePaths(text string) map[string]bool { return agytext.AttachedImagePaths(text) }

var agyToolNames = map[string]string{
	"exit_plan_mode": "ExitPlanMode",
	"run_command":    "Bash", "view_file": "Read", "read_file": "Read", "write_to_file": "Write", "write_file": "Write",
	"replace_file_content": "Edit", "edit_file": "Edit", "grep_search": "Grep", "find_by_name": "Glob",
	"search_web": "WebSearch", "read_url_content": "WebFetch", "ask_question": "AskUserQuestion", "invoke_subagent": "Agent",
	"bash": "Bash", "read": "Read", "write": "Write", "edit": "Edit", "multi_edit": "MultiEdit", "ls": "LS", "grep": "Grep", "glob": "Glob",
	"web_fetch": "WebFetch", "web_search": "WebSearch", "todo_write": "TodoWrite",
}

// agyDecodeArgString decodes one JSON string, closing a clipped prefix after
// dropping any escape the exporter cut in half.
func agyDecodeArgString(value string, clipped bool) (string, bool) {
	if !strings.HasPrefix(value, `"`) {
		return "", false
	}
	if clipped {
		if slash := strings.LastIndexByte(value, '\\'); slash >= 0 {
			escape := value[slash+1:]
			if escape == "" || strings.HasPrefix(escape, "u") && len(escape) < 5 {
				start := slash
				for start > 0 && value[start-1] == '\\' {
					start--
				}
				if (slash-start)%2 == 0 {
					value = value[:slash]
				}
			}
		}
		value += `"`
	}
	var decoded string
	err := json.Unmarshal([]byte(value), &decoded)
	return decoded, err == nil
}

// agyNormalizeArgValue copies the arguments so a failed decode leaves the original
// call available. Older exports can contain literal quotes in plain arguments.
func agyNormalizeArgValue(v any, truncated, encoded bool) (any, bool) {
	switch v := v.(type) {
	case string:
		head, tail, omitted := v, "", 0
		if truncated {
			head, tail, omitted = agytext.ArgPreview(v)
		}
		if encoded {
			if decoded, ok := agyDecodeArgString(head, omitted > 0); ok {
				if omitted > 0 {
					// The missing text and any retained suffix are counted in encoded bytes.
					return decoded + transcript.ApproximateClipNote(len(decoded)+omitted+len(tail)), true
				}
				return decoded, true
			}
			// Compact exports also JSON-encode non-string values (e.g. "1", "true", "null", "[...]").
			if omitted == 0 {
				var value any
				if err := json.Unmarshal([]byte(head), &value); err == nil {
					return value, true
				}
			}
			return nil, false
		}
		if omitted > 0 {
			return head + transcript.ClipNote(len(head)+omitted+len(tail)), true
		}
	case []any:
		out := make([]any, len(v))
		for i, elem := range v {
			normalized, ok := agyNormalizeArgValue(elem, truncated, encoded)
			if !ok {
				return nil, false
			}
			out[i] = normalized
		}
		return out, true
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, elem := range v {
			normalized, ok := agyNormalizeArgValue(elem, truncated, encoded)
			if !ok {
				return nil, false
			}
			out[k] = normalized
		}
		return out, true
	}
	return v, true
}

func agyTool(name string, raw json.RawMessage) (string, json.RawMessage) {
	return agyToolInput(name, raw, false)
}

func agyToolInput(name string, raw json.RawMessage, truncated bool) (string, json.RawMessage) {
	if name == "" {
		name = "tool"
	}
	appName := agyToolNames[name]
	if appName == "" {
		appName = name
	}
	if raw = bytes.TrimSpace(raw); len(raw) > 0 && raw[0] == '[' {
		// Kept as an array, as the companion does; one too long to send is bounded like any other input, under "args".
		wrapped := append(append([]byte(`{"args":`), raw...), '}')
		if clipped := transcript.ClipToolInput(wrapped); len(clipped) < len(wrapped) {
			return appName, clipped
		}
		return appName, raw
	}
	args, ok := agytext.DecodeToolArgs(raw)
	if !ok {
		return appName, json.RawMessage("{}")
	}
	// The compact export wraps every string argument in a JSON string literal.
	// Decode only when the whole call fits that format.
	if decoded, ok := agyNormalizeArgValue(args, truncated, true); ok {
		args = decoded.(map[string]any)
	} else if truncated {
		preview, _ := agyNormalizeArgValue(args, true, false)
		args = preview.(map[string]any)
	}
	if mappedName, mappedArgs, ok := agyplan.MapTool(name, args); ok {
		encoded, _ := json.Marshal(mappedArgs)
		return mappedName, transcript.ClipToolInput(encoded)
	}
	// Keep the arguments outside the alias mapping, including the model-authored toolSummary.
	// The canonical keys and legacy description keep their existing precedence for older clients.
	take := func(keys ...string) any {
		var value any
		for _, key := range keys {
			if value == nil {
				value = args[key]
			}
			delete(args, key)
		}
		if value == nil {
			return ""
		}
		return value
	}
	switch name {
	case "run_command":
		args["command"] = take("CommandLine", "command")
		legacyDescription := args["Cwd"]
		if args["Cwd"] != nil || args["cwd"] != nil {
			args["cwd"] = take("Cwd", "cwd")
		}
		if summary := args["toolSummary"]; summary != nil {
			args["description"] = summary
		} else if legacyDescription != nil {
			args["description"] = legacyDescription
		} else if args["description"] == nil {
			args["description"] = ""
		}
	case "view_file", "read_file":
		args["file_path"] = take("AbsolutePath", "Path", "file_path")
	case "write_to_file", "write_file":
		args["file_path"] = take("TargetFile", "Path", "file_path")
		args["content"] = take("CodeContent", "Content", "content")
	case "replace_file_content", "edit_file":
		args["file_path"] = take("TargetFile", "Path", "file_path")
		args["old_string"] = take("TargetContent", "Target", "old_string")
		args["new_string"] = take("ReplacementContent", "Replacement", "new_string")
	case "grep_search":
		args["pattern"] = take("Query", "Pattern", "pattern")
		args["path"] = take("SearchPath", "Path", "path")
	case "find_by_name":
		args["pattern"] = take("Pattern", "pattern")
		args["path"] = take("SearchDirectory", "Path", "path")
	case "search_web":
		args["query"] = take("query", "Query")
	case "read_url_content":
		args["url"] = take("Url", "url")
	case "invoke_subagent":
		description := args["toolSummary"]
		if description == nil {
			description = args["description"]
		}
		if description == nil {
			description = "subagent"
		}
		// An absent Subagents field renders as an empty prompt. The companion JSON-encodes its empty fallback.
		prompt := take("Subagents", "Prompt", "prompt")
		if _, ok := prompt.(string); !ok {
			encoded, _ := json.Marshal(prompt)
			prompt = string(encoded)
		}
		args["description"], args["prompt"] = description, prompt
	}
	encoded, _ := json.Marshal(args)
	return appName, transcript.ClipToolInput(encoded)
}
