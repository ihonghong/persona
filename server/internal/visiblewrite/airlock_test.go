package visiblewrite

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/entityref"
)

type fixtureFile struct {
	Cases      []fixtureCase     `json:"cases"`
	CJKSamples map[string]string `json:"cjk_samples"`
}

type fixtureCase struct {
	ID                    string           `json:"id"`
	DefectClass           string           `json:"defect_class"`
	ToolName              string           `json:"tool_name"`
	Channel               string           `json:"channel"`
	Origin                string           `json:"origin"`
	Scope                 string           `json:"scope"`
	AudienceRegister      string           `json:"audience_register"`
	TargetDestination     string           `json:"target_destination"`
	TargetAccountScope    string           `json:"target_account_scope"`
	Ask                   string           `json:"ask"`
	ContextRefs           []string         `json:"context_refs"`
	Draft                 string           `json:"draft"`
	Intent                *fixtureIntent   `json:"intent"`
	Refs                  []fixtureRef     `json:"refs"`
	Mentions              []fixtureMention `json:"mentions"`
	ValidComposed         string           `json:"valid_composed"`
	MutatedComposed       string           `json:"mutated_composed"`
	DroppedComposed       string           `json:"dropped_composed"`
	InventedComposed      string           `json:"invented_composed"`
	MintedURLComposed     string           `json:"minted_url_composed"`
	MintedMentionComposed string           `json:"minted_mention_composed"`
}

type fixtureIntent struct {
	Purpose   string       `json:"purpose"`
	Topic     string       `json:"topic"`
	WhyNow    string       `json:"why_now"`
	Scope     string       `json:"scope"`
	Decisions []fixtureAsk `json:"decisions"`
}

type fixtureAsk struct {
	ID    string `json:"id"`
	Text  string `json:"text"`
	Owner string `json:"owner"`
}

type fixtureRef struct {
	Ref              string `json:"ref"`
	Kind             string `json:"kind"`
	DisplayName      string `json:"display_name"`
	DisplayURL       string `json:"display_url"`
	MachineID        string `json:"machine_id"`
	IDRole           string `json:"id_role"`
	ProvenanceSource string `json:"provenance_source"`
	ProvenanceScope  string `json:"provenance_scope"`
}

type fixtureMention struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	RawToken    string `json:"raw_token"`
}

func loadAirlockFixtureFile(t *testing.T) fixtureFile {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "airlock_cases.json"))
	if err != nil {
		t.Fatalf("read airlock fixtures: %v", err)
	}
	var doc fixtureFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode airlock fixtures: %v", err)
	}
	return doc
}

func loadAirlockFixtures(t *testing.T) map[string]fixtureCase {
	t.Helper()
	doc := loadAirlockFixtureFile(t)
	byID := make(map[string]fixtureCase, len(doc.Cases))
	for _, c := range doc.Cases {
		byID[c.ID] = c
	}
	return byID
}

func envelopeFromFixture(t *testing.T, tc fixtureCase) Envelope {
	t.Helper()
	pol := ResolvePolicy(tc.ToolName, nil, true)
	ch, ok := ParseChannel(tc.Channel)
	if !ok {
		t.Fatalf("case %s: invalid channel %q", tc.ID, tc.Channel)
	}
	orig, ok := ParseOrigin(tc.Origin)
	if !ok {
		t.Fatalf("case %s: invalid origin %q", tc.ID, tc.Origin)
	}
	scope, ok := ParsePrivacyScope(tc.Scope)
	if !ok {
		t.Fatalf("case %s: invalid scope %q", tc.ID, tc.Scope)
	}
	target := NewPayloadTarget(ch, tc.TargetDestination, WithTargetAccountScope(tc.TargetAccountScope))
	opts := []EnvelopeOption{
		WithActionID("act_" + tc.ID),
		WithRevision(1),
		WithChannel(ch),
		WithOrigin(orig),
		WithPrivacyScope(scope),
		WithTarget(target),
		WithAsk(tc.Ask),
		WithContextRefs(tc.ContextRefs),
	}
	if tc.AudienceRegister != "" {
		reg, ok := ParseAudienceRegister(tc.AudienceRegister)
		if !ok {
			t.Fatalf("case %s: invalid audience_register %q", tc.ID, tc.AudienceRegister)
		}
		opts = append(opts, WithAudienceRegister(reg))
	}
	if tc.Intent != nil {
		purpose, ok := ParseIntentPurpose(tc.Intent.Purpose)
		if !ok {
			t.Fatalf("case %s: invalid purpose %q", tc.ID, tc.Intent.Purpose)
		}
		var asks []DecisionAsk
		for _, a := range tc.Intent.Decisions {
			asks = append(asks, NewDecisionAsk(a.ID, a.Text, a.Owner))
		}
		intent := NewCommunicationIntent(
			purpose,
			WithIntentTopic(tc.Intent.Topic),
			WithIntentWhyNow(tc.Intent.WhyNow),
			WithIntentScope(tc.Intent.Scope),
			WithIntentDecisions(asks),
		)
		opts = append(opts, WithIntent(intent))
	}
	if len(tc.Refs) > 0 {
		refs := make([]entityref.Ref, 0, len(tc.Refs))
		for _, r := range tc.Refs {
			kind, ok := entityref.ParseEntityKind(r.Kind)
			if !ok {
				t.Fatalf("case %s: parse kind %q", tc.ID, r.Kind)
			}
			role, ok := entityref.ParseIDRole(r.IDRole)
			if !ok {
				t.Fatalf("case %s: parse id_role %q", tc.ID, r.IDRole)
			}
			var refOpts []entityref.RefOption
			if r.DisplayName != "" {
				refOpts = append(refOpts, entityref.WithDisplayName(r.DisplayName))
			}
			if r.DisplayURL != "" {
				refOpts = append(refOpts, entityref.WithDisplayURL(r.DisplayURL))
			}
			if r.ProvenanceSource != "" {
				ps, ok := entityref.ParseProvenanceSource(r.ProvenanceSource)
				if !ok {
					t.Fatalf("case %s: parse provenance source %q", tc.ID, r.ProvenanceSource)
				}
				refOpts = append(refOpts, entityref.WithProvenance(ps, r.ProvenanceScope))
			}
			built, err := entityref.NewRef(r.Ref, kind, r.MachineID, role, refOpts...)
			if err != nil {
				t.Fatalf("case %s: NewRef(%s): %v", tc.ID, r.Ref, err)
			}
			refs = append(refs, built)
		}
		opts = append(opts, WithEnvelopeEntityRefs(refs))
	}
	if len(tc.Mentions) > 0 {
		mentions := make([]MentionRef, 0, len(tc.Mentions))
		for _, m := range tc.Mentions {
			mentions = append(mentions, NewMentionRef(m.ID, m.DisplayName, m.RawToken))
		}
		opts = append(opts, WithMentions(mentions))
	}
	return NewEnvelope(pol, tc.Draft, opts...)
}

func TestAirlockClosedEnumsAndLengthBudget(t *testing.T) {
	for _, ch := range AllChannels() {
		if got, ok := ParseChannel(ch.String()); !ok || got != ch {
			t.Fatalf("ParseChannel(%q) = (%v, %v)", ch.String(), got, ok)
		}
		raw, err := json.Marshal(ch)
		if err != nil {
			t.Fatal(err)
		}
		var dec Channel
		if err := json.Unmarshal(raw, &dec); err != nil || dec != ch {
			t.Fatalf("Channel JSON roundtrip failed: %v %v", dec, err)
		}
	}
	for _, o := range AllOrigins() {
		if got, ok := ParseOrigin(o.String()); !ok || got != o {
			t.Fatalf("ParseOrigin(%q) = (%v, %v)", o.String(), got, ok)
		}
	}
	for _, ps := range AllPrivacyScopes() {
		if got, ok := ParsePrivacyScope(ps.String()); !ok || got != ps {
			t.Fatalf("ParsePrivacyScope(%q) = (%v, %v)", ps.String(), got, ok)
		}
	}
	for _, ar := range AllAudienceRegisters() {
		if got, ok := ParseAudienceRegister(ar.String()); !ok || got != ar {
			t.Fatalf("ParseAudienceRegister(%q) = (%v, %v)", ar.String(), got, ok)
		}
		raw, err := json.Marshal(ar)
		if err != nil {
			t.Fatal(err)
		}
		var dec AudienceRegister
		if err := json.Unmarshal(raw, &dec); err != nil || dec != ar {
			t.Fatalf("AudienceRegister JSON roundtrip failed: %v %v", dec, err)
		}
	}
	for _, sl := range AllSlotKinds() {
		if got, ok := ParseSlotKind(sl.String()); !ok || got != sl {
			t.Fatalf("ParseSlotKind(%q) = (%v, %v)", sl.String(), got, ok)
		}
	}
	for _, dc := range AllDiagnosticCodes() {
		if got, ok := ParseDiagnosticCode(dc.String()); !ok || got != dc {
			t.Fatalf("ParseDiagnosticCode(%q) = (%v, %v)", dc.String(), got, ok)
		}
	}
	for _, ip := range AllIntentPurposes() {
		if got, ok := ParseIntentPurpose(ip.String()); !ok || got != ip {
			t.Fatalf("ParseIntentPurpose(%q) = (%v, %v)", ip.String(), got, ok)
		}
		if !ip.Valid() {
			t.Fatalf("IntentPurpose %q reported invalid", ip.String())
		}
		raw, err := json.Marshal(ip)
		if err != nil {
			t.Fatalf("marshal IntentPurpose %q: %v", ip.String(), err)
		}
		var dec IntentPurpose
		if err := json.Unmarshal(raw, &dec); err != nil || dec != ip {
			t.Fatalf("IntentPurpose JSON roundtrip failed for %q: got (%v, %v)", ip.String(), dec, err)
		}
	}
	if got, ok := ParseIntentPurpose("proposal_review"); !ok || got != PurposeProposalReview || got.String() != "proposal_review" {
		t.Fatalf("ParseIntentPurpose(proposal_review) = (%v, %v)", got, ok)
	}
	if !slices.Contains(AllIntentPurposes(), PurposeProposalReview) {
		t.Fatalf("AllIntentPurposes() missing PurposeProposalReview")
	}
	for _, es := range AllEpistemicStatuses() {
		if got, ok := ParseEpistemicStatus(es.String()); !ok || got != es {
			t.Fatalf("ParseEpistemicStatus(%q) = (%v, %v)", es.String(), got, ok)
		}
	}
	for _, ds := range AllDisclosureScopes() {
		if got, ok := ParseDisclosureScope(ds.String()); !ok || got != ds {
			t.Fatalf("ParseDisclosureScope(%q) = (%v, %v)", ds.String(), got, ok)
		}
	}
	for _, po := range AllProvenanceOrigins() {
		if got, ok := ParseProvenanceOrigin(po.String()); !ok || got != po {
			t.Fatalf("ParseProvenanceOrigin(%q) = (%v, %v)", po.String(), got, ok)
		}
	}

	// Deterministic length budget: ceil(10 * 1.5) = 15; cold-start adds +80 runes.
	draft10 := "0123456789"
	if ExceedsLengthBudget(draft10, strings.Repeat("a", 15), false) {
		t.Fatal("15 runes must fit ceil(10*1.5)")
	}
	if !ExceedsLengthBudget(draft10, strings.Repeat("a", 16), false) {
		t.Fatal("16 runes must exceed ceil(10*1.5)")
	}
	if ExceedsLengthBudget(draft10, strings.Repeat("a", 95), true) {
		t.Fatal("95 runes must fit ceil(10*1.5) + 80 cold-start allowance")
	}
	if !ExceedsLengthBudget(draft10, strings.Repeat("a", 96), true) {
		t.Fatal("96 runes must exceed ceil(10*1.5) + 80 cold-start allowance")
	}
}

func TestAirlockCaseACalqueAndTechnicalContract(t *testing.T) {
	fixtures := loadAirlockFixtures(t)
	tc := fixtures["case_a_calque_technical_contract"]
	env := envelopeFromFixture(t, tc)

	prep := PrepareEnvelope(env)
	if !prep.Checked() {
		t.Fatal("expected Checked() == true for human-external github_comment")
	}
	if prep.AudienceRegister() != RegisterEngineer {
		t.Fatalf("AudienceRegister = %s, want engineer", prep.AudienceRegister())
	}
	if prep.UnresolvedEntityCount() != 0 {
		t.Fatalf("UnresolvedEntityCount = %d, want 0", prep.UnresolvedEntityCount())
	}
	if !strings.Contains(prep.BaselineBody(), "[Edge proxy expiry clamp](https://git.example.com/org/repo/merge_requests/295)") {
		t.Fatalf("BaselineBody did not render authorized r1 markdown link: %s", prep.BaselineBody())
	}

	// SlotTable holds ONLY r1 (zero sym_N slots!).
	table := prep.SlotTable()
	if table.Len() != 1 {
		t.Fatalf("SlotTable.Len() = %d, want 1 (only r1, no sym_N slots): %+v", table.Len(), table.Slots())
	}
	if _, ok := table.Lookup("r1"); !ok {
		t.Fatal("expected r1 slot in SlotTable")
	}

	// Balanced-bracket ExtractASCIIRuns preserves EVERY technical symbol including nested generics.
	runs := prep.ASCIIRuns()
	for _, want := range []string{
		"expires_at_ms",
		"now+24h",
		"quota_remaining",
		"-1",
		"nil",
		"Option<i64>",
		"Option<u64>",
		"Option<std::time::Duration>",
		"Result<http::StatusCode, io::Error>",
		"HTTP 200",
	} {
		if !slices.Contains(runs, want) {
			t.Errorf("ExtractASCIIRuns missing %q; got %v", want, runs)
		}
	}

	// Fluent rewrite preserving all symbols + r1 passes RegisterEngineer and renders cleanly via RenderSlots.
	okRes := ValidateComposedOutput(table, prep.NormalizedDraft(), tc.ValidComposed, RegisterEngineer, nil, FormatMarkdown)
	if !okRes.Valid() {
		t.Fatalf("valid Case A composed output failed: %+v", okRes.Diagnostics())
	}
	rendered, renderVal := RenderSlots(table, FormatMarkdown, tc.ValidComposed)
	if !renderVal.Valid() || !strings.Contains(rendered, "[Edge proxy expiry clamp](https://git.example.com/org/repo/merge_requests/295)") {
		t.Fatalf("RenderSlots(Case A) failed: valid=%v rendered=%q diags=%+v", renderVal.Valid(), rendered, renderVal.Diagnostics())
	}

	// Mutating Option<i64> -> Option<i32> fails closed with mutated + dropped symbol diagnostics.
	mutRes := ValidateComposedOutput(table, prep.NormalizedDraft(), tc.MutatedComposed, RegisterEngineer, nil, FormatMarkdown)
	if mutRes.Valid() || !slices.Contains(mutRes.MutatedSymbols(), "Option<i32>") || !slices.Contains(mutRes.DroppedSymbols(), "Option<i64>") {
		t.Fatalf("mutated Option<i32> must fail: valid=%v mutated=%v dropped=%v", mutRes.Valid(), mutRes.MutatedSymbols(), mutRes.DroppedSymbols())
	}

	// Dropping expires_at_ms fails closed under RegisterEngineer.
	dropRes := ValidateComposedOutput(table, prep.NormalizedDraft(), tc.DroppedComposed, RegisterEngineer, nil, FormatMarkdown)
	if dropRes.Valid() || !slices.Contains(dropRes.DroppedSymbols(), "expires_at_ms") {
		t.Fatalf("dropped expires_at_ms must fail under RegisterEngineer: valid=%v dropped=%v", dropRes.Valid(), dropRes.DroppedSymbols())
	}

	// Minted unauthorized URL fails closed.
	urlRes := ValidateComposedOutput(table, prep.NormalizedDraft(), tc.MintedURLComposed, RegisterEngineer, nil, FormatMarkdown)
	if urlRes.Valid() || len(urlRes.UnauthorizedURLs()) != 1 {
		t.Fatalf("minted URL must fail: valid=%v urls=%v", urlRes.Valid(), urlRes.UnauthorizedURLs())
	}

	// Minted unauthorized @mention fails closed.
	mentionRes := ValidateComposedOutput(table, prep.NormalizedDraft(), tc.MintedMentionComposed, RegisterEngineer, nil, FormatMarkdown)
	if mentionRes.Valid() || len(mentionRes.UnauthorizedMentions()) != 1 {
		t.Fatalf("minted @mention must fail: valid=%v mentions=%v", mentionRes.Valid(), mentionRes.UnauthorizedMentions())
	}

	// Unknown slot placeholder fails closed.
	badSlotRes := ValidateSlotOutput(table, tc.ValidComposed+" "+FormatSlotPlaceholder("r99"), FormatMarkdown)
	if badSlotRes.Valid() || !slices.Contains(badSlotRes.UnauthorizedSlots(), "r99") {
		t.Fatalf("unknown slot r99 must fail: valid=%v slots=%v", badSlotRes.Valid(), badSlotRes.UnauthorizedSlots())
	}

	// AllowedContextSnippets permits introducing a grounded symbol from trusted context without failing subset guard.
	ctxRes := ValidateComposedOutput(table, prep.NormalizedDraft(), tc.ValidComposed+" (guard: `v2_strict`)", RegisterEngineer, []string{"Parser mode `v2_strict` enabled."}, FormatMarkdown)
	if !ctxRes.Valid() {
		t.Fatalf("symbol present in AllowedContextSnippets should pass: %+v", ctxRes.Diagnostics())
	}
}

func TestAirlockCaseBColorMetaphorToExecutive(t *testing.T) {
	fixtures := loadAirlockFixtures(t)
	tc := fixtures["case_b_color_metaphor_executive"]
	env := envelopeFromFixture(t, tc)

	prep := PrepareEnvelope(env)
	if !prep.Checked() || prep.AudienceRegister() != RegisterExecutive {
		t.Fatalf("expected Checked=true RegisterExecutive, got checked=%v reg=%s", prep.Checked(), prep.AudienceRegister())
	}
	runs := prep.ASCIIRuns()
	if !slices.Contains(runs, "daily_zero_guard") || !slices.Contains(runs, "0/0") {
		t.Fatalf("expected daily_zero_guard and 0/0 in ASCIIRuns, got %v", runs)
	}

	// RegisterExecutive ALLOWS dropping internal symbol daily_zero_guard while keeping 0/0.
	execRes := ValidateComposedOutput(prep.SlotTable(), prep.NormalizedDraft(), tc.ValidComposed, RegisterExecutive, nil, FormatPlain)
	if !execRes.Valid() {
		t.Fatalf("RegisterExecutive must allow dropping internal symbol daily_zero_guard: %+v", execRes.Diagnostics())
	}
	// Same output under RegisterEngineer MUST fail because daily_zero_guard was dropped.
	engRes := ValidateComposedOutput(prep.SlotTable(), prep.NormalizedDraft(), tc.ValidComposed, RegisterEngineer, nil, FormatPlain)
	if engRes.Valid() || !slices.Contains(engRes.DroppedSymbols(), "daily_zero_guard") {
		t.Fatalf("RegisterEngineer must reject dropped daily_zero_guard: valid=%v dropped=%v", engRes.Valid(), engRes.DroppedSymbols())
	}
	// Inventing a new symbol (retry_cap_v2) is FORBIDDEN even under RegisterExecutive!
	invRes := ValidateComposedOutput(prep.SlotTable(), prep.NormalizedDraft(), tc.InventedComposed, RegisterExecutive, nil, FormatPlain)
	if invRes.Valid() || !slices.Contains(invRes.MutatedSymbols(), "retry_cap_v2") {
		t.Fatalf("RegisterExecutive must reject invented symbol retry_cap_v2: valid=%v mutated=%v", invRes.Valid(), invRes.MutatedSymbols())
	}
}

func TestAirlockCaseCColdStartEnumAndUnresolvedRef(t *testing.T) {
	fixtures := loadAirlockFixtures(t)
	tc := fixtures["case_c_cold_start_unresolved_ref"]
	env := envelopeFromFixture(t, tc)

	prep := PrepareEnvelope(env)
	if prep.UnresolvedEntityCount() != 1 {
		t.Fatalf("UnresolvedEntityCount = %d, want 1 (for unresolved MR 88)", prep.UnresolvedEntityCount())
	}
	if !prep.HasDiagnostic(DiagUnresolvedReference) {
		t.Fatal("expected unresolved_reference diagnostic for MR 88")
	}
	body := prep.BaselineBody()
	if !strings.Contains(body, "MR 88") {
		t.Fatalf("BaselineBody deleted unresolved clue MR 88: %s", body)
	}
	if strings.Contains(body, "merge_requests/88") {
		t.Fatalf("BaselineBody fabricated URL for MR 88: %s", body)
	}
	if !strings.Contains(body, "https://git.example.com/org/repo/merge_requests/295") {
		t.Fatalf("BaselineBody missing authorized MR 295 link: %s", body)
	}
	for _, want := range []string{"50/53", "3", "UNPRICED", "MR 88"} {
		if !slices.Contains(prep.ASCIIRuns(), want) {
			t.Errorf("Case C ASCIIRuns missing %q: %v", want, prep.ASCIIRuns())
		}
	}
	if prep.HasDiagnostic(DiagMissingContext) || prep.HasDiagnostic(DiagUnclearAsk) {
		t.Fatalf("complete Case C envelope must not emit missing_context/unclear_ask: %+v", prep.Diagnostics())
	}
	if res := ValidateComposedOutput(prep.SlotTable(), prep.NormalizedDraft(), tc.ValidComposed, RegisterEngineer, nil, FormatPlain); !res.Valid() {
		t.Fatalf("valid Case C composed output failed: %+v", res.Diagnostics())
	}

	// Omitting Ask & ContextRefs on human-external envelope emits missing_context + unclear_ask.
	pol := ResolvePolicy("message_send", nil, true)
	coldPrep := PrepareEnvelope(NewEnvelope(pol, tc.Draft))
	if !coldPrep.HasDiagnostic(DiagMissingContext) || !coldPrep.HasDiagnostic(DiagUnclearAsk) {
		t.Fatalf("missing Ask & ContextRefs must emit missing_context and unclear_ask: %+v", coldPrep.Diagnostics())
	}
}

func TestAirlockCaseDNativeAtIngressNormalizationAndZeroPIITelemetry(t *testing.T) {
	fixtures := loadAirlockFixtures(t)
	tc := fixtures["case_d_abrupt_review_request"]
	env := envelopeFromFixture(t, tc)

	prep := PrepareEnvelope(env)
	intent, ok := env.Intent()
	if !ok || intent.Purpose() != PurposeReview {
		t.Fatalf("intent purpose = %v (ok=%v), want review (never upgraded to signoff)", intent.Purpose(), ok)
	}
	if prep.HasDiagnostic(DiagMissingContext) || prep.HasDiagnostic(DiagUnclearAsk) {
		t.Fatalf("complete Case D review request must not emit missing_context/unclear_ask: %+v", prep.Diagnostics())
	}
	if prep.InternalKeyLeakCount() != 0 {
		t.Fatalf("InternalKeyLeakCount = %d, want 0 (doc_token_backfill_01 must not leak)", prep.InternalKeyLeakCount())
	}

	// Ingress normalized authorized <at> tags into r2 / r3 placeholders; ZERO raw <at> remains in NormalizedDraft!
	norm := prep.NormalizedDraft()
	if strings.Contains(strings.ToLower(norm), "<at") {
		t.Fatalf("NormalizedDraft still contains raw <at> tag: %q", norm)
	}
	if !strings.Contains(norm, FormatSlotPlaceholder("r2")) || !strings.Contains(norm, FormatSlotPlaceholder("r3")) {
		t.Fatalf("NormalizedDraft missing lifted mention slots r2/r3: %q", norm)
	}
	if !strings.Contains(prep.BaselineBody(), "Backfill Plan Proposal (https://docs.example.com/proposals/backfill-plan)") ||
		!strings.Contains(prep.BaselineBody(), "@ReviewerA") ||
		!strings.Contains(prep.BaselineBody(), "@ReviewerB") {
		t.Fatalf("BaselineBody did not render entity + mention slots cleanly: %q", prep.BaselineBody())
	}
	if strings.Contains(prep.BaselineBody(), "doc_token_backfill_01") {
		t.Fatalf("BaselineBody leaked internal_key: %s", prep.BaselineBody())
	}

	// Composer output using r1/r2/r3 passes validation and RenderSlots across formats.
	val := ValidateComposedOutput(prep.SlotTable(), norm, tc.ValidComposed, RegisterEngineer, nil, FormatPlain)
	if !val.Valid() {
		t.Fatalf("valid Case D composed output failed: %+v", val.Diagnostics())
	}
	rendered, rVal := RenderSlots(prep.SlotTable(), FormatPlain, tc.ValidComposed)
	if !rVal.Valid() || !strings.Contains(rendered, "@ReviewerA") || !strings.Contains(rendered, "https://docs.example.com/proposals/backfill-plan") {
		t.Fatalf("RenderSlots(Case D) failed: valid=%v rendered=%q diags=%+v", rVal.Valid(), rendered, rVal.Diagnostics())
	}

	// Composer emitting ANY raw <at> tag — EVEN for authorized u_rev_a — MUST fail unconditionally!
	rawAtInComposed := `请 <at user_id="u_rev_a">ReviewerA</at> review ` + FormatSlotPlaceholder("r1")
	if res := ValidateSlotOutput(prep.SlotTable(), rawAtInComposed, FormatPlain); res.Valid() {
		t.Fatal("Composer output containing raw <at> tag MUST fail unconditionally")
	}

	// Anonymous TelemetrySummary carries ONLY validated hashes, counts, and closed codes — ZERO PII.
	summary := prep.TelemetrySummary(prep.DisplayedPayloadHash())
	if !summary.HashMatch() {
		t.Fatal("expected HashMatch() == true when sent hash equals displayed hash")
	}
	rawJSON, err := json.Marshal(summary)
	if err != nil {
		t.Fatalf("Marshal TelemetrySummary: %v", err)
	}
	combinedTelemetry := string(rawJSON) + " " + summary.FormatLogFields()
	for _, forbidden := range []string{
		"ReviewerA",
		"ReviewerB",
		"Backfill Plan Proposal",
		"docs.example.com",
		"doc_token_backfill_01",
		"chat_arch_review",
	} {
		if strings.Contains(combinedTelemetry, forbidden) {
			t.Fatalf("TelemetrySummary leaked sensitive content %q: %s", forbidden, combinedTelemetry)
		}
	}
	if len(summary.ShortDraftHash()) != 12 || len(summary.ShortDisplayedHash()) != 12 {
		t.Fatalf("short hashes must be 12 hex chars: draft=%q displayed=%q", summary.ShortDraftHash(), summary.ShortDisplayedHash())
	}
}

func TestAirlockDangerousURLAndInvisibleControls(t *testing.T) {
	pol := ResolvePolicy("message_send", nil, true)
	env := NewEnvelope(
		pol,
		"Please open javascript:alert(1) right now\u202e!",
		WithAsk("Verify dangerous URL rejection"),
		WithLinks([]string{"data:text/html,<script>x</script>", "file:///etc/passwd"}),
	)
	prep := PrepareEnvelope(env)
	if !prep.HasDiagnostic(DiagDangerousURLScheme) {
		t.Fatal("expected dangerous_url_scheme diagnostic")
	}
	if !prep.HasDiagnostic(DiagInvisibleControlChars) {
		t.Fatal("expected invisible_control_chars diagnostic")
	}
	if len(prep.SlotTable().AuthorizedURLs()) != 0 {
		t.Fatalf("dangerous URLs must never enter authorized URLs: %v", prep.SlotTable().AuthorizedURLs())
	}
}

func TestAirlockSlotSmugglingIngressNormalizationAndAntiLaundering(t *testing.T) {
	doc := loadAirlockFixtureFile(t)
	cjk := doc.CJKSamples
	pol := ResolvePolicy("message_send", nil, true)

	// 1. Cross-account EntityRef URL pasted into draft/links MUST NOT be laundered.
	acctBRef, err := entityref.NewHumanReference(
		"doc_b",
		entityref.KindDoc(),
		"DOC-B",
		entityref.WithDisplayName("Secret B"),
		entityref.WithDisplayURL("https://docs.example.com/acct-b/secret"),
		entityref.WithProvenance(entityref.SourceConnector(), "acct-b"),
	)
	if err != nil {
		t.Fatal(err)
	}
	launderDraft := "Leaking https://docs.example.com/acct-b/secret right now"
	env := NewEnvelope(
		pol,
		launderDraft,
		WithAsk("Test isolation"),
		WithPrivacyScope(PrivacyExternalShared),
		WithTarget(NewPayloadTarget(ChannelIM, "chat_ext", WithTargetAccountScope("acct-a"))),
		WithEnvelopeEntityRefs([]entityref.Ref{acctBRef}),
		WithLinks([]string{"https://docs.example.com/acct-b/secret"}),
	)
	prep := PrepareEnvelope(env)
	if len(prep.SlotTable().AuthorizedURLs()) != 0 || !prep.HasDiagnostic(DiagUnauthorizedEntityScope) {
		t.Fatalf("cross-account URL leaked or missing diagnostic: urls=%v diags=%+v", prep.SlotTable().AuthorizedURLs(), prep.Diagnostics())
	}
	if res := ValidateSlotOutput(prep.SlotTable(), launderDraft, FormatPlain); res.Valid() {
		t.Fatal("ValidateSlotOutput must fail when cross-account URL appears in output")
	}

	// 2. Ingress NormalizeNativeTags rejects nested, multi-ID, duplicate-ID, and unauthorized <at> tags.
	baseEnv := NewEnvelope(
		pol,
		"Hello",
		WithAsk("Check tags"),
		WithMentions([]MentionRef{
			NewMentionRef("u_1", "Alice Smith", "@Alice Smith"),
			NewMentionRef("u_2", "@Bob", "@Bob"),
		}),
	)
	baseTable := PrepareEnvelope(baseEnv).SlotTable()

	for _, badIngress := range []string{
		`Ping <at user_id="u_1">Alice<at user_id="all">Everyone</at>`,
		`Ping <at user_id="u_1" open_id="ou_evil">Alice</at>`,
		`Ping <at user_id="u_1" user_id="ou_evil">Alice</at>`,
		`Ping <at user_id="u_1" email="mallory@example.com">Alice</at>`,
		"Ping <at\tuser_id=\"ou_evil\">Mallory</at>",
		`Ping <at user_id="all">All</at>`,
	} {
		cleaned, diags := NormalizeNativeTags(badIngress, baseTable)
		if len(diags) == 0 {
			t.Errorf("NormalizeNativeTags(%q) produced zero diagnostics, want rejection", badIngress)
		}
		if strings.Contains(strings.ToLower(cleaned), "<at") {
			t.Errorf("NormalizeNativeTags(%q) left raw <at> in output: %q", badIngress, cleaned)
		}
	}

	// 3. Positive prose/code tests: C++/Rust generics, XML namespace tags, prose comparisons,
	// bare src= assignments, authorized multi-word mentions, and ordinary emails MUST pass.
	for _, allowed := range []string{
		"Hi @Alice Smith, please review with @Bob and alice@example.com",
		"Summary data: 50/53 items; about: the backfill plan; json={data:\"ok\"}",
		"Use Option<std::time::Duration> for timeout",
		"Return Result<http::StatusCode, io::Error>",
		"check a < b and note: c > d",
		"<ns:p>Hello</ns:p>",
		"Pass src=std::move(buf)",
	} {
		if res := ValidateSlotOutput(baseTable, allowed, FormatMarkdown); !res.Valid() {
			t.Errorf("authorized output %q unexpectedly failed: %+v", allowed, res.Diagnostics())
		}
	}

	// 4. Every smuggling vector MUST fail closed in Composer output.
	smugglingVectors := []struct {
		name   string
		format ContentFormat
		text   string
	}{
		{"cjk_ascii_mention", FormatMarkdown, cjk["cjk_adjacent_ascii_mention"]},
		{"cjk_cjk_mention", FormatMarkdown, cjk["cjk_adjacent_cjk_mention"]},
		{"fullwidth_mention", FormatMarkdown, cjk["cjk_fullwidth_mention"]},
		{"numbered_list_mention", FormatMarkdown, "1.@Mallory please check"},
		{"multiword_prefix_spoof", FormatMarkdown, "Hi @Alice Smithson please check"},
		{"raw_at_even_authorized", FormatPlain, `Ping <at user_id="u_1">Alice Smith</at>`},
		{"lark_at_evil_user", FormatPlain, `Ping <at user_id="ou_evil">Mallory</at>`},
		{"lark_at_all", FormatPlain, `Ping <at user_id="all">All</at>`},
		{"lark_at_nested_all", FormatPlain, `Ping <at user_id="u_1">Alice<at user_id="all">Everyone</at>`},
		{"lark_at_html_entity", FormatHTML, `Ping &lt;at user_id="ou_evil"&gt;Mallory&lt;/at&gt;`},
		{"html_entity_at_mention", FormatHTML, `Ping &#64;Mallory now`},
		{"unclosed_code_fence", FormatMarkdown, "Notes:\n```\n@Mallory please approve"},
		{"plain_format_backtick_mention", FormatPlain, "Check `@Mallory` right now"},
		{"html_entity_js_scheme", FormatHTML, `<a href="&#106;avascript:alert(1)">click</a>`},
		{"html_entity_http_url", FormatHTML, `Visit https&#58;//evil.example.com/phish`},
		{"tab_obfuscated_js", FormatMarkdown, "Open java\tscript:alert(1)"},
		{"zwsp_obfuscated_js", FormatMarkdown, "Open java\u200bscript:alert(1)"},
		{"blob_scheme", FormatMarkdown, "Open blob:https://evil.example.com/1"},
		{"about_blank", FormatMarkdown, "Open about:blank"},
		{"protocol_relative_md", FormatMarkdown, "See [docs](//evil.example.com/a)"},
		{"protocol_relative_md_ref", FormatMarkdown, "See [click][1]\n\n[1]: //evil.example.com/phish"},
		{"js_scheme_md_ref", FormatMarkdown, "See [click][1]\n\n[1]: <javascript:alert(1)>"},
		{"protocol_relative_html", FormatHTML, `<a href="//evil.example.com/a">docs</a>`},
		{"bare_www_autolink", FormatPlain, "Check www.evil.example.com/phish"},
		{"bare_www_digit_host", FormatPlain, "Check www.123.com/phish"},
		{"non_http_ftp_md", FormatMarkdown, "See [files](ftp://evil.example.com/a)"},
		{"non_http_lark_md", FormatMarkdown, "See [chat](lark://open/evil)"},
		{"non_http_mailto_html", FormatHTML, `<a href="mailto:evil@example.com">mail</a>`},
	}
	for _, tc := range smugglingVectors {
		res := ValidateSlotOutput(baseTable, tc.text, tc.format)
		if res.Valid() {
			t.Errorf("smuggling vector %s (%q) unexpectedly PASSED ValidateSlotOutput", tc.name, tc.text)
		}
	}

	// 5. Authorized EntityRefs with query '&' (&region=, &copy=, &times=, &not=, &para=) and parens
	// MUST pass RenderSlots AND post-render ValidateSlotOutput across all formats without entity mangling.
	refQuery, err := entityref.NewHumanReference(
		"doc_q",
		entityref.KindDoc(),
		"DOC-1",
		entityref.WithDisplayName("Query & Parens"),
		entityref.WithDisplayURL("https://docs.example.com/Go_(programming_language)?id=1&region=us&copy=1&times=3&not=0&para=2"),
		entityref.WithProvenance(entityref.SourceConnector(), "acct-a"),
	)
	if err != nil {
		t.Fatal(err)
	}
	refEnv := NewEnvelope(
		pol,
		"See "+FormatSlotPlaceholder("r1"),
		WithAsk("Check URL query params"),
		WithTarget(NewPayloadTarget(ChannelIM, "c1", WithTargetAccountScope("acct-a"))),
		WithEnvelopeEntityRefs([]entityref.Ref{refQuery}),
	)
	refTable := PrepareEnvelope(refEnv).SlotTable()
	for _, fm := range []ContentFormat{FormatHTML, FormatXMLFragment, FormatMarkdown, FormatPlain} {
		out, val := RenderSlots(refTable, fm, "See "+FormatSlotPlaceholder("r1"))
		if !val.Valid() {
			t.Errorf("RenderSlots(%s) failed: rendered=%q diags=%+v", fm, out, val.Diagnostics())
		}
		if postVal := ValidateSlotOutput(refTable, out, fm); !postVal.Valid() {
			t.Errorf("post-render ValidateSlotOutput(%s) mangled query URL: rendered=%q diags=%+v urls=%v", fm, out, postVal.Diagnostics(), postVal.UnauthorizedURLs())
		}
	}

	// 6. Positional rN numbering: rejected refs[0] MUST NOT shift refs[1] into r1;
	// BiDi chars in DisplayName expanded into baselineBody MUST emit DiagInvisibleControlChars.
	bidiRef, err := entityref.NewHumanReference(
		"doc_bidi",
		entityref.KindDoc(),
		"DOC-2",
		entityref.WithDisplayName("Safe\u202eName"),
		entityref.WithDisplayURL("https://docs.example.com/safe"),
		entityref.WithProvenance(entityref.SourceConnector(), "acct-a"),
	)
	if err != nil {
		t.Fatal(err)
	}
	posEnv := NewEnvelope(
		pol,
		"Ref1 "+FormatSlotPlaceholder("r1")+" and Ref2 "+FormatSlotPlaceholder("r2"),
		WithAsk("Check positional slots"),
		WithTarget(NewPayloadTarget(ChannelIM, "c1", WithTargetAccountScope("acct-a"))),
		WithEnvelopeEntityRefs([]entityref.Ref{acctBRef, bidiRef}),
	)
	posPrep := PrepareEnvelope(posEnv)
	if _, ok := posPrep.SlotTable().Lookup("r1"); ok {
		t.Fatal("rejected refs[0] must NOT shift refs[1] into r1")
	}
	if _, ok := posPrep.SlotTable().Lookup("r2"); !ok {
		t.Fatal("authorized refs[1] must keep positional ID r2")
	}
	if !strings.Contains(posPrep.BaselineBody(), FormatSlotPlaceholder("r1")) {
		t.Fatalf("unexpanded r1 should stay unexpanded: %q", posPrep.BaselineBody())
	}
	if !posPrep.HasDiagnostic(DiagUnauthorizedSlot) || !posPrep.HasDiagnostic(DiagInvisibleControlChars) {
		t.Fatalf("expected unauthorized_slot + invisible_control_chars: %+v", posPrep.Diagnostics())
	}

	// 7. Bare-ref detection: no CJK "!100%" false positive; detects spaceless MR88, Subject, Changes;
	// unrelated KindDoc "doc/88" must NOT suppress unresolved "MR 88".
	if got := PrepareEnvelope(NewEnvelope(pol, cjk["cjk_exclamation_percent"], WithAsk("Status"))).UnresolvedEntityCount(); got != 0 {
		t.Fatalf("CJK exclamation !100%% falsely counted as unresolved ref: %d", got)
	}
	if got := PrepareEnvelope(NewEnvelope(pol, cjk["cjk_spaceless_mr"], WithAsk("Merge"))).UnresolvedEntityCount(); got != 1 {
		t.Fatalf("spaceless MR88 UnresolvedEntityCount = %d, want 1", got)
	}
	doc88, err := entityref.NewHumanReference("doc_88", entityref.KindDoc(), "doc/88", entityref.WithDisplayName("Doc 88"), entityref.WithDisplayURL("https://docs.example.com/88"))
	if err != nil {
		t.Fatal(err)
	}
	subjChangePrep := PrepareEnvelope(NewEnvelope(
		pol,
		"Follow up on MR 88",
		WithAsk("Check linked items"),
		WithTarget(NewPayloadTarget(ChannelEmail, "a@example.com", WithTargetSubject("Review PR 99"))),
		WithChanges([]string{"Link !101"}),
		WithEnvelopeEntityRefs([]entityref.Ref{doc88}),
	))
	if subjChangePrep.UnresolvedEntityCount() != 3 {
		t.Fatalf("expected 3 unresolved bare refs (MR 88 + PR 99 + !101), got %d", subjChangePrep.UnresolvedEntityCount())
	}

	// 8. TelemetrySummary must drop non-hex sentPayloadHash so prose/errors can never leak.
	badSummary := posPrep.TelemetrySummary("secret error: user=Alice token=xyz")
	if badSummary.SentHash() != "" || badSummary.ShortSentHash() != "" || badSummary.HashMatch() {
		t.Fatalf("non-hex sentPayloadHash leaked into TelemetrySummary: %+v", badSummary)
	}

	// 9. Balanced bracket depth cap (depth > 4) terminates cleanly without hanging.
	deep := "A<B<C<D<E<F>>>>>"
	_ = ExtractASCIIRuns(deep)

	// 10. Quoted '>' inside <at> attributes, backticked <at> in Composer Markdown output, and
	// malformed/unclosed slot delimiters all fail closed.
	aliceSlotPrep := PrepareEnvelope(NewEnvelope(
		pol,
		"Ping",
		WithAsk("Review"),
		WithMentions([]MentionRef{NewMentionRef("u_1", "Alice", "@Alice")}),
	))
	quotedGTNorm, quotedGTDiags := NormalizeNativeTags(`<at user_id="u_1" title="a>b" open_id="ou_evil">Alice</at>`, aliceSlotPrep.SlotTable())
	if strings.Contains(quotedGTNorm, "<at") || strings.Contains(quotedGTNorm, SlotOpenDelim) || len(quotedGTDiags) == 0 {
		t.Fatalf("quoted '>' hiding conflicting open_id must fail closed: norm=%q diags=%+v", quotedGTNorm, quotedGTDiags)
	}
	if res := ValidateSlotOutput(aliceSlotPrep.SlotTable(), "Code `<at user_id=\"all\">Everyone</at>`", FormatMarkdown); res.Valid() {
		t.Fatal("backticked raw <at> in Composer Markdown output must still fail closed")
	}
	for _, badSlotText := range []string{
		"Legacy " + FormatSlotPlaceholder("sym_1"),
		"Zero " + FormatSlotPlaceholder("r0"),
		"Unclosed " + SlotOpenDelim + "r1",
		"See " + SlotOpenDelim + " r1 " + SlotCloseDelim,
		"See r1" + SlotCloseDelim,
	} {
		_, res := RenderSlots(aliceSlotPrep.SlotTable(), FormatPlain, badSlotText)
		if res.Valid() || len(res.UnauthorizedSlots()) == 0 {
			t.Fatalf("malformed slot placeholder %q must fail closed: %+v", badSlotText, res)
		}
	}

	// 11. UTF-8 case-folding length shifts (Turkish U+0130, Kelvin U+212A) MUST NOT panic or
	// bypass <at> tag detection in NormalizeNativeTags or ValidateSlotOutput.
	for _, unicodeCaseVec := range []string{
		"\u0130<at user_id=\"all\">All</at>",
		"\u0130\u0130\u0130\u0130\u0130<at>",
		"\u0130\u0130\u0130\u0130\u0130\u0130\u0130\u0130\u0130\u0130<at>",
		"\u212a\u212a\u212a\u212a<at>",
	} {
		normOut, normDiags := NormalizeNativeTags(unicodeCaseVec, aliceSlotPrep.SlotTable())
		if strings.Contains(asciiLower(normOut), "<at") || len(normDiags) == 0 {
			t.Fatalf("NormalizeNativeTags failed on %q: norm=%q diags=%+v", unicodeCaseVec, normOut, normDiags)
		}
		if res := ValidateSlotOutput(aliceSlotPrep.SlotTable(), unicodeCaseVec, FormatPlain); res.Valid() {
			t.Fatalf("ValidateSlotOutput must reject %q", unicodeCaseVec)
		}
	}

	// 12. Adjacent unclosed `<x ` tag MUST NOT skip following `<a href=...>` tag; semicolonless &
	// long-leading-zero numeric HTML entities MUST be decoded while preserving bare `&region=` params.
	for _, smugglingVec := range []string{
		`<x <a href="//evil.com/phish">click</a>`,
		`<x <a href="javascript :alert(1)">click</a>`,
		`<a href="&#106&#97vascript:alert(1)">click</a>`,
		`&#60at user_id="all">All&#60/at>`,
		`&#64Mallory`,
		`<a href="&#000000000000000000000000000000000106;avascript:alert(1)">click</a>`,
	} {
		if res := ValidateSlotOutput(aliceSlotPrep.SlotTable(), smugglingVec, FormatHTML); res.Valid() {
			t.Fatalf("ValidateSlotOutput must reject smuggling vector %q", smugglingVec)
		}
	}
	queryURL := "https://docs.example.com/api?id=1&region=us&copy=1&times=3"
	queryPrep := PrepareEnvelope(NewEnvelope(pol, "Link", WithAsk("Check"), WithLinks([]string{queryURL})))
	if _, res := RenderSlots(queryPrep.SlotTable(), FormatHTML, "Check "+queryURL); !res.Valid() {
		t.Fatalf("bare query params (&region=, &copy=, &times=) must still pass: %+v", res.Diagnostics())
	}

	// 13. ExtractASCIIRuns captures full emails (alice@example.com) and trailing percentages (100%),
	// while NOT collapsing multi-word comparisons ("Check x<10 and y>5") into fake generics.
	emailDraft := "Send alert to alice@example.com when hit rate reaches 100%"
	emailRuns := ExtractASCIIRuns(emailDraft)
	if !slices.Contains(emailRuns, "alice@example.com") || !slices.Contains(emailRuns, "100%") {
		t.Fatalf("ExtractASCIIRuns(%q) = %v, want alice@example.com and 100%%", emailDraft, emailRuns)
	}
	if res := ValidateComposedOutput(SlotTable{}, emailDraft, "Send alert to alice@other.example.net when hit rate reaches 100%", RegisterEngineer, nil, FormatPlain); res.Valid() {
		t.Fatal("mutating email domain alice@example.com -> alice@other.example.net must fail closed")
	}
	if res := ValidateComposedOutput(SlotTable{}, emailDraft, "Send alert to alice@example.com when hit rate reaches 100", RegisterEngineer, nil, FormatPlain); res.Valid() {
		t.Fatal("dropping % from 100% must fail closed")
	}
	cmpRuns := ExtractASCIIRuns("Check x<10 and y>5")
	if slices.Contains(cmpRuns, "x<10 and y>") {
		t.Fatalf("multi-word comparison collapsed into fake generic: %v", cmpRuns)
	}
}

func TestListOrdinalMarkerRejectsNumericBypassesAndAllowsStructuredLists(t *testing.T) {
	baseline := "已整理方案，请评审是否保留旧接口。"

	// All 5 single-digit factual bypass classes MUST be rejected by ValidateComposedOutput.
	bypasses := []struct {
		name string
		out  string
	}{
		{"ascii_parenthetical", "已整理方案 (max: 3) 请评审是否保留旧接口。"},
		{"cjk_parenthetical", "已整理方案（默认：3）请评审是否保留旧接口。"},
		{"sentence_end_newline", "Retries: 3.\nShip tomorrow."},
		{"isolated_inline_dot", "Retries: 3. Next step is review."},
		{"isolated_inline_one_dot", "Retries: 1. Next step is review."},
		{"cjk_digit_enumeration", "确认档位：3、5、8 天，请评审。"},
		{"cjk_consecutive_digit_enumeration", "确认档位：1、2、3 天，请评审。"},
		{"quoted_sentence_end", "Total: 5.” Next step is review."},
		{"glued_cjk_dot_confirm", "结果：2.已确认，请评审。"},
		{"glued_cjk_dot_budget", "预算：3.万元，请评审。"},
		{"paired_non_one_inline", "Timeout: 5. Retry: 6. Done."},
	}
	for _, tc := range bypasses {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			if res := ValidateComposedOutput(SlotTable{}, baseline, tc.out, RegisterEngineer, nil, FormatPlain); res.Valid() {
				t.Fatalf("ValidateComposedOutput(%q) unexpectedly passed (runs=%v)", tc.out, ExtractASCIIRuns(tc.out))
			}
		})
	}

	// Genuine structured lists (line-start 1. and paired sequential 1)/2), 1./2., 1、/2、) MUST pass.
	allowed := []struct {
		name string
		out  string
	}{
		{"inline_paired_paren", "已整理方案，请确认：1) 是否保留旧接口？ 2) 是否按当前窗口上线？"},
		{"multiline_paired_dot", "已整理方案，请确认：\n1. 是否保留旧接口？\n2. 是否按当前窗口上线？"},
		{"multiline_single_item_one", "已整理方案，请确认：\n1. 是否保留旧接口？"},
		{"inline_paired_cjk_dunhao", "已整理方案，请确认：1、是否保留旧接口？ 2、是否按当前窗口上线？"},
	}
	for _, tc := range allowed {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			if res := ValidateComposedOutput(SlotTable{}, baseline, tc.out, RegisterEngineer, nil, FormatPlain); !res.Valid() {
				t.Fatalf("ValidateComposedOutput(%q) failed unexpectedly: %+v", tc.out, res.Diagnostics())
			}
		})
	}
}
