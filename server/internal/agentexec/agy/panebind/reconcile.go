// Package agypanebind probes Antigravity transcripts and reconciles per-pane
// herdr and Persona hook reports so built-in subagents do not unbind or
// clobber their owning parent conversation.
//
//persona:layer library
package panebind

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

const (
	// TranscriptPath is the compact Antigravity transcript path inside a conversation brain directory.
	TranscriptPath = ".system_generated/logs/transcript.jsonl"
	// FullTranscriptPath is the fallback full Antigravity transcript path inside a conversation brain directory.
	FullTranscriptPath = ".system_generated/logs/transcript_full.jsonl"
)

var (
	uuidRe              = lazyre.New(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	agySubagentSenderRe = lazyre.New(`(?i)\bsender=([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\b`)
)

// RawReports is the uncontested per-pane pair of conversation IDs reported by herdr and Persona hooks.
type RawReports struct {
	herdr string
	hook  string
}

// NewRawReports constructs an immutable per-pane (herdr, hook) report pair.
func NewRawReports(herdr, hook string) RawReports {
	return RawReports{herdr: herdr, hook: hook}
}

// Herdr returns the herdr-reported conversation ID.
func (r RawReports) Herdr() string { return r.herdr }

// Hook returns the Persona-hook-reported conversation ID.
func (r RawReports) Hook() string { return r.hook }

// Single returns the sole conversation reported when only one reporter spoke or both agree.
func (r RawReports) Single() (string, bool) {
	if r.herdr == r.hook {
		return r.herdr, r.herdr != ""
	}
	if r.herdr == "" {
		return r.hook, true
	}
	if r.hook == "" {
		return r.herdr, true
	}
	return "", false
}

// Binding is a pane's last accepted non-subagent Antigravity conversation.
type Binding struct {
	conversation string
	verified     bool
	// verifiedFor caches the exact (herdr, hook) reporter pair that already resolved
	// definitively to this verified binding (e.g. herdr=subagent, hook=parent), avoiding
	// repeated disk probes while concurrent subagents run (#32816).
	verifiedFor RawReports
}

// NewBinding constructs a pane binding snapshot.
func NewBinding(conversation string, verified bool, verifiedFor RawReports) Binding {
	return Binding{conversation: conversation, verified: verified, verifiedFor: verifiedFor}
}

// Conversation returns the bound conversation ID.
func (b Binding) Conversation() string { return b.conversation }

// Verified reports whether the binding has been confirmed from a transcript on disk.
func (b Binding) Verified() bool { return b.verified }

// VerifiedFor returns the exact report pair cached as definitively resolved to this binding.
func (b Binding) VerifiedFor() RawReports { return b.verifiedFor }

// TranscriptKind classifies the opening step of an Antigravity transcript.
type TranscriptKind struct{ v uint8 }

var (
	TranscriptMissing    = TranscriptKind{0}
	TranscriptUnreadable = TranscriptKind{1}
	TranscriptEmpty      = TranscriptKind{2}
	TranscriptNormal     = TranscriptKind{3}
	TranscriptSubagent   = TranscriptKind{4}
)

// CandidateDecision classifies a newly reported conversation against a bound parent.
type CandidateDecision struct{ v uint8 }

var (
	CandidateSubagent   = CandidateDecision{0}
	CandidatePending    = CandidateDecision{1}
	CandidateNormal     = CandidateDecision{2}
	CandidateUnverified = CandidateDecision{3}
)

// HookProbe describes whether an incoming hook conversation (and the previous hook report) are built-in subagents.
type HookProbe struct {
	isSubagent     bool
	parent         string
	prevIsSubagent bool
}

// IsSubagent reports whether the incoming hook conversation is a built-in subagent.
func (p HookProbe) IsSubagent() bool { return p.isSubagent }

// Parent returns the resolved owning parent conversation ID, if known.
func (p HookProbe) Parent() string { return p.parent }

// PrevIsSubagent reports whether the previous hook conversation at probe time was itself a subagent.
func (p HookProbe) PrevIsSubagent() bool { return p.prevIsSubagent }

// HookAction chooses how a node should handle an incoming Antigravity hook report.
type HookAction struct{ v uint8 }

var (
	HookNormal     = HookAction{0}
	HookDrop       = HookAction{1}
	HookSeedParent = HookAction{2}
)

type resolvedReport struct {
	binding    Binding
	keepBound  bool
	clearedSub bool
	confirmed  bool
}

// Env supplies host lookups needed for disk probing without coupling this library to Node state.
type Env struct {
	rootFor         func(conversation string) string
	parentSubagents func(dir, parent string) (hasInvoke bool, children map[string]bool)
	openBrain       func(dir, id string) (*os.Root, error)
}

// NewEnv builds a probing environment from host callbacks.
func NewEnv(
	rootFor func(conversation string) string,
	parentSubagents func(dir, parent string) (hasInvoke bool, children map[string]bool),
	openBrain func(dir, id string) (*os.Root, error),
) Env {
	return Env{rootFor: rootFor, parentSubagents: parentSubagents, openBrain: openBrain}
}

func (e Env) dirFor(conversation, fallback string) string {
	if e.rootFor != nil {
		if dir := e.rootFor(conversation); dir != "" {
			return dir
		}
	}
	return fallback
}

func (e Env) parentInfo(dir, parent string) (bool, map[string]bool) {
	if e.parentSubagents == nil || dir == "" || parent == "" {
		return false, nil
	}
	return e.parentSubagents(dir, parent)
}

// IsSubagentHead reports whether a conversation's opening step indicates a built-in
// subagent conversation rather than a user-initiated or system-wake session.
func IsSubagentHead(stepType, stepSource string) bool {
	typ := strings.ToUpper(strings.TrimSpace(stepType))
	src := strings.ToUpper(strings.TrimSpace(stepSource))
	if typ == "SYSTEM_MESSAGE" || typ == "CORTEX_STEP_TYPE_SYSTEM_MESSAGE" {
		return true
	}
	// Do not classify source=="SYSTEM" alone (e.g. SYSTEM-sourced USER_INPUT wake/background
	// steps or ERROR_MESSAGE steps) as a subagent: only explicit non-user, non-system
	// USER_INPUT sources (such as SUBAGENT) qualify without a SYSTEM_MESSAGE header.
	if typ == "USER_INPUT" && src != "" && src != "USER_EXPLICIT" && src != "SYSTEM" {
		return true
	}
	return false
}

// ProbeTranscriptFile inspects the opening step of rel inside root and extracts any sender=<uuid> parent reference.
func ProbeTranscriptFile(root *os.Root, rel string) (TranscriptKind, string) {
	info, err := root.Stat(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return TranscriptMissing, ""
		}
		return TranscriptUnreadable, ""
	}
	if !info.Mode().IsRegular() {
		return TranscriptMissing, ""
	}
	f, err := root.Open(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return TranscriptMissing, ""
		}
		return TranscriptUnreadable, ""
	}
	defer f.Close()

	r := bufio.NewReader(f)
	for range 64 {
		line, err := r.ReadBytes('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				// Ignore any trailing line without a newline so in-progress writes wait for completion.
				return TranscriptEmpty, ""
			}
			return TranscriptUnreadable, ""
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var head struct {
			Type    string `json:"type"`
			Source  string `json:"source"`
			Content string `json:"content"`
		}
		if json.Unmarshal(line, &head) != nil {
			continue
		}
		if head.Type == "" && head.Source == "" {
			continue
		}
		if IsSubagentHead(head.Type, head.Source) {
			var sender string
			if m := agySubagentSenderRe.FindStringSubmatch(head.Content); len(m) == 2 {
				sender = strings.ToLower(m[1])
			}
			return TranscriptSubagent, sender
		}
		return TranscriptNormal, ""
	}
	return TranscriptEmpty, ""
}

// ProbeConversationWithSender probes a conversation's compact transcript (falling back to full) and returns its kind and sender.
func (e Env) ProbeConversationWithSender(dir, conversation string) (TranscriptKind, string) {
	if dir == "" || conversation == "" || !uuidRe.MatchString(conversation) || e.openBrain == nil {
		return TranscriptMissing, ""
	}
	root, err := e.openBrain(dir, conversation)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return TranscriptMissing, ""
		}
		return TranscriptUnreadable, ""
	}
	defer root.Close()

	kind, sender := ProbeTranscriptFile(root, TranscriptPath)
	if kind == TranscriptMissing || kind == TranscriptEmpty {
		if full, fullSender := ProbeTranscriptFile(root, FullTranscriptPath); full == TranscriptSubagent || full == TranscriptNormal {
			return full, fullSender
		}
	}
	return kind, sender
}

// ProbeConversation probes a conversation's opening step kind.
func (e Env) ProbeConversation(dir, conversation string) TranscriptKind {
	kind, _ := e.ProbeConversationWithSender(dir, conversation)
	return kind
}

// ResolveSubagentParent walks sender=<uuid> references in opening SYSTEM_MESSAGE
// steps up to 4 hops to recover the owning normal parent conversation.
func (e Env) ResolveSubagentParent(dir, subagent string) string {
	seen := map[string]bool{strings.ToLower(subagent): true}
	cur := subagent
	for range 4 {
		kind, sender := e.ProbeConversationWithSender(e.dirFor(cur, dir), cur)
		if kind != TranscriptSubagent || sender == "" || seen[sender] {
			return ""
		}
		seen[sender] = true
		parentKind, _ := e.ProbeConversationWithSender(e.dirFor(sender, dir), sender)
		if parentKind == TranscriptNormal {
			return sender
		}
		cur = sender
	}
	return ""
}

// IsSubagentOfCleared reports whether candidate is a subagent of any cleared parent conversation,
// walking sender=<uuid> chains directly (even if the cleared parent's own transcript is missing or empty).
func (e Env) IsSubagentOfCleared(candidate string, cleared map[string]bool) bool {
	if candidate == "" || len(cleared) == 0 {
		return false
	}
	if cleared[candidate] {
		return true
	}
	kind, sender := e.ProbeConversationWithSender(e.dirFor(candidate, ""), candidate)
	if kind == TranscriptSubagent {
		seen := map[string]bool{strings.ToLower(candidate): true}
		cur := candidate
		curKind, curSender := kind, sender
		for hop := range 4 {
			if curKind != TranscriptSubagent || curSender == "" || seen[curSender] {
				break
			}
			if cleared[curSender] {
				return true
			}
			if hop == 3 {
				break
			}
			seen[curSender] = true
			cur = curSender
			curKind, curSender = e.ProbeConversationWithSender(e.dirFor(cur, ""), cur)
		}
	}
	if kind != TranscriptNormal {
		lc := strings.ToLower(candidate)
		for parent := range cleared {
			if _, children := e.parentInfo(e.dirFor(parent, ""), parent); children[lc] {
				return true
			}
		}
	}
	return false
}

// ClassifyCandidate classifies candidate relative to an already-bound parent conversation.
func (e Env) ClassifyCandidate(dir, parent, candidate string) CandidateDecision {
	kind := e.ProbeConversation(dir, candidate)
	if kind == TranscriptSubagent {
		return CandidateSubagent
	}
	hasInvoke, children := e.parentInfo(e.dirFor(parent, dir), parent)
	if children[strings.ToLower(candidate)] {
		return CandidateSubagent
	}
	switch kind {
	case TranscriptNormal:
		return CandidateNormal
	case TranscriptEmpty, TranscriptUnreadable:
		return CandidatePending
	default: // TranscriptMissing
		if hasInvoke {
			return CandidatePending
		}
		return CandidateUnverified
	}
}

// IsChildOfParent reports whether candidate is a built-in subagent owned by parent
// (either via its SYSTEM_MESSAGE sender chain, listed in parent's subagent invocations,
// or a sender-less subagent transcript while parent has invoked subagents).
func (e Env) IsChildOfParent(parent, candidate string) bool {
	if parent == "" || candidate == "" || strings.EqualFold(parent, candidate) {
		return false
	}
	dir := e.dirFor(candidate, "")
	kind, sender := e.ProbeConversationWithSender(dir, candidate)
	if kind == TranscriptSubagent {
		if resolved := e.ResolveSubagentParent(dir, candidate); resolved != "" {
			return strings.EqualFold(resolved, parent)
		}
		if sender != "" && !strings.EqualFold(sender, parent) {
			return false
		}
		hasInvoke, _ := e.parentInfo(e.dirFor(parent, dir), parent)
		return hasInvoke
	}
	if kind != TranscriptNormal {
		_, children := e.parentInfo(e.dirFor(parent, dir), parent)
		return children[strings.ToLower(candidate)]
	}
	return false
}

func (e Env) resolveReport(raw string, bound Binding, cleared map[string]bool) resolvedReport {
	if len(cleared) > 0 && e.IsSubagentOfCleared(raw, cleared) {
		return resolvedReport{
			binding:    Binding{conversation: bound.conversation, verified: bound.verified},
			keepBound:  bound.conversation != "",
			clearedSub: true,
		}
	}
	dir := e.dirFor(raw, "")
	if bound.conversation == "" || bound.conversation == raw {
		switch e.ProbeConversation(dir, raw) {
		case TranscriptSubagent:
			if parent := e.ResolveSubagentParent(dir, raw); parent != "" {
				return resolvedReport{
					binding:   Binding{conversation: parent, verified: true},
					confirmed: true,
				}
			}
			return resolvedReport{}
		case TranscriptNormal:
			return resolvedReport{
				binding:   Binding{conversation: raw, verified: true},
				confirmed: true,
			}
		default:
			return resolvedReport{
				binding: Binding{conversation: raw, verified: false},
			}
		}
	}
	switch e.ClassifyCandidate(dir, bound.conversation, raw) {
	case CandidateSubagent:
		if parent := e.ResolveSubagentParent(dir, raw); parent != "" {
			if !strings.EqualFold(parent, bound.conversation) {
				return resolvedReport{
					binding:   Binding{conversation: parent, verified: true},
					confirmed: true,
				}
			}
			return resolvedReport{
				binding:   Binding{conversation: bound.conversation, verified: bound.verified},
				keepBound: true,
				confirmed: bound.verified,
			}
		}
		confirmed := bound.verified
		if confirmed {
			if kind, sender := e.ProbeConversationWithSender(dir, raw); kind == TranscriptSubagent && sender != "" && !strings.EqualFold(sender, bound.conversation) {
				if _, children := e.parentInfo(e.dirFor(bound.conversation, dir), bound.conversation); !children[strings.ToLower(raw)] {
					confirmed = false
				}
			}
		}
		return resolvedReport{
			binding:   Binding{conversation: bound.conversation, verified: bound.verified},
			keepBound: true,
			confirmed: confirmed,
		}
	case CandidatePending:
		return resolvedReport{
			binding:   Binding{conversation: bound.conversation, verified: bound.verified},
			keepBound: true,
		}
	case CandidateNormal:
		return resolvedReport{
			binding:   Binding{conversation: raw, verified: true},
			confirmed: true,
		}
	default: // CandidateUnverified
		return resolvedReport{
			binding: Binding{conversation: raw, verified: false},
		}
	}
}

// ReconcileReports resolves a pane's (herdr, hook) report pair into a single binding decision.
// When both reporters speak with different IDs, parent+subagent and sibling-subagent pairs
// reconcile to the owning parent while genuine disagreements between distinct conversations unbind.
func (e Env) ReconcileReports(rep RawReports, bound Binding, cleared map[string]bool) (next Binding, result string, keepBound bool) {
	var confirmed bool
	if single, isSingle := rep.Single(); isSingle {
		res := e.resolveReport(single, bound, cleared)
		next, result, keepBound, confirmed = res.binding, res.binding.conversation, res.keepBound, res.confirmed
	} else {
		herdrRes := e.resolveReport(rep.herdr, bound, cleared)
		hookRes := e.resolveReport(rep.hook, bound, cleared)
		switch {
		case herdrRes.clearedSub && hookRes.clearedSub:
			if bound.conversation != "" {
				next = Binding{conversation: bound.conversation, verified: bound.verified}
				keepBound = true
				result = bound.conversation
			}
		case herdrRes.clearedSub:
			next, keepBound, result = hookRes.binding, hookRes.keepBound, hookRes.binding.conversation
		case hookRes.clearedSub:
			next, keepBound, result = herdrRes.binding, herdrRes.keepBound, herdrRes.binding.conversation
		default:
			if herdrRes.binding.conversation != "" && herdrRes.binding.verified &&
				hookRes.binding.conversation != herdrRes.binding.conversation &&
				e.IsChildOfParent(herdrRes.binding.conversation, rep.hook) {
				hookRes = resolvedReport{binding: herdrRes.binding, confirmed: herdrRes.confirmed}
			} else if hookRes.binding.conversation != "" && hookRes.binding.verified &&
				herdrRes.binding.conversation != hookRes.binding.conversation &&
				e.IsChildOfParent(hookRes.binding.conversation, rep.herdr) {
				herdrRes = resolvedReport{binding: hookRes.binding, confirmed: hookRes.confirmed}
			}
			if herdrRes.binding.conversation != "" && herdrRes.binding.conversation == hookRes.binding.conversation {
				next = Binding{
					conversation: herdrRes.binding.conversation,
					verified:     herdrRes.binding.verified || hookRes.binding.verified,
				}
				keepBound = herdrRes.keepBound || hookRes.keepBound
				confirmed = herdrRes.confirmed && hookRes.confirmed
				result = next.conversation
			}
		}
	}
	if next.verified && confirmed {
		next.verifiedFor = rep
	}
	return next, result, keepBound
}

// InspectHookSubagent probes whether an incoming hook conversation is a built-in subagent and
// resolves its parent conversation (and whether prevAtProbe was itself a subagent written during a launch race).
func (e Env) InspectHookSubagent(conversation, boundAtProbe, prevAtProbe string) HookProbe {
	dir := e.dirFor(conversation, "")
	kind, _ := e.ProbeConversationWithSender(dir, conversation)
	probe := HookProbe{isSubagent: kind == TranscriptSubagent}
	if probe.isSubagent {
		probe.parent = e.ResolveSubagentParent(dir, conversation)
		if probe.parent == "" {
			if owner := cmp.Or(boundAtProbe, prevAtProbe); owner != "" && owner != conversation {
				if _, children := e.parentInfo(e.dirFor(owner, dir), owner); children[strings.ToLower(conversation)] {
					probe.parent = owner
				}
			}
		}
	} else if kind != TranscriptNormal {
		if owner := cmp.Or(boundAtProbe, prevAtProbe); owner != "" && owner != conversation {
			if _, children := e.parentInfo(e.dirFor(owner, dir), owner); children[strings.ToLower(conversation)] {
				probe.isSubagent = true
				probe.parent = owner
			}
		}
	}
	if probe.isSubagent && prevAtProbe != "" && prevAtProbe != conversation && prevAtProbe != probe.parent {
		prevKind, _ := e.ProbeConversationWithSender(e.dirFor(prevAtProbe, dir), prevAtProbe)
		probe.prevIsSubagent = prevKind == TranscriptSubagent
	}
	return probe
}

// DecideSubagentHook decides whether an incoming hook should run normally, be dropped so an existing
// parent hook report stays intact, or seed/upgrade a neutral parent observation.
func DecideSubagentHook(probe HookProbe, conversation, prevConversation, prevAtProbe string) (HookAction, string) {
	if !probe.isSubagent {
		return HookNormal, ""
	}
	if prevConversation != "" && prevConversation != conversation && !(probe.prevIsSubagent && prevConversation == prevAtProbe) {
		return HookDrop, ""
	}
	if probe.parent == "" {
		return HookDrop, ""
	}
	return HookSeedParent, probe.parent
}
