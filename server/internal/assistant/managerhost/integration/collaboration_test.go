package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/managerhost"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	_ "github.com/nwverse/persona/server/internal/modules/all"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	collabSettings = "/api/v1/settings/collab"
	larkSettings   = collabSettings + "/lark"
	groupsAPI      = "/api/v1/collab/groups"
	privateTurn    = "privately reported observation"
	publicSummary  = "Approved release summary"
)

// The only stand-in for the Agents sits below the production A2A driver. A private
// turn immediately before the request must never become a group reply.
type collabNodes struct {
	assistant.Devices
	mu       sync.Mutex
	sends    []string
	failNext bool
	items    map[string][]proto.Item
}

func (n *collabNodes) sent() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.sends)
}

func (n *collabNodes) CallNode(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, error) {
	if method != "session.a2a.send" && method != assistant.DeviceSessionItems {
		return n.Devices.CallNode(ctx, machine, method, raw)
	}
	var p struct {
		Session   string `json:"session_id"`
		Client    string `json:"client_msg_id"`
		Text      string
		Interrupt bool                `json:"a2a_interrupt"`
		Source    proto.MessageSource `json:"message_source"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if method == assistant.DeviceSessionItems {
		return json.Marshal(map[string]any{"items": n.items[p.Session]})
	}
	n.sends = append(n.sends, p.Session)
	if machine != "box" || p.Client == "" || p.Interrupt || p.Text == "" || strings.Contains(p.Text, "unrelated private chat") {
		return nil, fmt.Errorf("invalid delivery to %s on %s", p.Session, machine)
	}
	if p.Source.Kind != proto.SourceConversation || p.Source.ConversationID != "" || !strings.HasPrefix(p.Source.Title, "Persona · collab:") {
		return nil, fmt.Errorf("not a manager-originated turn: %+v", p.Source)
	}
	result := privateTurn + " by " + p.Session
	if p.Session == "chair-session" {
		result = publicSummary
	}
	n.items[p.Session] = []proto.Item{
		{Role: "user", ClientMsgID: "another-turn"},
		{Role: "assistant", Kind: proto.KindText, Text: "unrelated private chat"},
		{Role: "user", ClientMsgID: p.Client, Text: p.Text},
		{Role: "assistant", Kind: proto.KindText, Text: result, IsError: n.failNext},
		{Kind: "turn_duration", ID: "end-" + p.Client},
	}
	n.failNext = false
	return json.RawMessage(`{"ok":true}`), nil
}

type collabRoom struct {
	t     *testing.T
	nodes *collabNodes
	dir   string
	st    *db.DB
	host  *extmgr.Manager
	peer  *rpc.Peer
	cards chan proto.Interaction
	stop  func()
}

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

func newCollabRoom(t *testing.T) *collabRoom {
	t.Helper()
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " is required for the collaboration integration test")
	}
	st, err := db.Open(t.Context(), dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.TruncateForTest(t.Context()); err != nil {
		t.Fatal(err)
	}
	inventory := grouptest.Inventory("box", "chair-session", "research-session")
	for i := range inventory.Rows {
		inventory.Rows[i].Agent = "codex"
	}
	inventory.Rows = append(inventory.Rows, proto.Session{MachineID: "box", SessionID: "runtime.worker-0001", Agent: "pi", Status: proto.StatusIdle,
		SourceKind: proto.SourceRuntime, Capabilities: &proto.SessionCapabilities{Send: true, Read: true}})
	r := &collabRoom{t: t, st: st, dir: t.TempDir(), nodes: &collabNodes{Devices: inventory.Fleet(), items: map[string][]proto.Item{}}}
	r.start()
	return r
}

// Use the manager's real host wiring. The loopback Hub terminates the bus, captures
// the phone's permission cards, and relays each device's resolution back over it.
func (r *collabRoom) start() {
	t := r.t
	t.Helper()
	cards := make(chan proto.Interaction, 16)
	ready := make(chan *rpc.Peer, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ws, err := websocket.Accept(w, req, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		conn := bus.NewConn(req.Context(), ws)
		peer := rpc.New("test-hub", conn)
		peer.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
			if method == assistantwire.MethodHello {
				var hello assistantwire.Hello
				hello.Owner = "Owner"
				hello.Locale = "en"
				hello.Assistant.MachineID = "box"
				hello.Agents.A2A.Machines = []string{"box"}
				return hello, nil
			}
			return map[string]any{"ok": true}, nil
		}
		peer.OnEvent = func(event string, raw json.RawMessage) {
			var ev assistantwire.FleetInteraction
			if event == assistantwire.EventFleetInteraction && json.Unmarshal(raw, &ev) == nil {
				select {
				case cards <- ev.Interaction:
				case <-req.Context().Done():
				}
			}
		}
		select {
		case ready <- peer:
		case <-req.Context().Done():
			return
		}
		_ = peer.Serve(req.Context(), conn)
	}))
	t.Cleanup(srv.Close)
	peers, _ := managerhost.New(devices.Options{}, func(err error) { t.Errorf("host: %v", err) })
	b := assistant.NewBusHub(assistant.BusOptions{Hub: srv.URL, Token: "jb_stub", Devices: r.nodes})
	svc := assistant.New(assistant.Options{Hub: b, Store: func() assistant.Store { return r.st }, Devices: r.nodes, Modules: []modapi.Module{}})
	h := peers.NewExtensions(extmgr.Options{Config: &extmgr.Config{}, Dir: r.dir, Store: r.st, Devices: r.nodes, Lang: func() i18n.Lang { return "en" }}, b, svc)
	if h == nil {
		t.Fatal("no extension host")
	}
	svc.SetExtensions(h)
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	wg.Go(func() { _ = h.Run(ctx) })
	wg.Go(func() { _ = b.Run(ctx, svc) })
	r.stop = sync.OnceFunc(func() { cancel(); wg.Wait() })
	t.Cleanup(r.stop)
	deadline, done := context.WithTimeout(ctx, 10*time.Second)
	defer done()
	select {
	case <-h.Started():
	case <-deadline.Done():
		t.Fatal("host did not start")
	}
	if err := b.Wait(deadline); err != nil {
		t.Fatal(err)
	}
	r.host, r.peer, r.cards = h, <-ready, cards
}

func (r *collabRoom) call(role, method, path, body string, status int) []byte {
	r.t.Helper()
	req := httptest.NewRequestWithContext(r.t.Context(), method, path, strings.NewReader(body))
	req.Header.Set(extwire.HeaderDevice, "device-1")
	req.Header.Set(extwire.HeaderRole, role)
	req.Header.Set(extwire.HeaderLang, "en")
	out := httptest.NewRecorder()
	r.host.ServeHTTP(out, req)
	if out.Code != status {
		r.t.Fatalf("%s %s as %s: got %d, want %d: %s", method, path, role, out.Code, status, out.Body)
	}
	return out.Body.Bytes()
}

func (r *collabRoom) read(path string, out any) {
	r.t.Helper()
	if err := json.Unmarshal(r.call("full", "GET", path, "", 200), out); err != nil {
		r.t.Fatal(err)
	}
}

func (r *collabRoom) create() string {
	r.t.Helper()
	var settings struct{ Enabled bool }
	r.read(collabSettings, &settings)
	if settings.Enabled {
		r.t.Fatal("collaboration should start disabled")
	}
	r.call("scoped", "PUT", collabSettings, `{"enabled":true}`, 403)
	r.call("full", "PUT", collabSettings, `{"enabled":true}`, 200)
	raw := r.call("full", "POST", groupsAPI, `{"name":"Review panel","members":[
  {"participant_id":"chair","display_name":"Chair","kind":"persona_agent","role":"chair",
   "binding":{"endpoint_kind":"persona_conversation","conversation_id":"chair-session"}},
  {"participant_id":"research","display_name":"Research","kind":"persona_agent","role":"member",
   "binding":{"endpoint_kind":"persona_conversation","conversation_id":"research-session"}},
  {"participant_id":"build","display_name":"Build","kind":"coding_agent","role":"member",
   "binding":{"endpoint_kind":"coding_a2a","agent_ref":{"machine":"box","session":"runtime.worker-0001"}}}
 ]}`, 201)
	var created struct{ Group struct{ ID string } }
	if json.Unmarshal(raw, &created) != nil || created.Group.ID == "" {
		r.t.Fatalf("create: %s", raw)
	}
	return created.Group.ID
}

func (r *collabRoom) card() proto.Interaction {
	r.t.Helper()
	select {
	case ix := <-r.cards:
		if ix.Kind != proto.IxPermission || ix.ToolName != "collab_send" || ix.ID == "" || !ix.Private || ix.DecisionClass != proto.DecisionInPerson || ix.SessionID != "" {
			r.t.Fatalf("unexpected card %+v", ix)
		}
		return ix
	case <-time.After(12 * time.Second):
		r.t.Fatalf("no collaboration permission card, delivered %v", r.nodes.sent())
	}
	return proto.Interaction{}
}

func (r *collabRoom) answer(ix proto.Interaction, role string, allow bool, status int) {
	r.t.Helper()
	r.resolve(ix, role, role == "full", allow, status)
}

func (r *collabRoom) resolve(ix proto.Interaction, role string, ownerAnswer, allow bool, status int) {
	r.t.Helper()
	header := http.Header{}
	header.Set(assistantwire.RoleHeader, role)
	header.Set(assistantwire.DeviceIDHeader, "device-1")
	header.Set(assistantwire.InteractionCreatedAtHeader, ix.CreatedAt.Format(time.RFC3339Nano))
	req := assistantwire.HTTPRequest{Method: "POST", Path: "/api/v1/interactions/" + ix.ID + "/resolve", Header: header, OwnerAnswer: ownerAnswer, Body: []byte(fmt.Sprintf(`{"allow":%t}`, allow))}
	var out assistantwire.HTTPResponse
	ctx, cancel := context.WithTimeout(r.t.Context(), 5*time.Second)
	defer cancel()
	if err := r.peer.Call(ctx, assistantwire.MethodHTTP, req, &out); err != nil {
		r.t.Fatal(err)
	}
	if out.Status != status {
		r.t.Fatalf("resolve %s as %s: %d %s", ix.ID, role, out.Status, out.Body)
	}
}

type roomDetail struct {
	Messages []collabwire.GroupMessage
	Runs     []collabwire.GroupRun
}

func (r *collabRoom) detail(group string) roomDetail {
	var out roomDetail
	r.read(groupsAPI+"/"+group, &out)
	return out
}

func (r *collabRoom) wait(what string, ok func() bool) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), 12*time.Second)
	defer cancel()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for !ok() {
		select {
		case <-tick.C:
		case <-ctx.Done():
			r.t.Fatalf("waiting for %s: %v, delivered %v", what, ctx.Err(), r.nodes.sent())
		}
	}
}

func TestCollaborationMessages(t *testing.T) {
	r := newCollabRoom(t)
	group := r.create()
	post := "/api/v1/messaging/collab/conversations/" + group + "/messages"
	body := `{"client_id":"request-1","text":"@research check the plan"}`
	r.call("full", "POST", post, `{"client_id":"unauthorized","text":"@build send","expect_user":"research"}`, 409)
	var first, replay wire.MessagingSendReceipt
	if json.Unmarshal(r.call("full", "POST", post, body, 200), &first) != nil || json.Unmarshal(r.call("full", "POST", post, body, 200), &replay) != nil || first.MessageID == "" || first.MessageID != replay.MessageID {
		t.Fatalf("unstable receipt: %+v vs %+v", first, replay)
	}
	ix := r.card()
	r.answer(ix, "scoped", true, 403)
	r.resolve(ix, "full", false, true, 403)
	r.answer(ix, "full", false, 200)
	r.wait("denial visible in Messages", func() bool {
		d := r.detail(group)
		return len(d.Runs) == 1 && d.Runs[0].StopReason == "dispatch_denied"
	})
	if got := r.nodes.sent(); len(got) != 0 {
		t.Fatalf("denial delivered %v", got)
	}

	r.nodes.mu.Lock()
	r.nodes.failNext = true
	r.nodes.mu.Unlock()
	failed := `{"client_id":"request-2","text":"@build check the release"}`
	r.call("full", "POST", post, failed, 200)
	r.answer(r.card(), "full", true, 200)
	r.wait("asynchronous failure in Messages", func() bool {
		d := r.detail(group)
		return len(d.Runs) == 2 && slices.ContainsFunc(d.Runs, func(run collabwire.GroupRun) bool { return run.StopReason == collabwire.RunStopReasonDispatchFailed })
	})
	r.call("full", "POST", post, failed, 200)
	retry := `{"client_id":"request-3","text":"@build check again"}`
	r.call("full", "POST", post, retry, 200)
	r.answer(r.card(), "full", true, 200)
	r.wait("fresh result after failure", func() bool {
		return slices.ContainsFunc(r.detail(group).Messages, func(m collabwire.GroupMessage) bool {
			return m.SenderID == "build" && m.Text == privateTurn+" by runtime.worker-0001"
		})
	})
	r.call("full", "POST", post, retry, 200)
	d := r.detail(group)
	statements := slices.DeleteFunc(d.Messages, func(m collabwire.GroupMessage) bool { return m.Kind == collabwire.GroupMessageKindSystem })
	if len(d.Runs) != 3 || len(statements) != 4 || !slices.Equal(r.nodes.sent(), []string{"runtime.worker-0001", "runtime.worker-0001"}) {
		t.Fatalf("replay: %d runs, %d statements, sends %v", len(d.Runs), len(statements), r.nodes.sent())
	}

	var history wire.MessagingMessagePage
	r.read(post, &history)
	if !slices.ContainsFunc(history.Messages, func(m wire.MessagingMessage) bool {
		return !m.Mine && m.Sender.ID == "build" && m.Sender.Name == "Build" && m.Text == privateTurn+" by runtime.worker-0001"
	}) {
		t.Fatalf("missing attributed result in Messages: %+v", history)
	}
}

// Restart the host, Assistant and permission worker with the same durable manager
// database while an owner card is open. Its old permission cannot authorize a send.
func TestCollaborationPendingRestart(t *testing.T) {
	r := newCollabRoom(t)
	group := r.create()
	post := "/api/v1/messaging/collab/conversations/" + group + "/messages"
	body := `{"client_id":"pending","text":"@research review"}`
	r.call("full", "POST", post, body, 200)
	stale := r.card()
	r.stop()
	r.start()
	r.call("full", "POST", post, body, 200)
	r.answer(stale, "full", true, 410)
	if d := r.detail(group); len(d.Runs) != 1 || d.Runs[0].StopReason != collabwire.RunStopReasonDispatchInterrupted || d.Runs[0].ActiveTurn != nil || len(r.nodes.sent()) != 0 {
		t.Fatalf("unsafe recovery: %+v, deliveries %v", d, r.nodes.sent())
	}
}
