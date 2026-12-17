// Package agysubagent extracts Antigravity subagent lifecycles and parent-child
// authorization sets from parsed Antigravity transcripts.
//
//persona:layer library
package agysubagent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	staleRunningAfter = 20 * time.Minute
	endedRetainFor    = 24 * time.Hour
	lastTextMaxRunes  = 160
)

var (
	uuidExactRe        = lazyre.New(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	embeddedUUIDRe     = lazyre.New(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	subagentIdleRe     = lazyre.New(`(?i)\bSubagent ([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}) has gone idle\b`)
	msgBlockStartRe    = lazyre.New(`(?i)\[Message\]\s+(?:timestamp=[^\s]+\s+)?sender=`)
	subagentMsgRe      = lazyre.New(`(?is)^\[Message\]\s+(?:timestamp=([^\s]+)\s+)?sender=([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\s+(?:priority=[^\s]+\s+)?content=(.*)`)
	serverRestartRe    = lazyre.New(`(?i)All your subagents and background tasks have been stopped due to server restart\b`)
	emptySubagentList  = lazyre.New(`^You have 0 active subagent\(s\):(?:\s*\[\])?$`)
	subagentListHeader = lazyre.New(`(?i)^You have [1-9][0-9]* active subagent\(s\):\s*`)
	bareArrayStartRe   = lazyre.New(`^\[\s*\{`)
	truncatedPreviewRe = lazyre.New(`(?i)^The tool's output was truncated[^\r\n]*(?:(?:\r?\n)+(?:Here is a preview[^\r\n]*:(?:\r?\n)+)?)?`)
	doneErrorPrefixRe  = lazyre.New(`(?i)^(?:error:|failed to\b)`)
	sentMessageRe      = lazyre.New(`(?i)^Message sent to (?:"([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})"|([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}))\.?$`)
	sentChildrenRe     = lazyre.New(`(?is)^Message sent to [1-9][0-9]*(?: of [1-9][0-9]*)? subagents?:\s*([^.\r\n]+)(?:\.(?:\s+Failed to deliver to [\s\S]*)?)?$`)
	convIDFieldRe      = lazyre.New(`(?i)"conversationId"\s*:\s*"([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})"`)
)

// ToolCall is the minimal tool call projection needed from an agyStep.
type ToolCall struct {
	name string
	args json.RawMessage
}

// NewToolCall constructs a ToolCall projection.
func NewToolCall(name string, args json.RawMessage) *ToolCall {
	return &ToolCall{name: name, args: args}
}

// Step is the minimal parsed step projection needed from an agyStep.
type Step struct {
	seq              int
	index            *int
	typ              string
	status           string
	createdAt        string
	updatedAt        string
	content          string
	errText          string
	key              string
	truncatedContent bool
	toolCalls        []*ToolCall
}

// NewStep constructs a Step projection.
func NewStep(seq int, index *int, typ, status, createdAt, updatedAt, content, errText, key string, truncatedContent bool, calls []*ToolCall) Step {
	return Step{
		seq: seq, index: index, typ: typ, status: status, createdAt: createdAt, updatedAt: updatedAt,
		content: content, errText: errText, key: key, truncatedContent: truncatedContent, toolCalls: calls,
	}
}

// Result holds the parent-child authorization set and projected Session.Subagents entries.
type Result struct {
	hasInvoke bool
	children  map[string]bool
	subagents []proto.Subagent
}

// HasInvoke reports whether the transcript referenced any subagent tool.
func (r Result) HasInvoke() bool { return r.hasInvoke }

// Children returns the authorized child subagent UUID set.
func (r Result) Children() map[string]bool { return r.children }

// Subagents returns the projected Session.Subagents entries.
func (r Result) Subagents() []proto.Subagent { return r.subagents }

// ExternalReader reads truncated step output.txt files inside an opened AGY brain root.
func ExternalReader(root *os.Root) func(int) string {
	if root == nil {
		return nil
	}
	return func(stepIdx int) string {
		p := filepath.Join(".system_generated", "steps", itoa(stepIdx), "output.txt")
		info, err := root.Stat(p)
		if err != nil || !info.Mode().IsRegular() {
			return ""
		}
		b, err := root.ReadFile(p)
		if err != nil {
			return ""
		}
		return string(b)
	}
}

// SplitID parses "<parent>@<subagent-uuid>" without requiring parent to be a bare UUID.
func SplitID(id string) (parent, subUUID string, ok bool) {
	parent, sub, found := strings.Cut(id, "@")
	if !found || parent == "" || !uuidExactRe.MatchString(sub) {
		return "", "", false
	}
	return parent, strings.ToLower(sub), true
}

type pendingCall struct {
	name              string
	role              string
	typeName          string
	toolUseID         string
	action            string
	targetIDs         []string
	sendRecipient     string
	sendChildren      bool
	sendPrevRunning   bool
	sendPrevUpdated   time.Time
	sendExistedChild  bool
	sendExistedRecord bool
	sendOK            bool
	deliveredIDs      []string
	calledAt          time.Time
	used              bool
}

type subRecord struct {
	sub       proto.Subagent
	lastOrder int
}

// Extract scans steps for invoke_subagent, send_message, manage_subagents, and subagent
// idle notices, returning both the authorized child UUID set and projected Subagents.
func Extract(parent string, steps []Step, readExternal func(stepSeq int) string, now time.Time) Result {
	var res Result
	var records map[string]*subRecord
	var ordered []*subRecord

	addChild := func(raw string) (string, bool) {
		id := strings.ToLower(strings.TrimSpace(raw))
		if !uuidExactRe.MatchString(id) || strings.EqualFold(id, parent) {
			return "", false
		}
		id = strings.Clone(id)
		if res.children == nil {
			res.children = make(map[string]bool)
		}
		res.children[id] = true
		return id, true
	}

	ensureRecord := func(id string, at time.Time, order int) *subRecord {
		if records == nil {
			records = make(map[string]*subRecord)
		}
		rec := records[id]
		if rec == nil {
			rec = &subRecord{
				sub: proto.Subagent{
					ID:         id,
					Background: true,
					StartedAt:  at,
					UpdatedAt:  at,
				},
				lastOrder: order,
			}
			records[id] = rec
			ordered = append(ordered, rec)
		} else {
			if rec.sub.StartedAt.IsZero() && !at.IsZero() {
				rec.sub.StartedAt = at
			}
			if !at.IsZero() && (rec.sub.UpdatedAt.IsZero() || at.After(rec.sub.UpdatedAt)) {
				rec.sub.UpdatedAt = at
			}
			if order > rec.lastOrder {
				rec.lastOrder = order
			}
		}
		return rec
	}

	var slots []pendingCall
	var plannerNum int
	var plannerHasIndex bool
	var sawOther bool

	stepNum := func(s Step) (int, bool) {
		if s.index != nil && *s.index >= 0 {
			return *s.index, true
		}
		return s.seq - 1, false
	}

	for stepIdx, step := range steps {
		stepAt := parseStepTime(step.createdAt, step.updatedAt)
		switch step.typ {
		case "PLANNER_RESPONSE":
			slots = slots[:0]
			plannerNum = 0
			plannerHasIndex = false
			sawOther = false
			if strings.TrimSpace(step.errText) != "" || isFailedStepStatus(step.status) {
				continue
			}
			if len(step.toolCalls) > 0 {
				slots = make([]pendingCall, len(step.toolCalls))
				plannerNum, plannerHasIndex = stepNum(step)
			}
			for k, tc := range step.toolCalls {
				if tc == nil {
					continue
				}
				name := stripDefaultAPI(tc.name)
				pc := pendingCall{name: name, calledAt: stepAt}
				if step.key != "" {
					pc.toolUseID = "call_" + step.key + "_" + itoa(k)
				}
				switch name {
				case "invoke_subagent":
					res.hasInvoke = true
					args := decodeArgs(tc.args)
					pc.typeName = toolString(args["TypeName"])
					pc.role = firstNonEmpty(toolString(args["Role"]), toolString(args["toolSummary"]), pc.typeName)
				case "send_message":
					args := decodeArgs(tc.args)
					if recipient := firstNonEmpty(toolString(args["Recipient"]), toolString(args["recipient"])); recipient != "" {
						res.hasInvoke = true
						if strings.EqualFold(recipient, "@children") {
							pc.sendChildren = true
						} else if norm := strings.ToLower(strings.TrimSpace(recipient)); uuidExactRe.MatchString(norm) && !strings.EqualFold(norm, parent) {
							existedChild := res.children[norm]
							existedRecord := records[norm] != nil
							prevRunning := false
							var prevUpdated time.Time
							inherited := false
							for j := range k {
								if slots[j].sendRecipient == norm {
									existedChild = slots[j].sendExistedChild
									existedRecord = slots[j].sendExistedRecord
									prevRunning = slots[j].sendPrevRunning
									prevUpdated = slots[j].sendPrevUpdated
									inherited = true
									break
								}
							}
							if !inherited {
								if prevRec := records[norm]; prevRec != nil {
									prevRunning = prevRec.sub.Running
									prevUpdated = prevRec.sub.UpdatedAt
								}
							}
							id, _ := addChild(norm)
							pc.sendRecipient = id
							pc.sendPrevRunning = prevRunning
							pc.sendPrevUpdated = prevUpdated
							pc.sendExistedChild = existedChild
							pc.sendExistedRecord = existedRecord
							rec := ensureRecord(id, stepAt, stepIdx)
							rec.sub.Running = true
						}
					}
				case "manage_subagents":
					args := decodeArgs(tc.args)
					pc.action = strings.ToLower(strings.TrimSpace(toolString(args["Action"])))
					if cids := toolStringSlice(args["ConversationIds"]); len(cids) > 0 {
						res.hasInvoke = true
						for _, cid := range cids {
							if id, ok := addChild(cid); ok {
								pc.targetIDs = append(pc.targetIDs, id)
								markConfirmedChild(slots[:k], id, false)
							}
						}
					}
				}
				slots[k] = pc
			}
		case "USER_INPUT", "ERROR_MESSAGE":
			slots = slots[:0]
			plannerNum = 0
			plannerHasIndex = false
			sawOther = false
		case "SYSTEM_MESSAGE", "CORTEX_STEP_TYPE_SYSTEM_MESSAGE":
			sawOther = true
			lower := strings.ToLower(step.content)
			var idleMatches, msgStarts [][]int
			if strings.Contains(lower, "has gone idle") {
				idleMatches = subagentIdleRe.FindAllStringSubmatchIndex(step.content, -1)
			}
			if strings.Contains(lower, "[message]") && strings.Contains(lower, "sender=") {
				msgStarts = msgBlockStartRe.FindAllStringIndex(step.content, -1)
			}
			for _, m := range idleMatches {
				rawID := step.content[m[2]:m[3]]
				if id, ok := addChild(rawID); ok {
					markConfirmedChild(slots, id, true)
					rec := ensureRecord(id, stepAt, stepIdx)
					rec.sub.Running = false
					end := nextNoticeBound(m[1], len(step.content), idleMatches, msgStarts)
					tail := strings.TrimPrefix(step.content[m[1]:end], ".")
					if preview := extractIdlePreview(tail); preview != "" {
						rec.sub.LastText = preview
					}
				}
			}
			for _, b := range msgStarts {
				end := nextNoticeBound(b[0]+1, len(step.content), msgStarts, idleMatches)
				if m := subagentMsgRe.FindStringSubmatch(step.content[b[0]:end]); m != nil {
					id := strings.ToLower(m[2])
					if rec := records[id]; rec != nil {
						msgAt := stepAt
						if parsed := parseStepTime(m[1], ""); !parsed.IsZero() && (msgAt.IsZero() || parsed.After(msgAt)) {
							msgAt = parsed
						}
						ensureRecord(id, msgAt, stepIdx)
						rec.sub.Running = false
						if preview := extractIdlePreview(m[3]); preview != "" {
							rec.sub.LastText = preview
						}
					}
				}
			}
			if strings.Contains(lower, "server restart") && serverRestartRe.MatchString(step.content) {
				for _, rec := range ordered {
					if rec.sub.Running {
						rec.sub.Running = false
						if !stepAt.IsZero() && stepAt.After(rec.sub.UpdatedAt) {
							rec.sub.UpdatedAt = stepAt
						}
					}
				}
			}
		case "GENERIC":
			curNum, curHasIndex := stepNum(step)
			slotIdx := pairSlot(slots, curNum, plannerNum, plannerHasIndex, curHasIndex, sawOther)
			if slotIdx < 0 {
				continue
			}
			pc := &slots[slotIdx]
			pc.used = true
			failed := step.errText != "" || isFailedStepStatus(step.status)
			switch pc.name {
			case "invoke_subagent":
				text := step.content
				if readExternal != nil && step.errText == "" && (step.truncatedContent || strings.Contains(text, "The tool's output was truncated")) {
					if extra := readExternal(curNum); extra != "" {
						text = text + "\n" + extra
					}
				}
				for _, match := range embeddedUUIDRe.FindAllString(text, -1) {
					id, ok := addChild(match)
					if !ok {
						continue
					}
					markConfirmedChild(slots, id, true)
					started := pc.calledAt
					if started.IsZero() {
						started = stepAt
					}
					rec := ensureRecord(id, started, stepIdx)
					if !stepAt.IsZero() && stepAt.After(rec.sub.UpdatedAt) {
						rec.sub.UpdatedAt = stepAt
					}
					if rec.sub.Description == "" && pc.role != "" {
						rec.sub.Description = strings.Clone(pc.role)
					}
					if rec.sub.Type == "" && pc.typeName != "" {
						rec.sub.Type = strings.Clone(pc.typeName)
					}
					if rec.sub.ToolUseID == "" && pc.toolUseID != "" {
						rec.sub.ToolUseID = strings.Clone(pc.toolUseID)
					}
					rec.sub.Running = !failed
				}
			case "send_message":
				if pc.sendChildren {
					if failed || isLiveStepStatus(step.status) {
						continue
					}
					out, complete := resolveGenericOutput(step, curNum, readExternal)
					if !complete {
						continue
					}
					m := sentChildrenRe.FindStringSubmatch(out)
					if m == nil {
						continue
					}
					for _, rawID := range embeddedUUIDRe.FindAllString(m[1], -1) {
						if id, ok := addChild(rawID); ok {
							markConfirmedChild(slots, id, true)
							rec := ensureRecord(id, stepAt, stepIdx)
							rec.sub.Running = true
							pc.deliveredIDs = append(pc.deliveredIDs, id)
						}
					}
					continue
				}
				if pc.sendRecipient == "" {
					continue
				}
				if isLiveStepStatus(step.status) && step.errText == "" {
					pc.sendOK = true
					continue
				}
				sendFailed := failed
				if !sendFailed {
					out, complete := resolveGenericOutput(step, curNum, readExternal)
					if !complete {
						sendFailed = true
					} else if out != "" {
						m := sentMessageRe.FindStringSubmatch(out)
						if m == nil || !strings.EqualFold(firstNonEmpty(m[1], m[2]), pc.sendRecipient) {
							sendFailed = true
						}
					}
				}
				if !sendFailed {
					pc.sendOK = true
					if rec := records[pc.sendRecipient]; rec != nil {
						rec.sub.Running = true
						if !stepAt.IsZero() && stepAt.After(rec.sub.UpdatedAt) {
							rec.sub.UpdatedAt = stepAt
						}
					}
					continue
				}
				if hasActiveSendSlot(slots, pc.sendRecipient) {
					continue
				}
				if pc.sendPrevRunning {
					if rec := records[pc.sendRecipient]; rec != nil && !pc.sendPrevUpdated.IsZero() && rec.sub.UpdatedAt.Equal(pc.calledAt) {
						rec.sub.UpdatedAt = pc.sendPrevUpdated
					}
					continue
				}
				if !pc.sendExistedRecord {
					if rec := records[pc.sendRecipient]; rec != nil {
						delete(records, pc.sendRecipient)
						ordered = slices.DeleteFunc(ordered, func(r *subRecord) bool { return r == rec })
					}
				} else if rec := records[pc.sendRecipient]; rec != nil {
					rec.sub.Running = false
					if !pc.sendPrevUpdated.IsZero() && rec.sub.UpdatedAt.Equal(pc.calledAt) {
						rec.sub.UpdatedAt = pc.sendPrevUpdated
					}
				}
				if !pc.sendExistedChild {
					delete(res.children, pc.sendRecipient)
				}
			case "manage_subagents":
				if failed || isLiveStepStatus(step.status) {
					continue
				}
				switch pc.action {
				case "kill_all":
					if out, _ := resolveGenericOutput(step, curNum, readExternal); doneErrorPrefixRe.MatchString(out) {
						continue
					}
					for _, rec := range ordered {
						rec.sub.Running = false
						if !stepAt.IsZero() && stepAt.After(rec.sub.UpdatedAt) {
							rec.sub.UpdatedAt = stepAt
						}
					}
				case "kill":
					if out, _ := resolveGenericOutput(step, curNum, readExternal); doneErrorPrefixRe.MatchString(out) {
						continue
					}
					for _, id := range pc.targetIDs {
						if rec := records[id]; rec != nil {
							rec.sub.Running = false
							if !stepAt.IsZero() && stepAt.After(rec.sub.UpdatedAt) {
								rec.sub.UpdatedAt = stepAt
							}
						}
					}
				case "list":
					out, complete := resolveGenericOutput(step, curNum, readExternal)
					if complete && emptySubagentList.MatchString(out) {
						for _, rec := range ordered {
							clearRunningUnlessActiveSend(slots, rec)
						}
						continue
					}
					items, fallbackIDs, parsedComplete := parseListedSubagents(out, complete)
					listed := make(map[string]bool, len(items))
					for _, item := range items {
						id, ok := addChild(item.ConversationID)
						if !ok {
							continue
						}
						res.hasInvoke = true
						listed[id] = true
						markConfirmedChild(slots, id, true)
						rec := ensureRecord(id, stepAt, stepIdx)
						if rec.sub.Description == "" {
							if role := strings.TrimSpace(item.Role); role != "" {
								rec.sub.Description = strings.Clone(role)
							}
						}
						if rec.sub.Type == "" {
							if typ := firstNonEmpty(item.TypeName, item.Type); typ != "" {
								rec.sub.Type = strings.Clone(typ)
							}
						}
						switch classifySubagentState(item.State, item.Status) {
						case 1:
							rec.sub.Running = true
							markRunningInPendingSends(slots, id)
						case -1:
							clearRunningUnlessActiveSend(slots, rec)
						}
					}
					if parsedComplete {
						for _, rec := range ordered {
							if !listed[rec.sub.ID] {
								clearRunningUnlessActiveSend(slots, rec)
							}
						}
					}
					for _, rawID := range fallbackIDs {
						if id, ok := addChild(rawID); ok {
							res.hasInvoke = true
							markConfirmedChild(slots, id, true)
							ensureRecord(id, stepAt, stepIdx)
						}
					}
				}
			}
		default:
			sawOther = true
		}
	}

	if len(ordered) == 0 {
		return res
	}
	res.subagents = make([]proto.Subagent, 0, len(ordered))
	for _, rec := range ordered {
		sub := rec.sub
		refTime := sub.UpdatedAt
		if refTime.IsZero() {
			refTime = sub.StartedAt
		}
		if sub.Running && !now.IsZero() && !refTime.IsZero() && now.Sub(refTime) > staleRunningAfter {
			sub.Running = false
		}
		if !sub.Running && !now.IsZero() && !refTime.IsZero() && now.Sub(refTime) > endedRetainFor {
			continue
		}
		res.subagents = append(res.subagents, sub)
	}
	sortSubagents(res.subagents)
	return res
}

// Apply returns a session-scoped copy of src with SessionID set to "<parentSessionID>@<id>",
// dynamically applying the 20m stale-running cutoff, 24h finished retention window, and parent stopped state.
func Apply(parentSessionID string, parentStopped bool, src []proto.Subagent, now time.Time) []proto.Subagent {
	if parentSessionID == "" || len(src) == 0 {
		return nil
	}
	out := make([]proto.Subagent, 0, len(src))
	for _, s := range src {
		s.SessionID = parentSessionID + "@" + s.ID
		refTime := s.UpdatedAt
		if refTime.IsZero() {
			refTime = s.StartedAt
		}
		if parentStopped || (s.Running && !now.IsZero() && !refTime.IsZero() && now.Sub(refTime) > staleRunningAfter) {
			s.Running = false
		}
		if !s.Running && !now.IsZero() && !refTime.IsZero() && now.Sub(refTime) > endedRetainFor {
			continue
		}
		out = append(out, s)
	}
	if len(out) == 0 {
		return nil
	}
	sortSubagents(out)
	return out
}

func sortSubagents(list []proto.Subagent) {
	slices.SortStableFunc(list, func(a, b proto.Subagent) int {
		if a.Running != b.Running {
			if a.Running {
				return -1
			}
			return 1
		}
		if cmp := b.StartedAt.Compare(a.StartedAt); cmp != 0 {
			return cmp
		}
		if cmp := b.UpdatedAt.Compare(a.UpdatedAt); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.ID, b.ID)
	})
}

func pairSlot(slots []pendingCall, seq, plannerSeq int, plannerHasIndex, stepHasIndex, sawOther bool) int {
	if len(slots) == 0 {
		return -1
	}
	idx := seq - plannerSeq - 1
	if !sawOther && plannerHasIndex && stepHasIndex && idx >= 0 && idx < len(slots) {
		if !slots[idx].used && slots[idx].name != "" {
			return idx
		}
		return -1
	}
	for i := range slots {
		if !slots[i].used && slots[i].name != "" {
			return i
		}
	}
	return -1
}

func stripDefaultAPI(name string) string {
	return strings.TrimPrefix(strings.TrimSpace(name), "default_api:")
}

func decodeArgs(raw json.RawMessage) map[string]json.RawMessage {
	var args map[string]json.RawMessage
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &args)
	}
	return args
}

func toolString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	var decoded string
	if strings.HasPrefix(value, `"`) && json.Unmarshal([]byte(value), &decoded) == nil {
		return decoded
	}
	return value
}

func toolStringSlice(raw json.RawMessage) []string {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var out []string
	if json.Unmarshal(raw, &out) == nil {
		return out
	}
	if decoded := toolString(raw); strings.HasPrefix(strings.TrimSpace(decoded), "[") {
		if json.Unmarshal([]byte(decoded), &out) == nil {
			return out
		}
	}
	return nil
}

func parseStepTime(created, updated string) time.Time {
	if ts, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(created)); err == nil && !ts.IsZero() {
		return ts.UTC()
	}
	if ts, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(updated)); err == nil && !ts.IsZero() {
		return ts.UTC()
	}
	return time.Time{}
}

func stripGenericHeader(content string) string {
	rest := strings.TrimLeft(content, " \t\r\n")
	if !strings.HasPrefix(rest, "Created At:") {
		return content
	}
	for {
		line, after, hasNL := strings.Cut(rest, "\n")
		trimmed := strings.TrimSuffix(line, "\r")
		if strings.HasPrefix(trimmed, "Created At:") || strings.HasPrefix(trimmed, "Completed At:") {
			if !hasNL {
				return ""
			}
			rest = after
			continue
		}
		if strings.TrimRight(trimmed, " \t") == "Output:" {
			if !hasNL {
				return ""
			}
			rest = after
		}
		return rest
	}
}

func resolveGenericOutput(step Step, curNum int, readExternal func(int) string) (out string, complete bool) {
	out = strings.TrimSpace(stripGenericHeader(step.content))
	truncated := step.truncatedContent || truncatedPreviewRe.MatchString(out)
	if truncated && readExternal != nil {
		if extra := readExternal(curNum); extra != "" {
			out = strings.TrimSpace(stripGenericHeader(extra))
			truncated = truncatedPreviewRe.MatchString(out)
		}
	}
	if loc := truncatedPreviewRe.FindStringIndex(out); loc != nil {
		truncated = true
		out = strings.TrimSpace(stripGenericHeader(strings.TrimSpace(out[loc[1]:])))
	}
	return out, !truncated
}

func normalizeStepStatus(status string) string {
	return strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(status)), "CORTEX_STEP_STATUS_")
}

func isLiveStepStatus(status string) bool {
	switch normalizeStepStatus(status) {
	case "RUNNING", "PENDING", "IN_PROGRESS", "QUEUED":
		return true
	}
	return false
}

func isFailedStepStatus(status string) bool {
	switch normalizeStepStatus(status) {
	case "ERROR", "FAILED", "CANCELED", "CANCELLED", "KILLED", "STOPPED":
		return true
	}
	return false
}

func hasActiveSendSlot(slots []pendingCall, id string) bool {
	for i := range slots {
		if slots[i].sendRecipient == id && (slots[i].sendOK || !slots[i].used) {
			return true
		}
		if slices.Contains(slots[i].deliveredIDs, id) {
			return true
		}
	}
	return false
}

func markConfirmedChild(slots []pendingCall, id string, withRecord bool) {
	for i := range slots {
		if slots[i].sendRecipient == id {
			slots[i].sendExistedChild = true
			if withRecord {
				slots[i].sendExistedRecord = true
			}
		}
	}
}

func markRunningInPendingSends(slots []pendingCall, id string) {
	for i := range slots {
		if slots[i].sendRecipient == id && !slots[i].used {
			slots[i].sendPrevRunning = true
			slots[i].sendPrevUpdated = time.Time{}
		}
	}
}

func classifySubagentState(values ...string) int {
	for _, raw := range values {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "running", "working", "in_progress", "pending", "queued":
			return 1
		case "waiting", "idle", "stopped", "killed", "done", "completed", "finished", "failed", "error", "canceled", "cancelled":
			return -1
		}
	}
	return 0
}

func clearRunningUnlessActiveSend(slots []pendingCall, rec *subRecord) {
	active := false
	for i := range slots {
		if slots[i].sendRecipient == rec.sub.ID {
			if !slots[i].used {
				slots[i].sendPrevRunning = false
				active = true
			} else if slots[i].sendOK {
				active = true
			}
		}
		if slices.Contains(slots[i].deliveredIDs, rec.sub.ID) {
			active = true
		}
	}
	if !active {
		rec.sub.Running = false
	}
}

type listedSubagent struct {
	ConversationID string `json:"conversationId"`
	State          string `json:"state"`
	Status         string `json:"status"`
	Role           string `json:"role"`
	TypeName       string `json:"typeName"`
	Type           string `json:"type"`
}

func parseListedSubagents(output string, complete bool) (items []listedSubagent, fallbackIDs []string, parsedComplete bool) {
	body := output
	hasHeader := false
	if loc := subagentListHeader.FindStringIndex(body); loc != nil {
		hasHeader = true
		body = strings.TrimSpace(body[loc[1]:])
	}
	if !hasHeader && !bareArrayStartRe.MatchString(body) {
		return nil, nil, false
	}
	if strings.HasPrefix(body, "[") {
		var parsed []listedSubagent
		if json.Unmarshal([]byte(body), &parsed) == nil {
			validCount := 0
			for _, item := range parsed {
				if uuidExactRe.MatchString(strings.TrimSpace(item.ConversationID)) {
					validCount++
				}
			}
			if validCount == 0 {
				return nil, nil, false
			}
			return parsed, nil, complete && validCount == len(parsed)
		}
	}
	for _, m := range convIDFieldRe.FindAllStringSubmatchIndex(body, -1) {
		bs := 0
		for i := m[0] - 1; i >= 0 && body[i] == '\\'; i-- {
			bs++
		}
		if bs%2 == 1 {
			continue
		}
		fallbackIDs = append(fallbackIDs, body[m[2]:m[3]])
	}
	return nil, fallbackIDs, false
}

func nextNoticeBound(after, total int, lists ...[][]int) int {
	end := total
	for _, list := range lists {
		for _, span := range list {
			if len(span) > 0 && span[0] >= after && span[0] < end {
				end = span[0]
				break
			}
		}
	}
	return end
}

func extractIdlePreview(tail string) string {
	const marker = "most recent response:"
	if idx := strings.Index(strings.ToLower(tail), marker); idx >= 0 {
		tail = tail[idx+len(marker):]
	}
	if cut, _, ok := strings.Cut(tail, "</SYSTEM_MESSAGE>"); ok {
		tail = cut
	}
	tail = strings.TrimSpace(tail)
	for line := range strings.SplitSeq(tail, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		runes := []rune(line)
		if len(runes) > lastTextMaxRunes {
			return strings.Clone(string(runes[:lastTextMaxRunes-1]) + "…")
		}
		return strings.Clone(line)
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
