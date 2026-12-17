//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxoffer/inboxoffertest"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestInteractiveTurnLegacyHandoffWaitsForSend(t *testing.T) {
	h, _, it := handoffHub(t)
	const sendDelay = 200 * time.Millisecond
	h.f.onSendOnce = func(_ *fakeHub, _ map[string]any) { <-time.After(sendDelay) }
	started := time.Now()
	code, _ := handoffCall(t, h, it.ID, `{"text":"Check the dates","client_id":"`+handoffClient+`"}`)
	elapsed := time.Since(started)
	if code != 200 || elapsed < sendDelay {
		t.Fatalf("legacy handoff status=%d, response=%v", code, elapsed)
	}
	t.Logf("legacy handoff: injected send=%v HTTP=%v", sendDelay, elapsed)
}

// The real manager routes and worker use this store in the timing tests. SQL
// claim and replay behavior is also exercised against Postgres in internal/db.
type interactiveLatencyStore struct {
	*inboxMemStore
	platformtest.InteractiveQueue
}

func TestWorkspaceFirstTurnWorker(t *testing.T) {
	ctx := t.Context()
	store := todoTestDB(t)
	env := newTodoEnv(t, store)
	env.f.launcherList = []proto.Launcher{{Name: "claude", Agent: "claude", Source: "path"}}
	now := time.Now()
	record := extension.Record{ID: "example", Source: "local", Version: "1.0.0", Enabled: true, InstalledAt: now, UpdatedAt: now, Manifest: json.RawMessage(`{}`)}
	if err := store.PutExtension(ctx, record); err != nil {
		t.Fatal(err)
	}
	key := db.ExtensionConversationKey{ExtensionInstallation: db.ExtensionInstallation{OwnerScope: "owner", ManagerScope: "manager",
		InstallationScope: db.ExtensionInstallationScope(record.ID, now), ExtensionID: record.ID}, ScopeKind: "list", ObjectRef: "obj_aaaa"}
	scope := db.ExtensionTurnScope{Key: key, StorageID: record.ID, UpdatedAt: now}
	turns := env.s.workspaceTurns()
	receipt, err := turns.Admit(ctx, scope, "first", handoffClient, "Compare")
	if err != nil || receipt.State != "queued" || len(env.f.sends) != 0 {
		t.Fatalf("before launch: %+v, %v", receipt, err)
	}
	response := httptest.NewRecorder()
	writeInteractiveTurn(response, receipt, http.StatusAccepted)
	var reply interactiveTurnReply
	if err := json.Unmarshal(response.Body.Bytes(), &reply); err != nil || reply.Target == nil || reply.Target.SessionID == "" {
		t.Fatalf("receipt: %s, %v", response.Body, err)
	}
	env.f.onAssistantSend = func(_ *fakeHub, params map[string]any) {
		row, err := store.ExtensionConversationBinding(ctx, key)
		if err != nil || row == nil || row.Conversation != *reply.Target || params["new_session_id"] != row.Conversation.SessionID || params["client_msg_id"] != receipt.ID || params["is_main"] != false {
			t.Errorf("first tool lookup during start: %+v, %v, %v", row, params, err)
		}
	}
	claim, err := store.ClaimAssistantTurn(ctx)
	if err != nil || claim == nil {
		t.Fatalf("claim: %v, %v", claim, err)
	}
	env.s.runInteractiveTurn(ctx, store, *claim)
	replay, err := turns.Admit(ctx, scope, "second", handoffClient, "Compare")
	if err != nil || replay.State != "done" || len(env.f.sends) != 1 {
		t.Fatalf("after launch: %+v, %v", replay, err)
	}
}

func useInteractiveLatencyStore(h *inboxHub) *interactiveLatencyStore {
	st := &interactiveLatencyStore{inboxMemStore: h.st}
	h.Service.setStore(func() Store { return st })
	return st
}

func TestInteractiveTurnStartEffortAfterClear(t *testing.T) {
	for _, transport := range []string{"sync", "queued"} {
		t.Run(transport, func(t *testing.T) {
			for _, tc := range []struct {
				name, carriedEffort, body, wantEffort, wantPickEffort string
			}{
				{"profile", "", `{"prompt":"hello","main":true,"effort":"high"}`, "xhigh", ""},
				{"carried pick", "medium", `{"prompt":"hello","main":true,"effort":"high"}`, "medium", "medium"},
				{"explicit pick", "medium", `{"prompt":"hello","main":true,"launcher":"gw","model":"opus","effort":"high"}`, "high", "high"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					h := newInboxHub(t)
					store := useInteractiveLatencyStore(h)
					putLaunchers(t, h.Service, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
						Name: "gw", BaseURL: "https://gw.example", Model: "opus", Effort: "high",
					}})
					setModel(t, h.Service, "assistant", ModelBinding{Provider: "launcher.gw", Model: "opus", Effort: "xhigh"})
					setSettings(t, h.Service, func(v *Settings) { v.Main = "main" })
					h.f.setSessions("server", proto.Session{SessionID: "main", Assistant: true, Launcher: "gw"})
					pick, err := json.Marshal(proto.ModelPick{Launcher: "gw", Model: "opus", Effort: tc.carriedEffort})
					if err != nil {
						t.Fatal(err)
					}
					if res := putPick(t, h.Service, "main", string(pick)); res.Code != http.StatusOK {
						t.Fatalf("set pick: %d %s", res.Code, res.Body.String())
					}
					if code, reply := inboxCall(t, h.Service, http.MethodPost, "/api/v1/assistant/main/clear", `{"expect":"main"}`); code != http.StatusOK {
						t.Fatalf("clear: %d %v", code, reply)
					}

					path := "/api/v1/assistant/conversations"
					if transport == "queued" {
						path += "?defer_start=" + handoffClient
					}
					code, reply := inboxCall(t, h.Service, http.MethodPost, path, tc.body)
					if transport == "queued" {
						if code != http.StatusAccepted || reply["state"] != "queued" {
							t.Fatalf("admit: %d %v", code, reply)
						}
						row, err := store.ClaimAssistantTurn(t.Context())
						if err != nil || row == nil {
							t.Fatalf("claim: %v %v", row, err)
						}
						h.Service.runInteractiveTurn(t.Context(), store, *row)
						code, reply = inboxCall(t, h.Service, http.MethodGet, "/api/v1/assistant/turns/"+handoffClient, "")
						if reply["state"] != "done" {
							t.Fatalf("start receipt: %d %v", code, reply)
						}
					}
					session, ok := reply["session"].(map[string]any)
					if code != http.StatusOK || !ok {
						t.Fatalf("start: %d %v", code, reply)
					}
					sent := h.f.lastSend(t)
					if sent["launcher"] != "gw" || sent["model"] != "opus" || sent["effort"] != tc.wantEffort || session["effort"] != tc.wantEffort {
						t.Fatalf("start effort: node=%q session=%q want=%q (launcher=%q model=%q)", sent["effort"], session["effort"], tc.wantEffort, sent["launcher"], sent["model"])
					}
					kept, ok := session["model_pick"].(map[string]any)
					effort, _ := kept["effort"].(string)
					if !ok || kept["launcher"] != "gw" || kept["model"] != "opus" || effort != tc.wantPickEffort {
						t.Fatalf("kept pick: %v, want gw/opus effort %q", kept, tc.wantPickEffort)
					}
				})
			}
		})
	}
}

func TestInteractiveInboxHandoffPersistsDeliveryBeforeRetryingRecord(t *testing.T) {
	h, _, it := handoffHub(t)
	st := useInteractiveLatencyStore(h)
	h.f.setSessions("server", proto.Session{MachineID: "server", SessionID: "side-chat", Assistant: true, Status: proto.StatusIdle})
	version := inboxVersion(it)
	body := rawJSON(map[string]any{"text": "Summarize the entire body: alpha and omega", "client_id": handoffClient,
		"version": version, "session": SessionRef{MachineID: "server", SessionID: "side-chat"}, "mark_done": true})
	path := "/api/v1/inbox/" + it.ID + "/handoff/queue"
	const sendDelay = 200 * time.Millisecond
	h.f.onSendOnce = func(_ *fakeHub, _ map[string]any) { <-time.After(sendDelay) }
	started := time.Now()
	status, receipt := inboxCall(t, h.Service, "POST", path, string(body))
	admitted := time.Since(started)
	if status != 202 || receipt["target"] == nil || len(sendOnces(h.f)) > 0 {
		t.Fatalf("early handoff status=%d %v, sends=%v", status, receipt, sendOnces(h.f))
	}
	run := func() string {
		t.Helper()
		row, err := st.ClaimAssistantTurn(t.Context())
		if err != nil || row == nil {
			t.Fatalf("claim %+v %v", row, err)
		}
		h.Service.runInteractiveTurn(t.Context(), st, *row)
		recorded, _ := st.AssistantTurn(t.Context(), row.ID)
		return recorded.State
	}
	st.imu.Lock()
	st.down = errors.New("inbox database unavailable")
	st.imu.Unlock()
	if state := run(); state != "recording" {
		t.Fatalf("after sending: %s", state)
	}
	if state := run(); state != "recording" {
		t.Fatalf("failed bookkeeping: %s", state)
	}
	if !it.open() || len(sendOnces(h.f)) != 1 {
		t.Fatal("failed record filed the item or sent it twice")
	}
	// New email arrived before the Inbox record could commit. Record the turn
	// that went in, but leave the newer item unread and open.
	h.Service.inbox.mu.Lock()
	it.Last = "101"
	h.Service.inbox.mu.Unlock()
	st.imu.Lock()
	st.down = nil
	st.imu.Unlock()
	if state := run(); state != "done" {
		t.Fatalf("bookkeeping retry: %s", state)
	}
	sends := sendOnces(h.f)
	if len(sends) != 1 || sends[0]["client_msg_id"] != handoffClient || !strings.Contains(sends[0]["text"].(string), "alpha and omega") {
		t.Fatalf("lost or duplicated the input: %v", sends)
	}
	t.Logf("queued handoff: injected send=%v HTTP=%v completed with record retry=%v", sendDelay, admitted, time.Since(started))
	if n, _ := recordedHandoffCounts(h, it); n != 1 || !it.open() || it.Read || !st.saved(it.ID) {
		t.Fatalf("handoff count=%d, open=%t, read=%t", n, it.open(), it.Read)
	}
}

func TestInteractiveTurnReceiptIsScopedToSubmittingDevice(t *testing.T) {
	h, _, it := handoffHub(t)
	useInteractiveLatencyStore(h)
	path := "/api/v1/inbox/" + it.ID + "/handoff/queue"
	post := `{"text":"Check the dates","client_id":"` + handoffClient + `"}`
	if code, _ := inboxCall(t, h.Service, "POST", path, post, roleExtension); code != 403 {
		t.Fatalf("extension admission status %d", code)
	}
	r := httptest.NewRequest("POST", path, strings.NewReader(post))
	r.Header.Set(assistantwire.DeviceIDHeader, "dev_example")
	w := httptest.NewRecorder()
	h.Service.ServeHTTP(w, r)
	if w.Code != 202 {
		t.Fatalf("owner admission status %d: %s", w.Code, w.Body)
	}
	receipt := "/api/v1/assistant/turns/" + handoffClient
	if code, _ := inboxCall(t, h.Service, "GET", receipt, ""); code != 404 {
		t.Fatalf("wrong-device read status %d", code)
	}
	r = httptest.NewRequest("GET", receipt, nil)
	r.Header.Set(assistantwire.DeviceIDHeader, "dev_example")
	w = httptest.NewRecorder()
	h.Service.ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"queued"`) {
		t.Fatalf("owner receipt status %d: %s", w.Code, w.Body)
	}
}

func TestInteractiveInboxRestingConversation(t *testing.T) {
	for _, test := range inboxoffertest.QueuedChanges() {
		t.Run(test.Name, func(t *testing.T) {
			h, _, it := handoffHub(t)
			st := useInteractiveLatencyStore(h)
			to := SessionRef{MachineID: "server", SessionID: "resting"}
			row := proto.Session{MachineID: to.MachineID, SessionID: to.SessionID, Assistant: true, Agent: "codex",
				Cwd: "/example/.persona/assistant", State: proto.StateOffline, Status: proto.StatusOffline}
			h.f.setSessions("server", row)
			body := rawJSON(map[string]any{"text": "Check the dates", "client_id": handoffClient,
				"version": inboxVersion(it), "session": to})
			status, _ := inboxCall(t, h.Service, "POST", "/api/v1/inbox/"+it.ID+"/handoff/queue", string(body))
			if status != http.StatusAccepted || len(sendOnces(h.f)) != 0 {
				t.Fatalf("admission status %d, sends %d", status, len(sendOnces(h.f)))
			}
			if test.Change != nil {
				test.Change(&row)
				h.f.setSessions("server", row)
			}
			run := func() string {
				t.Helper()
				turn, err := st.ClaimAssistantTurn(t.Context())
				if err != nil || turn == nil {
					t.Fatalf("claim %v: %v", turn, err)
				}
				h.Service.runInteractiveTurn(t.Context(), st, *turn)
				settled, err := st.AssistantTurn(t.Context(), turn.ID)
				if err != nil {
					t.Fatal(err)
				}
				return settled.State
			}
			state := run()
			if test.Change != nil {
				if n, _ := recordedHandoffCounts(h, it); state != "failed" || len(sendOnces(h.f)) != 0 || n != 0 {
					t.Fatalf("invalid target: state %s, sends %d, records %d", state, len(sendOnces(h.f)), n)
				}
				return
			}
			if state != "recording" || run() != "done" {
				t.Fatalf("handoff state %s", state)
			}
			sends := sendOnces(h.f)
			if n, _ := recordedHandoffCounts(h, it); len(sends) != 1 || sends[0]["session_id"] != to.SessionID ||
				sends[0]["client_msg_id"] != handoffClient || n != 1 {
				t.Fatalf("sends %v, records %d", sends, n)
			}
		})
	}
}

// Check the decorated row and the node row together, including marks cleared from
// the usual fleet presentation. A missing device must fail before a write.
func TestInteractiveInboxFleetRechecksConversation(t *testing.T) {
	for _, test := range inboxoffertest.FleetChanges() {
		t.Run(test.Name, func(t *testing.T) {
			h, _, it := handoffHub(t)
			d := newFleetDevs()
			n := d.add("server", "Studio")
			h.Service.devs = d
			m, _ := h.Service.fleetMachine("server")
			row := proto.Session{MachineID: m.ID, SessionID: "project", Cwd: m.assistantCwd(), Agent: "codex", Status: proto.StatusOffline}
			if test.Change != nil {
				test.Change(&row)
			}
			d.setSessions(m.ID, []proto.Session{row})
			h.f.setSessions(m.ID, row)
			n.away = test.Name == "disconnected"
			in := queuedInboxHandoff{Item: it.ID, Text: "Review", Session: &SessionRef{MachineID: m.ID, SessionID: row.SessionID}}
			_, err := h.Service.deliverQueuedInboxHandoff(t.Context(), in, handoffClient, "")
			want := test.Name == "resting" || test.Name == "interrupted" || test.Name == "automatic retirement"
			if (err == nil) != want {
				t.Fatalf("send wanted %t, error %v", want, err)
			}
			if !want && len(sendOnces(h.f)) > 0 {
				t.Fatal("blocked conversation received a message")
			}
		})
	}
}
