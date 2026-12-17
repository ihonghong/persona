package hub

// Only the fixture process owns this scratch directory. The append-only event log outlives SIGKILL and
// records each outgoing dispatch at the receiving boundary, independently of the Manager database.
import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type workflowConnector struct {
	*fakeExt
	dir string
}

func (f *workflowConnector) record(kind string, args any) {
	b, _ := json.Marshal(map[string]any{"pid": os.Getpid(), "kind": kind, "args": args})
	file, err := os.OpenFile(filepath.Join(f.dir, "events"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		panic(err)
	}
	defer file.Close()
	if _, err = file.Write(append(b, '\n')); err != nil {
		panic(err)
	}
}
func (f *workflowConnector) ConnectorTool(name string) bool {
	return name == rolepipeline.ListTool || name == rolepipeline.SendTool || name == rolepipeline.ReadTool
}
func (f *workflowConnector) CallTool(ctx context.Context, machine, session, name string, args json.RawMessage, asst bool) (proto.ToolResult, bool) {
	switch name {
	case rolepipeline.ListTool:
		return proto.TextResult(`{"accounts":[{"account_id":"fixture","name":"Ensemble (fixture)","status":"active","assistant_control":"confirm","sessions":[{"session_key":"research","title":"Research","can_send":true},{"session_key":"forbidden","title":"Cannot send","can_send":false}]}]}`, false), true
	case rolepipeline.SendTool:
		cc, _ := connector.CallContextOf(ctx)
		f.record("send", map[string]any{"device": cc.OriginDeviceID, "request": args})
		if cc.OriginDeviceID != "dev_workflow" {
			return proto.TextResult("Missing paired owner", true), true
		}
		if _, err := os.Stat(filepath.Join(f.dir, "hold")); err == nil {
			<-ctx.Done()
			return proto.TextResult("interrupted", true), true
		}
		return proto.TextResult("sent", false), true
	case rolepipeline.ReadTool:
		data, err := os.ReadFile(filepath.Join(f.dir, "reply"))
		if err != nil {
			data = []byte(`{"session_key":"research","state":"running"}`)
		}
		f.record("read", args)
		return proto.TextResult(string(data), false), true
	}
	return f.fakeExt.CallTool(ctx, machine, session, name, args, asst)
}

func TestWorkflowLive(t *testing.T) {
	dir := os.Getenv("WORKFLOW_TEMP")
	if dir == "" {
		t.Skip("launched only by dynamic-workflow-live.mjs")
	}
	ctx := t.Context()
	dsn := os.Getenv("WORKFLOW_POSTGRES")
	store, err := db.Open(ctx, dsn, db.HubSet)
	requireNoError(t, err)
	t.Cleanup(store.Close)
	h := newTestHub(t)
	h.store = store
	h.cfg.Token = randomHex(24)
	h.cfg.Name = "Workflow lab"
	requireNoError(t, os.Symlink(os.Getenv("WEB_LIVE_DIST"), filepath.Join(h.cfg.dir, "web")))
	useManagerDB(t, h, dsn)
	mgr := managerDB(t, h)
	token := os.Getenv("WORKFLOW_OWNER")
	seed := os.Getenv("WORKFLOW_SEED") == "yes"
	if seed {
		issueTestDeviceToken(t, store, "dev_workflow", token)
		own := true
		requireNoError(t, mgr.PutSetting(ctx, "assistant", assistant.Settings{MachineID: "server", Main: "main-chat", MainMachineID: "server", MainSupervisesOwnTasks: &own}))
	}
	n := newAssistantNode(t, h)
	n.known["main-chat"] = true
	n.m.online = true
	n.m.info.Home = dir
	n.m.setSessions([]proto.Session{{MachineID: "server", SessionID: "main-chat", Title: "Persona", Assistant: true, Cwd: filepath.Join(dir, ".persona", "assistant"), Agent: "claude", Status: proto.StatusIdle, UpdatedAt: time.Now()}})
	ext := &workflowConnector{fakeExt: fakeExtOf(h), dir: dir}
	repo := filepath.Join(dir, "repo")
	m := newMachine(h, MachineConfig{ID: "box", Name: "Terminal (fixture)"})
	registerMachine(h, m)
	a, b := net.Pipe()
	hp, np := rpc.New("hub", a), rpc.New("node", b)
	m.peer, m.online = hp, true
	worker := func() proto.Session {
		return proto.Session{MachineID: "box", SessionID: "worker", Agent: "claude", Cwd: repo, Status: proto.StatusWorking, Title: "Retry limit · 3 attempts", UpdatedAt: time.Now(), StartedByPersona: true}
	}
	np.OnRequest = func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case "session.start":
			ext.record("start", raw)
			m.setSessions([]proto.Session{worker()})
			return map[string]any{"session": worker()}, nil
		case "session.send", "session.send_once":
			ext.record("terminal_send", raw)
			return map[string]any{"ok": true}, nil
		case "session.items":
			return map[string]any{"items": []any{}}, nil
		case "session.info":
			return map[string]any{"session": worker()}, nil
		case "launchers.check":
			return proto.LauncherCheck{OK: true, Agent: "claude"}, nil
		}
		return map[string]any{}, nil
	}
	go hp.Serve(ctx, a)
	go np.Serve(ctx, b)
	if _, err := os.Stat(filepath.Join(dir, "worker")); err == nil {
		m.setSessions([]proto.Session{worker()})
	}
	as := connectAssistant(t, h)
	as.svc.SetExtensions(ext)
	requireNoError(t, assistant.FixtureWorkflow(ctx, as.svc, repo, seed))
	go as.svc.Run(ctx)
	routes := h.routes()
	// These fixture-only inputs stand in for the two models' tool calls. The browser uses production routes.
	serve := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/__fixture/") {
			if r.Header.Get("Authorization") != "Bearer "+token || r.Method != "POST" {
				w.WriteHeader(403)
				return
			}
			var in struct{ Todo, Head string }
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			var params any
			machine := m
			switch r.URL.Path {
			case "/__fixture/report":
				params = map[string]any{"name": "report_to_supervisor", "session_id": "worker", "assistant": false, "args": map[string]any{"kind": "done", "text": "Three-attempt boundary tested.", "head": in.Head, "evidence": []string{"go test ./..."}}}
			case "/__fixture/review":
				machine = n.m
				params = map[string]any{"name": "task_review", "session_id": "main-chat", "assistant": true, "args": map[string]any{"todo_id": in.Todo, "verdict": "accepted", "user_check": true, "note": "Check the three-attempt limit.", "checks": []any{map[string]any{"criterion": "The regression test proves the three-attempt limit.", "met": true, "evidence": "go test ./... passed on " + in.Head}}}}
			default:
				w.WriteHeader(404)
				return
			}
			raw, _ := json.Marshal(params)
			result, err := nodeAsks(r.Context(), machine, "mcp.call", raw)
			if err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			tool := result.(proto.ToolResult)
			if tool.IsError {
				http.Error(w, textOf(tool), 409)
				return
			}
			_ = json.NewEncoder(w).Encode(textOf(tool))
			return
		}
		routes.ServeHTTP(w, r)
	})
	srv := httptest.NewUnstartedServer(serve)
	srv.Listener.Close()
	srv.Listener, err = net.Listen("tcp", "127.0.0.1:"+os.Getenv("WORKFLOW_PORT"))
	requireNoError(t, err)
	srv.Start()
	defer srv.Close()
	fmt.Println("WORKFLOW_READY", srv.URL)
	<-ctx.Done()
}
