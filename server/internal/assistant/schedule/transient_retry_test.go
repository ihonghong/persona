package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestClassifyTransientErrorText(t *testing.T) {
	cases := []struct {
		name string
		text string
		want string
	}{
		{"transient 401 unauthorized", "API Error: 401 Unauthorized", "401"},
		{"transient 401 auth error", "HTTP 401 authentication_error: token refresh in progress", "401"},
		{"transient 401 token expired", "API Error: 401 token expired", "401"},
		{"permanent 401 invalid api key", "API Error: 401 invalid api key", ""},
		{"permanent 401 invalid x-api-key", "API Error: 401 invalid x-api-key", ""},
		{"permanent 401 missing api key", "API Error: 401 missing api key", ""},
		{"permanent 401 revoked", "API Error: 401 token revoked", ""},
		{"permanent 401 not logged in", "Not logged in (401) - Please run /login", ""},
		{"permanent bare invalid argument", "INVALID_ARGUMENT", ""},
		{"permanent 400 invalid argument", "400 INVALID_ARGUMENT: messages: text content blocks must be non-empty", ""},
		{"transient 429", "API Error: 429 Too Many Requests", "429"},
		{"transient rate limit text", "rate_limit exceeded, slow down", "429"},
		{"permanent 429 quota exhausted", "API Error: 429 quota_exhausted", ""},
		{"permanent 429 usage limit", "API Error: 429 usage limit reached", ""},
		{"transient 500", "API Error: 500 Internal Server Error", "5xx"},
		{"transient 502", "HTTP 502 Bad Gateway", "5xx"},
		{"transient 503", "API Error: 503 Service Unavailable", "5xx"},
		{"transient 504", "504 Gateway Timeout", "5xx"},
		{"transient 529 overloaded", "API Error: 529 overloaded", "5xx"},
		{"transient capacity", "No capacity available for model", "5xx"},
		{"transient 408 timeout", "HTTP 408 Request Timeout", "network"},
		{"transient connection reset", "read tcp: connection reset by peer", "network"},
		{"transient socket hang up", "socket hang up", "network"},
		{"transient stream disconnected", "stream disconnected unexpectedly", "network"},
		{"transient tls handshake timeout", "net/http: TLS handshake timeout", "network"},
		{"transient 502 wrapping upstream connection refused", "HTTP 502 Bad Gateway: upstream connect error: connection refused", "5xx"},
		{"local dns no such host", `Post "https://api.example.com/v1": dial tcp: lookup api.example.com: no such host`, ""},
		{"local dns enotfound", "API Error: Can't reach the API server — check your internet or DNS (ENOTFOUND)", ""},
		{"local dns localized gateway", "stream disconnected before completion: custom provider connection failed: DNS 解析失败", ""},
		{"local connection refused", "API Error: Connection refused — a firewall or proxy may be blocking it (ECONNREFUSED)", ""},
		{"local no route to host", "dial tcp 203.0.113.1:443: connect: no route to host", ""},
		{"local network unreachable", "dial tcp: connect: network is unreachable", ""},
		{"local proxy connect failed", `Post "https://api.example.com": proxyconnect tcp: dial tcp 127.0.0.1:7890: i/o timeout`, ""},
		{"local failed to open socket", "API Error: Can't reach the API server — check your internet or DNS (FailedToOpenSocket)", ""},
		{"permanent 400", "API Error: 400 invalid_request_error", ""},
		{"permanent 403", "API Error: 403 Forbidden", ""},
		{"permanent 404", "API Error: 404 model_not_found", ""},
		{"permanent 413", "API Error: 413 payload too large", ""},
		{"permanent 422", "API Error: 422 unprocessable entity", ""},
		{"permanent 501", "HTTP 501 Not Implemented", ""},
		{"permanent safeguards wrapping 500", "API Error: 500 The model's safeguards flagged this request", ""},
		{"permanent context length", "prompt is too long: context_length_exceeded", ""},
		{"permanent user abort", "request was aborted by user", ""},
		{"non-status digits 4010", "process 4010 exited cleanly", ""},
		{"non-status identifier pr401", "merged pr401", ""},
		{"non-status digits 5030", "port 5030 ready", ""},
		{"empty", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyTransientErrorText(tc.text); got != tc.want {
				t.Fatalf("ClassifyTransientErrorText(%q) = %q, want %q", tc.text, got, tc.want)
			}
		})
	}
}

func TestIsTransientTurnFailureClassification(t *testing.T) {
	cases := []struct {
		name        string
		sess        proto.Session
		sessionCode string
		textCode    string
		text        string
		want        bool
	}{
		{"transient 401 under TurnErrorUser", proto.Session{TurnErrorKind: proto.TurnErrorUser}, proto.TurnErrorAuthFailed, proto.TurnErrorAuthFailed, "API Error: 401 Unauthorized", true},
		{"permanent 401 invalid key under TurnErrorUser", proto.Session{TurnErrorKind: proto.TurnErrorUser}, proto.TurnErrorAuthFailed, proto.TurnErrorAuthFailed, "API Error: 401 invalid api key", false},
		{"not logged in code", proto.Session{TurnErrorKind: proto.TurnErrorUser}, proto.TurnErrorNotLoggedIn, proto.TurnErrorNotLoggedIn, "API Error: 401", false},
		{"TurnErrorUser quoting 503 rejected", proto.Session{TurnErrorKind: proto.TurnErrorUser}, "", "", "rejected request mentioning 503", false},
		{"transient 429", proto.Session{TurnErrorKind: proto.TurnErrorTransient}, proto.TurnErrorRateLimited, proto.TurnErrorRateLimited, "API Error: 429 Too Many Requests", true},
		{"usage limit rejected", proto.Session{TurnErrorKind: proto.TurnErrorUsageLimit}, proto.TurnErrorRateLimited, proto.TurnErrorRateLimited, "API Error: 429", false},
		{"transient 503", proto.Session{TurnErrorKind: proto.TurnErrorTransient}, proto.TurnErrorUpstreamUnavailable, "", "API Error: 503 Service Unavailable", true},
		{"model route rejected", proto.Session{}, proto.TurnErrorModelRoute, proto.TurnErrorModelRoute, "API Error: 503 model unavailable", false},
		{"stopped rejected", proto.Session{TurnErrorKind: proto.TurnErrorStopped}, "", "", "API Error: 503", false},
		{"unrecoverable rejected", proto.Session{TurnErrorKind: proto.TurnErrorUnrecoverable}, "", "", "API Error: 503", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isTransientTurnFailure(tc.sess, tc.sessionCode, tc.textCode, tc.text); got != tc.want {
				t.Fatalf("isTransientTurnFailure() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTransientBackoffDelayAndPolicyClamping(t *testing.T) {
	cases := []struct {
		name     string
		base     time.Duration
		maxDelay time.Duration
		attempt  int
		want     time.Duration
	}{
		{"first retry", 5 * time.Second, 60 * time.Second, 1, 5 * time.Second},
		{"second retry", 5 * time.Second, 60 * time.Second, 2, 10 * time.Second},
		{"third retry", 5 * time.Second, 60 * time.Second, 3, 20 * time.Second},
		{"fourth retry", 5 * time.Second, 60 * time.Second, 4, 40 * time.Second},
		{"capped fifth retry", 5 * time.Second, 60 * time.Second, 5, 60 * time.Second},
		{"overflow safe large attempt", 5 * time.Second, 60 * time.Second, 100, 60 * time.Second},
		{"watch ladder 1", 3 * time.Minute, 15 * time.Minute, 1, 3 * time.Minute},
		{"watch ladder 2", 3 * time.Minute, 15 * time.Minute, 2, 6 * time.Minute},
		{"watch ladder 3", 3 * time.Minute, 15 * time.Minute, 3, 12 * time.Minute},
		{"watch ladder cap", 3 * time.Minute, 15 * time.Minute, 4, 15 * time.Minute},
		{"non-positive attempt falls back to base", 10 * time.Second, 30 * time.Second, 0, 10 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := TransientBackoffDelay(tc.base, tc.maxDelay, tc.attempt); got != tc.want {
				t.Fatalf("TransientBackoffDelay(%v, %v, %d) = %v, want %v", tc.base, tc.maxDelay, tc.attempt, got, tc.want)
			}
		})
	}

	c := New(nil)
	if def := c.transientRetryPolicy(); def.dispatchMaxRetries != DefaultTransientMaxRetries || def.watchMaxRetries != 0 {
		t.Fatalf("default policy = %+v, want dispatchMaxRetries=%d watchMaxRetries=0", def, DefaultTransientMaxRetries)
	}
	c.SetTransientRetryPolicy(99, 77, 2*time.Second, 10*time.Second, time.Minute, 5*time.Minute)
	if got := c.transientRetryPolicy(); got.dispatchMaxRetries != MaxTransientMaxRetries || got.watchMaxRetries != MaxTransientMaxRetries {
		t.Fatalf("clamped policy = %+v, want %d/%d", got, MaxTransientMaxRetries, MaxTransientMaxRetries)
	}
	c.SetTransientRetryPolicy(-5, -2, 0, 0, 0, 0)
	if got := c.transientRetryPolicy(); got.dispatchMaxRetries != 0 || got.watchMaxRetries != 0 || got.canRetryDispatch(false, 0) || got.canRetryWatch(false, 0) {
		t.Fatalf("negative maxRetries should disable retries: %+v", got)
	}
}

type transientTestHost struct {
	Host
	t      *testing.T
	base   *platformtest.FakeBase
	models *models.Component

	runCtxMu sync.Mutex
	runCtx   context.Context
	stopping atomic.Bool

	mu          sync.Mutex
	sendErrs    []error
	sendTimes   []time.Time
	sendOnceIDs []string
	onSend      func(attempt int, params map[string]any) error
	items       []proto.Item
	readTurn    func(context.Context) bool
	pushes      []assistantwire.Notification
	sendUnknown func(error) bool
}

func newTransientHarness(t *testing.T, taskID string, runCtx context.Context, sessions ...proto.Session) (*Component, *transientTestHost, *platformtest.FakeBase) {
	t.Helper()
	base := platformtest.NewBase(t)
	base.SetDevices(assistantwire.Device{ID: "mac", Name: "mac", Online: true})
	if len(sessions) > 0 {
		base.SetSessions("mac", sessions...)
	}
	mh := &busyModelsHost{store: base.MemStore(), taskID: taskID}
	if runCtx == nil {
		runCtx = context.Background()
	}
	watchCtx, stopWatchers := context.WithCancel(runCtx)
	h := &transientTestHost{
		t:      t,
		base:   base,
		models: models.New(mh),
		runCtx: watchCtx,
	}
	c := NewWithFeatures(h, nil, nil, h.PushRoutine)
	c.sched.Loaded = true
	// Cleanup is outside the bubble, so it can only cancel as a backstop. Each test also waits inside its bubble.
	t.Cleanup(stopWatchers)
	c.setTransientRandForTest(func(int64) int64 { return 0 })
	return c, h, base
}

func (h *transientTestHost) RunCtx() context.Context {
	h.runCtxMu.Lock()
	defer h.runCtxMu.Unlock()
	if h.runCtx != nil {
		return h.runCtx
	}
	return h.base.RunCtx()
}

func (h *transientTestHost) Store() platform.Store              { return h.base.Store() }
func (h *transientTestHost) Lang(ctx context.Context) i18n.Lang { return h.base.Lang(ctx) }
func (h *transientTestHost) Location(ctx context.Context) *time.Location {
	return h.base.Location(ctx)
}
func (h *transientTestHost) Hello(ctx context.Context) assistantwire.Hello { return h.base.Hello(ctx) }
func (h *transientTestHost) Logf(format string, args ...any)               { h.t.Logf(format, args...) }
func (h *transientTestHost) Publish(ctx context.Context)                   { h.base.Publish(ctx) }
func (h *transientTestHost) Event(ctx context.Context, ev map[string]any)  { h.base.Event(ctx, ev) }
func (h *transientTestHost) Session(ctx context.Context, machine, id string) (proto.Session, bool) {
	return h.base.Session(ctx, machine, id)
}
func (h *transientTestHost) DecoratedSession(machine, id string) (proto.Session, bool) {
	return h.base.DecoratedSession(machine, id)
}
func (h *transientTestHost) NodeSession(machine, id string) (proto.Session, bool) {
	return h.base.Session(context.Background(), machine, id)
}
func (h *transientTestHost) Device(ctx context.Context, id string) (assistantwire.Device, bool) {
	return h.base.Device(ctx, id)
}
func (h *transientTestHost) KnownMain(context.Context) (string, bool) { return "main-chat", true }
func (h *transientTestHost) OwnerHold(time.Time) func(Task, time.Time) time.Duration {
	return noOwnerHold
}
func (h *transientTestHost) Models() *models.Component                    { return h.models }
func (h *transientTestHost) DefaultPermissionMode(context.Context) string { return "default" }
func (h *transientTestHost) TaskKnowledge(context.Context) (string, bool) { return "", false }
func (h *transientTestHost) IsStopping() bool                             { return h.stopping.Load() }
func (h *transientTestHost) StoreInstalled() bool                         { return true }
func (h *transientTestHost) SnapshotOld()                                 {}
func (h *transientTestHost) PublishSessions(string)                       {}
func (h *transientTestHost) NoteReportTurn(string)                        {}
func (h *transientTestHost) NoteAsked(string)                             {}
func (h *transientTestHost) ClearConversationOriginDevice(string)         {}
func (h *transientTestHost) DirectionClearInProgress(context.Context, string, string) bool {
	return false
}
func (h *transientTestHost) DirectionTaskPrompt(_ context.Context, t Task, due, now time.Time, loc *time.Location, manual, kb bool) string {
	return TaskPrompt(t, due, now, loc, manual, kb, false)
}
func (h *transientTestHost) SendModel(context.Context, string, string, map[string]any, i18n.Lang) error {
	return nil
}

func (h *transientTestHost) StartTaskConversation(ctx context.Context, task Task, text string, ex TaskExecution, newSessionID string) (proto.Session, error) {
	machine := ex.MachineID
	if machine == "" {
		machine = task.RunMachineID
	}
	if machine == "" {
		machine = "mac"
	}
	sid := task.RunSessionID
	if sid == "" {
		sid = task.LastSessionID
	}
	if task.FreshEachRun || sid == "" {
		sid = newSessionID
	}
	if sid == "" {
		h.mu.Lock()
		sid = fmt.Sprintf("session-%d", len(h.sendTimes)+1)
		h.mu.Unlock()
	}
	params := map[string]any{"session_id": sid, "text": text, "message_source": TaskMessageSource(task)}
	err := h.Call(ctx, machine, assistantwire.DeviceAssistantSend, params, nil)
	sess := proto.Session{MachineID: machine, SessionID: sid, Assistant: true, Status: proto.StatusWorking, State: proto.StateWorking}
	if err == nil {
		h.mu.Lock()
		h.items = append(h.items, proto.Item{ID: fmt.Sprintf("task-prompt-%d", len(h.sendTimes)), Role: "user", Kind: proto.KindText,
			Text: prompts.MessageSourceText(text, TaskMessageSource(task)), TS: time.Now().UTC()})
		h.mu.Unlock()
		h.base.SetSessions(machine, sess)
	}
	return sess, err
}
func (h *transientTestHost) ValidateTaskSelections(context.Context, string, string, map[string]any, bool) error {
	return nil
}
func (h *transientTestHost) ScheduledWake(string, time.Time)                         {}
func (h *transientTestHost) ObserveStoreWriteErr(error)                              {}
func (h *transientTestHost) Muted(string, string) bool                               { return false }
func (h *transientTestHost) ExitRedact(context.Context, string, string, string) bool { return false }
func (h *transientTestHost) WaitKey(string, string, proto.Session) string            { return "wait-key" }
func (h *transientTestHost) WebBase(ctx context.Context) string                      { return h.base.WebBase(ctx) }
func (h *transientTestHost) AppCall(ctx context.Context, app, method string, params, out any) error {
	return h.base.AppCall(ctx, app, method, params, out)
}
func (h *transientTestHost) RunRetry() time.Duration       { return 0 }
func (h *transientTestHost) LoadWork(context.Context) bool { return true }
func (h *transientTestHost) ErrNotReady() error            { return nil }
func (h *transientTestHost) ScheduleFailureTarget(context.Context, Task) (string, bool) {
	return "", false
}
func (h *transientTestHost) GateRun(context.Context, Task) error                         { return nil }
func (h *transientTestHost) RetargetFormerMainTask(context.Context, *Task, *ScheduleRun) {}
func (h *transientTestHost) PrepareWorkoutRun(_ context.Context, t Task) (Task, WorkoutRouting, error) {
	return t, WorkoutRouting{}, nil
}
func (h *transientTestHost) SettingsMachineID(context.Context) string { return "mac" }
func (h *transientTestHost) MachineFallbackScheduleMachine(_ context.Context, machine string, _ time.Time) string {
	if machine == "" {
		return "mac"
	}
	return machine
}
func (h *transientTestHost) PrepareSpace(context.Context, string, string) (string, error) {
	return "", nil
}
func (h *transientTestHost) TitleFixed(string, string, time.Time, string) {}
func (h *transientTestHost) WorkEntry([2]string) (db.SessionWork, bool) {
	return db.SessionWork{}, false
}
func (h *transientTestHost) TransientTriageOn(context.Context) bool { return false }
func (h *transientTestHost) QuietRow(proto.Session) func(proto.Session) bool {
	return func(proto.Session) bool { return false }
}
func (h *transientTestHost) QuietRowAt(int64, time.Time) func(proto.Session) bool {
	return func(proto.Session) bool { return false }
}
func (h *transientTestHost) SameTurn(proto.Session, time.Time) bool { return false }
func (h *transientTestHost) StateWithBackground(_ string, c proto.Session) (string, bool) {
	return c.State, true
}
func (h *transientTestHost) AgentState(c proto.Session, _ time.Time) string { return c.State }
func (h *transientTestHost) ManagerCardsOf(string, string) (int, bool)      { return 0, false }
func (h *transientTestHost) SendUnknown(err error) bool {
	if h.sendUnknown != nil {
		return h.sendUnknown(err)
	}
	return err != nil && !errors.Is(err, rpc.ErrNotSent)
}
func (h *transientTestHost) LastTurnItems(ctx context.Context, _, _ string) ([]proto.Item, bool) {
	if h.readTurn != nil && !h.readTurn(ctx) {
		return nil, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.items) == 0 {
		return nil, false
	}
	out := make([]proto.Item, len(h.items))
	copy(out, h.items)
	return out, true
}
func (h *transientTestHost) PushRoutine(_ context.Context, _ string, n assistantwire.Notification, _, _, _ string, _ assistantwire.NotificationRunStatus, _ string, _ bool) error {
	h.mu.Lock()
	h.pushes = append(h.pushes, n)
	h.mu.Unlock()
	return nil
}
func (h *transientTestHost) recordSentPrompt(before []proto.Item, attempt int, params map[string]any) {
	text, _ := params["text"].(string)
	source, _ := params["message_source"].(*proto.MessageSource)
	prompt := proto.Item{ID: fmt.Sprintf("sent-%d", attempt+1), Role: "user", Kind: proto.KindText,
		Text: prompts.MessageSourceText(text, source), TS: time.Now().UTC()}
	h.mu.Lock()
	defer h.mu.Unlock()
	unchanged := len(before) == len(h.items)
	if unchanged {
		for i := range before {
			if before[i].ID != h.items[i].ID {
				unchanged = false
				break
			}
		}
	}
	if unchanged {
		return // the callback produced no turn yet; keep lagging-input attribution under the test's control
	}
	for _, it := range h.items {
		if it.Role == "user" && it.Text == prompt.Text {
			return // a callback that already recorded the exact sent prompt must not duplicate it
		}
	}
	at := 0
	if len(before) > 0 && len(h.items) >= len(before) {
		prefix := true
		for i := range before {
			if before[i].ID != h.items[i].ID {
				prefix = false
				break
			}
		}
		if prefix {
			at = len(before) // the callback appended this turn's output to the retained history
		}
	}
	h.items = append(h.items, proto.Item{})
	copy(h.items[at+1:], h.items[at:])
	h.items[at] = prompt
}

func (h *transientTestHost) Call(_ context.Context, _ string, method string, params any, out any) error {
	switch method {
	case assistantwire.DeviceSessionItems:
		h.mu.Lock()
		items := make([]proto.Item, len(h.items))
		copy(items, h.items)
		h.mu.Unlock()
		if out != nil {
			b, _ := json.Marshal(map[string]any{"items": items})
			_ = json.Unmarshal(b, out)
		}
		return nil
	case assistantwire.DeviceLaunchersList:
		raw, _ := json.Marshal(map[string]any{"launchers": []proto.Launcher{{Name: "claude", Agent: "claude", Source: "zshrc", BuiltinCompanion: true, Assistant: true}}})
		return json.Unmarshal(raw, out)
	case assistantwire.DeviceLaunchersModels:
		raw, _ := json.Marshal(proto.LauncherModels{Agent: "claude", Models: []proto.AgentModel{{ID: "test-model", Efforts: []string{"low"}}}})
		return json.Unmarshal(raw, out)
	case assistantwire.DeviceLaunchersModelCheck:
		raw, _ := json.Marshal(map[string]any{"agent": "claude"})
		return json.Unmarshal(raw, out)
	case assistantwire.DeviceAssistantSend:
		pm, _ := params.(map[string]any)
		h.mu.Lock()
		attempt := len(h.sendTimes)
		h.sendTimes = append(h.sendTimes, time.Now())
		if onceID, _ := pm["once_id"].(string); onceID != "" {
			h.sendOnceIDs = append(h.sendOnceIDs, onceID)
		}
		onSend := h.onSend
		before := append([]proto.Item(nil), h.items...)
		var err error
		if attempt < len(h.sendErrs) {
			err = h.sendErrs[attempt]
		}
		h.mu.Unlock()
		if onSend != nil {
			err = onSend(attempt, pm)
		}
		if err == nil || h.SendUnknown(err) {
			h.recordSentPrompt(before, attempt, pm)
		}
		return err
	default:
		return nil
	}
}

func (h *transientTestHost) pushList() []assistantwire.Notification {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]assistantwire.Notification, len(h.pushes))
	copy(out, h.pushes)
	return out
}

func (h *transientTestHost) sendRecords() ([]time.Time, []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	times := make([]time.Time, len(h.sendTimes))
	copy(times, h.sendTimes)
	ids := make([]string, len(h.sendOnceIDs))
	copy(ids, h.sendOnceIDs)
	return times, ids
}

func (h *transientTestHost) setItems(items ...proto.Item) {
	h.mu.Lock()
	h.items = items
	h.mu.Unlock()
}

func confirmedUnsentRPC(code, msg string) error {
	raw, _ := json.Marshal(map[string]any{"delivered": "none"})
	return &rpc.Error{Code: code, Message: msg, Data: raw}
}

func TestPreDeliveryTransientRetrySucceedsTable(t *testing.T) {
	cases := []struct {
		name   string
		repeat string
		errs   []error
	}{
		{
			name:   "recurring 401 auth jitter recovers on 3rd attempt",
			repeat: RepeatInterval,
			errs: []error{
				rpc.NotSent(errors.New("HTTP 401 Unauthorized")),
				confirmedUnsentRPC("upstream_401", "API Error: 401 token expired"),
			},
		},
		{
			name:   "recurring 429 rate limit recovers",
			repeat: RepeatInterval,
			errs: []error{
				rpc.NotSent(errors.New("HTTP 429 Too Many Requests")),
				rpc.NotSent(errors.New("rate_limit exceeded")),
			},
		},
		{
			name:   "recurring 502 and 503 recover",
			repeat: RepeatInterval,
			errs: []error{
				confirmedUnsentRPC("upstream_502", "502 Bad Gateway"),
				confirmedUnsentRPC("upstream_503", "503 Service Unavailable"),
			},
		},
		{
			name:   "one-off 504 and network reset recover",
			repeat: RepeatOnce,
			errs: []error{
				rpc.NotSent(errors.New("504 Gateway Timeout")),
				rpc.NotSent(errors.New("read tcp: connection reset by peer")),
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				runCtx, cancel := context.WithCancel(context.Background())
				defer func() { cancel(); synctest.Wait() }()
				sess := proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusDone, State: proto.StateIdle, Assistant: true}
				c, h, _ := newTransientHarness(t, "job", runCtx, sess)
				c.SetTurnPoll(time.Second)
				c.SetTransientRetryPolicy(3, 0, 5*time.Second, 60*time.Second, time.Minute, 5*time.Minute)
				h.sendErrs = tc.errs
				h.setItems(proto.Item{ID: "ok-1", Role: "assistant", Kind: proto.KindText, Text: "All good."})

				now := time.Now().UTC()
				task := Task{
					ID: "job", Title: "Health check", Prompt: "Check status", Repeat: tc.repeat,
					EveryMinutes: 30, At: now.Add(-time.Minute), Enabled: tc.repeat != RepeatOnce,
					MachineID: "mac", SessionID: "chat-1", LastRun: now,
				}
				c.sched.Tasks = []Task{task}

				gotSess, err := c.RunTask(task, now, now, false, false)
				if err != nil {
					t.Fatalf("RunTask failed despite transient recovery: %v", err)
				}
				if gotSess.SessionID != "chat-1" {
					t.Fatalf("session = %+v, want chat-1", gotSess)
				}
				times, onceIDs := h.sendRecords()
				if len(times) != 3 {
					t.Fatalf("send attempts = %d, want 3", len(times))
				}
				// Verify exponential backoff gaps: 5s then 10s.
				if gap1 := times[1].Sub(times[0]); gap1 != 5*time.Second {
					t.Fatalf("first backoff = %v, want 5s", gap1)
				}
				if gap2 := times[2].Sub(times[1]); gap2 != 10*time.Second {
					t.Fatalf("second backoff = %v, want 10s", gap2)
				}
				// Verify idempotency key remained identical across retries.
				if len(onceIDs) != 3 || onceIDs[0] == "" || onceIDs[0] != onceIDs[1] || onceIDs[1] != onceIDs[2] {
					t.Fatalf("once_id changed across retries: %v", onceIDs)
				}
				// Let watcher settle cleanly inside synctest bubble.
				<-time.After(4 * time.Second)
				synctest.Wait()
				if pushes := h.pushList(); len(pushes) != 0 {
					t.Fatalf("transient recovery emitted premature failure notifications: %+v", pushes)
				}
				runs := busyTaskRuns(c, "job")
				if len(runs) != 1 || runs[0].Status != RunOK {
					t.Fatalf("runs = %+v, want single RunOK", runs)
				}
				cancel()
				synctest.Wait()
			})
		})
	}
}

func TestPreDeliveryTransientRetryExhaustionNotifiesOnce(t *testing.T) {
	for _, repeat := range []string{RepeatInterval, RepeatOnce} {
		t.Run(repeat, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				runCtx, cancel := context.WithCancel(context.Background())
				defer func() { cancel(); synctest.Wait() }()
				sess := proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusDone, State: proto.StateIdle, Assistant: true}
				c, h, _ := newTransientHarness(t, "job", runCtx, sess)
				c.SetTransientRetryPolicy(3, 0, 5*time.Second, 15*time.Second, time.Minute, 5*time.Minute)
				h.onSend = func(int, map[string]any) error {
					return rpc.NotSent(errors.New("HTTP 503 Service Unavailable"))
				}

				now := time.Now().UTC()
				task := Task{
					ID: "job", Title: "Nightly check", Prompt: "Check status", Repeat: repeat,
					EveryMinutes: 60, At: now.Add(-time.Minute), Enabled: repeat != RepeatOnce,
					MachineID: "mac", SessionID: "chat-1", LastRun: now,
				}
				c.sched.Tasks = []Task{task}

				_, err := c.RunTask(task, now, now, false, false)
				if err == nil {
					t.Fatal("expected terminal error after exhausting retries")
				}
				times, _ := h.sendRecords()
				if len(times) != 4 { // initial + 3 retries
					t.Fatalf("attempts = %d, want 4", len(times))
				}
				// Verify capped exponential backoff: 5s, 10s, 15s (capped at 15s instead of 20s).
				if g1, g2, g3 := times[1].Sub(times[0]), times[2].Sub(times[1]), times[3].Sub(times[2]); g1 != 5*time.Second || g2 != 10*time.Second || g3 != 15*time.Second {
					t.Fatalf("backoff gaps = (%v, %v, %v), want (5s, 10s, 15s)", g1, g2, g3)
				}
				// Advance well past RunRetryDelay to confirm no stacked one-off retry fires after exhaustion.
				<-time.After(2 * RunRetryDelay)
				synctest.Wait()
				if timesAfter, _ := h.sendRecords(); len(timesAfter) != 4 {
					t.Fatalf("extra retry fired after transient budget exhausted: %d", len(timesAfter))
				}
				if pushes := h.pushList(); len(pushes) != 1 {
					t.Fatalf("failure notifications = %d, want exactly 1: %+v", len(pushes), pushes)
				}
				runs := busyTaskRuns(c, "job")
				if len(runs) != 1 || runs[0].Status != RunFailed || !runs[0].Retried {
					t.Fatalf("terminal run = %+v, want 1 RunFailed with Retried=true", runs)
				}
				cancel()
				synctest.Wait()
			})
		})
	}
}

func TestPreDeliveryNonRetryableAndUnknownNeverRetry(t *testing.T) {
	uncertainYes, _ := json.Marshal(map[string]any{"delivered": "yes"})
	uncertainUnknown, _ := json.Marshal(map[string]any{"delivered": "unknown"})
	cases := []struct {
		name string
		err  error
	}{
		{"400 bad request", rpc.NotSent(errors.New("API Error: 400 invalid_request_error"))},
		{"403 forbidden", rpc.NotSent(errors.New("API Error: 403 Forbidden"))},
		{"404 model not found", rpc.NotSent(errors.New("API Error: 404 model_not_found"))},
		{"401 invalid api key", rpc.NotSent(errors.New("API Error: 401 invalid api key"))},
		{"not logged in", rpc.NotSent(errors.New("Not logged in - Please run /login"))},
		{"uncertain 503 without delivered=none", errors.New("HTTP 503 Service Unavailable")},
		{"delivered=yes with 503", &rpc.Error{Code: "upstream_503", Message: "503 Service Unavailable", Data: uncertainYes}},
		{"delivered=unknown with 429", &rpc.Error{Code: "upstream_429", Message: "429 Too Many Requests", Data: uncertainUnknown}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				runCtx, cancel := context.WithCancel(context.Background())
				defer func() { cancel(); synctest.Wait() }()
				sess := proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusDone, State: proto.StateIdle, Assistant: true}
				c, h, _ := newTransientHarness(t, "job", runCtx, sess)
				c.SetTransientRetryPolicy(3, 0, 5*time.Second, 60*time.Second, time.Minute, 5*time.Minute)
				h.sendErrs = []error{tc.err}

				now := time.Now().UTC()
				task := Task{
					ID: "job", Title: "Patrol", Prompt: "Check", Repeat: RepeatInterval,
					EveryMinutes: 30, Enabled: true, MachineID: "mac", SessionID: "chat-1", LastRun: now,
				}
				c.sched.Tasks = []Task{task}

				if _, err := c.RunTask(task, now, now, false, false); err == nil {
					t.Fatal("expected error")
				}
				if times, _ := h.sendRecords(); len(times) != 1 {
					t.Fatalf("attempts = %d, want 1 (must not retry %s)", len(times), tc.name)
				}
				cancel()
				synctest.Wait()
			})
		})
	}
}

func TestPreDeliveryTransientRetryContextCancelExitsImmediately(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		sess := proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusDone, State: proto.StateIdle, Assistant: true}
		c, h, _ := newTransientHarness(t, "job", runCtx, sess)
		c.SetTransientRetryPolicy(3, 0, 10*time.Minute, 30*time.Minute, time.Minute, 5*time.Minute)
		h.onSend = func(int, map[string]any) error {
			return rpc.NotSent(errors.New("HTTP 503 Service Unavailable"))
		}

		now := time.Now().UTC()
		task := Task{
			ID: "job", Title: "Patrol", Prompt: "Check", Repeat: RepeatInterval,
			EveryMinutes: 30, Enabled: true, MachineID: "mac", SessionID: "chat-1", LastRun: now,
		}
		c.sched.Tasks = []Task{task}

		done := make(chan error, 1)
		go func() {
			_, err := c.RunTask(task, now, now, false, false)
			done <- err
		}()
		synctest.Wait()

		start := time.Now()
		cancel()
		synctest.Wait()

		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("err = %v, want context.Canceled", err)
			}
		default:
			t.Fatal("RunTask did not exit immediately when context was cancelled during backoff")
		}
		if elapsed := time.Since(start); elapsed >= time.Second {
			t.Fatalf("cancellation waited %v, want immediate exit", elapsed)
		}
		if times, _ := h.sendRecords(); len(times) != 1 {
			t.Fatalf("attempts = %d, want 1", len(times))
		}
	})
}

func TestPreDeliveryTransientRetryCancelledByTaskChange(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(c *Component, now time.Time)
	}{
		{
			name: "task deleted during backoff",
			mutate: func(c *Component, _ time.Time) {
				c.sched.Mu.Lock()
				c.sched.Tasks = nil
				c.sched.Mu.Unlock()
			},
		},
		{
			name: "recurring task disabled during backoff",
			mutate: func(c *Component, _ time.Time) {
				c.sched.Mu.Lock()
				c.sched.Tasks[0].Enabled = false
				c.sched.Mu.Unlock()
			},
		},
		{
			name: "manual run started during backoff",
			mutate: func(c *Component, now time.Time) {
				c.sched.Mu.Lock()
				c.sched.Tasks[0].LastRun = now.Add(time.Second)
				c.sched.Mu.Unlock()
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				runCtx, cancel := context.WithCancel(context.Background())
				defer func() { cancel(); synctest.Wait() }()
				sess := proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusDone, State: proto.StateIdle, Assistant: true}
				c, h, _ := newTransientHarness(t, "job", runCtx, sess)
				c.SetTransientRetryPolicy(3, 0, 10*time.Second, 60*time.Second, time.Minute, 5*time.Minute)
				h.sendErrs = []error{rpc.NotSent(errors.New("HTTP 429 Too Many Requests"))}

				now := time.Now().UTC()
				task := Task{
					ID: "job", Title: "Patrol", Prompt: "Check", Repeat: RepeatInterval,
					EveryMinutes: 30, Enabled: true, MachineID: "mac", SessionID: "chat-1", LastRun: now,
				}
				c.sched.Tasks = []Task{task}

				done := make(chan error, 1)
				go func() {
					_, err := c.RunTask(task, now, now, false, false)
					done <- err
				}()
				synctest.Wait()

				tc.mutate(c, now)
				<-time.After(11 * time.Second)
				synctest.Wait()

				select {
				case <-done:
				default:
					t.Fatal("RunTask did not stop after task state changed")
				}
				if times, _ := h.sendRecords(); len(times) != 1 {
					t.Fatalf("attempts = %d, want 1 (must not send duplicate after %s)", len(times), tc.name)
				}
				cancel()
				synctest.Wait()
			})
		})
	}
}

func TestWatchScheduledRunTransientRetrySucceedsTable(t *testing.T) {
	cases := []struct {
		name    string
		errText string
		errKind string
		errCode string
	}{
		{"transient 401 auth jitter", "API Error: 401 Unauthorized", proto.TurnErrorUser, proto.TurnErrorAuthFailed},
		{"transient 429 rate limit", "API Error: 429 Too Many Requests", proto.TurnErrorTransient, proto.TurnErrorRateLimited},
		{"transient 503 unavailable", "API Error: 503 Service Unavailable", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				runCtx, cancel := context.WithCancel(context.Background())
				defer func() { cancel(); synctest.Wait() }()
				now := time.Now().UTC()
				sess := proto.Session{
					MachineID: "mac", SessionID: "chat-1", Assistant: true,
					Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: now,
				}
				c, h, base := newTransientHarness(t, "job", runCtx, sess)
				c.SetTurnPoll(time.Second)
				c.SetTransientRetryPolicy(3, 3, 5*time.Second, 30*time.Second, 30*time.Second, 2*time.Minute)

				task := Task{
					ID: "job", Title: "Routine", Prompt: "Check status", Repeat: RepeatInterval,
					EveryMinutes: 60, Enabled: true, MachineID: "mac", SessionID: "chat-1", LastRun: now,
				}
				c.sched.Tasks = []Task{task}
				run := ScheduleRun{
					ID: "run_0", Kind: "routine", RefID: task.ID, Title: task.Title,
					Due: now, At: now, Of: now, Status: RunOK, MachineID: "mac", SessionID: "chat-1",
				}
				c.sched.Runs = []ScheduleRun{run}

				// Retry 1 (send attempt 0) fails transiently again; retry 2 (send attempt 1) succeeds.
				h.onSend = func(attempt int, _ map[string]any) error {
					if attempt == 0 {
						h.setItems(proto.Item{ID: "err-2", Role: "assistant", Kind: proto.KindText, Text: tc.errText})
						base.SetSessions("mac", proto.Session{
							MachineID: "mac", SessionID: "chat-1", Assistant: true,
							Status: proto.StatusDone, State: proto.StateIdle,
							TurnError: tc.errText, TurnErrorKind: tc.errKind, TurnErrorCode: tc.errCode,
							UpdatedAt: time.Now().UTC(),
						})
					} else {
						h.setItems(proto.Item{ID: "ok-final", Role: "assistant", Kind: proto.KindText, Text: "Recovered cleanly."})
						base.SetSessions("mac", proto.Session{
							MachineID: "mac", SessionID: "chat-1", Assistant: true,
							Status: proto.StatusDone, State: proto.StateIdle,
							LastText: "Recovered cleanly.", UpdatedAt: time.Now().UTC(),
						})
					}
					return nil
				}

				watchDone := make(chan struct{})
				go func() {
					defer close(watchDone)
					c.WatchScheduledRun(run, task, assistantwire.Device{ID: "mac", Name: "mac", Online: true})
				}()
				synctest.Wait()
				<-time.After(2 * time.Second)
				synctest.Wait()

				// End initial turn with transient error.
				h.setItems(proto.Item{ID: "err-1", Role: "assistant", Kind: proto.KindText, Text: tc.errText})
				base.SetSessions("mac", proto.Session{
					MachineID: "mac", SessionID: "chat-1", Assistant: true,
					Status: proto.StatusDone, State: proto.StateIdle,
					TurnError: tc.errText, TurnErrorKind: tc.errKind, TurnErrorCode: tc.errCode,
					UpdatedAt: time.Now().UTC(),
				})
				<-time.After(3 * time.Second)
				synctest.Wait()

				// Before 30s backoff expires: retry #1 must not have dispatched yet, and no failure push was sent.
				<-time.After(20 * time.Second)
				synctest.Wait()
				if times, _ := h.sendRecords(); len(times) != 0 {
					t.Fatalf("retry #1 dispatched prematurely: %d", len(times))
				}
				if pushes := h.pushList(); len(pushes) != 0 {
					t.Fatalf("premature failure push during transient retry: %+v", pushes)
				}

				// Past 30s: retry #1 dispatches (and fails transiently, arming 60s exponential backoff).
				<-time.After(15 * time.Second)
				synctest.Wait()
				if times, _ := h.sendRecords(); len(times) != 1 {
					t.Fatalf("expected retry #1 after 30s, got sends=%d", len(times))
				}

				// 40s into retry #2's 60s backoff: must NOT have dispatched yet (proves 2x exponential growth).
				<-time.After(40 * time.Second)
				synctest.Wait()
				if times, _ := h.sendRecords(); len(times) != 1 {
					t.Fatalf("retry #2 dispatched before 60s exponential backoff: sends=%d", len(times))
				}

				// Past 60s backoff: retry #2 dispatches and succeeds.
				<-time.After(30 * time.Second)
				synctest.Wait()
				if times, _ := h.sendRecords(); len(times) != 2 {
					t.Fatalf("expected retry #2 after 60s backoff, got sends=%d", len(times))
				}
				if pushes := h.pushList(); len(pushes) != 0 {
					t.Fatalf("recovered run still emitted failure notifications: %+v", pushes)
				}
				c.sched.Mu.Lock()
				gotTask := c.sched.Tasks[0]
				c.sched.Mu.Unlock()
				if gotTask.LastStatus != RunOK || gotTask.DeterministicFails != 0 || !gotTask.FailureBackoffUntil.IsZero() {
					t.Fatalf("recovered task state = (status=%q, detFails=%d, backoff=%v), want ok/0/zero",
						gotTask.LastStatus, gotTask.DeterministicFails, gotTask.FailureBackoffUntil)
				}
				cancel()
				synctest.Wait()
			})
		})
	}
}

func TestWatchScheduledRunTransientRetryExhaustedReportsOnce(t *testing.T) {
	cases := []struct {
		name         string
		errText      string
		errKind      string
		errCode      string
		wantDetFails int
	}{
		{"persistent 401 arms deterministic backoff after cap", "API Error: 401 Unauthorized", proto.TurnErrorUser, proto.TurnErrorAuthFailed, 1},
		{"persistent 503 reports terminal failure once", "API Error: 503 Service Unavailable", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable, 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				runCtx, cancel := context.WithCancel(context.Background())
				defer func() { cancel(); synctest.Wait() }()
				now := time.Now().UTC()
				sess := proto.Session{
					MachineID: "mac", SessionID: "chat-1", Assistant: true,
					Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: now,
				}
				c, h, base := newTransientHarness(t, "job", runCtx, sess)
				c.SetTurnPoll(time.Second)
				c.SetTransientRetryPolicy(2, 2, 5*time.Second, 30*time.Second, 10*time.Second, 30*time.Second)

				task := Task{
					ID: "job", Title: "Routine", Prompt: "Check status", Repeat: RepeatInterval,
					EveryMinutes: 60, Enabled: true, MachineID: "mac", SessionID: "chat-1", LastRun: now,
				}
				c.sched.Tasks = []Task{task}
				run := ScheduleRun{
					ID: "run_0", Kind: "routine", RefID: task.ID, Title: task.Title,
					Due: now, At: now, Of: now, Status: RunOK, MachineID: "mac", SessionID: "chat-1",
				}
				c.sched.Runs = []ScheduleRun{run}

				var itemSeq atomic.Int32
				h.onSend = func(_ int, _ map[string]any) error {
					id := "err-" + string(rune('a'+itemSeq.Add(1)))
					h.setItems(proto.Item{ID: id, Role: "assistant", Kind: proto.KindText, Text: tc.errText})
					base.SetSessions("mac", proto.Session{
						MachineID: "mac", SessionID: "chat-1", Assistant: true,
						Status: proto.StatusDone, State: proto.StateIdle,
						TurnError: tc.errText, TurnErrorKind: tc.errKind, TurnErrorCode: tc.errCode,
						UpdatedAt: time.Now().UTC(),
					})
					return nil
				}

				go c.WatchScheduledRun(run, task, assistantwire.Device{ID: "mac", Name: "mac", Online: true})
				synctest.Wait()
				<-time.After(2 * time.Second)
				synctest.Wait()

				// Initial failure -> retry #1 after 10s -> retry #2 after 20s -> exhausted -> terminal failure notice.
				h.setItems(proto.Item{ID: "err-0", Role: "assistant", Kind: proto.KindText, Text: tc.errText})
				base.SetSessions("mac", proto.Session{
					MachineID: "mac", SessionID: "chat-1", Assistant: true,
					Status: proto.StatusDone, State: proto.StateIdle,
					TurnError: tc.errText, TurnErrorKind: tc.errKind, TurnErrorCode: tc.errCode,
					UpdatedAt: time.Now().UTC(),
				})
				<-time.After(2 * time.Minute)
				synctest.Wait()

				if times, _ := h.sendRecords(); len(times) != 2 {
					t.Fatalf("retry sends = %d, want 2 (bounded by maxRetries=2)", len(times))
				}
				if pushes := h.pushList(); len(pushes) != 1 {
					t.Fatalf("terminal failure notifications = %d, want 1: %+v", len(pushes), pushes)
				}
				c.sched.Mu.Lock()
				gotTask := c.sched.Tasks[0]
				c.sched.Mu.Unlock()
				if gotTask.LastStatus != RunFailed || gotTask.DeterministicFails != tc.wantDetFails {
					t.Fatalf("exhausted task state = (status=%q, detFails=%d), want (failed, %d)",
						gotTask.LastStatus, gotTask.DeterministicFails, tc.wantDetFails)
				}
				if (tc.wantDetFails > 0) != !gotTask.FailureBackoffUntil.IsZero() {
					t.Fatalf("FailureBackoffUntil = %v, want non-zero=%v", gotTask.FailureBackoffUntil, tc.wantDetFails > 0)
				}
				cancel()
				synctest.Wait()
			})
		})
	}
}

func TestWatchScheduledRunNonRetryableAndAlreadyNotifiedNeverRetry(t *testing.T) {
	cases := []struct {
		name      string
		errText   string
		errKind   string
		errCode   string
		afterWork bool
		items     []proto.Item
	}{
		{
			name:    "400 invalid request",
			errText: "API Error: 400 invalid_request_error",
			errKind: proto.TurnErrorUser,
		},
		{
			name:    "403 forbidden",
			errText: "API Error: 403 Forbidden",
			errKind: proto.TurnErrorUser,
		},
		{
			name:    "401 invalid api key",
			errText: "API Error: 401 invalid api key",
			errKind: proto.TurnErrorUser,
			errCode: proto.TurnErrorAuthFailed,
		},
		{
			name:    "404 model not found",
			errText: "API Error: 404 model_not_found",
			errKind: proto.TurnErrorUser,
			errCode: proto.TurnErrorModelRoute,
		},
		{
			name:    "transient 503 after a folded notify_user already sent",
			errText: "API Error: 503 Service Unavailable",
			errKind: proto.TurnErrorTransient,
			errCode: proto.TurnErrorUpstreamUnavailable,
			items: []proto.Item{
				{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Check status"},
				{ID: "tu1", Role: "assistant", Kind: proto.KindToolUse, ToolName: "mcp__persona__persona_tool_call", ToolUseID: "c1",
					ToolInput: json.RawMessage(`{"name":"notify_user","arguments":{}}`)},
				{ID: "tr1", Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "sent"},
				{ID: "e1", Role: "assistant", Kind: proto.KindText, Text: "API Error: 503 Service Unavailable"},
			},
		},
		{
			name:      "transient 429 with TurnErrorAfterWork",
			errText:   "API Error: 429 Too Many Requests",
			errKind:   proto.TurnErrorTransient,
			errCode:   proto.TurnErrorRateLimited,
			afterWork: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				runCtx, cancel := context.WithCancel(context.Background())
				defer func() { cancel(); synctest.Wait() }()
				now := time.Now().UTC()
				sess := proto.Session{
					MachineID: "mac", SessionID: "chat-1", Assistant: true,
					Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: now,
				}
				c, h, base := newTransientHarness(t, "job", runCtx, sess)
				c.SetTurnPoll(time.Second)
				c.SetTransientRetryPolicy(3, 3, 5*time.Second, 30*time.Second, 10*time.Second, 30*time.Second)

				task := Task{
					ID: "job", Title: "Routine", Prompt: "Check status", Repeat: RepeatInterval,
					EveryMinutes: 60, Enabled: true, MachineID: "mac", SessionID: "chat-1", LastRun: now,
				}
				c.sched.Tasks = []Task{task}
				run := ScheduleRun{
					ID: "run_0", Kind: "routine", RefID: task.ID, Title: task.Title,
					Due: now, At: now, Of: now, Status: RunOK, MachineID: "mac", SessionID: "chat-1",
				}
				c.sched.Runs = []ScheduleRun{run}

				done := make(chan struct{})
				go func() {
					defer close(done)
					c.WatchScheduledRun(run, task, assistantwire.Device{ID: "mac", Name: "mac", Online: true})
				}()
				synctest.Wait()
				<-time.After(2 * time.Second)
				synctest.Wait()

				if len(tc.items) > 0 {
					h.setItems(tc.items...)
				} else {
					h.setItems(proto.Item{ID: "err-1", Role: "assistant", Kind: proto.KindText, Text: tc.errText})
				}
				base.SetSessions("mac", proto.Session{
					MachineID: "mac", SessionID: "chat-1", Assistant: true,
					Status: proto.StatusDone, State: proto.StateIdle,
					TurnError: tc.errText, TurnErrorKind: tc.errKind, TurnErrorCode: tc.errCode,
					TurnErrorAfterWork: tc.afterWork, UpdatedAt: time.Now().UTC(),
				})
				<-time.After(5 * time.Second)
				synctest.Wait()

				select {
				case <-done:
				default:
					t.Fatal("watcher did not finish immediately for non-retryable/already-notified failure")
				}
				<-time.After(time.Minute)
				synctest.Wait()
				if times, _ := h.sendRecords(); len(times) != 0 {
					t.Fatalf("unexpected retry sends = %d, want 0", len(times))
				}
				if pushes := h.pushList(); len(pushes) != 1 {
					t.Fatalf("failure pushes = %d, want 1", len(pushes))
				}
				cancel()
				synctest.Wait()
			})
		})
	}
}

func TestWatchScheduledRunDoesNotReplayLateNotifiedFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const (
			poll        = 100 * time.Millisecond
			watchWindow = 500 * time.Millisecond
			errText     = "API Error: 503 Service Unavailable"
		)
		runCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		now := time.Now().UTC()
		sess := proto.Session{
			MachineID: "mac", SessionID: "chat-1", Assistant: true,
			Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: now,
		}
		c, h, base := newTransientHarness(t, "job", runCtx, sess)
		c.SetTurnPoll(poll)
		c.SetTransientRetryPolicy(3, 3, 5*time.Second, 30*time.Second, 10*time.Second, 30*time.Second)
		task := Task{
			ID: "job", Title: "Routine", Prompt: "Check status", Repeat: RepeatInterval,
			EveryMinutes: 60, Enabled: true, MachineID: "mac", SessionID: "chat-1", LastRun: now,
		}
		run := ScheduleRun{
			ID: "run_0", Kind: "routine", RefID: task.ID, Title: task.Title,
			Due: now, At: now, Of: now, Status: RunOK, Phase: assistantwire.ScheduleRunning,
			MachineID: "mac", SessionID: "chat-1",
		}
		c.sched.Tasks, c.sched.Runs = []Task{task}, []ScheduleRun{run}

		deadline := now.Add(watchWindow)
		var readSpannedDeadline bool
		h.readTurn = func(ctx context.Context) bool {
			started := time.Now()
			select {
			case <-ctx.Done():
				return false
			case <-time.After(watchWindow):
				readSpannedDeadline = readSpannedDeadline || started.Before(deadline) && time.Now().After(deadline)
				return true
			}
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			c.WatchScheduledRun(run, task, assistantwire.Device{ID: "mac", Name: "mac", Online: true},
				ScheduledRunWatch{Timeout: watchWindow})
		}()
		synctest.Wait()
		<-time.After(poll)
		synctest.Wait()

		h.setItems(
			proto.Item{ID: "u1", Role: "user", Kind: proto.KindText, Text: task.Prompt,
				Source: &proto.MessageSource{Kind: proto.SourcePatrol, ScheduleRunID: run.ID}},
			proto.Item{ID: "tu1", Role: "assistant", Kind: proto.KindToolUse, ToolName: "notify_user", ToolUseID: "c1"},
			proto.Item{ID: "tr1", Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "sent"},
			proto.Item{ID: "e1", Role: "assistant", Kind: proto.KindText, Text: errText},
		)
		sess.Status, sess.State = proto.StatusDone, proto.StateIdle
		sess.TurnError, sess.TurnErrorKind, sess.TurnErrorCode = errText, proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable
		sess.UpdatedAt = time.Now().UTC()
		base.SetSessions("mac", sess)
		<-time.After(RunRetryDelay + time.Second)
		synctest.Wait()

		if sends, _ := h.sendRecords(); len(sends) != 0 {
			t.Fatalf("failed turn was replayed %d times", len(sends))
		}
		select {
		case <-done:
		default:
			t.Fatal("watcher did not finish")
		}
		if !readSpannedDeadline {
			t.Fatal("no transcript read completed across the watch deadline")
		}
		_, runs := scheduleState(c)
		if len(runs) != 1 || runs[0].Phase != assistantwire.ScheduleFailed || runs[0].Error != errText {
			t.Fatalf("runs = %+v, want one failed run with the 503 error", runs)
		}
	})
}

func TestWatchScheduledRunTransientRetryContextCancelExitsImmediately(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		now := time.Now().UTC()
		sess := proto.Session{
			MachineID: "mac", SessionID: "chat-1", Assistant: true,
			Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: now,
		}
		c, h, base := newTransientHarness(t, "job", runCtx, sess)
		c.SetTurnPoll(time.Second)
		c.SetTransientRetryPolicy(3, 3, 5*time.Second, 30*time.Second, 10*time.Minute, 30*time.Minute)

		task := Task{
			ID: "job", Title: "Routine", Prompt: "Check status", Repeat: RepeatInterval,
			EveryMinutes: 60, Enabled: true, MachineID: "mac", SessionID: "chat-1", LastRun: now,
		}
		c.sched.Tasks = []Task{task}
		run := ScheduleRun{
			ID: "run_0", Kind: "routine", RefID: task.ID, Title: task.Title,
			Due: now, At: now, Of: now, Status: RunOK, MachineID: "mac", SessionID: "chat-1",
		}
		c.sched.Runs = []ScheduleRun{run}

		done := make(chan struct{})
		go func() {
			defer close(done)
			c.WatchScheduledRun(run, task, assistantwire.Device{ID: "mac", Name: "mac", Online: true})
		}()
		synctest.Wait()
		<-time.After(2 * time.Second)
		synctest.Wait()

		h.setItems(proto.Item{ID: "err-1", Role: "assistant", Kind: proto.KindText, Text: "API Error: 503 Service Unavailable"})
		base.SetSessions("mac", proto.Session{
			MachineID: "mac", SessionID: "chat-1", Assistant: true,
			Status: proto.StatusDone, State: proto.StateIdle,
			TurnError: "API Error: 503 Service Unavailable", TurnErrorKind: proto.TurnErrorTransient,
			TurnErrorCode: proto.TurnErrorUpstreamUnavailable, UpdatedAt: time.Now().UTC(),
		})
		<-time.After(3 * time.Second)
		synctest.Wait()

		start := time.Now()
		cancel()
		synctest.Wait()

		select {
		case <-done:
		default:
			t.Fatal("WatchScheduledRun did not exit immediately when context was cancelled during backoff")
		}
		if elapsed := time.Since(start); elapsed >= time.Second {
			t.Fatalf("cancellation waited %v, want immediate exit", elapsed)
		}
		if times, _ := h.sendRecords(); len(times) != 0 {
			t.Fatalf("cancelled backoff still dispatched %d retries", len(times))
		}
	})
}

func TestWatchScheduledRunDefaultPolicyRescuesTransient401Once(t *testing.T) {
	t.Run("transient 401 retries once and recovers", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			runCtx, cancel := context.WithCancel(context.Background())
			defer func() { cancel(); synctest.Wait() }()
			now := time.Now().UTC()
			sess := proto.Session{
				MachineID: "mac", SessionID: "chat-1", Assistant: true,
				Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: now,
			}
			c, h, base := newTransientHarness(t, "job", runCtx, sess)
			c.SetTurnPoll(time.Second)

			task := Task{
				ID: "job", Title: "Routine", Prompt: "Check status", Repeat: RepeatInterval,
				EveryMinutes: 60, Enabled: true, MachineID: "mac", SessionID: "chat-1", LastRun: now,
			}
			c.sched.Tasks = []Task{task}
			run := ScheduleRun{
				ID: "run_0", Kind: "routine", RefID: task.ID, Title: task.Title,
				Due: now, At: now, Of: now, Status: RunOK, MachineID: "mac", SessionID: "chat-1",
			}
			c.sched.Runs = []ScheduleRun{run}
			h.onSend = func(_ int, _ map[string]any) error {
				h.setItems(proto.Item{ID: "ok-1", Role: "assistant", Kind: proto.KindText, Text: "Recovered"})
				base.SetSessions("mac", proto.Session{
					MachineID: "mac", SessionID: "chat-1", Assistant: true,
					Status: proto.StatusDone, State: proto.StateIdle, LastText: "Recovered", UpdatedAt: time.Now().UTC(),
				})
				return nil
			}

			done := make(chan struct{})
			go func() {
				defer close(done)
				c.WatchScheduledRun(run, task, assistantwire.Device{ID: "mac", Name: "mac", Online: true})
			}()
			synctest.Wait()
			<-time.After(2 * time.Second)
			synctest.Wait()

			h.setItems(proto.Item{ID: "err-401", Role: "assistant", Kind: proto.KindText, Text: "API Error: 401 Unauthorized"})
			base.SetSessions("mac", proto.Session{
				MachineID: "mac", SessionID: "chat-1", Assistant: true,
				Status: proto.StatusDone, State: proto.StateIdle,
				TurnError: "API Error: 401 Unauthorized", TurnErrorKind: proto.TurnErrorUser,
				TurnErrorCode: proto.TurnErrorAuthFailed, UpdatedAt: time.Now().UTC(),
			})
			<-time.After(3 * time.Second)
			synctest.Wait()

			// Before RunRetryDelay: deterministic auth_failed backoff must not have armed yet.
			c.sched.Mu.Lock()
			detFails := c.sched.Tasks[0].DeterministicFails
			c.sched.Mu.Unlock()
			if detFails != 0 {
				t.Fatalf("first transient 401 armed DeterministicFails=%d, want 0", detFails)
			}

			<-time.After(RunRetryDelay + 5*time.Second)
			synctest.Wait()
			select {
			case <-done:
			default:
				t.Fatal("default-policy watcher did not finish transient 401 retry")
			}
			if times, _ := h.sendRecords(); len(times) != 1 {
				t.Fatalf("transient 401 retries = %d, want 1", len(times))
			}
			<-time.After(3 * time.Second)
			synctest.Wait()
			c.sched.Mu.Lock()
			lastStatus := c.sched.Tasks[0].LastStatus
			detFails = c.sched.Tasks[0].DeterministicFails
			c.sched.Mu.Unlock()
			if lastStatus != RunOK || detFails != 0 {
				t.Fatalf("recovered task status=%q detFails=%d, want ok / 0", lastStatus, detFails)
			}
		})
	})

	t.Run("persistent 401 arms backoff on second failure", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			runCtx, cancel := context.WithCancel(context.Background())
			defer func() { cancel(); synctest.Wait() }()
			now := time.Now().UTC()
			sess := proto.Session{
				MachineID: "mac", SessionID: "chat-1", Assistant: true,
				Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: now,
			}
			c, h, base := newTransientHarness(t, "job", runCtx, sess)
			c.SetTurnPoll(time.Second)

			task := Task{
				ID: "job", Title: "Routine", Prompt: "Check status", Repeat: RepeatInterval,
				EveryMinutes: 60, Enabled: true, MachineID: "mac", SessionID: "chat-1", LastRun: now,
			}
			c.sched.Tasks = []Task{task}
			run := ScheduleRun{
				ID: "run_0", Kind: "routine", RefID: task.ID, Title: task.Title,
				Due: now, At: now, Of: now, Status: RunOK, MachineID: "mac", SessionID: "chat-1",
			}
			c.sched.Runs = []ScheduleRun{run}
			h.onSend = func(_ int, _ map[string]any) error {
				h.setItems(proto.Item{ID: "err-401-again", Role: "assistant", Kind: proto.KindText, Text: "API Error: 401 Unauthorized"})
				base.SetSessions("mac", proto.Session{
					MachineID: "mac", SessionID: "chat-1", Assistant: true,
					Status: proto.StatusDone, State: proto.StateIdle,
					TurnError: "API Error: 401 Unauthorized", TurnErrorKind: proto.TurnErrorUser,
					TurnErrorCode: proto.TurnErrorAuthFailed, UpdatedAt: time.Now().UTC(),
				})
				return nil
			}

			done := make(chan struct{})
			go func() {
				defer close(done)
				c.WatchScheduledRun(run, task, assistantwire.Device{ID: "mac", Name: "mac", Online: true})
			}()
			synctest.Wait()
			<-time.After(2 * time.Second)
			synctest.Wait()

			h.setItems(proto.Item{ID: "err-401", Role: "assistant", Kind: proto.KindText, Text: "API Error: 401 Unauthorized"})
			base.SetSessions("mac", proto.Session{
				MachineID: "mac", SessionID: "chat-1", Assistant: true,
				Status: proto.StatusDone, State: proto.StateIdle,
				TurnError: "API Error: 401 Unauthorized", TurnErrorKind: proto.TurnErrorUser,
				TurnErrorCode: proto.TurnErrorAuthFailed, UpdatedAt: time.Now().UTC(),
			})
			<-time.After(RunRetryDelay + 10*time.Second)
			synctest.Wait()
			select {
			case <-done:
			default:
				t.Fatal("default-policy watcher did not finish")
			}
			<-time.After(5 * time.Second)
			synctest.Wait()

			if times, _ := h.sendRecords(); len(times) != 1 {
				t.Fatalf("persistent 401 retries = %d, want 1", len(times))
			}
			c.sched.Mu.Lock()
			detFails := c.sched.Tasks[0].DeterministicFails
			backoffUntil := c.sched.Tasks[0].FailureBackoffUntil
			c.sched.Mu.Unlock()
			if detFails == 0 || backoffUntil.IsZero() {
				t.Fatalf("persistent 401 did not arm deterministic backoff after retry: detFails=%d until=%v", detFails, backoffUntil)
			}
		})
	})

	t.Run("permanent 401 arms backoff immediately without retry", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			runCtx, cancel := context.WithCancel(context.Background())
			defer func() { cancel(); synctest.Wait() }()
			now := time.Now().UTC()
			sess := proto.Session{
				MachineID: "mac", SessionID: "chat-1", Assistant: true,
				Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: now,
			}
			c, h, base := newTransientHarness(t, "job", runCtx, sess)
			c.SetTurnPoll(time.Second)

			task := Task{
				ID: "job", Title: "Routine", Prompt: "Check status", Repeat: RepeatInterval,
				EveryMinutes: 60, Enabled: true, MachineID: "mac", SessionID: "chat-1", LastRun: now,
			}
			c.sched.Tasks = []Task{task}
			run := ScheduleRun{
				ID: "run_0", Kind: "routine", RefID: task.ID, Title: task.Title,
				Due: now, At: now, Of: now, Status: RunOK, MachineID: "mac", SessionID: "chat-1",
			}
			c.sched.Runs = []ScheduleRun{run}

			done := make(chan struct{})
			go func() {
				defer close(done)
				c.WatchScheduledRun(run, task, assistantwire.Device{ID: "mac", Name: "mac", Online: true})
			}()
			synctest.Wait()
			<-time.After(2 * time.Second)
			synctest.Wait()

			h.setItems(proto.Item{ID: "err-login", Role: "assistant", Kind: proto.KindText, Text: "API Error: 401 invalid_api_key"})
			base.SetSessions("mac", proto.Session{
				MachineID: "mac", SessionID: "chat-1", Assistant: true,
				Status: proto.StatusDone, State: proto.StateIdle,
				TurnError: "API Error: 401 invalid_api_key", TurnErrorKind: proto.TurnErrorUser,
				TurnErrorCode: proto.TurnErrorAuthFailed, UpdatedAt: time.Now().UTC(),
			})
			<-time.After(5 * time.Second)
			synctest.Wait()
			select {
			case <-done:
			default:
				t.Fatal("permanent 401 watcher did not exit immediately")
			}
			if times, _ := h.sendRecords(); len(times) != 0 {
				t.Fatalf("permanent 401 retried %d times, want 0", len(times))
			}
			c.sched.Mu.Lock()
			detFails := c.sched.Tasks[0].DeterministicFails
			backoffUntil := c.sched.Tasks[0].FailureBackoffUntil
			c.sched.Mu.Unlock()
			if detFails == 0 || backoffUntil.IsZero() {
				t.Fatalf("permanent 401 did not arm deterministic backoff immediately: detFails=%d until=%v", detFails, backoffUntil)
			}
		})
	})
}

func TestTransientBackoffDelayWithHintAndJitter(t *testing.T) {
	zeroRand := func(int64) int64 { return 0 }
	maxRand := func(n int64) int64 { return n - 1 }

	if got := transientBackoffDelayWithHint(5*time.Second, 60*time.Second, 1, 0, true, zeroRand); got != 5*time.Second {
		t.Fatalf("min jitter = %v, want 5s", got)
	}
	if got := transientBackoffDelayWithHint(5*time.Second, 60*time.Second, 1, 0, true, maxRand); got != 6250*time.Millisecond {
		t.Fatalf("max jitter = %v, want 6.25s", got)
	}
	if got := transientBackoffDelayWithHint(5*time.Second, 60*time.Second, 1, 25*time.Second, true, zeroRand); got != 25*time.Second {
		t.Fatalf("hint lower bound = %v, want 25s", got)
	}
	if got := transientBackoffDelayWithHint(5*time.Second, 60*time.Second, 1, 25*time.Second, true, maxRand); got != 31250*time.Millisecond {
		t.Fatalf("hint upper bound = %v, want 31.25s", got)
	}
	if got := transientBackoffDelayWithHint(5*time.Second, 60*time.Second, 1, 24*time.Hour, true, maxRand); got != 60*time.Second {
		t.Fatalf("huge hint clamped = %v, want 60s", got)
	}

	seen := map[time.Duration]bool{}
	for range 25 {
		d := TransientBackoffDelayWithHint(5*time.Second, 60*time.Second, 1, 20*time.Second, true)
		if d < 20*time.Second || d > 25*time.Second {
			t.Fatalf("real jitter delay %v outside [20s, 25s]", d)
		}
		seen[d] = true
	}
	if len(seen) < 2 {
		t.Fatal("TransientBackoffDelayWithHint did not vary with real RNG")
	}

	cfg := defaultTransientRetryConfig()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	if got := cfg.watchDelay(1, 30*time.Second, "API Error: 429 Please try again in 90s", now, zeroRand); got != 90*time.Second {
		t.Fatalf("watchDelay with hint = %v, want 90s", got)
	}
	if got := cfg.watchDelay(1, 30*time.Second, "API Error: 429 Retry-After: 86400", now, maxRand); got != DefaultTransientWatchMaxDelay {
		t.Fatalf("watchDelay huge hint clamped = %v, want %v", got, DefaultTransientWatchMaxDelay)
	}
}

func TestPreDeliveryTransientRetryHonorsRetryAfterAndClamps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		sess := proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusDone, State: proto.StateIdle, Assistant: true}
		c, h, _ := newTransientHarness(t, "job", runCtx, sess)
		c.SetTurnPoll(time.Second)
		c.SetTransientRetryPolicy(3, 0, 5*time.Second, 60*time.Second, time.Minute, 5*time.Minute)
		// First error asks for 25s; second asks for an unbounded 24h (clamped to 60s max); third succeeds.
		h.sendErrs = []error{
			rpc.NotSent(errors.New("HTTP 429 Too Many Requests; Retry-After: 25")),
			rpc.NotSent(errors.New("HTTP 429 Too Many Requests; Retry-After: 86400")),
		}
		h.setItems(proto.Item{ID: "ok-1", Role: "assistant", Kind: proto.KindText, Text: "All good."})

		now := time.Now().UTC()
		task := Task{
			ID: "job", Title: "Health check", Prompt: "Check status", Repeat: RepeatInterval,
			EveryMinutes: 30, At: now.Add(-time.Minute), Enabled: true,
			MachineID: "mac", SessionID: "chat-1", LastRun: now,
		}
		c.sched.Tasks = []Task{task}

		if _, err := c.RunTask(task, now, now, false, false); err != nil {
			t.Fatalf("RunTask failed despite recovery: %v", err)
		}
		times, _ := h.sendRecords()
		if len(times) != 3 {
			t.Fatalf("send attempts = %d, want 3", len(times))
		}
		if gap1 := times[1].Sub(times[0]); gap1 != 25*time.Second {
			t.Fatalf("first backoff = %v, want 25s (Retry-After floor)", gap1)
		}
		if gap2 := times[2].Sub(times[1]); gap2 != 60*time.Second {
			t.Fatalf("second backoff = %v, want 60s (clamped Retry-After)", gap2)
		}
		<-time.After(4 * time.Second)
		synctest.Wait()
		cancel()
		synctest.Wait()
	})
}
