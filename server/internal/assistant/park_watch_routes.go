package assistant

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/routinecheck"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

type watchControlAdapter struct {
	s  *Service
	st parkWatchStore
}

func (a watchControlAdapter) Lang(ctx context.Context) i18n.Lang  { return a.s.lang(ctx) }
func (a watchControlAdapter) IsFull(r *http.Request) bool         { return fullRole(r) }
func (a watchControlAdapter) LoadTodos(ctx context.Context) error { return a.s.ensureTodosLoaded(ctx) }
func (a watchControlAdapter) HasStore() bool                      { return a.st != nil }
func (a watchControlAdapter) Logf(f string, args ...any)          { a.s.logf(f, args...) }
func (a watchControlAdapter) StartSweep(c context.Context, t time.Time) {
	a.s.startParkWatchSweep(c, t)
}
func (a watchControlAdapter) LockWrite() func() {
	a.s.todos.writing.Lock()
	return a.s.todos.writing.Unlock
}
func (a watchControlAdapter) LookupWatch(id string, parkAt time.Time) (string, *db.ParkWatchCondition, time.Time, bool) {
	t, ok := a.s.todoNow(id)
	p := t.Supervision.parking()
	if !ok || t.DoneAt != nil || p == nil || !p.At.Equal(parkAt) || p.WatchStopped || p.Evidence == nil || p.Evidence.Watch == nil {
		return "", nil, time.Time{}, false
	}
	return t.ID, p.Evidence.Watch, p.Until, true
}
func (a watchControlAdapter) AuthorizeCheck(ctx context.Context, id string, parkAt time.Time, w *db.ParkWatchCondition) (bool, string, string, error) {
	t, ok := a.s.todoNow(id)
	p := t.Supervision.parking()
	if !ok || p == nil || !p.At.Equal(parkAt) {
		return false, "", "watch_inactive", nil
	}
	watch := *w
	a.s.parkWatchApprovedRisk(&watch)
	allowed, reason, err := a.s.authorizeParkWatchExecution(ctx, a.st, t, p, &watch)
	return allowed, watch.Risk, reason, err
}
func (a watchControlAdapter) PutWatch(ctx context.Context, row db.ParkWatchRow) error {
	return a.st.PutParkWatch(ctx, row)
}
func (a watchControlAdapter) StopLedger(ctx context.Context, id string, parkAt time.Time) error {
	cancelledWait := false
	_, changed, err := a.s.updateSupervision(ctx, id, func(v *Supervision) bool {
		held := v.parking()
		if held == nil || !held.At.Equal(parkAt) {
			return false
		}
		held.WatchStopped = true
		if held.AgentWait != nil && held.AgentWait.Outcome == "" {
			held.AgentWait.Outcome = agentWaitOutcomeCancelled
			held.ParkEndedAt = time.Now().UTC()
			cancelledWait = true
		}
		return true
	})
	if err == nil && changed && cancelledWait {
		a.s.startAgentWaitSweep(ctx, time.Now())
	}
	return err
}
func (a watchControlAdapter) ControlWatch(ctx context.Context, id string, parkAt time.Time, stop bool, now time.Time) (bool, error) {
	return a.st.ControlParkWatch(ctx, id, parkAt, stop, now)
}

func (s *Service) parkWatchRoutes() {
	for _, action := range []string{"check", "stop"} {
		taskRoutesOf(s).HandleWave0S1("POST /api/v1/todos/{id}/watch/"+action, func(w http.ResponseWriter, r *http.Request) {
			st, _ := s.store().(parkWatchStore)
			routinecheck.ServeWatchControl(w, r, action, watchControlAdapter{s: s, st: st})
		})
	}
}
