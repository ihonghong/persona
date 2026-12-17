package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/db"
	devicestate "github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type reportQuotaDevices struct{ assistant.Devices }

func (reportQuotaDevices) Canonical(id string) string  { return id }
func (reportQuotaDevices) Has(string) bool             { return false }
func (reportQuotaDevices) ConnectedNodeIDs() []string  { return nil }
func (reportQuotaDevices) List() []devicestate.Summary { return nil }
func (reportQuotaDevices) Summary(string) (devicestate.Summary, bool) {
	return devicestate.Summary{}, false
}
func (reportQuotaDevices) Shown(string) (devicestate.Shown, bool) {
	return devicestate.Shown{}, false
}
func (reportQuotaDevices) Sessions(string) ([]proto.Session, bool) { return nil, false }
func (reportQuotaDevices) Notify(devicewire.NodeEvent)             {}
func (reportQuotaDevices) Session(machine, session string) (proto.Session, bool) {
	return proto.Session{MachineID: machine, SessionID: session, Agent: "agy", Status: proto.StatusWorking}, true
}

type reportQuotaStore struct {
	*backlogStore
	agents      []db.TodoAgentRow
	failReceipt atomic.Bool
	reports     []db.FeedRow
}

func (s *reportQuotaStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	return s.agents, nil
}

func (s *reportQuotaStore) TodoRepositories(context.Context, string) (repository.TaskSet, error) {
	return repository.TaskSet{}, nil
}

func (s *reportQuotaStore) CreateTodoWithRepositories(context.Context, db.TodoRow, repository.CreateBindings) error {
	return nil
}

func (s *reportQuotaStore) SetTodoRepositories(context.Context, string, repository.SetInput) (repository.TaskSet, error) {
	return repository.TaskSet{}, nil
}

func (s *reportQuotaStore) SetTodoRepositoryLinks(context.Context, string, string, repository.LinksInput) (repository.TaskSet, error) {
	return repository.TaskSet{}, nil
}

func (s *reportQuotaStore) PutSetting(ctx context.Context, key string, v any) error {
	if strings.HasPrefix(key, "assistant.worker_report.") && s.failReceipt.Load() {
		return errors.New("temporary storage error")
	}
	return s.backlogStore.PutSetting(ctx, key, v)
}

func (s *reportQuotaStore) AppendFeed(_ context.Context, row db.FeedRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if row.Kind == "report" {
		s.reports = append(s.reports, row)
	}
	return nil
}

func (s *reportQuotaStore) FeedItem(_ context.Context, id string) (*db.FeedRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, row := range s.reports {
		if row.ID == id {
			return &row, nil
		}
	}
	return nil, nil
}

func (s *reportQuotaStore) reportCount() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.reports) }

func reportClient(t *testing.T) (*reportQuotaStore, func(string) proto.ToolResult) {
	t.Helper()
	ctx := t.Context()
	now := time.Now().UTC()
	base := newBacklogStore(false)
	base.seedSetting("assistant.settings", map[string]any{
		"machine_id":            "server",
		"main":                  "main-conv",
		"auto_supervision_mode": "all",
	})
	base.todos = []db.TodoRow{
		{ID: "todo_agy_quota", Title: "AGY Quota Test", Origin: "main-conv", CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
	}
	base.supervision = []db.TodoSupervisionRow{
		{TodoID: "todo_agy_quota", Supervisor: "main-conv", State: "", UpdatedAt: now},
	}
	st := &reportQuotaStore{
		backlogStore: base,
		agents: []db.TodoAgentRow{
			{
				TodoID:    "todo_agy_quota",
				MachineID: "box",
				SessionID: "agy-worker-1",
				Title:     "AGY Worker",
				Cwd:       "/code/app",
				Agent:     "agy",
				LinkedAt:  now.Add(-30 * time.Minute),
			},
		},
	}
	lead := proto.Session{SessionID: "main-conv", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	worker := proto.Session{SessionID: "agy-worker-1", MachineID: "box", Cwd: "/code/app", Agent: "agy", Status: proto.StatusWorking}
	hub := &backlogHub{sessions: []proto.Session{lead, worker}, transcript: map[string][]proto.Item{}}
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Devices: reportQuotaDevices{},
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
	})

	report := func(raw string) proto.ToolResult {
		t.Helper()
		req, err := json.Marshal(map[string]any{
			"name":       "report_to_supervisor",
			"session_id": "agy-worker-1",
			"assistant":  false,
			"args":       json.RawMessage(raw),
		})
		if err != nil {
			t.Fatal(err)
		}
		reply, handled, err := svc.NodeRequest(ctx, "box", "mcp.call", req)
		if err != nil || !handled {
			t.Fatalf("NodeRequest(mcp.call): handled=%v err=%v", handled, err)
		}
		res, ok := reply.(proto.ToolResult)
		if !ok {
			t.Fatalf("NodeRequest reply type %T, want proto.ToolResult", reply)
		}
		return res
	}

	return st, report
}

func TestWorkerReportReceiptRetryKeepsOneEntry(t *testing.T) {
	st, report := reportClient(t)
	args := map[string]any{"kind": "blocked", "text": "Waiting for feedback", "report_id": "10000000-0000-4000-8000-000000000003", "reported_at": time.Now().UTC(), "report_todo_id": "other"}
	submit := func() proto.ToolResult { raw, _ := json.Marshal(args); return report(string(raw)) }
	if !submit().IsError || st.reportCount() != 0 {
		t.Fatal("another task received a report")
	}
	args["report_todo_id"] = "todo_agy_quota"
	st.failReceipt.Store(true)
	if res := submit(); !res.IsError || res.ErrorKind != proto.ToolErrorUnavailable || st.reportCount() != 1 {
		t.Fatalf("expected retryable result after feed write: %+v", res)
	}
	st.failReceipt.Store(false)
	for range 2 {
		if res := submit(); res.IsError || st.reportCount() != 1 {
			t.Fatalf("duplicate or lost report: %+v", res)
		}
	}
}

func TestReportToSupervisorRejectedCallsDoNotBurnQuotaAndRateLimitIsStructured(t *testing.T) {
	_, report := reportClient(t)
	// Repeated malformed and late-rejected reports must return actionable errors and must NOT consume the 10-in-10m quota.
	rejected := []struct {
		name      string
		payload   string
		wantParts []string
		forbid    []string
	}{
		{
			name:      "evidence string",
			payload:   `{"kind":"done","text":"finished","evidence":"go test ok"}`,
			wantParts: []string{`field "evidence"`, "JSON array of strings", "example:"},
			forbid:    []string{"[]string"},
		},
		{
			name:      "wait_target string",
			payload:   `{"kind":"done","phase":"waiting","text":"waiting","wait_state":{"waiting_on":"external","wait_target":"PR #1","reason":"CI"}}`,
			wantParts: []string{`field "wait_state.wait_target"`, `{"ref":"..."`},
			forbid:    []string{"TaskWaitTarget"},
		},
		{
			name:      "invalid kind",
			payload:   `{"kind":"update","text":"still running"}`,
			wantParts: []string{"kind must be progress, question, blocked or done"},
		},
		{
			name:      "late rejection invalid criterion number",
			payload:   `{"kind":"progress","text":"checking criteria","criteria":[{"number":0,"state":"pending"}]}`,
			wantParts: []string{"criteria: number must be between"},
		},
		{
			name:      "late rejection findings on ordinary task",
			payload:   `{"kind":"done","text":"found issue","findings":[{"id":"f1","summary":"bug","next":"fix","source":"log"}]}`,
			wantParts: []string{"multi_issue_report"},
		},
		{
			name:      "late rejection unlinked delivery_pr",
			payload:   `{"kind":"done","text":"opened PR","delivery_pr":"https://github.com/example/repo/pull/99"}`,
			wantParts: []string{"delivery_pr association failed"},
		},
	}

	// Run two passes (12 rejected calls > reportLimit of 10) to prove rejected reports never burn quota.
	for pass := range 2 {
		for _, tc := range rejected {
			res := report(tc.payload)
			text := ""
			if len(res.Content) > 0 {
				text = res.Content[0].Text
			}
			if !res.IsError {
				t.Fatalf("pass %d %s: expected error, got %q", pass, tc.name, text)
			}
			if res.ErrorKind == proto.ToolErrorRateLimited {
				t.Fatalf("pass %d %s: unexpectedly rate-limited: %+v", pass, tc.name, res)
			}
			for _, want := range tc.wantParts {
				if !strings.Contains(text, want) {
					t.Errorf("pass %d %s: error %q missing %q", pass, tc.name, text, want)
				}
			}
			for _, bad := range tc.forbid {
				if strings.Contains(text, bad) {
					t.Errorf("pass %d %s: error %q leaked %q", pass, tc.name, text, bad)
				}
			}
		}
	}

	// All 10 valid reports in the 10-minute window must still succeed.
	for i := range 10 {
		res := report(`{"kind":"progress","text":"valid step","evidence":["check passed"]}`)
		if res.IsError {
			t.Fatalf("valid report %d failed after rejected calls: %+v", i+1, res)
		}
	}

	// The 11th valid report must return structured ToolErrorRateLimited with a positive RetryAfter.
	limited := report(`{"kind":"progress","text":"eleventh report"}`)
	if !limited.IsError {
		t.Fatalf("11th valid report succeeded, want rate_limited error")
	}
	if limited.ErrorKind != proto.ToolErrorRateLimited {
		t.Fatalf("ErrorKind = %q, want %q (result=%+v)", limited.ErrorKind, proto.ToolErrorRateLimited, limited)
	}
	if limited.RetryAfter <= 0 || limited.RetryAfter > 600 {
		t.Fatalf("RetryAfter = %d, want in (0, 600]", limited.RetryAfter)
	}
}
