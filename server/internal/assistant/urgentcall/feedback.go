package urgentcall

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/reqbody"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
)

const (
	runtimeSettingsKey    = "assistant.urgent_call.runtime"
	maxStoredPackets      = 64
	maxStoredFeedback     = 512
	maxPendingEscalations = 32
	tightenThreshold      = 2 // two consecutive "push_enough" answers tighten the rule
)

type revisionedSettingStore interface {
	SettingWithRevision(ctx context.Context, key string, out any) (int64, bool, error)
	CompareSettingRevision(ctx context.Context, key string, expectedRev int64, value any) (int64, bool, error)
}

type urgentRuntime struct {
	Packets       map[string]assistantwire.OutboundCallContextPacket `json:"packets,omitempty"`
	PacketOrder   []string                                           `json:"packet_order,omitempty"`
	Feedback      map[string]assistantwire.CallFeedbackVerdict       `json:"feedback,omitempty"`
	FeedbackOrder []string                                           `json:"feedback_order,omitempty"`
	Streaks       map[string]int                                     `json:"streaks,omitempty"`
	Pending       []pendingOncallEscalation                          `json:"pending,omitempty"`
	CalledKeys    map[string]time.Time                               `json:"called_keys,omitempty"`
	Candidates    []connectorwire.OncallSourceCandidate              `json:"candidates,omitempty"`
}

func (s *Component) loadRuntime(ctx context.Context) (urgentRuntime, error) {
	s.runtimeMu.Lock()
	defer s.runtimeMu.Unlock()
	return s.loadRuntimeLocked(ctx)
}

// loadRuntimeLocked reads runtimeSettingsKey via Setting; it NEVER swallows a read error
// and retries once on a transient error before aborting (M5).
func (s *Component) loadRuntimeLocked(ctx context.Context) (urgentRuntime, error) {
	st := s.host.Store()
	if st == nil {
		return urgentRuntime{}, nil
	}
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		var rt urgentRuntime
		_, err := st.Setting(ctx, runtimeSettingsKey, &rt)
		if err == nil {
			return rt, nil
		}
		lastErr = err
	}
	return urgentRuntime{}, lastErr
}

// loadRuntimeWithRevisionLocked reads runtimeSettingsKey and its revision; it retries once on a transient error
// and NEVER swallows a read error (M5).
func (s *Component) loadRuntimeWithRevisionLocked(ctx context.Context, revStore revisionedSettingStore) (urgentRuntime, int64, error) {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		var rt urgentRuntime
		rev, _, err := revStore.SettingWithRevision(ctx, runtimeSettingsKey, &rt)
		if err == nil {
			return rt, rev, nil
		}
		lastErr = err
	}
	return urgentRuntime{}, 0, lastErr
}

// mutateRuntime performs a safe read-modify-write on runtimeSettingsKey:
//   - If reading fails, it aborts immediately without overwriting stored state (M5).
//   - When the store supports SettingWithRevision + CompareSettingRevision (real Postgres),
//     writes retry optimistic CAS until commit succeeds or ctx is cancelled (R7).
//   - Callers MUST keep side effects (pushes, logs, wakes) outside the edit closure.
func (s *Component) mutateRuntime(ctx context.Context, edit func(*urgentRuntime) bool) error {
	s.runtimeMu.Lock()
	defer s.runtimeMu.Unlock()
	st := s.host.Store()
	if st == nil {
		return nil
	}
	revStore, hasCAS := st.(revisionedSettingStore)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var (
			rt  urgentRuntime
			rev int64
			err error
		)
		if hasCAS {
			rt, rev, err = s.loadRuntimeWithRevisionLocked(ctx, revStore)
		} else {
			rt, err = s.loadRuntimeLocked(ctx)
		}
		if err != nil {
			s.host.Logf("assistant: urgent_call runtime read failed: aborting write")
			return err
		}
		if !edit(&rt) {
			return nil
		}
		if hasCAS {
			_, swapped, cerr := revStore.CompareSettingRevision(ctx, runtimeSettingsKey, rev, rt)
			if cerr != nil {
				return cerr
			}
			if swapped {
				return nil
			}
			continue // revision changed concurrently: re-read and re-apply
		}
		return st.PutSetting(ctx, runtimeSettingsKey, rt)
	}
}

func (s *Component) saveContextPacket(ctx context.Context, packet assistantwire.OutboundCallContextPacket) {
	if packet.CallID == "" {
		return
	}
	_ = s.mutateRuntime(ctx, func(rt *urgentRuntime) bool {
		if rt.Packets == nil {
			rt.Packets = map[string]assistantwire.OutboundCallContextPacket{}
		}
		id := packet.CallID.String()
		if _, exists := rt.Packets[id]; !exists {
			rt.PacketOrder = append(rt.PacketOrder, id)
		}
		rt.Packets[id] = packet
		for len(rt.PacketOrder) > maxStoredPackets {
			drop := rt.PacketOrder[0]
			rt.PacketOrder = rt.PacketOrder[1:]
			delete(rt.Packets, drop)
		}
		return true
	})
}

// enrichCallView attaches the outbound context packet and post-call feedback state to a call's JSON view.
func (s *Component) enrichCallView(ctx context.Context, v map[string]any, c db.UrgentCall, rt urgentRuntime) map[string]any {
	if p, ok := rt.Packets[c.ID]; ok {
		v["context_packet"] = p
	} else if c.Why != WhyReview && c.Why != WhyAppointment {
		v["context_packet"] = s.buildPacketForCall(ctx, c, assistantwire.OutboundPurposeUrgent, "", "")
	}
	if fb, ok := rt.Feedback[c.ID]; ok {
		v["feedback"] = fb
	}
	if usesUrgentPolicy(c.Why) && c.State == CallEnded {
		v["feedback_prompted"] = true
	}
	return v
}

// RecordCallFeedback records the owner's one-time worth-it verdict for an ended call.
// Unanswered/missed/ringing calls cannot be rated (S7).
// Two consecutive "push_enough" verdicts for the same rule automatically tighten that rule
// and append an undoable AutoTighten record with a unique ID to CallSettings.
func (s *Component) RecordCallFeedback(
	ctx context.Context,
	callID string,
	verdict assistantwire.CallFeedbackVerdict,
	now time.Time,
) (assistantwire.UrgentCallFeedbackResponse, error) {
	if !verdict.Valid() {
		return assistantwire.UrgentCallFeedbackResponse{}, errUrgentSettings
	}
	st := s.CallStore()
	if st == nil {
		return assistantwire.UrgentCallFeedbackResponse{}, errors.New("no call store")
	}
	call, ok, err := st.UrgentCall(ctx, callID)
	if err != nil {
		return assistantwire.UrgentCallFeedbackResponse{}, err
	}
	if !ok {
		return assistantwire.UrgentCallFeedbackResponse{}, errCallNotFound
	}
	// Only ended calls that were actually answered can be rated (S7).
	if call.State != CallEnded {
		return assistantwire.UrgentCallFeedbackResponse{}, errCallState
	}

	ruleKey := strings.TrimSpace(call.RuleID)
	if ruleKey == "" {
		ruleKey = strings.TrimSpace(call.Why)
	}

	var existingVerdict assistantwire.CallFeedbackVerdict
	alreadyRated := false
	shouldTighten := false
	if err := s.mutateRuntime(ctx, func(rt *urgentRuntime) bool {
		existingVerdict, alreadyRated, shouldTighten = "", false, false
		if rt.Feedback == nil {
			rt.Feedback = map[string]assistantwire.CallFeedbackVerdict{}
		}
		if rt.Streaks == nil {
			rt.Streaks = map[string]int{}
		}
		if existing, already := rt.Feedback[call.ID]; already {
			existingVerdict = existing
			alreadyRated = true
			return false
		}
		rt.Feedback[call.ID] = verdict
		rt.FeedbackOrder = append(rt.FeedbackOrder, call.ID)
		for len(rt.FeedbackOrder) > maxStoredFeedback {
			drop := rt.FeedbackOrder[0]
			rt.FeedbackOrder = rt.FeedbackOrder[1:]
			delete(rt.Feedback, drop)
		}
		if ruleKey != "" && usesUrgentPolicy(call.Why) {
			if verdict == assistantwire.CallFeedbackWorthIt {
				rt.Streaks[ruleKey] = 0
			} else {
				rt.Streaks[ruleKey]++
				if rt.Streaks[ruleKey] >= tightenThreshold {
					rt.Streaks[ruleKey] = 0
					shouldTighten = true
				}
			}
		}
		return true
	}); err != nil {
		return assistantwire.UrgentCallFeedbackResponse{}, err
	}
	if alreadyRated {
		return assistantwire.UrgentCallFeedbackResponse{
			CallID:   assistantwire.UrgentCallID(call.ID),
			Feedback: existingVerdict,
		}, nil
	}

	var tighten *assistantwire.UrgentCallAutoTighten
	if shouldTighten {
		t, terr := s.applyAutoTighten(ctx, ruleKey, now)
		if terr == nil && t != nil {
			tighten = t
			// Privacy: log only rule id and tightening action, never message text, names, or links.
			s.host.Logf("assistant: urgent_call auto_tightened (rule=%s action=%s)", ruleKey, t.Action)
		}
	}
	s.host.WorkEvent(call.MachineID, call.Conversation, "urgent_call_feedback", map[string]any{
		"call":    call.ID,
		"verdict": string(verdict),
		"rule":    ruleKey,
	})
	return assistantwire.UrgentCallFeedbackResponse{
		CallID:        assistantwire.UrgentCallID(call.ID),
		Feedback:      verdict,
		AutoTightened: tighten,
	}, nil
}

// applyAutoTighten tightens ruleKey by one step and records an undoable entry with a unique ID on CallSettings via CAS.
func (s *Component) applyAutoTighten(ctx context.Context, ruleKey string, now time.Time) (*assistantwire.UrgentCallAutoTighten, error) {
	entry := "t_" + randomHex(4)
	stamp := now.UTC().Format(time.RFC3339)
	var rec *assistantwire.UrgentCallAutoTighten
	_, err := s.mutateSettings(ctx, func(set *CallSettings) (bool, error) {
		rec = nil
		if set.Triggers == nil {
			set.Triggers = defaultTriggers()
		}
		if ruleKey == string(assistantwire.UrgentTriggerOncall) {
			trig := set.OncallTrigger()
			switch {
			case trig.MinSeverity != connectorwire.OncallSeverityP0:
				prev := trig.MinSeverity
				trig.MinSeverity = connectorwire.OncallSeverityP0
				set.Triggers[assistantwire.UrgentTriggerOncall] = trig
				rec = &assistantwire.UrgentCallAutoTighten{
					Entry:               entry,
					Rule:                ruleKey,
					Action:              assistantwire.UrgentTightenSeverityP0Only,
					AppliedAt:           stamp,
					PreviousMinSeverity: prev,
					CurrentMinSeverity:  connectorwire.OncallSeverityP0,
				}
			case trig.PushWindowMinutes < OncallPushWindowMax:
				prev := trig.PushWindowMinutes
				trig.PushWindowMinutes = min(prev+1, OncallPushWindowMax)
				set.Triggers[assistantwire.UrgentTriggerOncall] = trig
				rec = &assistantwire.UrgentCallAutoTighten{
					Entry:                 entry,
					Rule:                  ruleKey,
					Action:                assistantwire.UrgentTightenPushWindowLonger,
					AppliedAt:             stamp,
					PreviousPushWindowMin: prev,
					CurrentPushWindowMin:  trig.PushWindowMinutes,
				}
			case set.OncallP0BreakQuiet:
				set.OncallP0BreakQuiet = false
				rec = &assistantwire.UrgentCallAutoTighten{
					Entry:     entry,
					Rule:      ruleKey,
					Action:    assistantwire.UrgentTightenQuietOverrideOff,
					AppliedAt: stamp,
				}
			case trig.Enabled:
				trig.Enabled = false
				set.Triggers[assistantwire.UrgentTriggerOncall] = trig
				rec = &assistantwire.UrgentCallAutoTighten{
					Entry:     entry,
					Rule:      ruleKey,
					Action:    assistantwire.UrgentTightenTriggerDisabled,
					AppliedAt: stamp,
				}
			}
		} else {
			i := slices.IndexFunc(set.Rules, func(r Rule) bool { return r.ID == ruleKey && !r.Disabled })
			if i >= 0 {
				set.Rules[i].Disabled = true
				rec = &assistantwire.UrgentCallAutoTighten{
					Entry:     entry,
					Rule:      ruleKey,
					Action:    assistantwire.UrgentTightenRuleDisabled,
					AppliedAt: stamp,
				}
			}
		}
		if rec == nil {
			return false, nil
		}
		set.AutoTightenings = append(set.AutoTightenings, *rec)
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	return rec, nil
}

// UndoAutoTighten reverses the specified entry (or the most recent automatic tightening for ruleKey) and resets its streak.
func (s *Component) UndoAutoTighten(ctx context.Context, ruleKey string) (CallSettings, bool, error) {
	return s.UndoAutoTightenEntry(ctx, "", ruleKey)
}

// UndoAutoTightenEntry reverses a specific auto-tightening record by entryID (or latest matching ruleKey when entryID is empty) via CAS.
func (s *Component) UndoAutoTightenEntry(ctx context.Context, entryID, ruleKey string) (CallSettings, bool, error) {
	entryID = strings.TrimSpace(entryID)
	ruleKey = strings.TrimSpace(ruleKey)
	var undoneRule string
	var undone bool
	saved, err := s.mutateSettings(ctx, func(set *CallSettings) (bool, error) {
		undone, undoneRule = false, ""
		idx := -1
		if entryID != "" {
			// When a specific entry ID is requested and no longer exists, return not_found rather than undoing another entry (L-1).
			idx = slices.IndexFunc(set.AutoTightenings, func(r assistantwire.UrgentCallAutoTighten) bool { return r.Entry == entryID })
		} else {
			for i := len(set.AutoTightenings) - 1; i >= 0; i-- {
				if ruleKey == "" || set.AutoTightenings[i].Rule == ruleKey {
					idx = i
					break
				}
			}
		}
		if idx < 0 {
			return false, nil
		}
		rec := set.AutoTightenings[idx]
		set.AutoTightenings = slices.Delete(set.AutoTightenings, idx, idx+1)
		if set.Triggers == nil {
			set.Triggers = defaultTriggers()
		}
		switch rec.Action {
		case assistantwire.UrgentTightenSeverityP0Only:
			trig := set.OncallTrigger()
			if rec.PreviousMinSeverity.Known() {
				trig.MinSeverity = rec.PreviousMinSeverity
			} else {
				trig.MinSeverity = connectorwire.OncallSeverityP1
			}
			set.Triggers[assistantwire.UrgentTriggerOncall] = trig
		case assistantwire.UrgentTightenPushWindowLonger:
			trig := set.OncallTrigger()
			if rec.PreviousPushWindowMin >= OncallPushWindowMin && rec.PreviousPushWindowMin <= OncallPushWindowMax {
				trig.PushWindowMinutes = rec.PreviousPushWindowMin
			} else {
				trig.PushWindowMinutes = OncallPushWindowDefault
			}
			set.Triggers[assistantwire.UrgentTriggerOncall] = trig
		case assistantwire.UrgentTightenQuietOverrideOff:
			set.OncallP0BreakQuiet = true
		case assistantwire.UrgentTightenTriggerDisabled:
			trig := set.OncallTrigger()
			trig.Enabled = true
			set.Triggers[assistantwire.UrgentTriggerOncall] = trig
		case assistantwire.UrgentTightenRuleDisabled:
			if i := slices.IndexFunc(set.Rules, func(r Rule) bool { return r.ID == rec.Rule }); i >= 0 {
				set.Rules[i].Disabled = false
			}
		}
		undone = true
		undoneRule = rec.Rule
		return true, nil
	})
	if err != nil {
		return CallSettings{}, false, err
	}
	if !undone {
		return saved, false, nil
	}
	_ = s.mutateRuntime(ctx, func(rt *urgentRuntime) bool {
		if rt.Streaks == nil || rt.Streaks[undoneRule] == 0 {
			return false
		}
		rt.Streaks[undoneRule] = 0
		return true
	})
	return saved, true, nil
}

func (s *Component) postUrgentCallFeedback(w http.ResponseWriter, r *http.Request) {
	if !requestrole.Full(r) {
		urgentErr(w, 403, "read_only")
		return
	}
	var body struct {
		Verdict assistantwire.CallFeedbackVerdict `json:"verdict"`
	}
	if err := reqbody.Decode(w, r, &body, 8<<10); err != nil {
		reqbody.WriteErr(w, err, err)
		return
	}
	res, err := s.RecordCallFeedback(r.Context(), r.PathValue("id"), body.Verdict, time.Now())
	switch {
	case errors.Is(err, errUrgentSettings):
		urgentErr(w, 400, "invalid")
	case errors.Is(err, errCallNotFound):
		urgentErr(w, 404, "not_found")
	case errors.Is(err, errCallState):
		urgentErr(w, 409, "state")
	case err != nil:
		urgentErr(w, 503, "store")
	default:
		apierr.WriteJSON(w, res)
	}
}

func (s *Component) postUrgentUndoTighten(w http.ResponseWriter, r *http.Request) {
	if !requestrole.Full(r) {
		urgentErr(w, 403, "read_only")
		return
	}
	var body struct {
		Entry string `json:"id"`
		Rule  string `json:"rule_id"`
	}
	if err := reqbody.Decode(w, r, &body, 8<<10); err != nil {
		reqbody.WriteErr(w, err, err)
		return
	}
	set, undone, err := s.UndoAutoTightenEntry(r.Context(), body.Entry, body.Rule)
	if err != nil {
		urgentErr(w, 503, "store")
		return
	}
	if !undone {
		urgentErr(w, 404, "not_found")
		return
	}
	s.writeUrgentSettings(w, r, set)
}
