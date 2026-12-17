package proto

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestPlainAllowWithEditedText(t *testing.T) {
	yes := true
	no := false
	for _, tc := range []struct {
		name string
		r    Resolution
		want bool
	}{
		{"allow and text", Resolution{Allow: &yes, EditedText: "edited"}, true},
		{"allow text and selected sender", Resolution{Allow: &yes, EditedText: "edited", SelectedSender: "larkcli:bot"}, true},
		{"allow text and voice gate fields", Resolution{Allow: &yes, EditedText: "edited", AckHardBlocks: true, ApprovedTextSHA256: DraftSHA256("edited"), EditReason: VoiceLintEditReasonFactError}, true},
		{"allow text selected sender and always", Resolution{Allow: &yes, EditedText: "edited", SelectedSender: "larkcli:bot", Always: true}, false},
		{"no text", Resolution{Allow: &yes}, false},
		{"deny with text", Resolution{Allow: &no, EditedText: "edited"}, false},
		{"message", Resolution{Allow: &yes, EditedText: "edited", Message: "why"}, false},
		{"always", Resolution{Allow: &yes, EditedText: "edited", Always: true}, false},
		{"dismiss", Resolution{Allow: &yes, EditedText: "edited", Dismiss: true}, false},
		{"cancel", Resolution{Allow: &yes, EditedText: "edited", Cancel: true}, false},
		{"answers", Resolution{Allow: &yes, EditedText: "edited", Answers: map[string]string{"q": "a"}}, false},
		{"values", Resolution{Allow: &yes, EditedText: "edited", Values: map[string]string{"f": "v"}}, false},
		{"answered by", Resolution{Allow: &yes, EditedText: "edited", AnsweredBy: AnsweredByAssistant}, false},
		{"reason", Resolution{Allow: &yes, EditedText: "edited", Reason: "why"}, false},
		{"remembered", Resolution{Allow: &yes, EditedText: "edited", Remembered: true}, false},
		{"action", Resolution{Allow: &yes, EditedText: "edited", Action: "go"}, false},
		{"content", Resolution{Allow: &yes, EditedText: "edited", Content: map[string]any{"x": 1}}, false},
		{"edited from", Resolution{Allow: &yes, EditedText: "edited", EditedFrom: "original"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.r.PlainAllowWithEditedText(); got != tc.want {
				t.Fatalf("PlainAllowWithEditedText(%+v) = %v, want %v", tc.r, got, tc.want)
			}
		})
	}
	card := Interaction{EditableText: "original"}
	cardJSON, _ := json.Marshal(card)
	if string(cardJSON) != `{"id":"","machine_id":"","session_id":"","kind":"","created_at":"0001-01-01T00:00:00Z","expires_at":"0001-01-01T00:00:00Z","editable_text":"original"}` {
		t.Fatalf("card JSON: %s", cardJSON)
	}
	answerJSON, _ := json.Marshal(Resolution{Allow: &yes, EditedText: "edited"})
	if string(answerJSON) != `{"allow":true,"edited_text":"edited"}` {
		t.Fatalf("answer JSON: %s", answerJSON)
	}
}

func TestEditedExecutionErrorNotice(t *testing.T) {
	if got := EditedExecutionErrorNotice(""); got != "" {
		t.Fatalf("empty = %q, want empty", got)
	}
	if got := EditedExecutionErrorNotice("   \t\r\n\x00  "); got != "" {
		t.Fatalf("blank = %q, want empty", got)
	}

	multi := "Line 1\r\nLine 2\x00 with 中文"
	got := EditedExecutionErrorNotice(multi)
	if !strings.Contains(got, "MUST reuse the owner's edited text") || !strings.Contains(got, "Line 1\nLine 2 with 中文") || strings.Contains(got, "\x00") || strings.Contains(got, "\r") {
		t.Fatalf("notice = %q", got)
	}
	if strings.Contains(got, "(truncated)") {
		t.Fatalf("normal message unexpectedly truncated: %q", got)
	}

	// Oversized multi-byte UTF-8 input truncates cleanly on a rune boundary.
	huge := strings.Repeat("中", maxEditedExecutionErrorBytes/3+100)
	truncated := EditedExecutionErrorNotice(huge)
	if !utf8.ValidString(truncated) {
		t.Fatal("truncated notice is not valid UTF-8")
	}
	if !strings.Contains(truncated, "…(truncated)") {
		t.Fatalf("oversized notice did not mark truncation (len=%d)", len(truncated))
	}
}

func TestDraftSHA256AndVoiceLintWire(t *testing.T) {
	if got, want := DraftSHA256("hello\r\nworld\r!"), DraftSHA256("hello\nworld\n!"); got != want {
		t.Fatalf("CRLF/CR normalization mismatch: %q != %q", got, want)
	}
	if got := DraftSHA256("abc"); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("DraftSHA256(abc) = %q", got)
	}
	ix := Interaction{
		ID:          "ix_1",
		Kind:        IxPermission,
		DraftSHA256: DraftSHA256("draft"),
		LintReport: &VoiceLintReport{
			Lang: VoiceLintLangEn,
			HardBlocks: []VoiceLintHardBlock{{
				Code:         VoiceLintHardBlockCodePOLARITYFLIP,
				Msg:          "Possible dropped negation.",
				SourceClause: "not phone numbers",
				OutClause:    "phone numbers",
			}},
		},
	}
	if !ix.HasVoiceLintHardBlocks() {
		t.Fatal("expected HasVoiceLintHardBlocks=true")
	}
	raw, err := json.Marshal(ix)
	if err != nil {
		t.Fatal(err)
	}
	var round Interaction
	if err := json.Unmarshal(raw, &round); err != nil {
		t.Fatal(err)
	}
	if !round.HasVoiceLintHardBlocks() || round.DraftSHA256 != ix.DraftSHA256 || round.LintReport.HardBlocks[0].Code != VoiceLintHardBlockCodePOLARITYFLIP {
		t.Fatalf("round-trip mismatch: %+v", round)
	}
	if AutonomousApprovalEligible(ix) {
		t.Fatal("AutonomousApprovalEligible must return false when HasVoiceLintHardBlocks is true")
	}
	ix.LintReport = nil
	ix.ToolName = "message_send"
	if AutonomousApprovalEligible(ix) {
		t.Fatal("AutonomousApprovalEligible must fail closed for message_send without verified bot SenderOptions")
	}
	ix.SenderOptions = []SenderOption{{Key: "larkcli:bot", Identity: OutboundIdentityBot}}
	ix.DefaultSender = "larkcli:bot"
	if !AutonomousApprovalEligible(ix) {
		t.Fatal("AutonomousApprovalEligible should allow clean message_send permission with verified enabled bot sender and no hard blocks")
	}
}
