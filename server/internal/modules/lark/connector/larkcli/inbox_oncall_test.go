package larkcli

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/connectorwire"
	adapter "github.com/nwverse/persona/server/internal/modules/lark/larkcli"
)

func TestCardOncallSignalExtraction(t *testing.T) {
	auth := adapter.AuthStatus{OpenID: "ou_example_owner", AppID: "cli_example_persona", UserName: "Example Owner"}
	trusted := map[string]struct{}{"cli_example_oncall": {}}
	botSender := adapter.Sender{ID: "cli_example_oncall", AppID: "cli_example_oncall", SenderType: "app", Name: "Oncall Bot"}

	t.Run("trusted bot card with header P0 tag and ticket field emits active signal", func(t *testing.T) {
		card := map[string]any{
			"header": map[string]any{
				"title": map[string]any{"tag": "plain_text", "content": "[P0] Example Service Oncall Alert"},
			},
			"elements": []any{
				map[string]any{"tag": "markdown", "content": "Ticket: INC-9021"},
				map[string]any{"tag": "plain_text", "text": "On-call:"},
				map[string]any{"tag": "person", "user_id": "ou_example_owner"},
			},
		}
		raw, _ := json.Marshal(card)
		msg := adapter.Message{MsgType: "interactive", ChatID: "oc_oncall", Sender: botSender, Content: raw}
		sig, cand := extractCardOncall(msg, auth, "Oncall Notice", true, trusted, nil)
		if sig == nil || cand == nil {
			t.Fatalf("expected active signal and candidate, got sig=%+v cand=%+v", sig, cand)
		}
		if sig.Severity != connectorwire.OncallSeverityP0 || sig.TicketRef != "INC-9021" || sig.SenderApp != "cli_example_oncall" || !sig.Assigned {
			t.Fatalf("unexpected signal: %+v", sig)
		}
	})

	t.Run("trusted bot card with Chinese severity field P1 and direct mention", func(t *testing.T) {
		card := map[string]any{
			"elements": []any{
				map[string]any{"tag": "div", "text": map[string]any{"tag": "lark_md", "content": "**告警级别**：P1\n**工单号**：ONC-77"}},
				map[string]any{"tag": "at", "user_id": "ou_example_owner"},
			},
		}
		raw, _ := json.Marshal(card)
		msg := adapter.Message{MsgType: "interactive", ChatID: "oc_oncall", Sender: botSender, Content: raw}
		sig, _ := extractCardOncall(msg, auth, "Oncall Notice", false, trusted, nil)
		if sig == nil || sig.Severity != connectorwire.OncallSeverityP1 || sig.TicketRef != "ONC-77" || !sig.Mentioned {
			t.Fatalf("unexpected signal: %+v", sig)
		}
	})

	t.Run("untrusted bot emits candidate for Settings pre-fill but NEVER active Oncall signal", func(t *testing.T) {
		card := map[string]any{
			"header": map[string]any{"title": map[string]any{"content": "[P0] Example Alert"}},
			"elements": []any{
				map[string]any{"tag": "at", "user_id": "ou_example_owner"},
			},
		}
		raw, _ := json.Marshal(card)
		msg := adapter.Message{MsgType: "interactive", ChatID: "oc_oncall", Sender: botSender, Content: raw}
		sig, cand := extractCardOncall(msg, auth, "Oncall Notice", false, nil, nil)
		if sig != nil {
			t.Fatalf("untrusted bot must not emit active signal, got %+v", sig)
		}
		if cand == nil || cand.SenderApp != "cli_example_oncall" || cand.SenderName != "Oncall Bot" {
			t.Fatalf("expected candidate for Settings pre-fill, got %+v", cand)
		}
	})

	t.Run("optional chat whitelist filters trusted bot to allowed chats only", func(t *testing.T) {
		card := map[string]any{
			"header":   map[string]any{"title": map[string]any{"content": "[P0] Alert"}},
			"elements": []any{map[string]any{"tag": "at", "user_id": "ou_example_owner"}},
		}
		raw, _ := json.Marshal(card)
		msg := adapter.Message{MsgType: "interactive", ChatID: "oc_other", Sender: botSender, Content: raw}
		sig, _ := extractCardOncall(msg, auth, "Other Chat", false, trusted, map[string]struct{}{"oc_oncall": {}})
		if sig != nil {
			t.Fatalf("chat outside trusted_chats must not trigger, got %+v", sig)
		}
	})

	t.Run("plain free-text message never guesses severity", func(t *testing.T) {
		raw, _ := json.Marshal(map[string]string{"text": "P0 incident please look"})
		msg := adapter.Message{MsgType: "text", Sender: botSender, Content: raw, Mentions: []adapter.Mention{{ID: "ou_example_owner"}}}
		if sig, _ := extractCardOncall(msg, auth, "Oncall Notice", true, trusted, nil); sig != nil {
			t.Fatalf("free text must not produce oncall signal, got %+v", sig)
		}
	})

	t.Run("interactive card without structured severity returns nil", func(t *testing.T) {
		card := map[string]any{
			"header":   map[string]any{"title": map[string]any{"content": "Notice"}},
			"elements": []any{map[string]any{"tag": "markdown", "content": "Looks urgent, maybe P0?"}, map[string]any{"tag": "at", "user_id": "ou_example_owner"}},
		}
		raw, _ := json.Marshal(card)
		msg := adapter.Message{MsgType: "interactive", Sender: botSender, Content: raw}
		if sig, _ := extractCardOncall(msg, auth, "Oncall Notice", true, trusted, nil); sig != nil {
			t.Fatalf("unstructured card prose must not produce oncall signal, got %+v", sig)
		}
	})

	t.Run("P2 card and resolved P0 card are rejected", func(t *testing.T) {
		p2, _ := json.Marshal(map[string]any{
			"header":   map[string]any{"title": map[string]any{"content": "[P2] Disk 80%"}},
			"elements": []any{map[string]any{"tag": "markdown", "content": "Severity: P0 when >99%"}, map[string]any{"tag": "at", "user_id": "ou_example_owner"}},
		})
		if sig, _ := extractCardOncall(adapter.Message{MsgType: "interactive", Sender: botSender, Content: p2}, auth, "Oncall", false, trusted, nil); sig != nil {
			t.Fatalf("P2 card must not produce signal, got %+v", sig)
		}
		res, _ := json.Marshal(map[string]any{
			"header":   map[string]any{"title": map[string]any{"content": "Resolved [P0] Example"}},
			"elements": []any{map[string]any{"tag": "at", "user_id": "ou_example_owner"}},
		})
		if sig, _ := extractCardOncall(adapter.Message{MsgType: "interactive", Sender: botSender, Content: res}, auth, "Oncall", false, trusted, nil); sig != nil {
			t.Fatalf("resolved card must not produce signal, got %+v", sig)
		}
	})
}
