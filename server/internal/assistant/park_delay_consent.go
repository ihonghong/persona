package assistant

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/parkconsent"
	"github.com/nwverse/persona/server/internal/assistant/parkwaitguard"
	"github.com/nwverse/persona/server/internal/assistant/parkwatch"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Internal-delay date parks (#24561): a date is not evidence that someone else must act. When the supervisor says
// that its own or its Agent's next step can wait, the hub asks the owner before suppressing supervision. This is
// deliberately narrow: explicit next_actor=internal, or an unconditional statement that the work can continue now.

const (
	nextActorInternal = "internal"

	parkDelayOptionAgree = "park_delay_agree"
	parkDelayOptionNow   = "park_delay_now"
)

// parkDelayState is the original park kept on the consent review. The arguments already passed readPark, so answering
// the card never re-reads model input or invents a new deadline after a restart. ConsumedAt makes a repeated answer
// idempotent and records that this exact consent round produced (or refused) the park.
type parkDelayState struct {
	Reason    string        `json:"reason"`
	Until     time.Time     `json:"until"`
	WaitingOn string        `json:"waiting_on"`
	Evidence  *ParkEvidence `json:"evidence"`
	// Supervisor is the conversation that submitted the original park; the consent review is still its decision.
	Supervisor string     `json:"supervisor,omitempty"`
	Choice     string     `json:"choice,omitempty"`
	ConsumedAt *time.Time `json:"consumed_at,omitempty"`
	DidPark    bool       `json:"did_park,omitempty"`
}

const parkDelayCheck = "park_delay_consent"

// parkEvidenceHasExternalObject reports whether an already structurally validated park names something observable
// beyond its own target and clock. Date waits need a source event/window; the other kinds have their own required
// contact, URL/deploy or watch binding checked by readParkEvidence.
func parkEvidenceHasExternalObject(e *ParkEvidence) bool {
	bound := e != nil && (e.Deploy != nil || e.Watch != nil || e.Contact != nil || e.InteractionID != "" || e.PREvent != "" || e.Reply != nil || e.WakeOn != nil)
	return e != nil && parkwatch.ExternalObject(e.Kind, e.URL, bound)
}

// prepareInternalDateEvidence fills the internal-delay consent defaults; the pure rule is parkwaitguard.PrepareDateEvidence.
func prepareInternalDateEvidence(reason, waitingOn string, input *ParkEvidence) *ParkEvidence {
	k, a, t, w := "", "", "", ""
	if input != nil {
		k, a, t, w = input.Kind, input.NextActor, input.Target, input.Wake
	}
	k, a, t, w, ok := parkwaitguard.PrepareDateEvidence(waitingOn, reason, k, a, t, w, input != nil)
	if !ok {
		return input
	}
	e := input
	if e != nil {
		e = e.clone()
	} else {
		e = &ParkEvidence{}
	}
	e.Kind, e.NextActor, e.Target, e.Wake = k, a, t, w
	return e
}

var errParkDelayNotPending = errors.New("this postponement consent is no longer waiting")

// internalParkDelay reports whether a date park is evidently the supervisor's own postponement. The pure rule is
// parkwaitguard.InternalDateDelay; an owner decision is never converted and an explicit external wait stays external.
func internalParkDelay(p Parked) bool {
	actor := ""
	if p.Evidence != nil {
		actor = p.Evidence.NextActor
	}
	return parkwaitguard.InternalDateDelay(p.WaitingOn, actor, p.Reason, parkEvidenceHasExternalObject(p.Evidence))
}

// taskHasActiveBoundWake reports a durable wake owning the next step (#33716); kept here to avoid wait_until.go conflicts.
func taskHasActiveBoundWake(t Todo, now time.Time) bool {
	r := latestAgentWaitReview(t)
	aw := r != nil && taskapp.AgentWaitActive(r.AgentWait.Outcome, r.AgentWait.WakeSentAt, r.Until, now, r.AgentWait.Fallback, r.WatchStopped)
	p := t.Supervision.parking()
	return parkwaitguard.ActiveBoundWake(t.RemindAt != nil && t.RemindAt.After(now), aw, p != nil && p.Evidence != nil && p.Evidence.Kind == "watch" && !p.WatchStopped)
}

func parkMisrouteRefusal(a taskReviewArgs) string {
	kind, actor, target, wake := "", "", "", ""
	bound := false
	if e := a.Evidence; e != nil {
		kind, actor, target, wake = e.Kind, e.NextActor, e.Target, e.Wake
		bound = e.URL != "" || e.Deploy != nil || e.Watch != nil || e.Contact != nil || e.InteractionID != "" || e.PREvent != "" || e.Reply != nil || e.WakeOn != nil
	}
	return parkwaitguard.MisrouteRefusal(a.WaitingOn, kind, actor, a.Reason, target, wake, bound)
}

// parkDelayDecisionForLang builds the consent decision. why_owner=priority keeps it out of irreversible/
// visible-to-others UI treatment. The caller leaves Deadline zero and Reversible false: silence is never consent.
// It recommends what the supervisor proposing the delay judged (parkconsent.RecommendNow, due from committedDue), the
// recommended option first, and its detail, the card's body, says the supervisor's reason and the wake time.
func parkDelayDecisionForLang(l i18n.Lang, p Parked, due time.Time, loc *time.Location) reviewDecision {
	args := i18n.Args{"when": p.Until.In(loc).Format(toolTimeLayout), "reason": p.Reason, "due": due.In(loc).Format(toolTimeLayout)}
	reason := i18n.T(l, "assistant-reports.park_delay_reason", args)
	if parkconsent.PastDue(p.Until, due) {
		reason = i18n.T(l, "assistant-reports.park_delay_reason_past_due", args)
	}
	now := DecisionOption{ID: parkDelayOptionNow, Label: i18n.T(l, "assistant-reports.park_delay_now"),
		LeadsTo: i18n.T(l, "assistant-reports.park_delay_now_leads")}
	agree := DecisionOption{ID: parkDelayOptionAgree, Label: i18n.T(l, "assistant-reports.park_delay_agree"),
		LeadsTo: i18n.T(l, "assistant-reports.park_delay_agree_leads", args)}
	options, cost := []DecisionOption{agree, now}, "assistant-reports.park_delay_agree_cost"
	if parkconsent.RecommendNow(p.Reason, p.Until, due) {
		options, cost = []DecisionOption{now, agree}, "assistant-reports.park_delay_cost"
	}
	return reviewDecision{WhyOwner: whyPriority, Headline: i18n.T(l, "assistant-reports.park_delay_headline"), Reason: reason,
		EvidenceDetail: reason, Recommend: options[0].Label, Options: options, CostOfWaiting: i18n.T(l, cost)}
}

// committedDue is the deadline task t (of plan; nil: none) was given on purpose, the moment it is due by in loc; zero
// without one. The deadline the hub derives from a task's estimate at its start (plan_due.go, dueAuto) watches for a
// stuck task and nobody committed to it, so while the task still has it, it does not count: nearly every overnight
// postponement would pass it. A due given to task_plan, kept from the to-do, or moved since, counts.
func committedDue(t Todo, plan *TaskPlan, loc *time.Location) time.Time {
	by, ok := t.dueBy(loc)
	if plan != nil && slices.ContainsFunc(plan.Tasks, func(pt PlanTask) bool {
		return pt.TodoID == t.ID && pt.DueSource == dueAuto && pt.Due == todoDueString(t)
	}) || !ok {
		return time.Time{}
	}
	return by
}

// autonomousParkDelay reports whether self's internal date park p of supervised task t parks with no owner card (under
// autonomous, for a trusted supervisor, within parkconsent.Autonomous's limits), rewording a consent wake the hub filled in.
func (s *Service) autonomousParkDelay(ctx context.Context, self string, t Todo, p *Parked) bool {
	if eff := s.settings(ctx); t.Supervision == nil || !eff.autonomousOn() || !s.isTrustedSupervisorID(ctx, eff, self) {
		return false // an unsupervised task takes the guided path, which refuses its park
	}
	if plan, _ := s.loadPlan(ctx, t.PlanID); !parkconsent.Autonomous(p.Until, time.Now(), committedDue(t, plan, s.location(ctx)), internalParkChain(t.Supervision)) {
		return false
	} else if p.Evidence != nil && p.Evidence.Wake == parkconsent.ConsentWake {
		p.Evidence = p.Evidence.clone()
		p.Evidence.Wake = parkconsent.AutonomousWake
	}
	return true
}

// internalParkChain counts the internal date parks ending v's reviews while it is still parked (nil v: none).
func internalParkChain(v *Supervision) (n int) {
	for r := v.parking(); r != nil && n < len(v.Reviews); n++ {
		if r = &v.Reviews[len(v.Reviews)-1-n]; r.Verdict != reviewParked || !internalParkDelay(Parked{Reason: r.Reason, WaitingOn: r.WaitingOn, Evidence: r.Evidence}) {
			break
		}
	}
	return n
}

// pendingParkDelay returns the unconsumed consent on v's latest review.
func pendingParkDelay(v *Supervision) (*TaskReview, *parkDelayState) {
	if v == nil || v.State != reviewNeedsUser || len(v.Reviews) == 0 {
		return nil, nil
	}
	r := &v.Reviews[len(v.Reviews)-1]
	if r.Verdict != reviewNeedsUser || r.ParkDelay == nil || r.ParkDelay.ConsumedAt != nil {
		return nil, nil
	}
	return r, r.ParkDelay
}

// parkDelayOptionID maps the label chosen on this ask to its stable option id.
func parkDelayOptionID(a *acceptAsk, label string) string {
	for i := 0; a != nil && i < len(a.Options); i++ {
		if a.Options[i].Label == label {
			return string(a.Options[i].ID)
		}
	}
	return ""
}

// decideParkDelay handles an explicit answer to the internal-delay consent. The decision row and answered ask are
// already committed by the ordinary option/text path. Unlike an ordinary needs_user answer, nothing is relayed to
// the worker: agreeing appends the requested park, and every other answer returns the task to its supervisor now.
func (s *Service) decideParkDelay(ctx context.Context, t Todo, a *acceptAsk, label string, told bool) error {
	r, pending := pendingParkDelay(t.Supervision)
	if r == nil || !r.At.Equal(a.AskedAt) {
		return errParkDelayNotPending
	}
	option := parkDelayOptionID(a, label)
	agree := option == parkDelayOptionAgree
	now := time.Now().UTC()
	if agree && !pending.Until.After(now) {
		agree = false // the requested time passed while awaiting consent: resume now instead of parking in the past
	}
	key := map[bool]string{true: "assistant-reports.park_delay_agree", false: "assistant-reports.park_delay_now"}[agree]
	choice := cmp.Or(label, i18n.T(s.botLang(ctx), key)) // with no label, the answer is the option it took
	_, changed, err := s.updateSupervisionGuarded(ctx, t.ID, func(cur Todo) bool {
		cr, cp := pendingParkDelay(cur.Supervision)
		return cr != nil && cr.At.Equal(r.At) && cp != nil
	}, func(v *Supervision) bool {
		cr, cp := pendingParkDelay(v)
		if cr == nil || !cr.At.Equal(r.At) || cp == nil {
			return false
		}
		if agree {
			// Append the park first, then mark the consent on its own review by identity. Appending may reallocate
			// v.Reviews, so cp cannot be used after that point.
			park := Parked{Reason: cp.Reason, Until: cp.Until, WaitingOn: cp.WaitingOn, Evidence: cp.Evidence.clone()}
			reading := &parkWaitReading{Blocker: normalizeParkBlocker(park.Reason), Kind: park.Evidence.Kind,
				Target: strings.TrimSpace(park.Evidence.Target), Count: 1}
			pr := TaskReview{At: now, Verdict: reviewParked, Reason: park.Reason, Until: park.Until,
				WaitingOn: park.WaitingOn, Parks: 1, WaitReading: reading, Evidence: park.Evidence.clone()}
			if pr.Evidence != nil {
				pr.Evidence.RecordedBy = cp.Supervisor
				if pr.Evidence.WakeOn != nil {
					pr.Evidence.WakeOn.After(v.lastParkWakeOn())
				}
			}
			v.Reviews = append(v.Reviews, pr)
			if len(v.Reviews) > 20 {
				copy(v.Reviews, v.Reviews[len(v.Reviews)-20:])
				v.Reviews = v.Reviews[:20]
			}
			v.State = reviewParked
			cr = &v.Reviews[len(v.Reviews)-2]
		} else {
			v.State = ""
			if v.Round > 0 {
				v.State = reviewRework
			}
		}
		cr.ParkDelay.Choice = choice
		cr.ParkDelay.ConsumedAt = &now
		cr.ParkDelay.DidPark = agree
		return true
	}, db.TodoSupervisionGuard{AnswerAskID: projection.DecisionAskID(a.AskedAt)})
	if err != nil {
		return err
	}
	if !changed {
		return errParkDelayNotPending
	}
	s.todoPushOver(t.ID)
	if agree {
		if cur, ok := s.todoNow(t.ID); ok {
			if park := cur.Supervision.parking(); park != nil && park.Evidence != nil && park.Evidence.Kind == "watch" {
				s.startParkWatchSweep(context.WithoutCancel(ctx), now)
			}
		}
		return nil
	}
	// "Do it now", another option, or free text: no park. The ordinary check-decided signal is the immediate handback
	// to the supervisor (its prompt says the answer was not sent to the Agent).
	g := superviseSignal{Todo: t.ID, Kind: sigCheck, Report: checkDecidedReport,
		Key: checkDecidedReport + "@" + a.AskedAt.UTC().Format(time.RFC3339Nano), Detail: choice,
		Decision: s.signalDecision(ctx, a), Told: told}
	if ag := scheduleAgent(t); ag.SessionID != "" {
		g.Machine, g.Session = ag.MachineID, ag.SessionID
	}
	if s.agentSupervised(t) {
		g.To, _ = s.supervisorAboveTask(ctx, t)
	}
	s.signal(g)
	return nil
}
