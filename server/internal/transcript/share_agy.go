package transcript

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
)

const agyShareAdapter = "agy-jsonl.v1"

type agyShareToolCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

type agyShareStep struct {
	StepIndex       *int                `json:"step_index"`
	Source          string              `json:"source"`
	Type            string              `json:"type"`
	Status          string              `json:"status"`
	CreatedAt       string              `json:"created_at"`
	Content         string              `json:"content"`
	Thinking        string              `json:"thinking"`
	Error           string              `json:"error"`
	ToolCalls       []*agyShareToolCall `json:"tool_calls"`
	TruncatedFields []string            `json:"truncated_fields"`
	Media           json.RawMessage     `json:"media"`
}

func isAgyStepType(typ string) bool {
	switch typ {
	case "USER_INPUT", "PLANNER_RESPONSE", "GENERIC", "SYSTEM_MESSAGE", "CORTEX_STEP_TYPE_SYSTEM_MESSAGE", "CHECKPOINT", "ERROR_MESSAGE":
		return true
	default:
		return false
	}
}

func isAgyShareLine(line []byte) bool {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	var head struct {
		Type string `json:"type"`
	}
	return json.Unmarshal(trimmed, &head) == nil && isAgyStepType(head.Type)
}

// CaptureAgyShareProjectionInRoot captures an Antigravity transcript_full.jsonl
// confined inside its verified brain/<uuid> os.Root. Symlinks and non-regular
// files fail closed as source_unsupported; missing full exports fail closed as
// source_incomplete without falling back to the clipped transcript.jsonl export.
func CaptureAgyShareProjectionInRoot(ctx context.Context, root *os.Root, rel, sourcePath, incarnation string, previous *devicewire.ShareFrontier) (devicewire.ShareProjection, error) {
	deny := func(reason string) (devicewire.ShareProjection, error) {
		return devicewire.ShareProjection{Reason: reason, Messages: []devicewire.ShareProjectionMessage{}}, nil
	}
	if root == nil {
		return deny("source_incomplete")
	}
	lstat, err := root.Lstat(rel)
	if err != nil {
		return deny("source_incomplete")
	}
	if !lstat.Mode().IsRegular() {
		return deny("source_unsupported")
	}
	f, err := root.Open(rel)
	if err != nil {
		return deny("source_incomplete")
	}
	defer f.Close()
	fstat, err := f.Stat()
	if err != nil || !fstat.Mode().IsRegular() {
		return deny("source_unsupported")
	}
	if !os.SameFile(lstat, fstat) {
		return deny("source_changed")
	}
	if fstat.Size() > ShareSourceLimit {
		return deny("source_limit")
	}
	stID, err := statOpenedTranscript(f)
	if err != nil {
		return deny("source_incomplete")
	}
	n := fstat.Size()
	data := make([]byte, int(n))
	if _, err = io.ReadFull(f, data); err != nil {
		return deny("source_incomplete")
	}
	if err = ctx.Err(); err != nil {
		return devicewire.ShareProjection{}, err
	}
	again, err := root.Open(rel)
	if err != nil {
		return deny("source_incomplete")
	}
	defer again.Close()
	st2, err := again.Stat()
	if err != nil || !os.SameFile(fstat, st2) || st2.Size() < n {
		return deny("source_changed")
	}
	h := sha256.New()
	if _, err = io.CopyN(h, again, n); err != nil || hex.EncodeToString(h.Sum(nil)) != shareDigest(data) {
		return deny("source_changed")
	}
	source := shareDigest([]byte(fmt.Sprintf("%s\x00%d", sourcePath, inode(stID))))
	return ProjectAgyShareBytes(ctx, data, source, incarnation, previous)
}

type agyShareRecord struct {
	step        agyShareStep
	index       int
	offset      int64
	digest      string
	firstDigest string
	branch      string
	timestamp   time.Time
}

func normalizeAgyShareStatus(status string) string {
	return strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(status)), "CORTEX_STEP_STATUS_")
}

func isAgyShareStepRunning(status string) bool {
	switch normalizeAgyShareStatus(status) {
	case "RUNNING", "PENDING", "IN_PROGRESS", "QUEUED":
		return true
	default:
		return false
	}
}

func isAgyLateParallelGeneric(steps []agyShareRecord, floor int, rec agyShareRecord) bool {
	if rec.step.Type != "GENERIC" || floor < 0 || steps[floor].index == rec.index {
		return false
	}
	// Only permit out-of-order late arrival for a missing parallel tool slot of
	// the active, unclosed PLANNER_RESPONSE at the tail of the log.
	plannerPos := floor
	for plannerPos >= 0 && steps[plannerPos].step.Type == "GENERIC" {
		plannerPos--
	}
	if plannerPos < 0 {
		return false
	}
	planner := steps[plannerPos]
	if planner.step.Type != "PLANNER_RESPONSE" || len(planner.step.ToolCalls) == 0 {
		return false
	}
	if rec.index <= planner.index || rec.index > planner.index+len(planner.step.ToolCalls) {
		return false
	}
	for _, after := range steps[plannerPos+1:] {
		if after.step.Type != "GENERIC" {
			return false
		}
	}
	return true
}

func cleanAgyShareToolOutput(content string) string {
	stripped := StripToolResultTimestampHeaders(content)
	if stripped != content {
		return stripped
	}
	if strings.HasPrefix(content, "Created At:") {
		if _, output, ok := strings.Cut(content, "\nOutput:\n"); ok {
			return output
		}
		if _, output, ok := strings.Cut(content, "\r\nOutput:\r\n"); ok {
			return output
		}
	}
	return content
}

// ProjectAgyShareBytes projects an untruncated Antigravity transcript_full.jsonl
// byte snapshot (shared by agy CLI and Antigravity Desktop). Genuinely automated
// inputs (SYSTEM steps, task notifications, supervision rounds, heartbeats,
// approval/action cards, compaction summaries) stay omitted, Persona model-context
// blocks are stripped, credentials are redacted, and remaining user inputs
// (including relayed/delegated requester messages) are published as ordinary
// user messages.
func ProjectAgyShareBytes(ctx context.Context, data []byte, source, incarnation string, previous *devicewire.ShareFrontier) (devicewire.ShareProjection, error) {
	out := devicewire.ShareProjection{Messages: []devicewire.ShareProjectionMessage{}, Omissions: []string{}}
	deny := func(reason string) (devicewire.ShareProjection, error) {
		out.Reason = reason
		out.Messages = []devicewire.ShareProjectionMessage{}
		return out, nil
	}
	if len(data) > ShareSourceLimit {
		return deny("source_limit")
	}
	boundary := bytes.LastIndexByte(data, '\n') + 1
	frontier := devicewire.ShareFrontier{
		Incarnation: incarnation,
		Adapter:     agyShareAdapter,
		Source:      source,
		Boundary:    int64(boundary),
		EOF:         int64(len(data)),
		PrefixHash:  shareDigest(data[:boundary]),
		PartialHash: shareDigest(data[boundary:]),
		FirstSeen:   map[string]int64{},
	}
	if previous != nil {
		p := previous
		if p.Incarnation != incarnation || p.Adapter != agyShareAdapter || p.Source != source ||
			p.Boundary < 0 || p.EOF < p.Boundary || p.EOF > int64(len(data)) || p.Boundary > int64(boundary) {
			return deny("source_changed")
		}
		if shareDigest(data[:p.Boundary]) != p.PrefixHash || shareDigest(data[p.Boundary:p.EOF]) != p.PartialHash {
			return deny("source_changed")
		}
		for id, offset := range p.FirstSeen {
			frontier.FirstSeen[id] = offset
		}
	}

	var steps []agyShareRecord
	branch := ""
	lines := 0
	for start := 0; start < boundary; {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		end := start + bytes.IndexByte(data[start:boundary], '\n') + 1
		raw := bytes.TrimSpace(data[start:end])
		offset := int64(start)
		start = end
		if len(raw) == 0 {
			continue
		}
		lines++
		if lines > 100000 {
			return deny("source_limit")
		}
		var step agyShareStep
		if json.Unmarshal(raw, &step) != nil {
			return deny("source_incomplete")
		}
		if len(step.TruncatedFields) > 0 {
			return deny("source_incomplete")
		}
		if !isAgyStepType(step.Type) {
			return deny("source_unsupported")
		}
		if step.StepIndex == nil || *step.StepIndex < 0 {
			return deny("source_incomplete")
		}
		var ts time.Time
		if step.CreatedAt != "" {
			if parsed, err := time.Parse(time.RFC3339Nano, step.CreatedAt); err == nil {
				ts = parsed.UTC()
			}
		}
		digest := shareDigest(raw)
		rec := agyShareRecord{
			step:        step,
			index:       *step.StepIndex,
			offset:      offset,
			digest:      digest,
			firstDigest: digest,
			branch:      branch,
			timestamp:   ts,
		}
		if len(steps) == 0 || rec.index > steps[len(steps)-1].index {
			steps = append(steps, rec)
			continue
		}
		floor := len(steps) - 1
		for floor >= 0 && steps[floor].index > rec.index {
			floor--
		}
		if floor >= 0 && steps[floor].index == rec.index && steps[floor].digest == rec.digest {
			continue
		}
		// Antigravity appends in-place status updates (same step_index, type, and
		// created_at) when a RUNNING/PENDING/IN_PROGRESS/QUEUED step advances or
		// completes. Preserve the initial record's offset, branch, and firstDigest
		// so turn identity and FirstSeen stay stable without triggering branch_changed.
		if floor >= 0 && steps[floor].index == rec.index && isAgyShareStepRunning(steps[floor].step.Status) &&
			rec.step.Type == steps[floor].step.Type && rec.step.CreatedAt == steps[floor].step.CreatedAt {
			prev := steps[floor]
			rec.offset = prev.offset
			rec.firstDigest = prev.firstDigest
			rec.branch = prev.branch
			if rec.timestamp.IsZero() {
				rec.timestamp = prev.timestamp
			}
			steps[floor] = rec
			continue
		}
		if isAgyLateParallelGeneric(steps, floor, rec) {
			steps = slices.Insert(steps, floor+1, rec)
			continue
		}
		// Any earlier or differing step_index outside an active parallel tool batch
		// is a rewind/branch transition; drop the abandoned tail and advance branch.
		branch = shareDigest([]byte(branch + "\n" + string(raw)))
		for len(steps) > 0 && steps[len(steps)-1].index >= rec.index {
			steps = steps[:len(steps)-1]
		}
		rec.branch = branch
		steps = append(steps, rec)
	}

	frontier.Branch = shareDigest([]byte("agy-branch:" + branch))
	if previous != nil && previous.Branch != frontier.Branch {
		return deny("branch_changed")
	}

	omit := func(reason string) {
		out.Omitted++
		if out.OmissionCounts == nil {
			out.OmissionCounts = map[string]int{}
		}
		out.OmissionCounts[reason]++
		if !slices.Contains(out.Omissions, reason) {
			out.Omissions = append(out.Omissions, reason)
		}
	}

	type turn struct {
		id          string
		first       int64
		timestamp   time.Time
		texts       []string
		execution   []devicewire.ShareExecution
		omittedExec map[int]bool
		plannerIdx  int
		toolSlots   []int
		seenSlots   map[int]bool
	}
	var current *turn

	openTurn := func(rec agyShareRecord) bool {
		id := rec.branch + ":" + strconv.Itoa(rec.index) + ":" + rec.firstDigest
		current = &turn{
			id:         id,
			first:      rec.offset,
			timestamp:  rec.timestamp,
			plannerIdx: -1,
		}
		identity := shareDigest([]byte("turn:" + id))
		if old, ok := frontier.FirstSeen[identity]; ok {
			current.first = old
		} else {
			frontier.FirstSeen[identity] = current.first
		}
		return len(frontier.FirstSeen) <= ShareLogicalLimit
	}

	addUser := func(rec agyShareRecord, text string) bool {
		identity := shareDigest([]byte("user:" + rec.branch + ":" + strconv.Itoa(rec.index) + ":" + rec.firstDigest))
		first := rec.offset
		if old, ok := frontier.FirstSeen[identity]; ok {
			first = old
		} else {
			frontier.FirstSeen[identity] = first
		}
		if len(frontier.FirstSeen) > ShareLogicalLimit {
			return false
		}
		out.Messages = append(out.Messages, devicewire.ShareProjectionMessage{
			Identity:  identity,
			FirstSeen: first,
			Timestamp: rec.timestamp,
			Message: devicewire.PublicShareMessage{
				Role: devicewire.PublicShareRoleUser,
				Text: text,
			},
		})
		return len(out.Messages) <= ShareLogicalLimit
	}

	finish := func(interrupted bool) bool {
		if current == nil {
			return true
		}
		defer func() { current = nil }()
		if len(current.texts) == 0 {
			if interrupted {
				omit("unfinished_turn")
			} else {
				omit("component_incomplete")
			}
			return true
		}
		segments, err := sanitizeShareSegments(current.texts)
		if err != nil {
			omit("component_limit")
			return true
		}
		final := segments[len(segments)-1]
		var exec []devicewire.ShareExecution
		for i, item := range current.execution {
			if current.omittedExec[i] {
				continue
			}
			exec = append(exec, item)
		}
		for _, clean := range segments[:len(segments)-1] {
			exec = append(exec, devicewire.ShareExecution{
				Kind: devicewire.ShareExecutionKindText,
				Text: ShareDisplayText(clean),
			})
		}
		identity := shareDigest([]byte("turn:" + current.id))
		first := current.first
		if old, ok := frontier.FirstSeen[identity]; ok {
			first = old
		} else {
			frontier.FirstSeen[identity] = first
		}
		if len(frontier.FirstSeen) > ShareLogicalLimit {
			return false
		}
		out.Messages = append(out.Messages, devicewire.ShareProjectionMessage{
			Identity:  identity,
			FirstSeen: first,
			Timestamp: current.timestamp,
			Message: devicewire.PublicShareMessage{
				Role:      devicewire.PublicShareRoleAssistant,
				Text:      ShareDisplayText(final),
				Execution: exec,
			},
		})
		return len(out.Messages) <= ShareLogicalLimit
	}

	for _, rec := range steps {
		step := rec.step
		switch step.Type {
		case "USER_INPUT":
			if current != nil {
				if !finish(true) {
					return deny("source_limit")
				}
			}
			src := strings.ToUpper(strings.TrimSpace(step.Source))
			if src == "SYSTEM" {
				omit("unattended_turn")
				continue
			}
			res := classifyAndCleanShareUserInput(step.Content, true)
			switch res.outcome {
			case shareUserInputOmit:
				omit(res.reason)
			case shareUserInputInclude:
				for _, r := range res.omissions {
					omit(r)
				}
				if !addUser(rec, res.text) {
					return deny("source_limit")
				}
			}
		case "PLANNER_RESPONSE":
			status := normalizeAgyShareStatus(step.Status)
			if (status == "DONE" || status == "FINISHED") && strings.TrimSpace(step.Error) != "" {
				status = "ERROR"
			}
			switch status {
			case "DONE", "FINISHED":
				if current == nil {
					if !openTurn(rec) {
						return deny("source_limit")
					}
				} else if current.timestamp.IsZero() && !rec.timestamp.IsZero() {
					current.timestamp = rec.timestamp
				}
				if strings.TrimSpace(step.Content) != "" {
					current.texts = append(current.texts, step.Content)
				}
				current.plannerIdx = -1
				current.toolSlots = nil
				current.seenSlots = nil
				if len(step.ToolCalls) > 0 {
					current.plannerIdx = rec.index
					current.toolSlots = make([]int, len(step.ToolCalls))
					current.seenSlots = make(map[int]bool, len(step.ToolCalls))
					for k, tc := range step.ToolCalls {
						rawName := ""
						if tc != nil {
							rawName = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(tc.Name), "default_api:"))
						}
						if rawName == "" {
							omit("component_incomplete")
							current.toolSlots[k] = -1
							continue
						}
						name, err := SanitizeShareText(rawName)
						if err != nil {
							omit("component_limit")
							current.toolSlots[k] = -1
							continue
						}
						rawArgs := bytes.TrimSpace(tc.Args)
						if len(rawArgs) == 0 {
							rawArgs = json.RawMessage("{}")
						}
						args, err := SanitizeShareArguments(rawArgs)
						if err != nil {
							omit(shareArgSanitizeOmission(err))
							current.toolSlots[k] = -1
							continue
						}
						toolID := devicewire.ShareToolID(shareDigest([]byte(fmt.Sprintf("%s:%d:%d", current.id, rec.index, k))))
						current.toolSlots[k] = len(current.execution)
						current.execution = append(current.execution, devicewire.ShareExecution{
							Kind:      devicewire.ShareExecutionKindTool,
							ToolID:    toolID,
							Name:      ShareDisplayText(name),
							Arguments: ShareDisplayText(args),
							Results:   []devicewire.ShareResult{},
						})
					}
				} else {
					// PLANNER_RESPONSE(DONE/FINISHED) with no tool_calls is the turn-end marker.
					if !finish(false) {
						return deny("source_limit")
					}
				}
			case "RUNNING", "PENDING", "IN_PROGRESS", "QUEUED":
				if current == nil {
					if !openTurn(rec) {
						return deny("source_limit")
					}
				}
			case "CANCELED", "CANCELLED", "INTERRUPTED":
				if strings.TrimSpace(step.Error) == "" && strings.TrimSpace(step.Content) != "" {
					if current == nil {
						if !openTurn(rec) {
							return deny("source_limit")
						}
					} else if current.timestamp.IsZero() && !rec.timestamp.IsZero() {
						current.timestamp = rec.timestamp
					}
					current.texts = append(current.texts, step.Content)
				}
				if current != nil {
					if !finish(true) {
						return deny("source_limit")
					}
				} else {
					omit("unfinished_turn")
				}
			case "ERROR", "FAILED":
				if current != nil {
					if !finish(true) {
						return deny("source_limit")
					}
				} else {
					omit("unfinished_turn")
				}
			default:
				if current != nil {
					if !finish(true) {
						return deny("source_limit")
					}
				} else {
					omit("unfinished_turn")
				}
			}
		case "GENERIC":
			if current == nil || current.plannerIdx < 0 {
				omit("unassociated_execution")
				continue
			}
			slot := rec.index - current.plannerIdx - 1
			if slot < 0 || slot >= len(current.toolSlots) || current.seenSlots[slot] {
				omit("unassociated_execution")
				continue
			}
			current.seenSlots[slot] = true
			execIdx := current.toolSlots[slot]
			if execIdx < 0 {
				continue
			}
			rawOut := cleanAgyShareToolOutput(step.Content)
			if step.Error == "" && IsAntigravityExternalOutputNotice(strings.TrimLeft(rawOut, "\r\n \t")) {
				// Spilled output lives in an external side file (.system_generated/steps/<n>/output.txt)
				// outside the prefix-hashed JSONL. Never read the side file or expose the clipped notice.
				if current.omittedExec == nil {
					current.omittedExec = map[int]bool{}
				}
				current.omittedExec[execIdx] = true
				omit("component_incomplete")
				continue
			}
			if step.Error != "" {
				rawOut = step.Error
			}
			clean, err := SanitizeShareText(rawOut)
			if err != nil {
				if current.omittedExec == nil {
					current.omittedExec = map[int]bool{}
				}
				current.omittedExec[execIdx] = true
				omit("component_limit")
				continue
			}
			current.execution[execIdx].Results = append(current.execution[execIdx].Results, devicewire.ShareResult{
				Text: ShareDisplayText(clean),
			})
		case "SYSTEM_MESSAGE", "CORTEX_STEP_TYPE_SYSTEM_MESSAGE", "CHECKPOINT":
			// Internal notifications, background wakes and compaction checkpoints are
			// structurally excluded. When no turn is open, a subsequent PLANNER_RESPONSE
			// opens a separate assistant turn rather than merging into the prior turn.
		case "ERROR_MESSAGE":
			if current != nil {
				if !finish(true) {
					return deny("source_limit")
				}
			}
		}
	}

	if current != nil {
		omit("unfinished_turn")
	}
	if len(frontier.FirstSeen) > ShareLogicalLimit {
		return deny("source_limit")
	}
	out.Complete = true
	out.Frontier = frontier
	return out, nil
}
