package models

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestOutboundComposeModelSlotInheritsFromKBAndCanOverride(t *testing.T) {
	if !OwnModelRecord(PurposeOutboundCompose) {
		t.Fatalf("OwnModelRecord(%q) = false, want true", PurposeOutboundCompose)
	}
	if got := ModelRecordKey(PurposeOutboundCompose); got != "model_config.outbound.compose" {
		t.Fatalf("ModelRecordKey(%q) = %q, want model_config.outbound.compose", PurposeOutboundCompose, got)
	}
	if slices.Contains(ModelConfigIDs, PurposeOutboundCompose) {
		t.Fatalf("%q must not be added to legacy ModelConfigIDs", PurposeOutboundCompose)
	}

	s, _, _ := modelService(t)
	ctx := context.Background()
	putLaunchers(t, s, apiProviderL1(t, s, "fast", "messages"), apiProviderL1(t, s, "compose", "messages"))
	if w := modelRequest(s, http.MethodPatch, "kb", `{"revision":0,"provider":"launcher.fast"}`); w.Code != http.StatusOK {
		t.Fatalf("Processing's provider: %d %s", w.Code, w.Body.String())
	}

	purpose := assistantwire.PurposeOutboundCompose
	provider := func(id string) string {
		t.Helper()
		b, err := s.ResolveModel(ctx, id)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		return b.Provider
	}

	// Inherits from Processing (kb) by default.
	if got := provider(purpose); got != "launcher.fast" {
		t.Fatalf("with nothing saved outbound.compose runs on %q, want kb's launcher.fast", got)
	}
	if p := purposeOf(t, s, purpose); !slices.Contains(p.Fields, "provider") || !slices.Contains(p.Fields, "model") || p.CategoryID != "kb" {
		t.Fatalf("outbound.compose is not offered as an independent child under kb: %+v", p)
	}

	// Independent override does not move Processing (kb) or sibling kb uses.
	if w := modelRequest(s, http.MethodPatch, purpose, `{"revision":0,"provider":"launcher.compose","model":"compose-v1"}`); w.Code != http.StatusOK {
		t.Fatalf("outbound.compose override: %d %s", w.Code, w.Body.String())
	}
	if b, _ := s.ResolveModel(ctx, purpose); b.Provider != "launcher.compose" || b.Model != "compose-v1" {
		t.Fatalf("outbound.compose runs on %+v, want launcher.compose / compose-v1", b)
	}
	for _, sibling := range []string{"kb", "inbox.draft", PurposeSuggestNext} {
		if got := provider(sibling); got != "launcher.fast" {
			t.Fatalf("%s moved with outbound.compose: %q", sibling, got)
		}
	}

	// Resetting follows Processing (kb) again.
	if w := modelRequest(s, http.MethodPatch, purpose, `{"revision":1,"provider":null}`); w.Code != http.StatusOK {
		t.Fatalf("reset outbound.compose: %d %s", w.Code, w.Body.String())
	}
	if got := provider(purpose); got != "launcher.fast" {
		t.Fatalf("after reset outbound.compose runs on %q, want kb's launcher.fast", got)
	}
}

func TestOutboundComposeModelPurposeTrilingualI18nAndNoBrands(t *testing.T) {
	forbiddenBrands := []string{"claude", "opus", "sonnet", "haiku", "fable", "gpt", "gemini", "openai", "anthropic"}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		name := PurposeName(lang, PurposeOutboundCompose)
		desc := PurposeDescription(lang, PurposeOutboundCompose)
		if strings.TrimSpace(name) == "" || strings.Contains(name, "name_outbound_compose") {
			t.Errorf("lang=%s missing PurposeName: %q", lang, name)
		}
		if strings.TrimSpace(desc) == "" || strings.Contains(desc, "desc_outbound_compose") {
			t.Errorf("lang=%s missing PurposeDescription: %q", lang, desc)
		}
		low := strings.ToLower(name + " " + desc)
		for _, brand := range forbiddenBrands {
			if strings.Contains(low, brand) {
				t.Errorf("lang=%s outbound.compose copy must not mention model brand %q: name=%q desc=%q", lang, brand, name, desc)
			}
		}
	}
	if strings.Contains(PurposeName(i18n.Ja, PurposeOutboundCompose), "社外向け") {
		t.Errorf("ja name_outbound_compose should not restrict wording to 社外向け: %q", PurposeName(i18n.Ja, PurposeOutboundCompose))
	}
}

func TestOutboundComposeProviderModelUsesAndDeleteProtection(t *testing.T) {
	s, _, _ := modelService(t)
	ctx := context.Background()
	putLaunchers(t, s, apiProviderL1(t, s, "fast", "messages"), apiProviderL1(t, s, "compose", "messages"))

	l := s.RequestCtxLang(ctx)
	composeName := PurposeName(l, PurposeOutboundCompose)
	usesOf := func(name string) []string {
		t.Helper()
		got, err := s.ProviderModelUses(ctx, LauncherProvider(name))
		if err != nil {
			t.Fatalf("ProviderModelUses(%s): %v", name, err)
		}
		return got
	}

	// 1. Automatic fallback (kb unset, outbound.compose unset): deleting fast is not blocked because
	// automatic selection falls back to compose.
	if b, _ := s.ResolveModel(ctx, PurposeOutboundCompose); b.Provider != "launcher.fast" {
		t.Fatalf("automatic outbound.compose provider = %q, want launcher.fast", b.Provider)
	}
	if got := usesOf("fast"); len(got) != 0 {
		t.Fatalf("automatic fallback should report no uses on fast: %v", got)
	}

	// 2. Explicit kb override while outbound.compose inherits: kb (and legacy ModelConfigIDs dependents)
	// protect fast, and unset outbound.compose does NOT claim an extra own-record use beyond kb itself.
	if w := modelRequest(s, http.MethodPatch, "kb", `{"revision":0,"provider":"launcher.fast"}`); w.Code != http.StatusOK {
		t.Fatalf("patch kb: %d %s", w.Code, w.Body.String())
	}
	if got := usesOf("fast"); slices.Contains(got, composeName) {
		t.Fatalf("inherited unset outbound.compose must not add own-record use on kb's provider: %v", got)
	}
	if got := usesOf("compose"); len(got) != 0 {
		t.Fatalf("unused compose provider uses = %v, want empty", got)
	}

	// 3. Explicit outbound.compose override: ProviderModelUses reports it, and DELETE returns 409 in all
	// supported locales without mutating stored providers or the purpose record.
	if w := modelRequest(s, http.MethodPatch, PurposeOutboundCompose, `{"revision":0,"provider":"launcher.compose","model":"compose-v1"}`); w.Code != http.StatusOK {
		t.Fatalf("patch outbound.compose: %d %s", w.Code, w.Body.String())
	}
	if got := usesOf("compose"); !slices.Equal(got, []string{composeName}) {
		t.Fatalf("explicit outbound.compose provider uses = %v, want [%s]", got, composeName)
	}
	beforeProviders, err := s.ReadStoredLaunchers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	beforePurpose := purposeOf(t, s, PurposeOutboundCompose)
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		res, err := serveHTTP(ctx, s.host.(*serviceHost), assistantwire.HTTPRequest{
			Method: http.MethodDelete,
			Path:   "/api/v1/launchers/compose",
			Header: map[string][]string{"Accept-Language": {string(lang)}},
		}, s.host.Lang)
		if err != nil {
			t.Fatal(err)
		}
		var body struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(res.Body, &body); err != nil {
			t.Fatal(err)
		}
		want := i18n.T(lang, "assistant-models_launchers.err_in_use", i18n.Args{"uses": PurposeName(lang, PurposeOutboundCompose)})
		if res.Status != http.StatusConflict || body.Error != want {
			t.Fatalf("lang=%s DELETE /api/v1/launchers/compose: %d %s; want 409 %q", lang, res.Status, res.Body, want)
		}
	}
	afterProviders, err := s.ReadStoredLaunchers(ctx)
	if err != nil || !reflect.DeepEqual(afterProviders, beforeProviders) {
		t.Fatalf("rejected deletion mutated stored providers: %+v %v", afterProviders, err)
	}
	afterPurpose := purposeOf(t, s, PurposeOutboundCompose)
	if afterPurpose.Override != beforePurpose.Override || afterPurpose.Effective != beforePurpose.Effective || afterPurpose.Revision != beforePurpose.Revision {
		t.Fatalf("rejected deletion mutated purpose: before %+v, after %+v", beforePurpose, afterPurpose)
	}

	// 4. Resetting outbound.compose back to inheritance releases launcher.compose so DELETE succeeds.
	if w := modelRequest(s, http.MethodPatch, PurposeOutboundCompose, `{"revision":1,"provider":null}`); w.Code != http.StatusOK {
		t.Fatalf("reset outbound.compose: %d %s", w.Code, w.Body.String())
	}
	if got := usesOf("compose"); len(got) != 0 {
		t.Fatalf("after reset compose provider uses = %v, want empty", got)
	}
	if w := request(s, http.MethodDelete, "/api/v1/launchers/compose", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"deleted":true`) {
		t.Fatalf("delete released compose provider: %d %s", w.Code, w.Body.String())
	}
}
