package extmgr

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func approveCollab(t *testing.T, h *Manager) {
	t.Helper()
	h.opts.Ask = func(_ context.Context, ix proto.Interaction) (proto.Resolution, error) {
		var input struct {
			Permit collabwire.TurnPermit `json:"permit"`
			Text   string                `json:"text"`
		}
		if ix.MachineID != "" || ix.SessionID != "" || !ix.Private || ix.ToolName != "collab_send" ||
			ix.DecisionClass != proto.DecisionInPerson || !ix.OutwardWrite || ix.Kind != proto.IxPermission ||
			json.Unmarshal(ix.ToolInput, &input) != nil || input.Permit.SpeakerID == "" || input.Permit.TurnID == "" ||
			ix.MessagePreview == nil || ix.MessagePreview.Body != input.Text || !strings.Contains(ix.Summary, string(ix.MessagePreview.TargetID)) {
			t.Errorf("bad group approval: %+v", ix)
		}
		yes := true
		return proto.Resolution{Allow: &yes}, nil
	}
}

// @codex is reached over A2A; the owner pauses while it works; its answer still arrives and lands in the collapsed
// returned-after-takeover area, and the next member it names (@verifier) is never woken.
func TestCollabA2APauseQuarantinesLateReply(t *testing.T) {
	h := newTestManager(t)
	h.store = newMemStore()
	t.Cleanup(h.stopCollab)
	tok := deviceToken("phone-collab-e2e", roleFull)

	approveCollab(t, h)
	sent := make(chan struct{})
	cancelled := false
	h.opts.DispatchCollabTurn = func(ctx context.Context, req collabwire.TurnDispatchRequest, live func(context.Context) error) (collabwire.TurnDispatchOutput, error) {
		to := req.Member.Binding.AgentRef
		if to == nil || to.Machine != "mac-1" || to.Session != "sess-codex" || !strings.Contains(req.Prompt, "implement") || live(ctx) != nil {
			t.Errorf("bad request or a second member was reached: %+v", req.Member)
			return collabwire.TurnDispatchOutput{}, context.Canceled
		}
		close(sent)
		<-ctx.Done()
		cancelled = live(context.WithoutCancel(ctx)) != nil
		return collabwire.TurnDispatchOutput{Text: "@verifier late Codex patch ready"}, nil
	}
	mux := h.routes()
	if code, out := call(t, mux, http.MethodPut, "/api/v1/settings/collab", tok, `{"enabled":true}`); code != http.StatusOK {
		t.Fatalf("turn on: %d %v", code, out)
	}
	code, created := call(t, mux, http.MethodPost, "/api/v1/collab/groups", tok, `{"name":"Relay","members":[
		{"participant_id":"codex","display_name":"Codex","kind":"coding_agent","role":"member",
		 "binding":{"endpoint_kind":"coding_a2a","agent_ref":{"machine":"mac-1","session":"sess-codex"}}},
		{"participant_id":"verifier","display_name":"Verifier","kind":"persona_agent","role":"reviewer",
		 "binding":{"endpoint_kind":"persona_conversation","conversation_id":"conv-verifier"}}]}`)
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, created)
	}
	groupID := created["group"].(map[string]any)["id"].(string)
	if code, out := call(t, mux, http.MethodPost, "/api/v1/messaging/collab/conversations/"+groupID+"/messages", tok,
		`{"client_id":"c-1","text":"@codex implement the feature, then @verifier run the tests"}`); code != http.StatusOK {
		t.Fatalf("send: %d %v", code, out)
	}
	select {
	case <-sent:
	case <-time.After(5 * time.Second):
		t.Fatal("codex was never reached over A2A")
	}
	_, detail := call(t, mux, http.MethodGet, "/api/v1/collab/groups/"+groupID, tok, "")
	run, _ := detail["active_run"].(map[string]any)
	if run == nil {
		t.Fatalf("no active run: %v", detail)
	}
	epoch := detail["group"].(map[string]any)["epoch"].(float64)
	if code, out := call(t, mux, http.MethodPost, "/api/v1/collab/groups/"+groupID+"/runs/"+run["id"].(string)+"/pause", tok, `{"reason":"hold on"}`); code != http.StatusOK {
		t.Fatalf("pause: %d %v", code, out)
	}
	h.collab.executor.Wait()

	if !cancelled {
		t.Fatal("pausing did not cancel codex's A2A task")
	}
	_, after := call(t, mux, http.MethodGet, "/api/v1/collab/groups/"+groupID, tok, "")
	if got := after["group"].(map[string]any)["epoch"].(float64); got != epoch+1 {
		t.Fatalf("epoch %v → %v, want +1", epoch, got)
	}
	found := false
	for _, raw := range after["messages"].([]any) {
		m := raw.(map[string]any)
		if m["sender_id"] == "codex" {
			if m["returned_after_takeover"] != true || !strings.Contains(m["text"].(string), "late Codex patch") {
				t.Fatalf("codex's late answer = %v", m)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("codex's late answer was dropped: %v", after["messages"])
	}
	if _, ok := after["budget"].(map[string]any); !ok {
		t.Fatalf("detail has no budget: %v", after)
	}
}

func TestCollabRequiresFreshOwnerApproval(t *testing.T) {
	yes, no := true, false
	for name, answer := range map[string]proto.Resolution{
		"denied": {Allow: &no}, "agent": {Allow: &yes, AnsweredBy: proto.AnsweredByAssistant},
		"expired": {Allow: &yes, Late: true}, "recalled": {Allow: &yes, Remembered: true},
		"grant": {Allow: &yes, Reason: "exact owner-action grant"}, "always": {Allow: &yes, Always: true},
		"edited": {Allow: &yes, EditedText: "replacement"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newTestManager(t)
			h.store = newMemStore()
			t.Cleanup(h.stopCollab)
			tok := deviceToken("phone", roleFull)
			cards := 0
			h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) {
				cards++
				return answer, nil
			}
			h.opts.DispatchCollabTurn = func(context.Context, collabwire.TurnDispatchRequest, func(context.Context) error) (collabwire.TurnDispatchOutput, error) {
				t.Error("dispatched without a fresh owner decision")
				return collabwire.TurnDispatchOutput{}, nil
			}
			mux := h.routes()
			call(t, mux, http.MethodPut, "/api/v1/settings/collab", tok, `{"enabled":true}`)
			_, created := call(t, mux, http.MethodPost, "/api/v1/collab/groups", tok, `{"name":"Review","members":[{"participant_id":"lead","display_name":"Lead","kind":"persona_agent","role":"member","binding":{"endpoint_kind":"persona_conversation","conversation_id":"c-lead"}}]}`)
			groupID := created["group"].(map[string]any)["id"].(string)
			code, out := call(t, mux, http.MethodPost, "/api/v1/messaging/collab/conversations/"+groupID+"/messages", tok, `{"client_id":"start","text":"@lead review this"}`)
			if code != http.StatusOK {
				t.Fatalf("send: %d %v", code, out)
			}
			h.collab.executor.Wait()
			if cards != 1 {
				t.Fatalf("asked %d times", cards)
			}
		})
	}
}

// A roundtable started from the web: the chair's members speak in order, one turn each, through their transports.
func TestCollabRoundtableRoute(t *testing.T) {
	h := newTestManager(t)
	h.store = newMemStore()
	t.Cleanup(h.stopCollab)
	tok := deviceToken("phone-collab-rt", roleFull)
	var mu sync.Mutex
	var sentTo []string
	approveCollab(t, h)
	h.opts.DispatchCollabTurn = func(ctx context.Context, req collabwire.TurnDispatchRequest, live func(context.Context) error) (collabwire.TurnDispatchOutput, error) {
		mu.Lock()
		sentTo = append(sentTo, string(req.Member.Binding.ConversationID))
		mu.Unlock()
		<-ctx.Done()
		return collabwire.TurnDispatchOutput{}, ctx.Err()
	}
	mux := h.routes()
	call(t, mux, http.MethodPut, "/api/v1/settings/collab", tok, `{"enabled":true}`)
	_, created := call(t, mux, http.MethodPost, "/api/v1/collab/groups", tok, `{"name":"RT","members":[
		{"participant_id":"architect","display_name":"Architect","kind":"persona_agent","role":"chair","binding":{"endpoint_kind":"persona_conversation","conversation_id":"c-arch"}},
		{"participant_id":"reviewer","display_name":"Reviewer","kind":"persona_agent","role":"reviewer","binding":{"endpoint_kind":"persona_conversation","conversation_id":"c-rev"}}]}`)
	groupID := created["group"].(map[string]any)["id"].(string)
	if code, out := call(t, mux, http.MethodPost, "/api/v1/collab/groups/"+groupID+"/roundtable", tok, `{"topic":""}`); code != http.StatusBadRequest {
		t.Fatalf("empty topic: %d %v", code, out)
	}
	code, out := call(t, mux, http.MethodPost, "/api/v1/collab/groups/"+groupID+"/roundtable", tok, `{"topic":"Ship or wait?"}`)
	if code != http.StatusOK {
		t.Fatalf("roundtable: %d %v", code, out)
	}
	if mode := out["run"].(map[string]any)["policy"].(map[string]any)["mode"]; mode != "roundtable" {
		t.Fatalf("run mode = %v", mode)
	}
	eventually(t, 5*time.Second, "the first speaker's turn", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sentTo) == 1
	})
	if code, _ := call(t, mux, http.MethodPost, "/api/v1/collab/groups/"+groupID+"/roundtable", tok, `{"topic":"again"}`); code != http.StatusConflict {
		t.Fatalf("a second roundtable while one runs: %d, want 409", code)
	}
	if code, out := call(t, mux, http.MethodPost, "/api/v1/collab/groups/"+groupID+"/takeover", tok, ``); code != http.StatusOK {
		t.Fatalf("takeover: %d %v", code, out)
	}
	h.collab.executor.Wait()
}

// Annotate an Agent's answer, then send it back to its author in one step: the author's conversation gets the
// message at its revision with the annotation, and nobody else is reached.
func TestCollabAnnotateAndSendBackToAuthor(t *testing.T) {
	h := newTestManager(t)
	h.store = newMemStore()
	t.Cleanup(h.stopCollab)
	tok := deviceToken("phone-collab-rev", roleFull)
	var mu sync.Mutex
	sends := map[string][]string{}
	approveCollab(t, h)
	h.opts.DispatchCollabTurn = func(ctx context.Context, req collabwire.TurnDispatchRequest, live func(context.Context) error) (collabwire.TurnDispatchOutput, error) {
		mu.Lock()
		defer mu.Unlock()
		id := string(req.Member.Binding.ConversationID)
		sends[id] = append(sends[id], req.Prompt)
		return collabwire.TurnDispatchOutput{Text: "draft number " + string(rune('0'+len(sends[id])))}, nil
	}
	mux := h.routes()
	call(t, mux, http.MethodPut, "/api/v1/settings/collab", tok, `{"enabled":true}`)
	_, created := call(t, mux, http.MethodPost, "/api/v1/collab/groups", tok, `{"name":"Rev","members":[
		{"participant_id":"implementer","display_name":"Implementer","kind":"persona_agent","role":"member","binding":{"endpoint_kind":"persona_conversation","conversation_id":"c-impl"}},
		{"participant_id":"reviewer","display_name":"Reviewer","kind":"persona_agent","role":"reviewer","binding":{"endpoint_kind":"persona_conversation","conversation_id":"c-rev"}}]}`)
	groupID := created["group"].(map[string]any)["id"].(string)
	base := "/api/v1/collab/groups/" + groupID
	call(t, mux, http.MethodPost, "/api/v1/messaging/collab/conversations/"+groupID+"/messages", tok, `{"client_id":"c1","text":"@implementer draft it"}`)
	var draftID string
	eventually(t, 5*time.Second, "the implementer's draft", func() bool {
		_, d := call(t, mux, http.MethodGet, base, tok, "")
		for _, raw := range d["messages"].([]any) {
			if m := raw.(map[string]any); m["sender_id"] == "implementer" {
				draftID = m["id"].(string)
			}
		}
		return draftID != "" && d["active_run"] == nil
	})
	if code, out := call(t, mux, http.MethodPost, base+"/messages/"+draftID+"/annotations", tok, `{"kind":"shout","text":"x"}`); code != http.StatusBadRequest {
		t.Fatalf("bad annotation kind: %d %v", code, out)
	}
	if code, out := call(t, mux, http.MethodPost, base+"/messages/"+draftID+"/annotations", tok, `{"kind":"critique","text":"Keep the rollback."}`); code != http.StatusOK {
		t.Fatalf("annotate: %d %v", code, out)
	}
	code, out := call(t, mux, http.MethodPost, base+"/messages/"+draftID+"/request-revision", tok, `{"note":"Shorter, please."}`)
	if code != http.StatusOK {
		t.Fatalf("request revision: %d %v", code, out)
	}
	msg := out["message"].(map[string]any)
	if msg["reply_to"] != draftID || !strings.Contains(msg["text"].(string), "@implementer") || !strings.Contains(msg["text"].(string), "Shorter, please.") {
		t.Fatalf("revision request message = %v", msg)
	}
	eventually(t, 5*time.Second, "the revised draft", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sends["c-impl"]) == 2
	})
	h.collab.executor.Wait()
	mu.Lock()
	prompt := sends["c-impl"][1]
	reviewer := len(sends["c-rev"])
	mu.Unlock()
	if !strings.Contains(prompt, "["+draftID+"@1 ") || !strings.Contains(prompt, "critique (") || !strings.Contains(prompt, "Keep the rollback.") {
		t.Fatalf("the author's prompt lacks the anchored message and its annotation:\n%s", prompt)
	}
	if reviewer != 0 {
		t.Fatalf("the reviewer was reached %d times", reviewer)
	}
	// The owner's own message cannot be sent back.
	_, d := call(t, mux, http.MethodGet, base, tok, "")
	first := d["messages"].([]any)[0].(map[string]any)
	if code, _ := call(t, mux, http.MethodPost, base+"/messages/"+first["id"].(string)+"/request-revision", tok, `{}`); code != http.StatusBadRequest {
		t.Fatalf("sending back the owner's message: %d, want 400", code)
	}
}
