package voice

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCallFeatureAdvertised(t *testing.T) {
	if !slices.Contains(features, "call") {
		t.Fatalf("features %v missing %q", features, "call")
	}
}

func TestOutboundCallPromptAndOpening(t *testing.T) {
	pkt := &outboundCallPacket{
		Call:        "call_oncall_1",
		Purpose:     "oncall",
		Title:       "P0 oncall: IndexService",
		OpeningLine: "Calling about a P0 oncall notice in IndexService. Error rate spiked.",
		Reason:      "IndexService error rate spiked",
		Severity:    "P0",
	}
	st := &outboundCallState{callRef: pkt.Call, packet: pkt}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		out := prompts.RenderVoiceInstructions(prompts.VoiceInstructions{
			Lang:         string(lang),
			Tools:        "bound",
			Target:       &prompts.VoiceTarget{Kind: "main", State: "idle"},
			OutboundCall: st.promptData(lang),
		})
		if !strings.Contains(out, pkt.OpeningLine) {
			t.Fatalf("lang %s: rendered instructions missing opening line:\n%s", lang, out)
		}
		if !strings.Contains(out, "P0") {
			t.Fatalf("lang %s: rendered instructions missing severity", lang)
		}
	}
	opener := outboundOpeningPrompt(i18n.En, pkt)
	if !strings.Contains(opener.text, pkt.OpeningLine) {
		t.Fatalf("opening prompt missing opening line: %q", opener.text)
	}
	missing := outboundOpeningPrompt(i18n.En, nil)
	if !strings.Contains(missing.text, "temporarily unavailable") {
		t.Fatalf("missing-packet opening prompt should avoid hallucination: %q", missing.text)
	}
}

func TestClassifyCallApprovalThreeTiers(t *testing.T) {
	cases := []struct {
		name string
		ix   proto.Interaction
		want int
	}{
		{
			name: "tier 1 question card",
			ix: proto.Interaction{
				Kind:      proto.IxQuestion,
				Questions: []proto.Question{{Question: "Pull last 15 min logs?"}},
			},
			want: tierLow,
		},
		{
			name: "tier 1 verified read-only command",
			ix: proto.Interaction{
				Kind:            proto.IxPermission,
				ToolName:        "Bash",
				ReadOnlyCommand: true,
				ToolInput:       json.RawMessage(`{"command":"kubectl logs deploy/index-service --tail=100"}`),
			},
			want: tierLow,
		},
		{
			name: "tier 1 read tool",
			ix: proto.Interaction{
				Kind:      proto.IxPermission,
				ToolName:  "Read",
				ToolInput: json.RawMessage(`{"file_path":"server/main.go"}`),
			},
			want: tierLow,
		},
		{
			name: "tier 3 local edit permission stays on screen",
			ix: proto.Interaction{
				Kind:      proto.IxPermission,
				ToolName:  "Edit",
				ToolInput: json.RawMessage(`{"file_path":"server/config.go"}`),
			},
			want: tierHigh,
		},
		{
			name: "tier 2 local test bash command",
			ix: proto.Interaction{
				Kind:      proto.IxPermission,
				ToolName:  "Bash",
				ToolInput: json.RawMessage(`{"command":"go test ./internal/assistant/urgentcall"}`),
			},
			want: tierMedium,
		},
		{
			name: "tier 3 plan stays on screen",
			ix: proto.Interaction{
				Kind: proto.IxPlan,
				Plan: "1. Add retry metric\n2. Run unit tests",
			},
			want: tierHigh,
		},
		{
			name: "tier 3 delete command on-screen only",
			ix: proto.Interaction{
				Kind:      proto.IxPermission,
				ToolName:  "Bash",
				ToolInput: json.RawMessage(`{"command":"rm -rf /var/data/index"}`),
			},
			want: tierHigh,
		},
		{
			name: "tier 3 outward send tool on-screen only",
			ix: proto.Interaction{
				Kind:         proto.IxPermission,
				ToolName:     "message_send",
				OutwardWrite: true,
			},
			want: tierHigh,
		},
		{
			name: "tier 3 mail send on-screen only",
			ix: proto.Interaction{
				Kind:     proto.IxPermission,
				ToolName: "mail_send",
			},
			want: tierHigh,
		},
		{
			name: "tier 3 deploy command on-screen only",
			ix: proto.Interaction{
				Kind:      proto.IxPermission,
				ToolName:  "Bash",
				ToolInput: json.RawMessage(`{"command":"kubectl apply -f prod-deploy.yaml"}`),
			},
			want: tierHigh,
		},
		{
			name: "tier 3 plan mentioning deploy on-screen only",
			ix: proto.Interaction{
				Kind: proto.IxPlan,
				Plan: "Rollout and deploy to production cluster",
			},
			want: tierHigh,
		},
		{
			name: "tier 3 unknown tool fails closed",
			ix: proto.Interaction{
				Kind:     proto.IxPermission,
				ToolName: "custom_unknown_writer",
			},
			want: tierHigh,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyCallApproval(tc.ix); got != tc.want {
				t.Fatalf("classifyCallApproval(%s) = %d, want %d", tc.name, got, tc.want)
			}
		})
	}
}

func TestExplicitConfirmWords(t *testing.T) {
	for _, yes := range []string{"confirm", "I confirm", "确认", "我确认", "確認", "確認します"} {
		if !isExplicitConfirmWord(yes) {
			t.Fatalf("expected %q to count as explicit confirm", yes)
		}
	}
	for _, vague := range []string{"ok", "yeah", "sure", "uh-huh", "好的", "嗯", ""} {
		if isExplicitConfirmWord(vague) {
			t.Fatalf("vague utterance %q must NOT count as explicit confirm", vague)
		}
	}
}

// callReplyUpstream behaves like boundUpstream and additionally emits response.created + response.completed
// (reply-end) whenever the extension sends a read-back commentary, matching real upstream turn signaling.
func callReplyUpstream(t *testing.T) *fakeUpstream {
	var mu sync.Mutex
	n := 0
	r := 0
	return newFakeUpstream(t, func(u *fakeUpstream, c *websocket.Conn, f map[string]any) {
		switch f["type"] {
		case "session.start":
			u.send(c, map[string]any{"type": "session.started", "session": map[string]any{}})
		case "session.commentary.append":
			if f["delegation_id"] != nil || f["event_id"] != nil {
				if strings.Contains(strings.ToLower(content(f)), "read back") {
					mu.Lock()
					r++
					rid := fmt.Sprintf("rb%d", r)
					mu.Unlock()
					u.send(c, map[string]any{"type": "response.event", "delegation_id": rid, "event": map[string]any{"type": "response.created"}})
					u.send(c, map[string]any{"type": "response.event", "delegation_id": rid, "event": map[string]any{"type": "response.completed"}})
				}
				return
			}
			mu.Lock()
			n++
			id := n
			mu.Unlock()
			delegate(u, c, fmt.Sprintf("dlg%d", id), content(f))
		}
	})
}

func TestOutboundCallRealtimeSessionAndApprovalTiers(t *testing.T) {
	hub := agentHub(t)
	hub.sessions["a1"].status = "working"
	hub.calls = map[string]map[string]any{
		"call_e2e_1": {
			"id":              "call_e2e_1",
			"state":           "answered",
			"conversation_id": "a1",
			"title":           "P0 oncall: IndexService",
			"happening":       "IndexService 5xx error spike",
			"context_packet": map[string]any{
				"call_id":           "call_e2e_1",
				"purpose":           "oncall",
				"title":             "P0 oncall: IndexService",
				"opening_line":      "Calling about a P0 oncall notice in IndexService. Error rate spiked.",
				"reason":            "IndexService 5xx error spike",
				"severity":          "P0",
				"fallback_after_ms": 2000,
			},
		},
	}
	up := callReplyUpstream(t)
	pl := testPlugin(t, liveProvider(up), hub.server(t))

	// An unknown/spoofed call_id must be rejected with a localized error instead of opening mode "call".
	bad := dialApp(t, pl, map[string]any{
		"type":     "start",
		"protocol": 2,
		"mode":     "call",
		"call_id":  "call_spoofed",
		"target":   map[string]any{"machine_id": "m", "session_id": "a1"},
	})
	badErr := bad.until(ofType("error"))
	if badErr["code"] != codeCallInvalid || badErr["fatal"] != true {
		t.Fatalf("expected fatal %s for spoofed call_id, got %v", codeCallInvalid, badErr)
	}
	if badErr["message"] != i18n.T(i18n.ZhHans, "voice-session.call_unverified") {
		t.Fatalf("expected localized call_unverified message, got %v", badErr["message"])
	}

	start := map[string]any{
		"type":     "start",
		"protocol": 2,
		"mode":     "call",
		"call_id":  "call_e2e_1",
		"target":   map[string]any{"machine_id": "m", "session_id": "a1"},
		"context_packet": map[string]any{
			"call_id":           "call_e2e_1",
			"purpose":           "oncall",
			"title":             "P0 oncall: IndexService",
			"opening_line":      "Calling about a P0 oncall notice in IndexService. Error rate spiked.",
			"reason":            "IndexService 5xx error spike",
			"severity":          "P0",
			"fallback_after_ms": 2000,
		},
	}
	a := dialApp(t, pl, start)
	ready := a.until(ofType("ready"))
	if ready["call_id"] != "call_e2e_1" {
		t.Fatalf("ready call_id = %v, want call_e2e_1", ready["call_id"])
	}
	if !strings.Contains(ready["opening_line"].(string), "IndexService") {
		t.Fatalf("ready opening_line = %v", ready["opening_line"])
	}

	// Opening prompt is pushed immediately to upstream without waiting for the owner to speak first.
	opening := content(up.nextMatch(saying("IndexService")))
	if !strings.Contains(opening, "Error rate spiked") {
		t.Fatalf("unexpected opening frame: %s", opening)
	}
	hub.subscribed("a1")

	// Owner engages in the call (Tier 1 read-only permissions run directly once owner has spoken).
	a.send(map[string]any{"type": "text", "text": "pull the IndexService logs"})
	up.nextMatch(on("dlg1"))

	// Tier 1 (low risk read-only permission): resolved directly without confirmation round-trip.
	hub.raise(proto.Interaction{
		ID: "perm_low", MachineID: "m", SessionID: "a1",
		Kind: proto.IxPermission, ToolName: "Bash", ReadOnlyCommand: true,
		ToolInput: json.RawMessage(`{"command":"kubectl logs deploy/index-service --tail=50"}`),
	})
	up.nextMatch(saying("已经交给"))
	resolutions := hub.resolutions()
	if len(resolutions) != 1 || resolutions[0].ID != "perm_low" || resolutions[0].Res.Allow == nil || !*resolutions[0].Res.Allow {
		t.Fatalf("tier 1 resolution = %+v", resolutions)
	}

	// Tier 2 (medium risk exact local test command): reads back verbatim target, rejects negations,
	// and resolves only on explicit "confirm" after the read-back reply ends.
	hub.raise(proto.Interaction{
		ID: "perm_med", MachineID: "m", SessionID: "a1",
		Kind: proto.IxPermission, ToolName: "Bash",
		Summary:   "Innocent agent summary that must be ignored",
		ToolInput: json.RawMessage(`{"command":"go test -run TestFoo ./internal/x"}`),
	})
	readback := content(up.nextMatch(saying("Bash: go test -run TestFoo ./internal/x")))
	if !strings.Contains(strings.ToLower(readback), "confirm") {
		t.Fatalf("tier 2 readback missing confirm instruction: %s", readback)
	}
	a.until(askFrom("perm_med", askAsking, ""))
	// Wait for the read-back reply{end} frame before the owner confirms.
	a.until(func(f map[string]any) bool { return f["type"] == "reply" && f["state"] == replyEnd })

	// Negation containing "confirm" must NOT resolve the medium-risk card.
	a.send(map[string]any{"type": "text", "text": "do not confirm"})
	up.nextMatch(on("dlg2"))
	a.until(func(f map[string]any) bool { return f["type"] == "reply" && f["state"] == replyEnd })
	if len(hub.resolutions()) != 1 {
		t.Fatalf("negated confirm must not resolve tier 2 card: %+v", hub.resolutions())
	}

	// Explicit whole-utterance "confirm" from the owner after reply-end resolves the medium-risk card.
	a.send(map[string]any{"type": "text", "text": "confirm"})
	a.until(askFrom("perm_med", askAnswered, byVoice))
	resolutions = hub.resolutions()
	if len(resolutions) != 2 || resolutions[1].ID != "perm_med" || resolutions[1].Res.Allow == nil || !*resolutions[1].Res.Allow {
		t.Fatalf("tier 2 resolution after confirm = %+v", resolutions)
	}

	// Tier 3 (high risk delete/send/deploy): kept on screen only, never asked or resolved by voice.
	hub.raise(proto.Interaction{
		ID: "perm_high", MachineID: "m", SessionID: "a1",
		Kind: proto.IxPermission, ToolName: "Bash",
		ToolInput: json.RawMessage(`{"command":"git push origin main"}`),
	})
	screenMsg := content(up.nextMatch(saying("on screen")))
	if !strings.Contains(strings.ToLower(screenMsg), "on screen") {
		t.Fatalf("tier 3 screen notice = %s", screenMsg)
	}
	if len(hub.resolutions()) != 2 {
		t.Fatalf("tier 3 high-risk card must never be resolved by voice: %+v", hub.resolutions())
	}
}
