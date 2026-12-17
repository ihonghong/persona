package extmgr

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/collabwire"
)

// Test the liaison through the product's event and settings routes on a local
// fake platform. All ids and names are placeholders.

const (
	larkPlainChat = "oc_plain"
	larkRoundChat = "oc_round"
	larkTopicRoot = "om_root"
)

// fakeCollabTransport answers every turn with the member's name, at once, or once release is closed while hold is
// set; a summary turn (the chair's, on the owner's request) is answered as one.
type fakeCollabTransport struct {
	mu      sync.Mutex
	turns   []string
	prompts map[string][]string // member id -> the prompts it got
	hold    bool
	release chan struct{}
}

func (f *fakeCollabTransport) DispatchTurn(ctx context.Context, req collabwire.TurnDispatchRequest) (collabwire.TurnDispatchOutput, error) {
	id := string(req.Member.ParticipantID)
	f.mu.Lock()
	f.turns = append(f.turns, id)
	if f.prompts == nil {
		f.prompts = map[string][]string{}
	}
	f.prompts[id] = append(f.prompts[id], req.Prompt)
	hold, release := f.hold, f.release
	f.mu.Unlock()
	if hold {
		select {
		case <-release:
		case <-ctx.Done():
			return collabwire.TurnDispatchOutput{}, ctx.Err()
		}
	}
	if req.Member.Role == collabwire.GroupMemberRoleChair {
		return collabwire.TurnDispatchOutput{Text: "summary by " + req.Member.DisplayName, Tokens: 10}, nil
	}
	return collabwire.TurnDispatchOutput{Text: "view of " + req.Member.DisplayName, Tokens: 10}, nil
}

// holdTurns makes every later turn wait until the returned func is called (or the turn is cancelled).
func (f *fakeCollabTransport) holdTurns() func() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hold, f.release = true, make(chan struct{})
	ch := f.release
	var once sync.Once
	return func() {
		once.Do(func() {
			f.mu.Lock()
			f.hold = false
			f.mu.Unlock()
			close(ch)
		})
	}
}

func (f *fakeCollabTransport) turnsOf(id string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, t := range f.turns {
		if t == id {
			n++
		}
	}
	return n
}

func (f *fakeCollabTransport) lastPrompt(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.prompts[id]
	if len(p) == 0 {
		return ""
	}
	return p[len(p)-1]
}

type larkWorld struct {
	*botWorld
	mux   http.Handler
	tok   string
	tr    *fakeCollabTransport
	tplID string
}

// newLarkWorld is a paired bot with group collaboration on and a template of a chair and two speakers; liaison says
// whether the Feishu liaison is turned on with it.
func newLarkWorld(t *testing.T, liaison bool) *larkWorld {
	t.Helper()
	w := newBotWorld(t)
	w.pair(t)
	tr := &fakeCollabTransport{}
	w.h.collab.transport = tr
	w.h.cfg.PublicURL = "https://persona.example.com/" // set before anything relays: the liaison's worker reads it
	w.api.chatMode(larkRoundChat, "topic")             // the topic group chat of the tests below; larkPlainChat is ordinary
	t.Cleanup(w.h.stopCollab)
	lw := &larkWorld{botWorld: w, mux: w.h.routes(), tok: deviceToken("phone-lark", roleFull), tr: tr}
	if code, out := call(t, lw.mux, http.MethodPut, "/api/v1/settings/collab", lw.tok, `{"enabled":true}`); code != http.StatusOK {
		t.Fatalf("collab on: %d %v", code, out)
	}
	code, created := call(t, lw.mux, http.MethodPost, "/api/v1/collab/groups", lw.tok, `{"name":"Panel","members":[
		{"participant_id":"host","display_name":"Host","kind":"persona_agent","role":"chair",
		 "binding":{"endpoint_kind":"persona_conversation","conversation_id":"conv-host"}},
		{"participant_id":"claude","display_name":"Claude","kind":"coding_agent","role":"member",
		 "binding":{"endpoint_kind":"coding_a2a","agent_ref":{"machine":"mac-1","session":"sess-claude"}}},
		{"participant_id":"codex","display_name":"Codex","kind":"coding_agent","role":"member",
		 "binding":{"endpoint_kind":"coding_a2a","agent_ref":{"machine":"mac-1","session":"sess-codex"}}}]}`)
	if code != http.StatusCreated {
		t.Fatalf("template: %d %v", code, created)
	}
	lw.tplID = created["group"].(map[string]any)["id"].(string)
	if liaison {
		lw.liaison(t, true)
	}
	return lw
}

func (lw *larkWorld) liaison(t *testing.T, on bool) {
	t.Helper()
	body := fmt.Sprintf(`{"enabled":%v,"template_group_id":%q}`, on, lw.tplID)
	if code, out := call(t, lw.mux, http.MethodPut, "/api/v1/settings/collab/lark", lw.tok, body); code != http.StatusOK || out["enabled"] != on {
		t.Fatalf("liaison %v: %d %v", on, code, out)
	}
}

func (lw *larkWorld) groups(t *testing.T) int {
	t.Helper()
	_, out := call(t, lw.mux, http.MethodGet, "/api/v1/collab/groups", lw.tok, "")
	return len(out["groups"].([]any))
}

// roundtableEvent is the owner's (or from's) message in the topic of larkTopicRoot; id == larkTopicRoot is the topic's
// first message.
func roundtableEvent(id, from, text string, mentions []map[string]any) []byte {
	extra := map[string]any{"chat_type": "group", "chat_id": larkRoundChat, "thread_id": "omt_round"}
	if id != larkTopicRoot {
		extra["root_id"] = larkTopicRoot
	}
	if mentions != nil {
		extra["mentions"] = mentions
	}
	return botMessageEvent(id, from, "text", textContent(text), extra)
}

func (lw *larkWorld) settle(t *testing.T) {
	t.Helper()
	lw.h.collab.mu.Lock()
	x := lw.h.collab.executor
	lw.h.collab.mu.Unlock()
	if x != nil {
		x.Wait()
	}
	eventually(t, 5*time.Second, "the liaison's queue drained", lw.h.collabLarkIdle)
}

// bound is the collab group of the one topic bound so far.
func (lw *larkWorld) bound(t *testing.T) collabLarkBinding {
	t.Helper()
	lw.h.collabLark.mu.Lock()
	defer lw.h.collabLark.mu.Unlock()
	if n := len(lw.h.collabLark.state.Bindings); n != 1 {
		t.Fatalf("%d topics bound, want 1: %+v", n, lw.h.collabLark.state.Bindings)
	}
	return lw.h.collabLark.state.Bindings[0]
}

const larkSettings = "/api/v1/settings/collab/lark"

func (lw *larkWorld) settings(t *testing.T) map[string]any {
	t.Helper()
	code, out := call(t, lw.mux, http.MethodGet, larkSettings, lw.tok, "")
	if code != 200 {
		t.Fatalf("settings: %d %v", code, out)
	}
	return out
}

func (lw *larkWorld) decision(t *testing.T, action, id string, want int) map[string]any {
	t.Helper()
	code, out := call(t, lw.mux, http.MethodPut, larkSettings, lw.tok, fmt.Sprintf(`{%q:%q}`, action, id))
	if code != want {
		t.Fatalf("%s: %d %v, want %d", action, code, out, want)
	}
	return out
}

func (lw *larkWorld) request(t *testing.T) map[string]any {
	t.Helper()
	var req map[string]any
	eventually(t, 5*time.Second, "one pending request", func() bool {
		list := lw.settings(t)["requests"].([]any)
		if len(list) != 1 {
			return false
		}
		req = list[0].(map[string]any)
		return true
	})
	return req
}

func (lw *larkWorld) approve(t *testing.T) {
	t.Helper()
	lw.decision(t, "approve_request", lw.request(t)["id"].(string), 200)
}

func (lw *larkWorld) barrier(t *testing.T, id string) {
	t.Helper()
	marker := id + "_marker"
	lw.send(t, roundtableEvent(marker, "ou_me", "@_user_1 /ai marker", atBot))
	eventually(t, 5*time.Second, "the next event", func() bool { return slices.Contains(lw.handed(), marker) })
}

// The first command receives no answer and runs no Agent before approval. The
// same topic reuses the group but has a new grant and a new receipt cursor.
func TestCollabLarkOwnerOpensARoundtableInTheTopicsGroup(t *testing.T) {
	lw := newLarkWorld(t, true)
	before := lw.groups(t)
	lw.send(t, roundtableEvent(larkTopicRoot, "ou_me", "@_user_1 /圆桌 下季度的发布节奏", atBot))
	req := lw.request(t)
	if req["chat_id"] != larkRoundChat || req["root_id"] != larkTopicRoot || req["mode"] != "topic" || lw.groups(t) != before || lw.api.count("/reply") != 0 || lw.tr.turnsOf("codex") != 0 {
		t.Fatalf("unapproved request: %v", req)
	}
	id := req["id"].(string)
	lw.approve(t)
	lw.settle(t)
	lw.decision(t, "approve_request", id, 409)
	b := lw.bound(t)
	if b.ChatID != larkRoundChat || b.RootID != larkTopicRoot || lw.groups(t) != before+1 || lw.tr.turnsOf("codex") != 1 || lw.tr.turnsOf("claude") != 1 {
		t.Fatalf("binding: %+v", b)
	}
	path := "/open-apis/im/v1/messages/" + larkTopicRoot + "/reply"
	lw.api.find(t, path, "圆桌已启动", `"reply_in_thread":true`)
	lw.api.find(t, path, "成员已发言", `"reply_in_thread":true`)
	if lw.api.count(path) != 2 || lw.api.count("view of") != 0 || lw.api.count("下季度") != 0 || lw.api.count("Codex") != 0 {
		t.Fatal("unexpected relay")
	}
	if n := lw.api.count("GET /open-apis/im/v1/chats/" + larkRoundChat); n != 1 {
		t.Fatalf("chat lookup count=%d", n)
	}
	_, _ = call(t, lw.mux, http.MethodPost, "/api/v1/collab/groups/"+string(b.GroupID)+"/takeover", lw.tok, `{"reason":"next"}`)
	lw.settle(t)
	lw.send(t, roundtableEvent("om_again", "ou_me", "@_user_1 /roundtable second pass", atBot))
	lw.approve(t)
	lw.settle(t)
	if again := lw.bound(t); again.GroupID != b.GroupID || again.ID == b.ID || again.RunID == b.RunID || lw.groups(t) != before+1 {
		t.Fatalf("second binding: %+v (was %+v)", again, b)
	}
	if runs := lw.detail(t, b.GroupID)["runs"].([]any); len(runs) != 2 {
		t.Fatalf("runs: %v", runs)
	}
}

// Chatter never opens one: no @ of the bot, an @ without the command, the command without the @, someone else's
// message, a forward-looking word that only starts like the command, and the liaison turned off.
func TestCollabLarkChatterDoesNotTrigger(t *testing.T) {
	lw := newLarkWorld(t, true)
	otherAt := []map[string]any{{"key": "@_user_1", "id": map[string]any{"open_id": "ou_someone"}, "name": "Someone"}}
	cases := []struct {
		name, id, from, text string
		mentions             []map[string]any
	}{
		{"plain chat", "om_c1", "ou_me", "我们聊聊发布节奏吧", nil},
		{"the bot without the command", "om_c2", "ou_me", "@_user_1 你觉得呢", atBot},
		{"the command without the bot", "om_c3", "ou_me", "/圆桌 发布节奏", nil},
		{"the command at someone else", "om_c4", "ou_me", "@_user_1 /roundtable release", otherAt},
		{"the command not first", "om_c5", "ou_me", "@_user_1 please /roundtable release", atBot},
		{"a longer word", "om_c6", "ou_me", "@_user_1 /roundtables release", atBot},
		{"no topic", "om_c7", "ou_me", "@_user_1 /圆桌", atBot},
		{"someone else", "om_c8", "ou_stranger", "@_user_1 /圆桌 发布节奏", atBot},
	}
	before := lw.groups(t)
	for _, c := range cases {
		lw.send(t, roundtableEvent(c.id, c.from, c.text, c.mentions))
	}
	lw.liaison(t, false)
	lw.send(t, roundtableEvent("om_off", "ou_me", "@_user_1 /圆桌 发布节奏", atBot))
	// The owner's /ai from the same chat still goes through as before: it is handed to the assistant, so every
	// message before it has been through the bot too.
	lw.send(t, roundtableEvent("om_marker", "ou_me", "@_user_1 /ai marker", atBot))
	eventually(t, 5*time.Second, "the marker handed", func() bool {
		got := lw.handed()
		return len(got) > 0 && got[len(got)-1] == "om_marker"
	})
	lw.settle(t)
	if n := lw.groups(t); n != before {
		t.Fatalf("chatter made %d group(s)", n-before)
	}
	lw.h.collabLark.mu.Lock()
	n := len(lw.h.collabLark.state.Bindings)
	lw.h.collabLark.mu.Unlock()
	if n != 0 {
		t.Fatalf("chatter bound %d topic(s)", n)
	}
	for _, c := range append(cases, struct {
		name, id, from, text string
		mentions             []map[string]any
	}{name: "liaison off", id: "om_off"}) {
		if lw.api.count("/open-apis/im/v1/messages/"+c.id+"/reply") != 0 {
			t.Fatalf("%s: the bot answered", c.name)
		}
	}
	if lw.api.count("[Host]") != 0 {
		t.Fatal("something was relayed into Feishu")
	}
}

// Nothing leaves without the owner's say: a roundtable in a group no topic is bound to, a bound group's roundtable
// after the liaison is turned off, and the owner's own words in a bound group stay in the hub.
func TestCollabLarkRelaysNothingUnauthorized(t *testing.T) {
	lw := newLarkWorld(t, true)
	// A roundtable in the template itself: no topic is bound to it.
	if code, out := call(t, lw.mux, http.MethodPost, "/api/v1/collab/groups/"+lw.tplID+"/roundtable", lw.tok, `{"topic":"in the hub"}`); code != http.StatusOK {
		t.Fatalf("roundtable: %d %v", code, out)
	}
	lw.settle(t)
	if len(lw.tr.turns) == 0 {
		t.Fatal("the template's roundtable never ran")
	}
	if n := lw.api.count("/reply"); n != 0 {
		t.Fatalf("an unbound group's statements went to Feishu (%d)", n)
	}

	// Bind a topic, then turn the liaison off: the next roundtable there stays in the hub.
	lw.send(t, roundtableEvent(larkTopicRoot, "ou_me", "@_user_1 /roundtable first", atBot))
	lw.approve(t)
	lw.settle(t)
	sent := lw.api.count("/reply")
	b := lw.bound(t)
	lw.liaison(t, false)
	_, _ = call(t, lw.mux, http.MethodPost, "/api/v1/collab/groups/"+string(b.GroupID)+"/takeover", lw.tok, `{}`)
	turns := len(lw.tr.turns)
	if code, out := call(t, lw.mux, http.MethodPost, "/api/v1/collab/groups/"+string(b.GroupID)+"/roundtable", lw.tok, `{"topic":"after off"}`); code != http.StatusOK {
		t.Fatalf("roundtable: %d %v", code, out)
	}
	lw.settle(t)
	if len(lw.tr.turns) == turns {
		t.Fatal("the second roundtable never ran")
	}
	if n := lw.api.count("/reply"); n != sent {
		t.Fatalf("%d statement(s) went to Feishu with the liaison off", n-sent)
	}

	// On again: the owner's own message in the bound group is not relayed.
	lw.liaison(t, true)
	if code, out := call(t, lw.mux, http.MethodPost, "/api/v1/messaging/collab/conversations/"+string(b.GroupID)+"/messages", lw.tok,
		`{"client_id":"c-owner","text":"owner's private note"}`); code != http.StatusOK {
		t.Fatalf("owner message: %d %v", code, out)
	}
	lw.settle(t)
	if lw.api.count("owner's private note") != 0 {
		t.Fatal("the owner's own words went to Feishu")
	}
}

// Turning the liaison on needs a template that can hold a roundtable, and full access.
func TestCollabLarkSettingChecksTheTemplate(t *testing.T) {
	lw := newLarkWorld(t, false)
	_, out := call(t, lw.mux, http.MethodGet, "/api/v1/settings/collab/lark", lw.tok, "")
	if out["enabled"] != false {
		t.Fatalf("default = %v, want off", out)
	}
	code, created := call(t, lw.mux, http.MethodPost, "/api/v1/collab/groups", lw.tok, `{"name":"No chair","members":[
		{"participant_id":"claude","display_name":"Claude","kind":"coding_agent","role":"member",
		 "binding":{"endpoint_kind":"coding_a2a","agent_ref":{"machine":"mac-1","session":"sess-claude"}}}]}`)
	if code != http.StatusCreated {
		t.Fatalf("group: %d %v", code, created)
	}
	noChair := created["group"].(map[string]any)["id"].(string)
	for _, body := range []string{`{"enabled":true}`, `{"enabled":true,"template_group_id":"` + noChair + `"}`,
		`{"enabled":true,"template_group_id":"grp_missing"}`, `{}`, `{"enabled":true,"other":1}`} {
		if code, out := call(t, lw.mux, http.MethodPut, "/api/v1/settings/collab/lark", lw.tok, body); code != http.StatusBadRequest {
			t.Fatalf("%s: %d %v", body, code, out)
		}
	}
	watch := deviceToken("watch-lark", roleAnswer)
	if code, _ := call(t, lw.mux, http.MethodPut, "/api/v1/settings/collab/lark", watch, `{"enabled":false}`); code != http.StatusForbidden {
		t.Fatalf("an answer-only device changed it: %d", code)
	}
}

// detail is the bound group's detail as the apps read it.
func (lw *larkWorld) detail(t *testing.T, group collabwire.GroupID) map[string]any {
	t.Helper()
	code, out := call(t, lw.mux, http.MethodGet, "/api/v1/collab/groups/"+string(group), lw.tok, "")
	if code != http.StatusOK {
		t.Fatalf("detail: %d %v", code, out)
	}
	return out
}

func groupEpoch(d map[string]any) float64 { return d["group"].(map[string]any)["epoch"].(float64) }

func activeRunStatus(d map[string]any) string {
	if r, ok := d["active_run"].(map[string]any); ok {
		return r["status"].(string)
	}
	return ""
}

// ownerMessages are the owner's own messages in the group, their words.
func ownerMessages(d map[string]any) []string {
	var out []string
	for _, raw := range d["messages"].([]any) {
		m := raw.(map[string]any)
		if m["sender_id"] == string(collabOwnerID) && m["kind"] == "statement" {
			out = append(out, m["text"].(string))
		}
	}
	return out
}

// inTopic is the owner's @bot message in the topic of larkTopicRoot, once the bot has answered it (the bot takes
// messages in its own goroutine), with every turn it started run.
func (lw *larkWorld) inTopic(t *testing.T, id, words string) {
	t.Helper()
	lw.send(t, roundtableEvent(id, "ou_me", "@_user_1 "+words, atBot))
	lw.barrier(t, id)
	lw.settle(t)
}

// The owner's words in a bound topic: summary closes the roundtable through its chair,
// stop ends the round in flight, /ask and 让…再看一下 hand the next turn to one member, anything else takes over
// (epoch + 1) and is kept as the owner's message. Someone else's words, and the owner's without the @, change nothing.
func TestCollabLarkOwnerInterjectsInTheTopic(t *testing.T) {
	lw := newLarkWorld(t, true)
	lw.send(t, roundtableEvent(larkTopicRoot, "ou_me", "@_user_1 /圆桌 发布节奏", atBot))
	lw.approve(t)
	lw.settle(t)
	b := lw.bound(t)

	// The terminal receipt is fixed. The exact reviewed text may be shared once.
	lw.inTopic(t, "om_sum", "总结")
	lw.api.find(t, "/open-apis/im/v1/messages/"+larkTopicRoot+"/reply", "圆桌已完成", `"reply_in_thread":true`)
	if lw.api.count("summary by Host") != 0 || lw.api.count("https://persona.example.com") != 0 || lw.api.count("om_sum/reply") != 0 {
		t.Fatal("unexpected summary, link or destination")
	}
	preview := lw.settings(t)["bindings"].([]any)[0].(map[string]any)["summary"].(map[string]any)
	if preview["text"] != "[Host] summary by Host" {
		t.Fatalf("preview: %v", preview)
	}
	lw.decision(t, "share_summary", preview["id"].(string), 200)
	lw.decision(t, "share_summary", preview["id"].(string), 409)
	lw.api.find(t, "/open-apis/im/v1/messages/"+larkTopicRoot+"/reply", preview["text"].(string), `"reply_in_thread":true`)
	if lw.api.count("summary by Host") != 1 {
		t.Fatal("duplicate summary")
	}
	if p := lw.tr.lastPrompt("host"); !strings.Contains(p, "Claude: view of Claude") || !strings.Contains(p, "Codex: view of Codex") || !strings.Contains(p, "简体中文") {
		t.Fatalf("the chair's summary prompt lacks the statements or the owner's language:\n%s", p)
	}
	d := lw.detail(t, b.GroupID)
	runs := d["runs"].([]any)
	if st := runs[len(runs)-1].(map[string]any)["status"]; st != "converged" {
		t.Fatalf("the summarised roundtable is %v, want converged", st)
	}

	// 停 while a member is still speaking: the round ends, nothing that member says later comes out.
	release := lw.tr.holdTurns()
	defer release()
	lw.send(t, roundtableEvent("om_rt2", "ou_me", "@_user_1 /roundtable second pass", atBot))
	lw.approve(t)
	eventually(t, 5*time.Second, "a turn in flight", func() bool { return activeRunStatus(lw.detail(t, b.GroupID)) == "running" })
	epochBefore := groupEpoch(lw.detail(t, b.GroupID))
	// Premature summaries, someone else's stop and messages without the mention change nothing.
	lw.send(t, roundtableEvent("om_too_early", "ou_me", "@_user_1 /summary", atBot))
	lw.send(t, roundtableEvent("om_x_stop", "ou_stranger", "@_user_1 停", atBot))
	lw.send(t, roundtableEvent("om_no_at", "ou_me", "停", nil))
	// A marker that changes nothing: once it is answered, the two before it have been through.
	lw.send(t, roundtableEvent("om_mark", "ou_me", "@_user_1 /ask Nobody", atBot))
	lw.api.find(t, "/open-apis/im/v1/messages/"+larkTopicRoot+"/reply", "请选择")
	if d := lw.detail(t, b.GroupID); activeRunStatus(d) != "running" || groupEpoch(d) != epochBefore {
		t.Fatalf("someone else's 停 or the owner's without the @ changed the round: %v, epoch %v → %v", activeRunStatus(d), epochBefore, groupEpoch(d))
	}
	lw.send(t, roundtableEvent("om_stop", "ou_me", "@_user_1 停", atBot))
	lw.api.find(t, "/open-apis/im/v1/messages/"+larkTopicRoot+"/reply", "已停止")
	release()
	lw.settle(t)
	if lw.api.count("/open-apis/im/v1/messages/om_x_stop/reply") != 0 || lw.api.count("/open-apis/im/v1/messages/om_no_at/reply") != 0 {
		t.Fatal("the bot answered someone else's 停, or the owner's without the @")
	}
	d = lw.detail(t, b.GroupID)
	if activeRunStatus(d) != "" {
		t.Fatalf("the round is still active after 停: %v", d["active_run"])
	}
	if n := lw.api.count("view of"); n != 0 {
		t.Fatal("raw answer went out")
	}

	// /ask Codex <what to add>: Codex alone takes the next turn and sees the owner's words.
	before := lw.tr.turnsOf("claude")
	lw.inTopic(t, "om_ask", "/ask codex 补充一下回滚方案 @claude")
	if p := lw.tr.lastPrompt("codex"); !strings.Contains(p, "@codex 补充一下回滚方案") {
		t.Fatalf("Codex's turn lacks the owner's ask:\n%s", p)
	}
	if lw.tr.turnsOf("claude") != before {
		t.Fatal("/ask Codex woke Claude too")
	}
	if n := lw.api.count("view of"); n != 0 {
		t.Fatal("raw answer went out")
	}
	// 让 Claude 再看一下: the same, in words.
	lw.inTopic(t, "om_ask2", "让 Claude 再看一下")
	if lw.tr.turnsOf("claude") != before+1 {
		t.Fatal("让 Claude 再看一下 did not reach Claude")
	}
	// An unknown name: a hint, nobody woken.
	turns := len(lw.tr.turns)
	lw.inTopic(t, "om_ask3", "/ask Nobody 看看")
	if lw.api.count("Nobody") != 0 {
		t.Fatal("unknown name echoed")
	}
	if len(lw.tr.turns) != turns {
		t.Fatal("an unknown name woke someone")
	}

	// On an idle group no epoch changes. A quoted name is data, not a handoff.
	epoch := groupEpoch(lw.detail(t, b.GroupID))
	lw.inTopic(t, "om_take", "我觉得应该先发安卓 @codex")
	d = lw.detail(t, b.GroupID)
	if groupEpoch(d) != epoch || !slices.Contains(ownerMessages(d), "我觉得应该先发安卓 @codex") {
		t.Fatalf("takeover: epoch %v → %v, owner messages %q", epoch, groupEpoch(d), ownerMessages(d))
	}
	if lw.api.count("[Owner]") != 0 || lw.api.count("先发安卓") != 0 {
		t.Fatal("the owner's own words went back out")
	}
	if len(lw.tr.turns) != turns {
		t.Fatal("the takeover woke someone")
	}
}

// "/圆桌 <topic> 成员：…" seats only the named members of the template, with its chair; a name that matches nobody
// opens nothing and discloses no template details.
func TestCollabLarkNamedMembers(t *testing.T) {
	lw := newLarkWorld(t, true)
	before := lw.groups(t)
	lw.send(t, roundtableEvent(larkTopicRoot, "ou_me", "@_user_1 /圆桌 发布节奏 成员：Fable、Carbon", atBot))
	lw.barrier(t, "om_unknown")
	lw.settle(t)
	lw.h.collabLark.mu.Lock()
	n := len(lw.h.collabLark.state.Bindings)
	lw.h.collabLark.mu.Unlock()
	if lw.groups(t) != before || n != 0 || len(lw.tr.turns) != 0 {
		t.Fatalf("unknown names opened something: groups %d → %d, bindings %d, turns %v", before, lw.groups(t), n, lw.tr.turns)
	}

	lw.send(t, roundtableEvent("om_named", "ou_me", "@_user_1 /圆桌 发布节奏 成员：codex", atBot))
	req := lw.request(t)
	if got := fmt.Sprint(req["members"]); strings.Contains(got, "Claude") || !strings.Contains(got, "Host") || !strings.Contains(got, "Codex") {
		t.Fatalf("wrong seats: %v", got)
	}
	lw.approve(t)
	lw.settle(t)
	if lw.tr.turnsOf("codex") != 1 || lw.tr.turnsOf("claude") != 0 {
		t.Fatalf("turns %v, want Codex alone", lw.tr.turns)
	}
	if lw.api.count("view of") != 0 || lw.api.count("Fable") != 0 {
		t.Fatal("private answer or unknown member sent")
	}
}

func TestCollabLarkParsesCommands(t *testing.T) {
	for _, c := range []struct {
		in, topic string
		names     []string
		ok        bool
	}{
		{"/圆桌 发布节奏", "发布节奏", nil, true},
		{"/圆桌 发布节奏 成员：Fable、Carbon", "发布节奏", []string{"Fable", "Carbon"}, true},
		{"/roundtable release members: Fable, Carbon", "release", []string{"Fable", "Carbon"}, true},
		{"/roundtable release 成员:Fable，Carbon", "release", []string{"Fable", "Carbon"}, true},
		{"/圆桌 成员：Fable", "", nil, false},
		{"/roundtables x", "", nil, false},
	} {
		topic, names, ok := collabLarkCommand(c.in)
		if ok != c.ok || topic != c.topic || !slices.Equal(names, c.names) {
			t.Errorf("%q → %q %q %v, want %q %q %v", c.in, topic, names, ok, c.topic, c.names, c.ok)
		}
	}
	for _, c := range []struct{ in, kind, name, extra string }{
		{"停", collabLarkStop, "", ""},
		{"/stop", collabLarkStop, "", ""},
		{"总结。", collabLarkSummary, "", ""},
		{"/summary", collabLarkSummary, "", ""},
		{"/ask Fable 看看回滚", collabLarkAsk, "Fable", "看看回滚"},
		{"让 Carbon 再看一下", collabLarkAsk, "Carbon", ""},
		{"让Carbon再看一下，重点是性能", collabLarkAsk, "Carbon", "重点是性能"},
		{"停一下我想想", collabLarkTakeover, "", "停一下我想想"},
		{"/asking x", collabLarkTakeover, "", "/asking x"},
	} {
		kind, name, extra := collabLarkInterjection(c.in)
		if kind != c.kind || name != c.name || extra != c.extra {
			t.Errorf("%q → %s %q %q, want %s %q %q", c.in, kind, name, extra, c.kind, c.name, c.extra)
		}
	}
}

// plainEvent is the owner's message in an ordinary group chat's main stream (no topic, no thread).
func plainEvent(id, chat, text string, mentions []map[string]any) []byte {
	extra := map[string]any{"chat_type": "group", "chat_id": chat}
	if mentions != nil {
		extra["mentions"] = mentions
	}
	return botMessageEvent(id, "ou_me", "text", textContent(text), extra)
}

func notInThread(t *testing.T, call string) {
	t.Helper()
	if strings.Contains(call, `"reply_in_thread":true`) {
		t.Fatalf("a line in an ordinary group chat went into a thread: %s", call)
	}
}

// The current ordinary-chat table quotes its own opening message. Approval of
// the next round moves the anchor and invalidates outstanding work on the old one.
func TestCollabLarkOrdinaryGroupChat(t *testing.T) {
	lw := newLarkWorld(t, true)
	lw.api.chatMode(larkPlainChat, "group")
	groups := lw.groups(t)
	lw.send(t, plainEvent("om_p1", larkPlainChat, "@_user_1 /圆桌 发布节奏", atBot))
	lw.approve(t)
	lw.settle(t)
	notInThread(t, lw.api.find(t, "/open-apis/im/v1/messages/om_p1/reply", "圆桌已启动"))
	b := lw.bound(t)
	if b.ChatID != larkPlainChat || b.Mode != collabLarkChat || b.RootID != "om_p1" || lw.groups(t) != groups+1 {
		t.Fatalf("binding %+v", b)
	}
	release := lw.tr.holdTurns()
	defer release()
	lw.send(t, plainEvent("om_p2", larkPlainChat, "@_user_1 /roundtable second pass", atBot))
	lw.approve(t)
	notInThread(t, lw.api.find(t, "/open-apis/im/v1/messages/om_p2/reply", "圆桌已启动"))
	b2 := lw.bound(t)
	if b2.GroupID != b.GroupID || b2.RootID != "om_p2" || lw.groups(t) != groups+1 {
		t.Fatalf("second table: %+v (first %+v)", b2, b)
	}
	d := lw.detail(t, b.GroupID)
	runs := d["runs"].([]any)
	if len(runs) != 2 || runs[0].(map[string]any)["status"] != "stopped" || activeRunStatus(d) != "running" {
		t.Fatalf("runs: %v", runs)
	}
	lw.send(t, plainEvent("om_p3", larkPlainChat, "@_user_1 停", atBot))
	notInThread(t, lw.api.find(t, "/open-apis/im/v1/messages/om_p2/reply", "已停止"))
	release()
	lw.settle(t)
	if activeRunStatus(lw.detail(t, b.GroupID)) != "" || lw.api.count("view of") != 0 {
		t.Fatal("stop failed or answer leaked")
	}
	epoch := groupEpoch(lw.detail(t, b.GroupID))
	lw.send(t, plainEvent("om_p4", larkPlainChat, "@_user_1 你好", atBot))
	lw.barrier(t, "om_p5")
	if groupEpoch(lw.detail(t, b.GroupID)) != epoch || lw.api.count("om_p4/reply") != 0 {
		t.Fatal("unexpected takeover")
	}
	lw.send(t, plainEvent("om_p6", larkPlainChat, "@_user_1 /ask codex 补充一下回滚方案", atBot))
	notInThread(t, lw.api.find(t, "/open-apis/im/v1/messages/om_p2/reply", "已请指定"))
	lw.settle(t)
	if n := lw.api.count("GET /open-apis/im/v1/chats/" + larkPlainChat); n != 1 {
		t.Fatalf("chat lookup count=%d", n)
	}
}

func TestCollabLarkUnknownChatKindStaysSilent(t *testing.T) {
	lw := newLarkWorld(t, true)
	lw.send(t, plainEvent("om_u1", "oc_unknown", "@_user_1 /圆桌 发布节奏", atBot))
	lw.barrier(t, "om_after_unknown")
	if lw.api.count("/reply") != 0 || len(lw.settings(t)["requests"].([]any)) != 0 {
		t.Fatal("unknown audience reached")
	}
}

// The receipt cursor, one-use decisions and event IDs are in the saved
// snapshot. Drop the in-memory copies before redelivery on the same fake bot.
func TestCollabLarkReplayAndRevocation(t *testing.T) {
	lw := newLarkWorld(t, true)
	trigger := roundtableEvent(larkTopicRoot, "ou_me", "@_user_1 /roundtable private", atBot)
	lw.send(t, trigger)
	id := lw.request(t)["id"].(string)
	denied := deviceToken("answer-lark", roleAnswer)
	if code, _ := call(t, lw.mux, http.MethodPut, larkSettings, denied, fmt.Sprintf(`{"approve_request":%q}`, id)); code != 403 {
		t.Fatalf("answer-only approval: %d", code)
	}
	if code, _ := call(t, lw.mux, http.MethodPut, larkSettings, lw.tok, fmt.Sprintf(`{"approve_request":%q,"enabled":true}`, id)); code != 400 {
		t.Fatalf("mixed action: %d", code)
	}
	lw.approve(t)
	lw.settle(t)
	b := lw.bound(t)
	replies := lw.api.count("/reply")
	lw.h.collabLark.mu.Lock()
	lw.h.collabLark.state = collabLarkState{}
	lw.h.collabLark.known = false
	lw.h.collabLark.mu.Unlock()
	lw.h.bots.mu.Lock()
	lw.h.bots.seen = nil
	lw.h.bots.mu.Unlock()
	lw.send(t, trigger)
	lw.barrier(t, "om_replay")
	if len(lw.settings(t)["requests"].([]any)) != 0 {
		t.Fatal("redelivery created another request")
	}
	lw.decision(t, "approve_request", id, 409)
	eng, _, _, err := lw.h.collabEngine(lw.ctx)
	if err != nil {
		t.Fatal(err)
	}
	lw.h.collabLarkReconcile(eng, []collabLarkBinding{lw.bound(t)})
	lw.h.collabLarkEvent(collabwire.CollabEvent{Kind: collabwire.CollabEventKindPhaseChanged, GroupID: b.GroupID, RunID: b.RunID, Detail: string(collabwire.RoundtablePhaseConfirmed)})
	lw.settle(t)
	if lw.tr.turnsOf("codex") != 1 || lw.api.count("/reply") != replies {
		t.Fatal("replayed execution or receipt")
	}
	lw.decision(t, "revoke_binding", id, 200)
	lw.h.collabLarkRelay(collabLarkOut{binding: b, status: collabLarkFinished})
	lw.settle(t)
	if lw.api.count("/reply") != replies || activeRunStatus(lw.detail(t, b.GroupID)) != "" {
		t.Fatal("message or active run after revocation")
	}
	lw.decision(t, "revoke_binding", id, 409)
}

func TestCollabLarkRevocationDoesNotEndUnrelatedRun(t *testing.T) {
	lw := newLarkWorld(t, true)
	lw.send(t, roundtableEvent(larkTopicRoot, "ou_me", "@_user_1 /roundtable initial", atBot))
	lw.approve(t)
	lw.settle(t)
	b := lw.bound(t)
	lw.inTopic(t, "om_end", "/stop")
	replies := lw.api.count("/reply")
	if code, out := call(t, lw.mux, http.MethodPost, "/api/v1/collab/groups/"+string(b.GroupID)+"/roundtable", lw.tok, `{"topic":"private new round"}`); code != 200 {
		t.Fatalf("start: %d %v", code, out)
	}
	lw.settle(t)
	lw.decision(t, "revoke_binding", b.ID, 200)
	if lw.api.count("/reply") != replies || activeRunStatus(lw.detail(t, b.GroupID)) != "running" {
		t.Fatal("private run was relayed or interrupted")
	}
}

func TestCollabLarkActiveTopicRejectsChangedRoster(t *testing.T) {
	lw := newLarkWorld(t, true)
	lw.send(t, roundtableEvent(larkTopicRoot, "ou_me", "@_user_1 /roundtable first", atBot))
	lw.approve(t)
	lw.settle(t)
	b := lw.bound(t)
	groups, replies := lw.groups(t), lw.api.count("/reply")
	lw.send(t, roundtableEvent("om_replace", "ou_me", "@_user_1 /roundtable second members: Codex", atBot))
	lw.decision(t, "approve_request", lw.request(t)["id"].(string), 409)
	lw.settle(t)
	if lw.bound(t).ID != b.ID || activeRunStatus(lw.detail(t, b.GroupID)) != "running" || lw.groups(t) != groups || lw.api.count("/reply") != replies {
		t.Fatal("changed roster displaced an active topic or opened a second group")
	}
}

func TestCollabLarkOrdinaryReplacementStopsChangedRoster(t *testing.T) {
	lw := newLarkWorld(t, true)
	lw.api.chatMode(larkPlainChat, "group")
	release := lw.tr.holdTurns()
	defer release()
	lw.send(t, plainEvent("om_first", larkPlainChat, "@_user_1 /roundtable first", atBot))
	lw.approve(t)
	b := lw.bound(t)
	eventually(t, 5*time.Second, "first turn in flight", func() bool {
		return lw.tr.turnsOf("codex")+lw.tr.turnsOf("claude") == 1
	})
	lw.send(t, plainEvent("om_replace", larkPlainChat, "@_user_1 /roundtable second members: Codex", atBot))
	lw.approve(t)
	next := lw.bound(t)
	if next.GroupID == b.GroupID || activeRunStatus(lw.detail(t, b.GroupID)) != "" || activeRunStatus(lw.detail(t, next.GroupID)) != "running" {
		t.Fatal("ordinary chat did not replace exactly the displaced run")
	}
	replies := lw.api.count("om_first/reply")
	release()
	lw.settle(t)
	if lw.api.count("om_first/reply") != replies {
		t.Fatal("late response relayed to the old root")
	}
}

func TestCollabLarkBindingLimitStopsEvictedRun(t *testing.T) {
	lw := newLarkWorld(t, true)
	lw.send(t, roundtableEvent(larkTopicRoot, "ou_me", "@_user_1 /roundtable first", atBot))
	lw.approve(t)
	lw.settle(t)
	b := lw.bound(t)
	// Fill the remaining slots without opening hundreds of actual tables.
	l := &lw.h.collabLark
	l.mu.Lock()
	for i := 1; i < collabLarkMaxBindings; i++ {
		id := fmt.Sprint(i)
		l.state.Bindings = append(l.state.Bindings, collabLarkBinding{ID: id, ChatID: id, Mode: collabLarkChat, RootID: id, RunID: collabwire.GroupRunID(id), Pair: b.Pair})
	}
	l.mu.Unlock()
	lw.api.chatMode(larkPlainChat, "group")
	lw.send(t, plainEvent("om_overflow", larkPlainChat, "@_user_1 /roundtable new", atBot))
	lw.approve(t)
	lw.settle(t)
	if _, ok := lw.h.collabLarkBindingFor(b.ChatID, b.RootID, b.Mode); ok || activeRunStatus(lw.detail(t, b.GroupID)) != "" {
		t.Fatal("evicted destination retained a grant or active run")
	}
}

func TestCollabLarkNoRerouteOrRetryAfterAmbiguousShare(t *testing.T) {
	lw := newLarkWorld(t, true)
	lw.send(t, roundtableEvent(larkTopicRoot, "ou_me", "@_user_1 /roundtable release", atBot))
	lw.approve(t)
	lw.settle(t)
	lw.inTopic(t, "om_summary", "/summary")
	b := lw.bound(t)
	id := lw.settings(t)["bindings"].([]any)[0].(map[string]any)["summary"].(map[string]any)["id"].(string)
	lw.api.mu.Lock()
	lw.api.rejectReply = 230011
	lw.api.mu.Unlock()
	lw.decision(t, "share_summary", id, 409)
	lw.decision(t, "share_summary", id, 409)
	lw.h.collabLarkEvent(collabwire.CollabEvent{Kind: collabwire.CollabEventKindMessageAppended, GroupID: b.GroupID, RunID: b.RunID, MessageID: b.Candidate})
	lw.settle(t)
	view := lw.settings(t)["bindings"].([]any)[0].(map[string]any)
	if view["summary"] != nil || view["delivery_failed"] != true || lw.api.count("summary by Host") != 1 || lw.api.count("POST /open-apis/im/v1/messages ") != 0 {
		t.Fatalf("replay or detour: %v", view)
	}
}

func TestCollabLarkRequestBoundToPairAndTemplate(t *testing.T) {
	lw := newLarkWorld(t, true)
	lw.send(t, roundtableEvent(larkTopicRoot, "ou_me", "@_user_1 /roundtable review", atBot))
	req := lw.request(t)
	lw.h.bots.mu.Lock()
	lw.h.bots.set.Owner.At = lw.h.bots.set.Owner.At.Add(time.Second)
	lw.h.bots.mu.Unlock()
	lw.decision(t, "approve_request", req["id"].(string), 409)
	lw.send(t, roundtableEvent("om_forget", "ou_me", "@_user_1 /roundtable forget", atBot))
	req = lw.request(t)
	lw.decision(t, "reject_request", req["id"].(string), 200)
	lw.decision(t, "approve_request", req["id"].(string), 409)
	lw.send(t, roundtableEvent("om_disable", "ou_me", "@_user_1 /roundtable disable", atBot))
	req = lw.request(t)
	lw.liaison(t, false)
	lw.liaison(t, true)
	lw.decision(t, "approve_request", req["id"].(string), 409)
	if lw.api.count("/reply") != 0 || lw.groups(t) != 1 || lw.tr.turnsOf("codex") != 0 {
		t.Fatal("ran an unapproved request")
	}
}

func TestCollabLarkReviewIsRevisionPinned(t *testing.T) {
	lw := newLarkWorld(t, true)
	lw.send(t, roundtableEvent(larkTopicRoot, "ou_me", "@_user_1 /roundtable next", atBot))
	lw.approve(t)
	lw.settle(t)
	lw.inTopic(t, "om_summary", "/summary")
	b := lw.bound(t)
	preview := func() string {
		return lw.settings(t)["bindings"].([]any)[0].(map[string]any)["summary"].(map[string]any)["id"].(string)
	}
	old := preview()
	eng, _, _, err := lw.h.collabEngine(lw.ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, err = eng.EditMessage(lw.ctx, collabwire.EditMessageRequest{GroupID: b.GroupID, MessageID: b.Candidate, ActorID: "host", NewText: "changed after review"})
	if err != nil {
		t.Fatal(err)
	}
	lw.settle(t)
	lw.decision(t, "share_summary", old, 409)
	updated := preview()
	if updated == old {
		t.Fatal("approval survived a content change")
	}
	lw.decision(t, "discard_summary", updated, 200)
	lw.decision(t, "share_summary", updated, 409)
	if lw.api.count("changed after review") != 0 || lw.api.count("summary by Host") != 0 {
		t.Fatal("stale or discarded text sent")
	}
}

func TestCollabLarkRevokeCancelsPendingChair(t *testing.T) {
	lw := newLarkWorld(t, true)
	lw.send(t, roundtableEvent(larkTopicRoot, "ou_me", "@_user_1 /roundtable next", atBot))
	lw.approve(t)
	lw.settle(t)
	release := lw.tr.holdTurns()
	defer release()
	lw.send(t, roundtableEvent("om_chair", "ou_me", "@_user_1 /summary", atBot))
	eventually(t, 5*time.Second, "chair in flight", func() bool { return lw.tr.turnsOf("host") == 1 })
	b := lw.bound(t)
	posts := lw.api.count("/reply")
	lw.decision(t, "revoke_binding", b.ID, 200)
	release()
	lw.settle(t)
	if lw.api.count("/reply") != posts || activeRunStatus(lw.detail(t, b.GroupID)) != "" || len(lw.settings(t)["bindings"].([]any)) != 0 {
		t.Fatal("revoked chair turn remained active or posted")
	}
}

func TestCollabLarkBlockedGroupCannotShare(t *testing.T) {
	lw := newLarkWorld(t, true)
	lw.send(t, roundtableEvent(larkTopicRoot, "ou_me", "@_user_1 /roundtable next", atBot))
	lw.approve(t)
	lw.settle(t)
	lw.inTopic(t, "om_summary", "/summary")
	id := lw.settings(t)["bindings"].([]any)[0].(map[string]any)["summary"].(map[string]any)["id"].(string)
	lw.h.bots.mu.Lock()
	lw.h.bots.set.GroupAccess = &botGroupAccess{BlockedChats: []botGroupMember{{ID: larkRoundChat}}}
	lw.h.bots.mu.Unlock()
	posts := lw.api.count("/reply")
	lw.decision(t, "share_summary", id, 409)
	lw.send(t, roundtableEvent("om_blocked", "ou_me", "@_user_1 /roundtable blocked", atBot))
	lw.send(t, plainEvent("om_allowed", "oc_elsewhere", "@_user_1 /ai marker", atBot))
	eventually(t, 5*time.Second, "group gate", func() bool { return slices.Contains(lw.handed(), "om_allowed") })
	if len(lw.settings(t)["requests"].([]any)) != 0 || lw.api.count("/reply") != posts {
		t.Fatal("blocked group received a message or started a request")
	}
}

func TestCollabLarkSkipsBotInfoForOffAndUnboundOrdinaryMessages(t *testing.T) {
	lw := newLarkWorld(t, false)
	lw.h.bots.mu.Lock()
	lw.h.bots.set.TopicChats = []BotChat{{ChatID: larkRoundChat}}
	lw.h.bots.info.OpenID = ""
	lw.h.bots.mu.Unlock()
	infos := lw.api.count("/open-apis/bot/v3/info")

	// With the liaison off, @bot /roundtable in an opted-in topic group reads no bot id
	// and goes on as an ordinary topic message without opening a roundtable request.
	lw.send(t, roundtableEvent("om_off_topic", "ou_me", "@_user_1 /roundtable release", atBot))
	eventually(t, 5*time.Second, "off-liaison topic message handed", func() bool {
		return slices.Contains(lw.handed(), "om_off_topic")
	})
	if got := lw.api.count("/open-apis/bot/v3/info") - infos; got != 0 {
		t.Fatalf("%d bot info read(s) while liaison is off", got)
	}
	if len(lw.settings(t)["requests"].([]any)) != 0 {
		t.Fatal("liaison off created a roundtable request")
	}

	// With the liaison on, an ordinary @bot message in an unbound group also skips bot info.
	lw.liaison(t, true)
	lw.send(t, plainEvent("om_ordinary", larkPlainChat, "@_user_1 hello", atBot))
	lw.send(t, roundtableEvent("om_after_ordinary", "ou_me", "plain topic marker", nil))
	eventually(t, 5*time.Second, "plain topic marker handed", func() bool {
		return slices.Contains(lw.handed(), "om_after_ordinary")
	})
	if got := lw.api.count("/open-apis/bot/v3/info") - infos; got != 0 {
		t.Fatalf("%d bot info read(s) for ordinary message in unbound group", got)
	}
}
