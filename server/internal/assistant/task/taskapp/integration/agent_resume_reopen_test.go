package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestPickResumeTodoAgent(t *testing.T) {
	t1 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)

	t.Run("open todo blocks when any agent is active", func(t *testing.T) {
		agents := []taskapp.ResumeTodoCandidate{
			taskapp.NewResumeTodoCandidate("box", "old1", "Old", "/code", "claude", t1, false),
			taskapp.NewResumeTodoCandidate("box", "act1", "Active", "/code", "claude", t2, true),
		}
		_, found, otherActive := taskapp.PickResumeTodoAgent(false, agents)
		if found || !otherActive {
			t.Fatalf("got found=%v otherActive=%v, want false/true", found, otherActive)
		}
	})

	t.Run("open todo picks latest released agent", func(t *testing.T) {
		agents := []taskapp.ResumeTodoCandidate{
			taskapp.NewResumeTodoCandidate("box", "old1", "Old", "/code", "claude", t1, false),
			taskapp.NewResumeTodoCandidate("box", "new2", "New", "/code", "codex", t2, false),
		}
		picked, found, otherActive := taskapp.PickResumeTodoAgent(false, agents)
		if !found || otherActive || picked.SessionID() != "new2" || picked.Agent() != "codex" {
			t.Fatalf("picked=%+v found=%v otherActive=%v", picked, found, otherActive)
		}
	})

	t.Run("closed todo picks latest agent whether unreleased or released", func(t *testing.T) {
		unreleased := []taskapp.ResumeTodoCandidate{
			taskapp.NewResumeTodoCandidate("box", "old1", "Old", "/code", "claude", t1, false),
			taskapp.NewResumeTodoCandidate("box", "cur2", "Cur", "/code", "claude", t2, true),
		}
		picked, found, otherActive := taskapp.PickResumeTodoAgent(true, unreleased)
		if !found || otherActive || picked.SessionID() != "cur2" || !picked.Active() {
			t.Fatalf("unreleased: picked=%+v found=%v otherActive=%v", picked, found, otherActive)
		}

		released := []taskapp.ResumeTodoCandidate{
			taskapp.NewResumeTodoCandidate("box", "old1", "Old", "/code", "claude", t1, false),
			taskapp.NewResumeTodoCandidate("box", "cur2", "Cur", "/code", "claude", t2, false),
		}
		picked, found, otherActive = taskapp.PickResumeTodoAgent(true, released)
		if !found || otherActive || picked.SessionID() != "cur2" || picked.Active() {
			t.Fatalf("released: picked=%+v found=%v otherActive=%v", picked, found, otherActive)
		}
	})

	t.Run("closed todo blocks when a different agent is still active", func(t *testing.T) {
		agents := []taskapp.ResumeTodoCandidate{
			taskapp.NewResumeTodoCandidate("box", "act1", "Active", "/code", "claude", t1, true),
			taskapp.NewResumeTodoCandidate("box", "rel2", "Rel", "/code", "claude", t2, false),
		}
		_, found, otherActive := taskapp.PickResumeTodoAgent(true, agents)
		if found || !otherActive {
			t.Fatalf("got found=%v otherActive=%v, want false/true", found, otherActive)
		}
	})

	t.Run("empty returns not found", func(t *testing.T) {
		for _, done := range []bool{false, true} {
			_, found, otherActive := taskapp.PickResumeTodoAgent(done, nil)
			if found || otherActive {
				t.Fatalf("done=%v: got found=%v otherActive=%v", done, found, otherActive)
			}
		}
	})
}

func TestCheckResumeTodoAgent(t *testing.T) {
	now := time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)
	rel := []taskapp.ResumeTodoCandidate{
		taskapp.NewResumeTodoCandidate("box", "wrk1", "Work", "/code", "claude", now, false),
	}
	act := []taskapp.ResumeTodoCandidate{
		taskapp.NewResumeTodoCandidate("box", "wrk1", "Work", "/code", "claude", now, true),
	}

	if _, _, err := taskapp.CheckResumeTodoAgent(" ", "lead", "lead", "", false, false, nil, "wrk1", "box", "wrk1", false, "", rel); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("blank todoID err = %v", err)
	}
	if _, _, err := taskapp.CheckResumeTodoAgent("todo_1", "lead", "lead", "", true, false, nil, "wrk1", "box", "wrk1", true, "", act); err == nil || !strings.Contains(err.Error(), "waiting for the user") {
		t.Fatalf("waitingForUser err = %v", err)
	}
	if _, _, err := taskapp.CheckResumeTodoAgent("todo_1", "lead2", "lead1", "lead1", true, false, nil, "wrk1", "box", "wrk1", false, "", act); err == nil || !strings.Contains(err.Error(), "not opened from this conversation") {
		t.Fatalf("wrong owner err = %v", err)
	}
	if _, _, err := taskapp.CheckResumeTodoAgent("todo_1", "lead1", "lead1", "", true, false, nil, "wrk1", "box", "wrk1", false, "todo_other", act); err == nil || !strings.Contains(err.Error(), "still on to-do todo_other") {
		t.Fatalf("other open todo err = %v", err)
	}
	if _, _, err := taskapp.CheckResumeTodoAgent("todo_1", "lead1", "lead1", "", true, false, nil, "other", "box", "other", false, "", act); err == nil || !strings.Contains(err.Error(), "task_plan with continues") {
		t.Fatalf("non-latest on closed todo err = %v", err)
	}
	picked, needsReopen, err := taskapp.CheckResumeTodoAgent("todo_1", "sup1", "origin1", "sup1", true, false, nil, "wrk1", "box", "wrk1", false, "", act)
	if err != nil || !needsReopen || picked.SessionID() != "wrk1" {
		t.Fatalf("supervisor closed todo: picked=%+v needsReopen=%v err=%v", picked, needsReopen, err)
	}
	picked, needsReopen, err = taskapp.CheckResumeTodoAgent("todo_1", "lead1", "lead1", "", false, false, nil, "wrk1", "box", "wrk1", false, "", rel)
	if err != nil || needsReopen || picked.SessionID() != "wrk1" {
		t.Fatalf("open todo: picked=%+v needsReopen=%v err=%v", picked, needsReopen, err)
	}

	// An archived Agent on its closed to-do is the task_retired dead end: fast refusal, never a reopen card.
	retired := &proto.ArchiveSource{Kind: proto.ArchiveSourceTaskRetired, Action: proto.ArchiveActionTaskRetired, TodoID: proto.ArchiveTodoID("todo_1")}
	_, needsReopen, err = taskapp.CheckResumeTodoAgent("todo_1", "lead1", "lead1", "", true, true, retired, "wrk1", "box", "wrk1", false, "", rel)
	if err == nil || needsReopen {
		t.Fatalf("archived+closed must refuse without reopen: needsReopen=%v err=%v", needsReopen, err)
	}
	for _, want := range []string{"archived (task_retired)", "already done", "task_plan", `continues": "todo_1"`, "Nothing was started or sent", "todo_reopen"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("archived refusal missing %q: %v", want, err)
		}
	}
	// An unarchived Agent on a closed to-do keeps the owner reopen-card path.
	if _, needsReopen, err = taskapp.CheckResumeTodoAgent("todo_1", "lead1", "lead1", "", true, false, nil, "wrk1", "box", "wrk1", false, "", rel); err != nil || !needsReopen {
		t.Fatalf("unarchived closed todo keeps reopen path: needsReopen=%v err=%v", needsReopen, err)
	}
}

func TestParseReopenArgsAndCardSummary(t *testing.T) {
	req, err := taskapp.ParseReopenArgs(json.RawMessage(`{"id":" todo_1 "}`))
	if err != nil || req.ID() != "todo_1" || req.Resume() {
		t.Fatalf("plain reopen = %+v err=%v", req, err)
	}
	if _, err := taskapp.ParseReopenArgs(json.RawMessage(`{"id":""}`)); err == nil || !strings.Contains(err.Error(), "id is required") {
		t.Fatalf("empty id err = %v", err)
	}
	if _, err := taskapp.ParseReopenArgs(json.RawMessage(`{"id":"todo_1","text":"hi"}`)); err == nil || !strings.Contains(err.Error(), "require resume: true") {
		t.Fatalf("resume=false with text err = %v", err)
	}
	if _, err := taskapp.ParseReopenArgs(json.RawMessage(`{"id":"todo_1","resume":true}`)); err == nil || !strings.Contains(err.Error(), "text is required") {
		t.Fatalf("resume=true without text err = %v", err)
	}
	longWhy := strings.Repeat("a", 320)
	req, err = taskapp.ParseReopenArgs(json.RawMessage(`{"id":"todo_1","resume":true,"resume_why":"  ` + longWhy + `  ","resume_session":" sess1 ","text":"  keep going  "}`))
	if err != nil || !req.Resume() || len(req.ResumeWhy()) != 300 || req.ResumeSession() != "sess1" || req.Text() != "keep going" {
		t.Fatalf("resume reopen = %+v err=%v", req, err)
	}

	summary := taskapp.BuildReopenResumeCardSummary("Reopen \"Fix login\"", "Resume wrk1 on Box: context", "Run tests")
	want := "Reopen \"Fix login\"\nResume wrk1 on Box: context\n\nRun tests"
	if summary != want {
		t.Fatalf("summary = %q, want %q", summary, want)
	}
}

func TestResumePrecheckAndHelperRefusals(t *testing.T) {
	stopped := proto.Session{
		SessionID: "wrk1", Agent: "claude", Status: proto.StatusOffline,
		Capabilities: &proto.SessionCapabilities{StopCause: proto.StopUnknown},
	}
	if err := taskapp.CheckResumePrecheck(stopped, "wrk1", "Box", proto.StopUnknown, "need context", true, errors.New("offline"), "codex_app", true); err != nil {
		t.Fatalf("valid precheck failed: %v", err)
	}
	if err := taskapp.CheckResumePrecheck(stopped, "wrk1", "Box", proto.StopUser, "need context", true, errors.New("offline"), "codex_app", true); err == nil || !strings.Contains(err.Error(), "user's Resume") {
		t.Fatalf("StopUser err = %v", err)
	}
	if err := taskapp.CheckResumePrecheck(stopped, "wrk1", "Box", proto.StopUnknown, "", true, errors.New("offline"), "codex_app", true); err == nil || !strings.Contains(err.Error(), "resume_why is required") {
		t.Fatalf("empty why err = %v", err)
	}
	if err := taskapp.CheckResumePrecheck(stopped, "wrk1", "Box", proto.StopUnknown, "why", false, errors.New("machine is offline"), "codex_app", true); err == nil || !strings.Contains(err.Error(), "machine is offline") {
		t.Fatalf("offline err = %v", err)
	}
	fullGemini := stopped
	fullGemini.Agent = "gemini"
	fullGemini.ContextTokens, fullGemini.ContextWindow = 95000, 100000
	if err := taskapp.CheckResumePrecheck(fullGemini, "wrk1", "Box", proto.StopUnknown, "why", true, errors.New("offline"), "codex_app", true); err == nil || !strings.Contains(err.Error(), "cannot be compacted") {
		t.Fatalf("full non-compactable err = %v", err)
	}

	// Every variant gives the call that works (#30252). A closed to-do of the caller's comes first, whether or not the
	// caller supervises agents: a conversation that opened or supervised that to-do can reopen it with todo_id.
	adopt := `"resume": true, "resume_why": "…", "task": {"title": "…", "done_when": ["…"]}`
	for _, supervises := range []bool{true, false} {
		err := taskapp.NoOpenTaskResumeRefusal("wrk1", supervises, "todo_1")
		for _, want := range []string{`"resume": true, "resume_why": "…", "todo_id": "todo_1"`, `todo_reopen with id "todo_1"`, adopt,
			`task_plan with a task that has "continues": "todo_1" and "continues_why"`, "agent_send_advanced", "Nothing was started or sent"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("closed-todo refusal (supervises %t) lacks %q: %v", supervises, want, err)
			}
		}
		if strings.Contains(err.Error(), "only the main conversation") {
			t.Errorf("closed-todo refusal (supervises %t) says only the main conversation supervises: %v", supervises, err)
		}
	}
	for _, supervises := range []bool{true, false} {
		err := taskapp.NoOpenTaskResumeRefusal("wrk1", supervises, "")
		if !strings.Contains(err.Error(), "Give task") || !strings.Contains(err.Error(), adopt) || !strings.Contains(err.Error(), "Nothing was started or sent") ||
			strings.Contains(err.Error(), `"todo_id":`) || strings.Contains(err.Error(), "only the main conversation") {
			t.Errorf("plain refusal (supervises %t) = %v", supervises, err)
		}
	}
	if !strings.Contains(taskapp.StoppedRefusal("wrk1").Error(), "reopen-and-resume") {
		t.Fatalf("StoppedRefusal missing reopen-and-resume hint")
	}

	quitErr := &rpc.Error{Code: proto.CodeCompactFailed, Message: "compact failed", Data: json.RawMessage(`{"agent_quit":true}`)}
	if !taskapp.AgentQuit(quitErr) || taskapp.AgentQuit(errors.New("plain")) {
		t.Fatal("AgentQuit mismatch")
	}
	if err := taskapp.CompactFailed("wrk1", "Box", quitErr, true, true); !strings.Contains(err.Error(), "compact_failed") {
		t.Fatalf("CompactFailed = %v", err)
	}
	p := taskapp.ResumeParams("wrk1", "hello")
	if p["resume_session_id"] != "wrk1" || p["prompt"] != "hello" || p["resume_automatic"] != true {
		t.Fatalf("ResumeParams = %+v", p)
	}
}

type resumeFakeStore struct {
	assistant.Store
	mu       sync.Mutex
	settings map[string]json.RawMessage
	feed     []db.FeedRow
}

func newResumeFakeStore() *resumeFakeStore {
	return &resumeFakeStore{settings: map[string]json.RawMessage{}}
}

func (s *resumeFakeStore) Setting(_ context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	raw, ok := s.settings[key]
	s.mu.Unlock()
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (s *resumeFakeStore) PutSetting(_ context.Context, key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.settings[key] = b
	s.mu.Unlock()
	return nil
}

func (s *resumeFakeStore) AppendFeed(_ context.Context, f db.FeedRow) error {
	s.mu.Lock()
	s.feed = append(s.feed, f)
	s.mu.Unlock()
	return nil
}

func (s *resumeFakeStore) Feed(_ context.Context, conv string, _ time.Time, _ int) ([]db.FeedRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.FeedRow
	for _, f := range s.feed {
		if conv == "" || f.Conversation == conv {
			out = append(out, f)
		}
	}
	return out, nil
}
func (s *resumeFakeStore) PutPlacement(context.Context, db.PlacementRow) error       { return nil }
func (s *resumeFakeStore) PutModelRouting(context.Context, db.ModelRoutingRow) error { return nil }
func (s *resumeFakeStore) CreateTaskPlan(context.Context, db.TaskPlanRow) error      { return nil }
func (s *resumeFakeStore) TaskPlan(context.Context, string) (*db.TaskPlanRow, error) {
	return nil, db.ErrTaskPlanNotFound
}
func (s *resumeFakeStore) TaskPlansByID(context.Context, []string) ([]db.TaskPlanRow, error) {
	return nil, nil
}
func (s *resumeFakeStore) TaskPlans(context.Context, string) ([]db.TaskPlanRow, error) {
	return nil, nil
}
func (s *resumeFakeStore) UpdateTaskPlan(context.Context, string, string, string, json.RawMessage, time.Time) (bool, error) {
	return false, nil
}
func (s *resumeFakeStore) FeedItem(context.Context, string) (*db.FeedRow, error) { return nil, nil }
func (s *resumeFakeStore) MarkFeedSent(context.Context, string, string, time.Time, json.RawMessage) ([]db.FeedRow, error) {
	return nil, nil
}

type resumeFakeHub struct {
	mu          sync.Mutex
	hello       assistant.Hello
	devices     []assistant.Device
	sessions    map[string][]proto.Session
	starts      []map[string]any
	sends       []map[string]any
	startErr    error
	broadcasts  []assistant.Broadcast
	snapshotIxs []proto.Interaction
	ixCh        chan proto.Interaction
}

func newResumeFakeHub() *resumeFakeHub {
	return &resumeFakeHub{
		hello: assistant.Hello{
			Assistant: assistant.Placement{MachineID: "server"},
			Locale:    "en",
		},
		devices: []assistant.Device{
			{ID: "server", Name: "Server", Online: true, Reachable: true},
			{ID: "box", Name: "Box", Online: true, Reachable: true},
		},
		sessions: map[string][]proto.Session{},
		ixCh:     make(chan proto.Interaction, 16),
	}
}

func (h *resumeFakeHub) setSessions(machine string, list ...proto.Session) {
	h.mu.Lock()
	h.sessions[machine] = append([]proto.Session(nil), list...)
	h.mu.Unlock()
}

func (h *resumeFakeHub) setReachable(machine string, reachable bool) {
	h.mu.Lock()
	for i := range h.devices {
		if h.devices[i].ID == machine {
			h.devices[i].Reachable = reachable
			h.devices[i].Online = reachable
		}
	}
	h.mu.Unlock()
}

func (h *resumeFakeHub) setStartErr(err error) {
	h.mu.Lock()
	h.startErr = err
	h.mu.Unlock()
}

func (h *resumeFakeHub) Hello(context.Context) (assistant.Hello, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello, nil
}

func (h *resumeFakeHub) DeviceCall(_ context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch p.Method {
	case assistantwire.DeviceDevicesList:
		b, _ := json.Marshal(map[string]any{"devices": h.devices})
		return b, nil
	case assistantwire.DeviceSessionsList:
		b, _ := json.Marshal(map[string]any{"sessions": h.sessions[p.Device]})
		return b, nil
	case assistantwire.DeviceSessionStart:
		var m map[string]any
		b, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(b, &m)
		h.starts = append(h.starts, m)
		if h.startErr != nil {
			return nil, h.startErr
		}
		sid, _ := m["resume_session_id"].(string)
		out, _ := json.Marshal(map[string]any{"session_id": sid})
		return out, nil
	case assistantwire.DeviceSessionSend:
		var m map[string]any
		b, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(b, &m)
		h.sends = append(h.sends, m)
		return json.RawMessage(`{}`), nil
	case "session.info":
		var m map[string]any
		b, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(b, &m)
		sid, _ := m["session_id"].(string)
		for _, s := range h.sessions[p.Device] {
			if s.SessionID == sid && s.Capabilities != nil {
				out, _ := json.Marshal(map[string]any{"stop_cause": s.Capabilities.StopCause})
				return out, nil
			}
		}
		return json.RawMessage(`{}`), nil
	default:
		return json.RawMessage(`{}`), nil
	}
}

func (h *resumeFakeHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (h *resumeFakeHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (h *resumeFakeHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{OK: true}, nil
}
func (h *resumeFakeHub) Broadcast(_ context.Context, b assistant.Broadcast) {
	h.mu.Lock()
	h.broadcasts = append(h.broadcasts, b)
	h.mu.Unlock()
}
func (h *resumeFakeHub) Snapshot(_ context.Context, s assistant.Snapshot) (assistant.SnapshotResult, error) {
	h.mu.Lock()
	prev := map[string]bool{}
	for _, ix := range h.snapshotIxs {
		prev[ix.ID] = true
	}
	h.snapshotIxs = append([]proto.Interaction(nil), s.Interactions...)
	var added []proto.Interaction
	for _, ix := range s.Interactions {
		if !prev[ix.ID] {
			added = append(added, ix)
		}
	}
	h.mu.Unlock()
	for _, ix := range added {
		select {
		case h.ixCh <- ix:
		default:
		}
	}
	return assistant.SnapshotResult{}, nil
}
func (h *resumeFakeHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (h *resumeFakeHub) Tell(string, any) error                                   { return nil }

func (h *resumeFakeHub) startCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.starts)
}

func (h *resumeFakeHub) lastStart() map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.starts) == 0 {
		return nil
	}
	return h.starts[len(h.starts)-1]
}

func (h *resumeFakeHub) answerNextCard(t *testing.T, s *assistant.Service, allow bool, beforeAnswer func(), got chan<- proto.Interaction) {
	t.Helper()
	select {
	case ix := <-h.ixCh:
		if beforeAnswer != nil {
			beforeAnswer()
		}
		raw, _ := json.Marshal(proto.Resolution{Allow: &allow})
		if _, err := s.Action(context.Background(), assistant.Action{Op: "answer", InteractionID: ix.ID, Answer: raw}); err != nil {
			t.Errorf("answer card %s: %v", ix.ID, err)
		}
		got <- ix
	case <-time.After(5 * time.Second):
		t.Error("timed out waiting for confirmation card")
		close(got)
	}
}

func runToolJSON(t *testing.T, s *assistant.Service, conv, name string, args map[string]any) (string, error) {
	t.Helper()
	b, _ := json.Marshal(args)
	res := s.Tool(t.Context(), assistant.ToolCall{MachineID: "server", SessionID: conv, Name: name, Arguments: b})
	text := ""
	if len(res.Content) > 0 {
		text = res.Content[0].Text
	}
	if res.IsError {
		return text, errors.New(text)
	}
	return text, nil
}

func resumeHTTPJSON(t *testing.T, s *assistant.Service, method, path string, body any) (int, []byte) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(assistant.RoleHeader, "full")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

type todoAPIView struct {
	ID         string     `json:"id"`
	Title      string     `json:"title"`
	DoneAt     *time.Time `json:"done_at"`
	DoneReason string     `json:"done_reason"`
	Agents     []struct {
		MachineID  string     `json:"machine_id"`
		SessionID  string     `json:"session_id"`
		ReleasedAt *time.Time `json:"released_at"`
		Via        string     `json:"via"`
	} `json:"agents"`
}

func readTodoAPI(t *testing.T, s *assistant.Service, id string) todoAPIView {
	t.Helper()
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
	}
	var resp struct {
		Todos []todoAPIView `json:"todos"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode todos: %v (%s)", err, body)
	}
	for _, td := range resp.Todos {
		if td.ID == id {
			return td
		}
	}
	t.Fatalf("todo %s not found in %s", id, body)
	return todoAPIView{}
}

type closedTodoEnv struct {
	svc    *assistant.Service
	hub    *resumeFakeHub
	store  *resumeFakeStore
	todoID string
}

func setupClosedLeadTodo(t *testing.T, cause proto.StopCause, releaseLink bool) closedTodoEnv {
	t.Helper()
	fh := newResumeFakeHub()
	st := newResumeFakeStore()
	_ = st.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id": "server",
		"main":       "main0001",
		"leaders":    []string{"lead0001", "lead0002"},
	})
	lead1 := proto.Session{SessionID: "lead0001", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/u/.persona/assistant"}
	lead2 := proto.Session{SessionID: "lead0002", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/u/.persona/assistant"}
	running := proto.Session{SessionID: "wrk00001", MachineID: "box", Agent: "claude", Status: proto.StatusIdle, PaneID: "%1", Cwd: "/code/app"}
	fh.setSessions("server", lead1, lead2)
	fh.setSessions("box", running)

	s := assistant.New(assistant.Options{Hub: fh, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {}})
	res, err := runToolJSON(t, s, "lead0001", "agent_send", map[string]any{
		"machine": "box", "session_id": "wrk00001", "text": "Fix the login handler",
		"task": map[string]any{"title": "Fix login", "done_when": []string{"tests pass"}},
	})
	if err != nil {
		t.Fatalf("adopt task: %v (%s)", err, res)
	}
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
	}
	var list struct {
		Todos []todoAPIView `json:"todos"`
	}
	if err := json.Unmarshal(body, &list); err != nil || len(list.Todos) != 1 {
		t.Fatalf("expected 1 todo, got %d (%s)", len(list.Todos), body)
	}
	todoID := list.Todos[0].ID

	if releaseLink {
		// Binding wrk00001 onto another to-do via the HTTP API releases its link on todoID without dismissing it,
		// then closing that other to-do leaves wrk00001 on no open task with a released historical link on todoID.
		code, body = resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/todos", map[string]any{"title": "Tangent"})
		if code != http.StatusOK && code != http.StatusCreated {
			t.Fatalf("POST tangent todo = %d: %s", code, body)
		}
		var created struct {
			Todo struct {
				ID string `json:"id"`
			} `json:"todo"`
		}
		if err := json.Unmarshal(body, &created); err != nil || created.Todo.ID == "" {
			t.Fatalf("decode tangent todo: %v (%s)", err, body)
		}
		if code, body = resumeHTTPJSON(t, s, http.MethodPut, "/api/v1/todos/"+created.Todo.ID+"/agents/box/wrk00001", map[string]any{}); code != http.StatusOK {
			t.Fatalf("PUT tangent agent = %d: %s", code, body)
		}
		if code, body = resumeHTTPJSON(t, s, http.MethodPatch, "/api/v1/todos/"+created.Todo.ID, map[string]any{"done": true}); code != http.StatusOK {
			t.Fatalf("PATCH tangent done = %d: %s", code, body)
		}
	}

	stopped := proto.Session{
		SessionID: "wrk00001", MachineID: "box", Agent: "claude", Status: proto.StatusOffline, Cwd: "/code/app",
		Capabilities: &proto.SessionCapabilities{Send: false, StopCause: cause},
	}
	fh.setSessions("box", stopped)
	code, body = resumeHTTPJSON(t, s, http.MethodPatch, "/api/v1/todos/"+todoID, map[string]any{"done": true})
	if code != http.StatusOK {
		t.Fatalf("PATCH done = %d: %s", code, body)
	}
	td := readTodoAPI(t, s, todoID)
	if td.DoneAt == nil || len(td.Agents) != 1 {
		t.Fatalf("setup expected done todo with agent, got %+v", td)
	}
	if releaseLink && td.Agents[0].ReleasedAt == nil {
		t.Fatalf("expected released link before test, got %+v", td.Agents[0])
	}
	return closedTodoEnv{svc: s, hub: fh, store: st, todoID: todoID}
}

func TestClosedTodoAgentSendReopenAndResume(t *testing.T) {
	for _, tc := range []struct {
		name        string
		releaseLink bool
	}{
		{"unreleased link at close", false},
		{"released link at close", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := setupClosedLeadTodo(t, proto.StopUnknown, tc.releaseLink)
			cardCh := make(chan proto.Interaction, 1)
			go env.hub.answerNextCard(t, env.svc, true, nil, cardCh)

			res, err := runToolJSON(t, env.svc, "lead0001", "agent_send", map[string]any{
				"machine": "box", "session_id": "wrk00001",
				"text":       "Address review comments on the login handler",
				"resume":     true,
				"resume_why": "it holds the login investigation context",
				"todo_id":    env.todoID,
			})
			if err != nil {
				t.Fatalf("agent_send failed: %v", err)
			}
			ix := <-cardCh
			if ix.ToolName != "todo_reopen" {
				t.Fatalf("card tool = %q, want todo_reopen", ix.ToolName)
			}
			for _, want := range []string{"Fix login", "it holds the login investigation context", "Address review comments"} {
				if !strings.Contains(ix.Summary, want) {
					t.Fatalf("card summary %q missing %q", ix.Summary, want)
				}
			}
			if len(env.hub.ixCh) != 0 {
				t.Fatalf("expected exactly 1 confirmation card, found extra %d", len(env.hub.ixCh))
			}
			if env.hub.startCount() != 1 {
				t.Fatalf("starts = %d, want 1", env.hub.startCount())
			}
			start := env.hub.lastStart()
			if start["resume_session_id"] != "wrk00001" || start["prompt"] != "Address review comments on the login handler" || start["resume_automatic"] != true {
				t.Fatalf("unexpected start params: %+v", start)
			}
			if !strings.Contains(res, "Reopened "+env.todoID) || !strings.Contains(res, "Resumed app on Box") {
				t.Fatalf("unexpected receipt: %q", res)
			}
			td := readTodoAPI(t, env.svc, env.todoID)
			if td.DoneAt != nil || len(td.Agents) != 1 || td.Agents[0].ReleasedAt != nil || td.Agents[0].Via != "resume" {
				t.Fatalf("reopened todo state = %+v", td)
			}
			feed, _ := env.store.Feed(t.Context(), "lead0001", time.Time{}, 50)
			foundResumeNote := false
			for _, row := range feed {
				if row.Ref == env.todoID && strings.Contains(string(row.Body), "it holds the login investigation context") {
					foundResumeNote = true
				}
			}
			if !foundResumeNote {
				t.Fatalf("expected noteResume feed entry on %s, feed=%+v", env.todoID, feed)
			}
		})
	}
}

func TestClosedTodoReopenResumeDeclinedAndRollback(t *testing.T) {
	t.Run("declined card leaves todo done and starts nothing", func(t *testing.T) {
		env := setupClosedLeadTodo(t, proto.StopUnknown, false)
		cardCh := make(chan proto.Interaction, 1)
		go env.hub.answerNextCard(t, env.svc, false, nil, cardCh)

		res, err := runToolJSON(t, env.svc, "lead0001", "agent_send", map[string]any{
			"machine": "box", "session_id": "wrk00001",
			"text": "Continue", "resume": true, "resume_why": "context", "todo_id": env.todoID,
		})
		if err != nil {
			t.Fatalf("declined card returned error: %v", err)
		}
		<-cardCh
		if !strings.Contains(res, "declined") {
			t.Fatalf("unexpected decline receipt: %q", res)
		}
		if env.hub.startCount() != 0 {
			t.Fatalf("starts = %d, want 0", env.hub.startCount())
		}
		if td := readTodoAPI(t, env.svc, env.todoID); td.DoneAt == nil {
			t.Fatalf("declined card must leave todo done: %+v", td)
		}
	})

	t.Run("known start error rolls back both reopen and relink", func(t *testing.T) {
		for _, releaseLink := range []bool{false, true} {
			env := setupClosedLeadTodo(t, proto.StopUnknown, releaseLink)
			env.hub.setStartErr(errors.New("tmux exited"))
			cardCh := make(chan proto.Interaction, 1)
			go env.hub.answerNextCard(t, env.svc, true, nil, cardCh)

			_, err := runToolJSON(t, env.svc, "lead0001", "agent_send", map[string]any{
				"machine": "box", "session_id": "wrk00001",
				"text": "Continue", "resume": true, "resume_why": "context", "todo_id": env.todoID,
			})
			<-cardCh
			if err == nil || !strings.Contains(err.Error(), "tmux exited") {
				t.Fatalf("releaseLink=%v: expected start failure, got %v", releaseLink, err)
			}
			td := readTodoAPI(t, env.svc, env.todoID)
			if td.DoneAt == nil {
				t.Fatalf("releaseLink=%v: known start error must roll back reopen: %+v", releaseLink, td)
			}
			if releaseLink && td.Agents[0].ReleasedAt == nil {
				t.Fatalf("releaseLink=true: known start error must roll back relink: %+v", td.Agents[0])
			}
		}
	})

	t.Run("unknown start error preserves reopen and active link", func(t *testing.T) {
		env := setupClosedLeadTodo(t, proto.StopUnknown, true)
		env.hub.setStartErr(context.DeadlineExceeded)
		cardCh := make(chan proto.Interaction, 1)
		go env.hub.answerNextCard(t, env.svc, true, nil, cardCh)

		_, err := runToolJSON(t, env.svc, "lead0001", "agent_send", map[string]any{
			"machine": "box", "session_id": "wrk00001",
			"text": "Continue", "resume": true, "resume_why": "context", "todo_id": env.todoID,
		})
		<-cardCh
		if err == nil {
			t.Fatal("expected timeout error")
		}
		td := readTodoAPI(t, env.svc, env.todoID)
		if td.DoneAt != nil || td.Agents[0].ReleasedAt != nil {
			t.Fatalf("unknown start outcome must keep reopen and active link: %+v", td)
		}
	})

	t.Run("agent running while card pending refuses without reopening", func(t *testing.T) {
		env := setupClosedLeadTodo(t, proto.StopUnknown, false)
		cardCh := make(chan proto.Interaction, 1)
		go env.hub.answerNextCard(t, env.svc, true, func() {
			env.hub.setSessions("box", proto.Session{
				SessionID: "wrk00001", MachineID: "box", Agent: "claude", Status: proto.StatusIdle, PaneID: "%1", Cwd: "/code/app",
			})
		}, cardCh)

		_, err := runToolJSON(t, env.svc, "lead0001", "agent_send", map[string]any{
			"machine": "box", "session_id": "wrk00001",
			"text": "Continue", "resume": true, "resume_why": "context", "todo_id": env.todoID,
		})
		<-cardCh
		if err == nil || !strings.Contains(err.Error(), "no longer stopped") {
			t.Fatalf("expected no-longer-stopped refusal, got %v", err)
		}
		if env.hub.startCount() != 0 {
			t.Fatalf("starts = %d, want 0", env.hub.startCount())
		}
		if td := readTodoAPI(t, env.svc, env.todoID); td.DoneAt == nil {
			t.Fatalf("todo must remain done when agent started while card pending: %+v", td)
		}
	})
}

func TestClosedTodoReopenResumePrecheckRefusalsBeforeCard(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T) (closedTodoEnv, string, map[string]any)
		want  string
	}{
		{
			name: "user stop cause refused before card",
			setup: func(t *testing.T) (closedTodoEnv, string, map[string]any) {
				env := setupClosedLeadTodo(t, proto.StopUser, false)
				return env, "lead0001", map[string]any{
					"machine": "box", "session_id": "wrk00001", "text": "go",
					"resume": true, "resume_why": "context", "todo_id": env.todoID,
				}
			},
			want: "user's Resume",
		},
		{
			name: "offline machine refused before card",
			setup: func(t *testing.T) (closedTodoEnv, string, map[string]any) {
				env := setupClosedLeadTodo(t, proto.StopUnknown, false)
				env.hub.setReachable("box", false)
				return env, "lead0001", map[string]any{
					"machine": "box", "session_id": "wrk00001", "text": "go",
					"resume": true, "resume_why": "context", "todo_id": env.todoID,
				}
			},
			want: "could not resume app on Box",
		},
		{
			name: "waiting on user refused before card",
			setup: func(t *testing.T) (closedTodoEnv, string, map[string]any) {
				env := setupClosedLeadTodo(t, proto.StopUnknown, false)
				env.hub.setSessions("box", proto.Session{
					SessionID: "wrk00001", MachineID: "box", Agent: "claude", Status: proto.StatusOffline,
					State: proto.StateNeedsYou, PendingInteractions: 1, Cwd: "/code/app",
					Capabilities: &proto.SessionCapabilities{Send: false, StopCause: proto.StopUnknown},
				})
				return env, "lead0001", map[string]any{
					"machine": "box", "session_id": "wrk00001", "text": "go",
					"resume": true, "resume_why": "context", "todo_id": env.todoID,
				}
			},
			want: "waiting for the user",
		},
		{
			name: "non-compactable full context refused before card",
			setup: func(t *testing.T) (closedTodoEnv, string, map[string]any) {
				env := setupClosedLeadTodo(t, proto.StopUnknown, false)
				env.hub.setSessions("box", proto.Session{
					SessionID: "wrk00001", MachineID: "box", Agent: "gemini", Status: proto.StatusOffline,
					ContextTokens: 95000, ContextWindow: 100000, Cwd: "/code/app",
					Capabilities: &proto.SessionCapabilities{Send: false, StopCause: proto.StopUnknown},
				})
				return env, "lead0001", map[string]any{
					"machine": "box", "session_id": "wrk00001", "text": "go",
					"resume": true, "resume_why": "context", "todo_id": env.todoID,
				}
			},
			want: "cannot be compacted",
		},
		{
			name: "wrong conversation refused before card",
			setup: func(t *testing.T) (closedTodoEnv, string, map[string]any) {
				env := setupClosedLeadTodo(t, proto.StopUnknown, false)
				return env, "lead0002", map[string]any{
					"machine": "box", "session_id": "wrk00001", "text": "go",
					"resume": true, "resume_why": "context", "todo_id": env.todoID,
				}
			},
			want: "not opened from this conversation",
		},
		{
			name: "non-latest agent refused before card",
			setup: func(t *testing.T) (closedTodoEnv, string, map[string]any) {
				env := setupClosedLeadTodo(t, proto.StopUnknown, false)
				env.hub.setSessions("box",
					proto.Session{
						SessionID: "wrk00001", MachineID: "box", Agent: "claude", Status: proto.StatusOffline, Cwd: "/code/app",
						Capabilities: &proto.SessionCapabilities{Send: false, StopCause: proto.StopUnknown},
					},
					proto.Session{
						SessionID: "other001", MachineID: "box", Agent: "claude", Status: proto.StatusOffline, Cwd: "/code/app",
						Capabilities: &proto.SessionCapabilities{Send: false, StopCause: proto.StopUnknown},
					},
				)
				return env, "lead0001", map[string]any{
					"machine": "box", "session_id": "other001", "text": "go",
					"resume": true, "resume_why": "context", "todo_id": env.todoID,
				}
			},
			want: "not the to-do's latest released Agent",
		},
		{
			name: "missing resume_why refused before card",
			setup: func(t *testing.T) (closedTodoEnv, string, map[string]any) {
				env := setupClosedLeadTodo(t, proto.StopUnknown, false)
				return env, "lead0001", map[string]any{
					"machine": "box", "session_id": "wrk00001", "text": "go",
					"resume": true, "todo_id": env.todoID,
				}
			},
			want: "resume_why is required",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, caller, args := tc.setup(t)
			_, err := runToolJSON(t, env.svc, caller, "agent_send", args)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want contains %q", err, tc.want)
			}
			if len(env.hub.ixCh) != 0 {
				t.Fatalf("expected 0 confirmation cards on precheck refusal, got %d", len(env.hub.ixCh))
			}
			if env.hub.startCount() != 0 {
				t.Fatalf("expected 0 starts on precheck refusal, got %d", env.hub.startCount())
			}
			if td := readTodoAPI(t, env.svc, env.todoID); td.DoneAt == nil {
				t.Fatalf("todo must stay done on refusal: %+v", td)
			}
		})
	}
}

func TestTodoReopenAndTaskReopenWithResume(t *testing.T) {
	t.Run("todo_reopen with resume=true approves, reopens, resumes, and notes feed", func(t *testing.T) {
		env := setupClosedLeadTodo(t, proto.StopUnknown, false)
		cardCh := make(chan proto.Interaction, 1)
		go env.hub.answerNextCard(t, env.svc, true, nil, cardCh)

		res, err := runToolJSON(t, env.svc, "lead0001", "todo_reopen", map[string]any{
			"id": env.todoID, "resume": true, "resume_why": "follow up with its context",
			"text": "Add the regression test for login",
		})
		if err != nil {
			t.Fatalf("todo_reopen failed: %v", err)
		}
		ix := <-cardCh
		if ix.ToolName != "todo_reopen" || !strings.Contains(ix.Summary, "follow up with its context") {
			t.Fatalf("unexpected card: %+v", ix)
		}
		if env.hub.startCount() != 1 || !strings.Contains(res, "Reopened "+env.todoID) || !strings.Contains(res, "Resumed") {
			t.Fatalf("res=%q starts=%d", res, env.hub.startCount())
		}
		if td := readTodoAPI(t, env.svc, env.todoID); td.DoneAt != nil || td.Agents[0].ReleasedAt != nil {
			t.Fatalf("todo state = %+v", td)
		}
	})

	t.Run("task_reopen with matching resume_session succeeds", func(t *testing.T) {
		env := setupClosedLeadTodo(t, proto.StopUnknown, true)
		cardCh := make(chan proto.Interaction, 1)
		go env.hub.answerNextCard(t, env.svc, true, nil, cardCh)

		res, err := runToolJSON(t, env.svc, "lead0001", "task_reopen", map[string]any{
			"id": env.todoID, "resume": true, "resume_why": "same context",
			"resume_session": "wrk00001", "text": "Finish login fix",
		})
		if err != nil {
			t.Fatalf("task_reopen failed: %v", err)
		}
		<-cardCh
		if env.hub.startCount() != 1 || !strings.Contains(res, "Reopened "+env.todoID) {
			t.Fatalf("res=%q starts=%d", res, env.hub.startCount())
		}
	})

	t.Run("task_reopen with mismatched resume_session refuses before card", func(t *testing.T) {
		env := setupClosedLeadTodo(t, proto.StopUnknown, false)
		_, err := runToolJSON(t, env.svc, "lead0001", "task_reopen", map[string]any{
			"id": env.todoID, "resume": true, "resume_why": "same context",
			"resume_session": "wrong999", "text": "Finish login fix",
		})
		if err == nil || !strings.Contains(err.Error(), "not "+env.todoID+"'s latest released Agent") {
			t.Fatalf("err = %v", err)
		}
		if len(env.hub.ixCh) != 0 || env.hub.startCount() != 0 {
			t.Fatalf("cards=%d starts=%d", len(env.hub.ixCh), env.hub.startCount())
		}
	})

	t.Run("todo_reopen with resume=true refuses already-open todo before card", func(t *testing.T) {
		env := setupClosedLeadTodo(t, proto.StopUnknown, false)
		resumeHTTPJSON(t, env.svc, http.MethodPatch, "/api/v1/todos/"+env.todoID, map[string]any{"done": false})
		_, err := runToolJSON(t, env.svc, "lead0001", "todo_reopen", map[string]any{
			"id": env.todoID, "resume": true, "resume_why": "same context", "text": "Finish",
		})
		if err == nil || !strings.Contains(err.Error(), "already open") {
			t.Fatalf("err = %v", err)
		}
		if len(env.hub.ixCh) != 0 || env.hub.startCount() != 0 {
			t.Fatalf("cards=%d starts=%d", len(env.hub.ixCh), env.hub.startCount())
		}
	})

	t.Run("todo_reopen with resume=true rolls back on known start failure", func(t *testing.T) {
		env := setupClosedLeadTodo(t, proto.StopUnknown, false)
		env.hub.setStartErr(errors.New("node refused"))
		cardCh := make(chan proto.Interaction, 1)
		go env.hub.answerNextCard(t, env.svc, true, nil, cardCh)

		_, err := runToolJSON(t, env.svc, "lead0001", "todo_reopen", map[string]any{
			"id": env.todoID, "resume": true, "resume_why": "context", "text": "Continue",
		})
		<-cardCh
		if err == nil || !strings.Contains(err.Error(), "node refused") {
			t.Fatalf("err = %v", err)
		}
		if td := readTodoAPI(t, env.svc, env.todoID); td.DoneAt == nil {
			t.Fatalf("todo must roll back to done: %+v", td)
		}
	})

	t.Run("guided status-only reopen neither prompts nor starts a process", func(t *testing.T) {
		env := setupClosedLeadTodo(t, proto.StopUnknown, false)
		res, err := runToolJSON(t, env.svc, "lead0001", "todo_reopen", map[string]any{"id": env.todoID})
		if err != nil {
			t.Fatalf("plain todo_reopen failed: %v", err)
		}
		select {
		case ix := <-env.hub.ixCh:
			t.Fatalf("unexpected approval for %s", ix.ToolName)
		default:
		}
		if env.hub.startCount() != 0 || !strings.Contains(res, "Reopened:") {
			t.Fatalf("res=%q starts=%d", res, env.hub.startCount())
		}
		if td := readTodoAPI(t, env.svc, env.todoID); td.DoneAt != nil {
			t.Fatalf("plain todo_reopen did not reopen: %+v", td)
		}
	})
}

func TestPlainResumeWithoutTodoIDStillRefusesClosedTodo(t *testing.T) {
	env := setupClosedLeadTodo(t, proto.StopUnknown, false)
	_, err := runToolJSON(t, env.svc, "lead0001", "agent_send", map[string]any{
		"machine": "box", "session_id": "wrk00001",
		"text": "Follow up", "resume": true, "resume_why": "context",
	})
	if err == nil {
		t.Fatal("expected refusal when resuming without todo_id on a closed todo")
	}
	for _, want := range []string{"on no open task of yours", `"todo_id": "` + env.todoID + `"`, "todo_reopen", `"continues": "` + env.todoID + `"`} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("err %q missing %q", err.Error(), want)
		}
	}
	if len(env.hub.ixCh) != 0 || env.hub.startCount() != 0 {
		t.Fatalf("cards=%d starts=%d", len(env.hub.ixCh), env.hub.startCount())
	}
	if td := readTodoAPI(t, env.svc, env.todoID); td.DoneAt == nil {
		t.Fatalf("plain resume refusal must leave todo done: %+v", td)
	}
}
