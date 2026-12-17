package outboundcompose

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/visiblewrite"
)

func TestEnumsAndLengthStratumBoundaries(t *testing.T) {
	// Closed enum JSON round-trip and invalid rejection.
	for _, m := range AllModes() {
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatalf("marshal mode %s: %v", m, err)
		}
		var back Mode
		if err := json.Unmarshal(raw, &back); err != nil || back != m {
			t.Fatalf("unmarshal mode %s: back=%v err=%v", m, back, err)
		}
	}
	var badMode Mode
	if err := json.Unmarshal([]byte(`"advisory"`), &badMode); err == nil {
		t.Fatal("expected unknown Mode to fail unmarshal")
	}

	// LengthStratum boundaries: < 80 short, 80..240 medium, > 240 long.
	if got := ClassifyLengthStratum(strings.Repeat("a", 79)); got != StratumShort {
		t.Fatalf("79 runes = %s, want short", got)
	}
	if got := ClassifyLengthStratum(strings.Repeat("a", 80)); got != StratumMedium {
		t.Fatalf("80 runes = %s, want medium", got)
	}
	if got := ClassifyLengthStratum(strings.Repeat("中", 240)); got != StratumMedium {
		t.Fatalf("240 runes = %s, want medium", got)
	}
	if got := ClassifyLengthStratum(strings.Repeat("中", 241)); got != StratumLong {
		t.Fatalf("241 runes = %s, want long", got)
	}
}

func TestSanitizeModelID(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"gpt-5.4-mini", "gpt-5.4-mini"},
		{"claude-haiku-4-5", "claude-haiku-4-5"},
		{"providers/model:v2", "providers/model:v2"},
		{"https://api.example.com/v1/models", ""},
		{"sk-secret-key-1234", ""},
		{"model?api_key=abc", ""},
		{"model with spaces", ""},
		{"user@internal.host/model", ""},
		{"AIzaSySecretKeyToken", ""},
		{"AKIAIOSFODNN7EXAMPLE", ""},
		{"ghp_secretToken12345", ""},
		{"a/b/c/model", ""},
	}
	for _, tc := range cases {
		if got := SanitizeModelID(tc.in); got != tc.want {
			t.Errorf("SanitizeModelID(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestComposeOutcomeTelemetryZeroPII(t *testing.T) {
	secretDraft := "Hi @alice_secret please inspect SECRET_PROJ_PROSE_991 at https://private.example.org/doc/88412"
	secretSnippet := "INTERNAL_SNIPPET_TOKEN_772 explaining sensitive migration"
	rawActionID := "act_raw_sensitive_identifier_4455"
	rawAccount := "im:secret-tenant-account-8899"

	sink := &recordingSink{}
	comp := NewComposer(
		stubCompleter{
			fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse("Hi ⟦r1⟧ please inspect SECRET_PROJ_PROSE_991 at ⟦r2⟧", "https://leak.example.com/model", 10, 10), nil
			},
		},
		WithTelemetrySink(sink),
		WithClock(func() time.Time { return time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC) }),
	)

	env := visiblewrite.NewEnvelope(
		visiblewrite.NewToolPolicy("message_send", visiblewrite.AudienceHumanExternal),
		secretDraft,
		visiblewrite.WithChannel(visiblewrite.ChannelIM),
		visiblewrite.WithOrigin(visiblewrite.OriginMain),
		visiblewrite.WithPrivacyScope(visiblewrite.PrivacyExternalShared),
		visiblewrite.WithTarget(visiblewrite.NewPayloadTarget(
			visiblewrite.ChannelIM,
			"chat-raw-9988",
			visiblewrite.WithTargetAccountScope(rawAccount),
		)),
		visiblewrite.WithActionID(rawActionID),
		visiblewrite.WithRevision(1),
		visiblewrite.WithMentions([]visiblewrite.MentionRef{
			visiblewrite.NewMentionRef("ou_raw_user_77", "Alice Secret", "@alice_secret"),
		}),
		visiblewrite.WithLinks([]string{"https://private.example.org/doc/88412"}),
	)
	pack := BuildContextPack(
		secretDraft,
		visiblewrite.PrivacyExternalShared,
		rawAccount,
		[]ContextSnippet{
			NewContextSnippet(SourceProjectMemory, secretSnippet, visiblewrite.PrivacyExternalShared, rawAccount, visiblewrite.ProvenanceAgent),
		},
		nil,
		nil,
	)

	res := comp.Compose(context.Background(), env, pack, WithComposeMode(ModeShadow))
	if len(sink.outcomes) != 1 {
		t.Fatalf("expected 1 telemetry outcome, got %d", len(sink.outcomes))
	}
	out := res.Outcome()
	rawJSON, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal outcome: %v", err)
	}
	logLine := out.FormatLogFields()

	for _, payload := range []string{string(rawJSON), logLine} {
		for _, forbidden := range []string{
			"SECRET_PROJ_PROSE_991",
			"INTERNAL_SNIPPET_TOKEN_772",
			"alice_secret",
			"Alice Secret",
			"private.example.org",
			"leak.example.com",
			rawActionID,
			rawAccount,
			"chat-raw-9988",
			"ou_raw_user_77",
			"https://",
			"@alice",
		} {
			if strings.Contains(payload, forbidden) {
				t.Errorf("telemetry leaked %q in %s", forbidden, payload)
			}
		}
	}
	if len(out.ActionHash()) != 16 || len(out.AccountScopeHash()) != 16 || len(out.TargetScopeHash()) != 16 {
		t.Fatalf("expected 16-hex anonymous hashes, got action=%q acct=%q scope=%q",
			out.ActionHash(), out.AccountScopeHash(), out.TargetScopeHash())
	}
}
