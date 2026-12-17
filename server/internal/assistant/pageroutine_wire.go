package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/pageroutine"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/db"
)

// The page routines' side of the root package (internal/assistant/pageroutine): the component and its Host, and the
// root's names for what orchestration_policy.go, tools.go, tool_loading.go, fleet_tools.go, inbox_bulk.go,
// externalsources_wire.go and modules_ports.go call.

// pageRoutine is the Service's page routines: a dashboard page's bound routine following the page, and the data grant
// a routine's run gets for it (internal/assistant/pageroutine). It holds no state, so each use makes it on the
// Service, a Service a test builds as a literal too.
func (s *Service) pageRoutine() *pageroutine.Component {
	return pageroutine.New(pageRoutineHost{Base: s, SessionLookup: s, s: s})
}

// pageRoutineHost is the page routines' Host: shared platform ports plus the narrowed Service answers.
type pageRoutineHost struct {
	platform.Base
	platform.SessionLookup
	s *Service
}

var _ pageroutine.Host = pageRoutineHost{}

func (h pageRoutineHost) CanonicalMachine(machine string) string {
	return h.s.canonical(machine)
}

func (h pageRoutineHost) GuestOf(ctx context.Context, machine string, session string) ([]string, bool, error) {
	return h.s.guestOf(ctx, machine, session)
}

func (h pageRoutineHost) BackgroundSupervisor(ctx context.Context, session string) bool {
	return h.s.isBackground(ctx, h.s.supervisionHoldKey(ctx, session))
}

func (h pageRoutineHost) OutwardReader(ctx context.Context, machine string, session string) bool {
	return h.s.outwardReader(ctx, machine, session)
}

func (h pageRoutineHost) PageRoutineRuntime() pageroutine.Runtime {
	return pageRoutineRuntime{s: h.s}
}

type pageRoutineRuntime struct{ s *Service }

func (r pageRoutineRuntime) Starts() *sessionauth.PageRoutineStartBook {
	return r.s.startingAssistants.PageRoutineStarts()
}

func (r pageRoutineRuntime) StartingCount(machine string) int {
	return r.s.startingAssistants.Count(machine)
}

func (r pageRoutineRuntime) AccessChanged(ctx context.Context) { r.s.pageRoutineAccessChanged(ctx) }

func (r pageRoutineRuntime) DiscoveryChanged() { r.s.pageRoutineDiscoveryChanged() }

func (h pageRoutineHost) SameMachine(a string, b string) bool { return h.s.sameMachine(a, b) }

func (h pageRoutineHost) Schedule() *schedule.Component { return h.s.schedule() }

func (h pageRoutineHost) SessionOrigin(ctx context.Context, machine string, session string) (origin, originMachine, ref string, found bool, err error) {
	origin, ref, _, originMachine, found, err = h.s.conversationOriginOf(ctx, machine, session)
	return origin, originMachine, ref, found, err
}

func (h pageRoutineHost) Views() *views.Component { return h.s.viewsComp() }

func (s *Service) isPageRoutineConversation(ctx context.Context, machine, session string) bool {
	return s.pageRoutine().IsConversation(ctx, machine, session)
}

func (s *Service) isPageRoutineSession(ctx context.Context, session string) bool {
	return s.pageRoutine().IsSession(ctx, session)
}

func (s *Service) pageRoutineTask(ctx context.Context, id string) (schedule.Task, bool) {
	return s.schedule().PeekTask(ctx, id)
}

func (s *Service) originTaskRef(ctx context.Context, machine, session string) (ref string, isTask bool) {
	return s.pageRoutine().OriginTaskRef(ctx, machine, session)
}

func (s *Service) originTaskRefChecked(ctx context.Context, machine, session string) (ref string, isTask bool, err error) {
	return s.pageRoutine().OriginTaskRefChecked(ctx, machine, session)
}

// pageRoutineAccessChanged wakes revision watchers and makes existing node-side tool snapshots reauthorize.
func (s *Service) pageRoutineAccessChanged(ctx context.Context) {
	s.mcpChanges.Notify()
	if err := s.invalidateNodeToolVisibility(context.WithoutCancel(ctx)); err != nil {
		s.logf("page routine authorization operation=invalidate outcome=unavailable reason=node_invalidate")
	}
}

// pageRoutineDiscoveryChanged wakes revision watchers without invalidating the in-flight node request currently
// computing this fresh decision. originSet and pageRoutineRunRecorded invalidate other snapshots after that reply.
func (s *Service) pageRoutineDiscoveryChanged() { s.mcpChanges.Notify() }

func (s *Service) beginPageRoutineStart(ctx context.Context, machine string, p StartParams, main bool) string {
	if p.Origin != OriginTask {
		return ""
	}
	source := s.startModelSource(ctx, p, main)
	return s.pageRoutine().Begin(ctx, machine, source.Routine, p.OriginRef, p.NewSessionID)
}

func (s *Service) bindPageRoutineStart(ctx context.Context, id, machine, session string) error {
	return s.pageRoutine().Bind(ctx, id, machine, session)
}

func (s *Service) finishPageRoutineStart(ctx context.Context, id string, startErr error) {
	s.pageRoutine().Finish(ctx, id, startErr)
}

func (s *Service) pendingPageRoutineStartBound(machine, session string) (*sessionauth.PageRoutineStart, bool) {
	machine = s.canonical(machine)
	return s.startingAssistants.PageRoutineStarts().Bound(machine, session, time.Now().UTC())
}

func (s *Service) pageRoutineRunRecorded(ctx context.Context, routine, runID, machine, session string) {
	s.pageRoutine().RunRecorded(ctx, routine, runID, machine, session)
}

// pageRoutineOf caches one identity capture so the visible list and its revision use the same evidence.
func (s *Service) pageRoutineOf(ctx context.Context, machine, session string) (id, pageID string, ok bool, err error) {
	if capture, captured := ctx.Value(guardDecisionKey{}).(*guardDecisionCapture); captured {
		if !capture.pageIdentitySampled {
			capture.pageRoutine, capture.pageRoutinePage, capture.pageRoutineOK, capture.pageIdentityErr = s.pageRoutine().Of(ctx, machine, session)
			capture.pageIdentitySampled = true
		}
		return capture.pageRoutine, capture.pageRoutinePage, capture.pageRoutineOK, capture.pageIdentityErr
	}
	return s.pageRoutine().Of(ctx, machine, session)
}

// pageRoutineGrant carries the exact current-run identity into page acceptance evidence.
func (s *Service) pageRoutineGrant(ctx context.Context, machine, session, id, routinePage, action, pageID string, listing bool) (*db.AssistantPageRow, string, string, string, error) {
	if listing && action == "" && pageID == "" {
		if capture, captured := ctx.Value(guardDecisionKey{}).(*guardDecisionCapture); captured {
			if !capture.pageGrantSampled {
				_, _, _, _, capture.pageGrantErr = s.pageRoutine().Grant(ctx, machine, session, id, routinePage, action, pageID, listing)
				capture.pageGrantSampled = true
			}
			return nil, "", "", "", capture.pageGrantErr
		}
	}
	return s.pageRoutine().Grant(ctx, machine, session, id, routinePage, action, pageID, listing)
}
