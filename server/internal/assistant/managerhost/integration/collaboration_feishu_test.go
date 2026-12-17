package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/extensions/lark/botcodec"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

const botAPI = "/api/v1/bots/feishu"

type collabBot struct {
	t           *testing.T
	connections chan *websocket.Conn
	ws          *websocket.Conn
	mu          sync.Mutex
	writes      []string
}

func newCollabBot(r *collabRoom) *collabBot {
	t := r.t
	f := &collabBot{t: t, connections: make(chan *websocket.Conn, 2)}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	r.call("full", "PUT", botAPI, fmt.Sprintf(`{"enabled":true,"app_id":"cli_test","app_secret":"stub","domain":%q,"features":{"main":true,"cards":true}}`, srv.URL), 200)
	f.connect()
	var pair struct{ Pairing struct{ Code string } }
	if err := json.Unmarshal(r.call("full", "POST", botAPI+"/pair", "", 200), &pair); err != nil || pair.Pairing.Code == "" {
		t.Fatalf("pairing: %v", err)
	}
	f.send("om_pair", "ou_owner", pair.Pairing.Code)
	r.wait("paired owner", func() bool {
		var out struct{ Owner any }
		r.read(botAPI, &out)
		return out.Owner != nil
	})
	return f
}

func (f *collabBot) connect() {
	select {
	case f.ws = <-f.connections:
		ws := f.ws
		f.t.Cleanup(func() { _ = ws.CloseNow() })
	case <-time.After(8 * time.Second):
		f.t.Fatal("no bot connection")
	}
}

func (f *collabBot) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	path := req.URL.Path
	switch {
	case path == "/callback/ws/endpoint":
		fmt.Fprintf(w, `{"code":0,"data":{"URL":"ws://%s/ws?device_id=stub&service_id=9"}}`, req.Host)
	case path == "/ws":
		ws, err := websocket.Accept(w, req, nil)
		if err != nil {
			return
		}
		f.connections <- ws
	case path == "/open-apis/auth/v3/tenant_access_token/internal":
		io.WriteString(w, `{"code":0,"tenant_access_token":"stub","expire":7200}`)
	case path == "/open-apis/bot/v3/info":
		io.WriteString(w, `{"code":0,"bot":{"app_name":"Persona","open_id":"ou_bot"}}`)
	case strings.HasPrefix(path, "/open-apis/contact/v3/users/"):
		io.WriteString(w, `{"code":0,"data":{"user":{"name":"Owner"}}}`)
	case path == "/open-apis/im/v1/chats/oc_board":
		io.WriteString(w, `{"code":0,"data":{"chat_mode":"topic","group_message_type":"thread"}}`)
	case req.Method == "POST" && strings.HasPrefix(path, "/open-apis/im/v1/messages"):
		b, _ := io.ReadAll(req.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.writes = append(f.writes, path+" "+string(b))
		fmt.Fprintf(w, `{"code":0,"data":{"message_id":"om_bot%d","chat_id":"oc_board"}}`, len(f.writes))
	default:
		http.NotFound(w, req)
	}
}

func (f *collabBot) posts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.writes)
}

// Exercise the real long connection, including parsing, app and sender gates,
// owner pairing and platform acknowledgement, with a local Open Platform peer.
func (f *collabBot) send(id, from, text string) {
	f.t.Helper()
	group := id != "om_pair"
	if group {
		text = "@_user_1 " + text
	}
	content, _ := json.Marshal(map[string]string{"text": text})
	msg := map[string]any{"message_id": id, "message_type": "text", "chat_type": "p2p", "chat_id": "oc_direct", "content": string(content), "create_time": fmt.Sprint(time.Now().UnixMilli())}
	if group {
		msg["chat_id"], msg["chat_type"], msg["thread_id"] = "oc_board", "group", "omt_board"
		if id != "om_root" {
			msg["root_id"] = "om_root"
		}
		msg["mentions"] = []any{map[string]any{"key": "@_user_1", "name": "Persona", "id": map[string]string{"open_id": "ou_bot"}}}
	}
	senderType := "user"
	if from == "ou_bot" {
		senderType = "app"
	}
	payload, _ := json.Marshal(map[string]any{
		"schema": "2.0", "header": map[string]any{"event_id": "ev_" + id, "event_type": "im.message.receive_v1", "app_id": "cli_test"},
		"event": map[string]any{"message": msg, "sender": map[string]any{"sender_type": senderType, "sender_id": map[string]string{"open_id": from}}},
	})
	fr := botcodec.Frame{Service: 9, Method: botcodec.FrameData, Payload: payload, Headers: []botcodec.Header{{Key: "type", Value: "event"}, {Key: "message_id", Value: id}}}
	ctx, cancel := context.WithTimeout(f.t.Context(), 5*time.Second)
	defer cancel()
	if err := f.ws.Write(ctx, websocket.MessageBinary, fr.Marshal()); err != nil {
		f.t.Fatal(err)
	}
	for {
		_, raw, err := f.ws.Read(ctx)
		if err != nil {
			f.t.Fatal(err)
		}
		ack, err := botcodec.UnmarshalFrame(raw)
		if err != nil {
			f.t.Fatal(err)
		}
		if ack.Method == botcodec.FrameControl && ack.Header("type") == "ping" {
			pong := botcodec.Frame{Service: 9, Method: botcodec.FrameControl, Headers: []botcodec.Header{{Key: "type", Value: "pong"}}}
			if err := f.ws.Write(ctx, websocket.MessageBinary, pong.Marshal()); err != nil {
				f.t.Fatal(err)
			}
			continue
		}
		var response struct{ Code int }
		if ack.Header("message_id") != id || json.Unmarshal(ack.Payload, &response) != nil || response.Code != 200 {
			f.t.Fatalf("bad event acknowledgement: %v", ack)
		}
		return
	}
}

type liaisonRequest struct {
	ID      string
	Chat    string `json:"chat_id"`
	Root    string `json:"root_id"`
	Topic   string
	Members []string
}
type liaisonState struct {
	Requests []liaisonRequest
	Bindings []struct {
		ID      string
		Group   string `json:"group_id"`
		Summary *struct{ ID, Text string }
	}
}

func (r *collabRoom) liaison() liaisonState {
	var s liaisonState
	r.read(larkSettings, &s)
	return s
}

func TestCollaborationFeishuRoundTrip(t *testing.T) {
	if !botport.InBuild() {
		t.Skip("Feishu not included in this build")
	}
	r := newCollabRoom(t)
	template := r.create()
	bot := newCollabBot(r)
	r.call("full", "PUT", larkSettings, fmt.Sprintf(`{"enable_requests":true,"template_group_id":%q}`, template), 200)
	const command = "/roundtable Release plan members: Research, Build"
	bot.send("om_stranger", "ou_stranger", command)
	bot.send("om_loop", "ou_bot", command)
	bot.send("om_root", "ou_owner", command)
	bot.send("om_root", "ou_owner", command)
	r.wait("exactly one request", func() bool { return len(r.liaison().Requests) == 1 })
	request := r.liaison().Requests[0]
	if !slices.Equal(request.Members, []string{"Chair", "Research", "Build"}) || request.Chat != "oc_board" || request.Root != "om_root" || request.Topic != "Release plan" || len(bot.posts()) != 0 || len(r.nodes.sent()) != 0 {
		t.Fatalf("request before approval: %+v posts=%v deliveries=%v", request, bot.posts(), r.nodes.sent())
	}
	approve := fmt.Sprintf(`{"approve_request":%q}`, request.ID)
	r.call("scoped", "PUT", larkSettings, approve, 403)
	r.call("full", "PUT", larkSettings, approve, 200)
	r.call("full", "PUT", larkSettings, approve, 409)
	state := r.liaison()
	if len(state.Requests) != 0 || len(state.Bindings) != 1 || state.Bindings[0].Group == template {
		t.Fatalf("binding: %+v", state)
	}
	binding := state.Bindings[0]
	sessions := []string{"research-session", "runtime.worker-0001", "chair-session"}
	for i, member := range []string{"research", "build", "chair"} {
		if i == 2 {
			r.wait("participant replies", func() bool {
				messages := r.detail(binding.Group).Messages
				for j, sender := range []collabwire.ParticipantID{"research", "build"} {
					if !slices.ContainsFunc(messages, func(m collabwire.GroupMessage) bool {
						return m.SenderID == sender && m.Text == privateTurn+" by "+sessions[j] && m.TurnID != "" && m.RunID != ""
					}) {
						return false
					}
				}
				return true
			})
			bot.send("om_summary", "ou_owner", "/summary")
		}
		ix := r.card()
		var payload struct{ Permit collabwire.TurnPermit }
		if json.Unmarshal(ix.ToolInput, &payload) != nil || string(payload.Permit.GroupID) != binding.Group || string(payload.Permit.SpeakerID) != member || !strings.Contains(string(ix.ToolInput), sessions[i]) || !slices.Equal(r.nodes.sent(), sessions[:i]) {
			t.Fatalf("wrong speaker, target, or premature send: %+v %s delivered=%v", ix, ix.ToolInput, r.nodes.sent())
		}
		r.answer(ix, "full", true, 200)
	}
	r.wait("summary approval", func() bool { b := r.liaison().Bindings; return len(b) == 1 && b[0].Summary != nil })
	r.wait("same-thread lifecycle receipts", func() bool {
		all := strings.Join(bot.posts(), "")
		for _, key := range []string{"lark_opened", "lark_feedback", "lark_finished"} {
			if strings.Count(all, i18n.T("en", "hub-collab."+key)) != 1 {
				return false
			}
		}
		return true
	})
	summary := r.liaison().Bindings[0].Summary
	if !strings.Contains(summary.Text, publicSummary) || len(bot.posts()) == 0 || strings.Contains(strings.Join(bot.posts(), ""), publicSummary) {
		t.Fatalf("preview=%+v posts=%v", summary, bot.posts())
	}
	share := fmt.Sprintf(`{"share_summary":%q}`, summary.ID)
	r.call("scoped", "PUT", larkSettings, share, 403)
	r.call("full", "PUT", larkSettings, share, 200)
	r.call("full", "PUT", larkSettings, share, 409)
	r.wait("public summary", func() bool { return strings.Contains(strings.Join(bot.posts(), ""), publicSummary) })
	before := bot.posts()
	allowed := []string{summary.Text}
	for _, key := range []string{"lark_opened", "lark_feedback", "lark_summary_asked", "lark_finished"} {
		allowed = append(allowed, i18n.T("en", "hub-collab."+key))
	}
	for _, post := range before {
		path, body, _ := strings.Cut(post, " ")
		var reply struct {
			Content  string
			InThread bool `json:"reply_in_thread"`
		}
		var message struct{ Text string }
		if path != "/open-apis/im/v1/messages/om_root/reply" ||
			json.Unmarshal([]byte(body), &reply) != nil || !reply.InThread ||
			json.Unmarshal([]byte(reply.Content), &message) != nil || !slices.Contains(allowed, message.Text) ||
			strings.Contains(post, privateTurn) || strings.Contains(post, "unrelated private chat") {
			t.Fatalf("misdirected or unapproved reply: %s", post)
		}
	}
	if strings.Count(strings.Join(before, ""), publicSummary) != 1 || !slices.Equal(r.nodes.sent(), sessions) {
		t.Fatalf("deliveries: %v posts=%v", r.nodes.sent(), before)
	}
	r.stop()
	r.start()
	bot.connect()
	r.call("full", "PUT", larkSettings, share, 409)
	bot.send("om_root", "ou_owner", command)
	bot.send("om_next", "ou_owner", "/roundtable Next")
	r.wait("subsequent request after restart", func() bool {
		return slices.ContainsFunc(r.liaison().Requests, func(req liaisonRequest) bool { return req.Topic == "Next" })
	})
	state = r.liaison()
	if len(state.Requests) != 1 || len(state.Bindings) != 1 || state.Bindings[0].Summary != nil || !slices.Equal(before, bot.posts()) || !slices.Equal(sessions, r.nodes.sent()) {
		t.Fatalf("restart replayed work: %+v deliveries=%v posts=%v", state, r.nodes.sent(), bot.posts())
	}
	// Revoke a new grant while its first turn is still waiting for approval.
	next := state.Requests[0]
	r.call("full", "PUT", larkSettings, fmt.Sprintf(`{"approve_request":%q}`, next.ID), 200)
	_ = r.card()
	state = r.liaison()
	if len(state.Bindings) != 1 || state.Bindings[0].ID == binding.ID {
		t.Fatalf("unreplaced grant: %+v", state)
	}
	active := state.Bindings[0]
	r.call("full", "PUT", larkSettings, fmt.Sprintf(`{"revoke_binding":%q}`, active.ID), 200)
	bot.send("om_next", "ou_owner", "/roundtable Next")
	if state := r.liaison(); len(state.Bindings) != 0 || len(state.Requests) != 0 || !slices.Equal(sessions, r.nodes.sent()) || slices.ContainsFunc(r.detail(active.Group).Runs, func(run collabwire.GroupRun) bool { return run.ActiveTurn != nil }) {
		t.Fatalf("revoked work remained active: %+v, deliveries %v", state, r.nodes.sent())
	}
}
