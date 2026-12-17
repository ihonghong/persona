package outboundcompose

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/visiblewrite"
)

func TestCheckEligibilityPR3HardenedPredicates(t *testing.T) {
	cases := []struct {
		name       string
		env        visiblewrite.Envelope
		verbatim   bool
		userEdited bool
		want       bool
		wantReason string
	}{
		{
			name:       "fenced backtick block mixed with prose skipped",
			env:        newTestEnvelope("Here is the reproduction:\n```go\nfunc f() {}\n```\nPlease check."),
			want:       false,
			wantReason: "raw_code_block",
		},
		{
			name:       "fenced tilde block mixed with prose skipped",
			env:        newTestEnvelope("Config snippet:\n~~~yaml\nmode: enforce\n~~~"),
			want:       false,
			wantReason: "raw_code_block",
		},
		{
			name: "inline backticks stay eligible",
			env:  newTestEnvelope("这里 `Option<u64>` 需要改为 `Option<i64>`，请确认是否对齐。"),
			want: true,
		},
		{
			name:       "structured ack two Chinese clauses skipped",
			env:        newTestEnvelope("收到，谢谢"),
			want:       false,
			wantReason: "trivial_ack",
		},
		{
			name:       "structured ack ok and no problem skipped",
			env:        newTestEnvelope("好的，没问题！"),
			want:       false,
			wantReason: "trivial_ack",
		},
		{
			name:       "structured ack English two clauses skipped",
			env:        newTestEnvelope("OK, thanks!"),
			want:       false,
			wantReason: "trivial_ack",
		},
		{
			name:       "structured ack with leading @mention skipped",
			env:        newTestEnvelope("@Alice 收到"),
			want:       false,
			wantReason: "trivial_ack",
		},
		{
			name:       "structured ack with slot placeholder and emoji skipped",
			env:        newTestEnvelope("⟦r1⟧ 收到，谢谢 👍"),
			want:       false,
			wantReason: "trivial_ack",
		},
		{
			name:       "structured ack plus one skipped",
			env:        newTestEnvelope("+1"),
			want:       false,
			wantReason: "trivial_ack",
		},
		{
			name: "short ack with Chinese commitment word stays eligible",
			env:  newTestEnvelope("收到，稍后我来查一下"),
			want: true,
		},
		{
			name: "short ack with tomorrow stays eligible",
			env:  newTestEnvelope("OK, will check tomorrow"),
			want: true,
		},
		{
			name: "short ack with technical symbol stays eligible",
			env:  newTestEnvelope("好的 `Option<u64>`"),
			want: true,
		},
		{
			name:       "verbatim signal in ask (English verbatim) skipped",
			env:        newTestEnvelope("SyncWorker 已修复重试边界，请确认。", visiblewrite.WithAsk("Send verbatim without changes")),
			want:       false,
			wantReason: "verbatim_requested",
		},
		{
			name:       "verbatim signal in ask (as-is) skipped",
			env:        newTestEnvelope("SyncWorker 已修复重试边界，请确认。", visiblewrite.WithAsk("Please send as-is")),
			want:       false,
			wantReason: "verbatim_requested",
		},
		{
			name:       "verbatim signal in ask (Chinese 原样) skipped",
			env:        newTestEnvelope("SyncWorker 已修复重试边界，请确认。", visiblewrite.WithAsk("请原样转发")),
			want:       false,
			wantReason: "verbatim_requested",
		},
		{
			name:       "verbatim signal in ask (Chinese 原文发送) skipped",
			env:        newTestEnvelope("SyncWorker 已修复重试边界，请确认。", visiblewrite.WithAsk("原文发送即可")),
			want:       false,
			wantReason: "verbatim_requested",
		},
		{
			name:       "verbatim signal in ask (Chinese 不要改写) skipped",
			env:        newTestEnvelope("SyncWorker 已修复重试边界，请确认。", visiblewrite.WithAsk("不要改写这条公告")),
			want:       false,
			wantReason: "verbatim_requested",
		},
		{
			name:       "user-edited revision skipped (I2)",
			env:        newTestEnvelope("SyncWorker 已修复重试边界，请确认。"),
			userEdited: true,
			want:       false,
			wantReason: "user_edited",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := CheckEligibility(tc.env, tc.verbatim, tc.userEdited)
			if got != tc.want || (tc.wantReason != "" && reason != tc.wantReason) {
				t.Fatalf("CheckEligibility() = (%v, %q), want (%v, %q)", got, reason, tc.want, tc.wantReason)
			}
		})
	}
}

func TestResolveEffectivePurposeAndGroupReviewRequired(t *testing.T) {
	pack5 := BuildContextPack("draft", visiblewrite.PrivacyExternalShared, "acct-1", nil, nil, nil, WithIsGroup(true), WithRecipientCount(5))
	pack4 := BuildContextPack("draft", visiblewrite.PrivacyExternalShared, "acct-1", nil, nil, nil, WithIsGroup(true), WithRecipientCount(4))
	pack0 := BuildContextPack("draft", visiblewrite.PrivacyExternalShared, "acct-1", nil, nil, nil, WithIsGroup(true), WithRecipientCount(0))
	packDM := BuildContextPack("draft", visiblewrite.PrivacyExternalShared, "acct-1", nil, nil, nil, WithIsGroup(false), WithRecipientCount(2))

	// Explicit PurposeReview MUST NEVER be upgraded to PurposeSignoff even if draft mentions 拍板/审批.
	explicitReviewEnv := newTestEnvelope(
		"请大家审批并拍板这个方案。",
		visiblewrite.WithIntent(visiblewrite.NewCommunicationIntent(visiblewrite.PurposeReview)),
	)
	if got := ResolveEffectivePurpose(explicitReviewEnv); got != visiblewrite.PurposeReview {
		t.Fatalf("explicit PurposeReview was upgraded to %q", got)
	}
	if !GroupReviewRequired(explicitReviewEnv, pack5) {
		t.Fatal("expected GroupReviewRequired=true for 5-member group review")
	}
	if GroupReviewRequired(explicitReviewEnv, pack4) {
		t.Fatal("expected GroupReviewRequired=false for 4-member group (< 5)")
	}
	if GroupReviewRequired(explicitReviewEnv, pack0) {
		t.Fatal("expected GroupReviewRequired=false for unknown recipient count (0)")
	}
	if GroupReviewRequired(explicitReviewEnv, packDM) {
		t.Fatal("expected GroupReviewRequired=false for DM")
	}

	// Explicit PurposeInform stays inform even if draft contains review words.
	explicitInformEnv := newTestEnvelope(
		"同步一下今天评审纪要。",
		visiblewrite.WithIntent(visiblewrite.NewCommunicationIntent(visiblewrite.PurposeInform)),
	)
	if got := ResolveEffectivePurpose(explicitInformEnv); got != visiblewrite.PurposeInform {
		t.Fatalf("explicit PurposeInform got %q", got)
	}
	if GroupReviewRequired(explicitInformEnv, pack5) {
		t.Fatal("explicit inform must not trigger GroupReviewRequired")
	}

	// Un-tagged detection: active review & signoff asks vs pure past-tense status reports.
	purposeCases := []struct {
		name string
		env  visiblewrite.Envelope
		want visiblewrite.IntentPurpose
	}{
		{
			name: "Chinese review ask (看下方案)",
			env:  newTestEnvelope("方案写好了，发群里大家看下方案，有问题随时提。"),
			want: visiblewrite.PurposeReview,
		},
		{
			name: "Chinese review ask (帮忙 review)",
			env:  newTestEnvelope("请各位帮忙 review 下 PR 88 的回填逻辑。"),
			want: visiblewrite.PurposeReview,
		},
		{
			name: "Chinese signoff ask (审批/拍板)",
			env:  newTestEnvelope("发布窗口定了两种方案，请各位今天 18:00 前审批拍板。"),
			want: visiblewrite.PurposeSignoff,
		},
		{
			name: "English review ask",
			env:  newTestEnvelope("Please review the backfill plan and confirm the chunk size."),
			want: visiblewrite.PurposeReview,
		},
		{
			name: "English sign-off ask",
			env:  newTestEnvelope("Need sign-off on the release checklist before Friday."),
			want: visiblewrite.PurposeSignoff,
		},
		{
			name: "past-tense Chinese status report excluded",
			env:  newTestEnvelope("方案已评审通过，今天开始排期开发。"),
			want: visiblewrite.IntentPurpose{},
		},
		{
			name: "past-tense English status report excluded",
			env:  newTestEnvelope("The PR was reviewed and approved yesterday; merging now."),
			want: visiblewrite.IntentPurpose{},
		},
		{
			name: "URL path containing review does not falsely trigger",
			env:  newTestEnvelope("已同步进展，详情见 https://git.example.com/org/repo/review/42"),
			want: visiblewrite.IntentPurpose{},
		},
	}
	for _, tc := range purposeCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResolveEffectivePurpose(tc.env); got != tc.want {
				t.Fatalf("ResolveEffectivePurpose() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestComposerGroupReviewContractLengthBudgetAndFallbackNonBlocking(t *testing.T) {
	// Case D: short abrupt group review draft in a 6-member group.
	// Without the +80 rune allowance, expanding a 19-rune draft to ~85 runes would trigger
	// length-budget fallback (> 29 runes). With GroupReviewRequired, it MUST pass!
	shortDraft := "方案写好了，大家看下方案，有问题随时提。"
	env := newTestEnvelope(
		shortDraft,
		visiblewrite.WithActionID("act-case-d-review"),
		visiblewrite.WithRevision(1),
		visiblewrite.WithAsk("确认回填分片窗口与重试上限"),
		visiblewrite.WithIntent(visiblewrite.NewCommunicationIntent(visiblewrite.PurposeReview)),
	)
	pack := BuildContextPack(
		shortDraft,
		visiblewrite.PrivacyInternalWorkspace,
		"acct-work",
		[]ContextSnippet{
			NewContextSnippet(SourceTodoNotes, "下周预发回填前需确认：24h分片还是12h分片；重试上限3次；周五18:00前确认", visiblewrite.PrivacyInternalWorkspace, "acct-work", visiblewrite.ProvenanceAgent),
		},
		[]string{"上周已经对齐过回填方案范围"},
		nil,
		WithIsGroup(true),
		WithRecipientCount(6),
	)
	if pack.ColdStart() {
		t.Fatal("expected cold_start=false so this test specifically verifies Group Review Contract +80 rune budget")
	}

	var capturedReq CompletionRequest
	sink := &recordingSink{}
	composedText := "为了下周预发回填顺利启动，目前已完成方案初稿。请大家在周五 18:00 前帮忙确认：1) 回填窗口按 24h 还是 12h 分片？2) 重试上限是否设为 3 次？"
	comp := NewComposer(stubCompleter{
		fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
			capturedReq = req
			return NewCompletionResponse(composedText, "compose-v1", 60, 50), nil
		},
	}, WithTelemetrySink(sink))

	res := comp.Compose(context.Background(), env, pack, WithComposeMode(ModeEnforce))
	if !res.Composed() || res.UsedBaseline() {
		t.Fatalf("Case D group review rewrite unexpectedly fell back: outcome=%s reason=%s guards=%v",
			res.Outcome().Kind(), res.Outcome().FallbackReason(), res.Outcome().GuardCodes())
	}
	if !strings.Contains(capturedReq.System(), "Group review contract (purpose: review):") {
		t.Fatalf("system prompt missing Group Review Contract instructions:\n%s", capturedReq.System())
	}
	if !strings.Contains(capturedReq.User(), "GROUP_REVIEW_CONTRACT: required (purpose=review, members=6)") {
		t.Fatalf("user prompt missing GROUP_REVIEW_CONTRACT header:\n%s", capturedReq.User())
	}
	gr := res.GroupReview()
	if !gr.Required() || gr.EffectivePurpose() != visiblewrite.PurposeReview || !gr.HasDecisionAsk() || gr.MissingDecisionAsk() || !gr.HasBackground() || !gr.HasScope() || !gr.HasReplyTime() {
		t.Fatalf("unexpected GroupReviewReport on structured rewrite: %+v", gr)
	}
	if !res.Outcome().GroupReviewApplied() || res.Outcome().GroupReviewMissingDecision() {
		t.Fatalf("unexpected telemetry group review flags: applied=%v missing=%v",
			res.Outcome().GroupReviewApplied(), res.Outcome().GroupReviewMissingDecision())
	}

	// Non-blocking check on composed output missing a decision ask: MUST still publish composed text
	// (NEVER trigger fallback) and flag MissingDecisionAsk=true on report and telemetry!
	vagueComp := NewComposer(stubCompleter{
		fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
			return NewCompletionResponse("方案初稿已整理完成，发群里同步给大家看下。", "compose-v1", 40, 20), nil
		},
	})
	vagueRes := vagueComp.Compose(context.Background(), env, pack, WithComposeMode(ModeEnforce))
	if !vagueRes.Composed() || vagueRes.UsedBaseline() {
		t.Fatalf("missing decision ask MUST be non-blocking (no fallback): outcome=%s", vagueRes.Outcome().Kind())
	}
	if !vagueRes.GroupReview().Required() || !vagueRes.GroupReview().MissingDecisionAsk() {
		t.Fatalf("expected MissingDecisionAsk=true on vague composed output, got %+v", vagueRes.GroupReview())
	}
	if !vagueRes.Outcome().GroupReviewApplied() || !vagueRes.Outcome().GroupReviewMissingDecision() {
		t.Fatalf("expected telemetry group_review_applied=true and group_review_missing_decision=true")
	}

	// Baseline fallback (e.g. provider error) MUST ALSO run EvaluateGroupReview and flag MissingDecisionAsk!
	var failCalls atomic.Int32
	failComp := NewComposer(stubCompleter{
		fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
			failCalls.Add(1)
			return CompletionResponse{}, errors.New("provider error")
		},
	})
	fbRes := failComp.Compose(context.Background(), env, pack, WithComposeMode(ModeEnforce))
	if fbRes.Composed() || !fbRes.UsedBaseline() {
		t.Fatalf("expected baseline fallback, got composed=%v", fbRes.Composed())
	}
	if !fbRes.GroupReview().Required() || !fbRes.GroupReview().MissingDecisionAsk() {
		t.Fatalf("baseline fallback must still evaluate GroupReviewReport and flag MissingDecisionAsk=true, got %+v", fbRes.GroupReview())
	}
	rawJSON, err := json.Marshal(fbRes.Outcome())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawJSON), `"group_review_applied":true`) || !strings.Contains(string(rawJSON), `"group_review_missing_decision":true`) {
		t.Fatalf("telemetry JSON missing group review booleans: %s", string(rawJSON))
	}

	// Dedup I3: second identical call hits dedup cache without invoking completer again and preserves GroupReviewReport.
	dupRes := failComp.Compose(context.Background(), env, pack, WithComposeMode(ModeEnforce))
	if failCalls.Load() != 1 || dupRes.Outcome().Kind() != OutcomeDeduplicated || !dupRes.GroupReview().MissingDecisionAsk() {
		t.Fatalf("dedup failed: calls=%d outcome=%s gr=%+v", failCalls.Load(), dupRes.Outcome().Kind(), dupRes.GroupReview())
	}
}

func TestStructuredAckUnicodeCaseFoldAndGluedMentionSafety(t *testing.T) {
	pol := visiblewrite.ResolvePolicy("message_send", nil, true)

	// Unicode case-folding characters (Ⱥ expands 2->3 bytes, İ shrinks 2->1 byte under strings.ToLower)
	// MUST NEVER panic in trimLeadingAtTag / trimTrailingAtTag!
	for _, draft := range []string{
		`<at id="1">Ⱥ</at>`,
		`<at id="1">İ</at>收到`,
		`Ⱥ<at id="1">x</at>`,
		`收到 <at id="1">Ⱥ</at>`,
		`<at id="1">nested<at id="2">x</at></at>收到`,
	} {
		env := visiblewrite.NewEnvelope(pol, draft)
		_, _ = CheckEligibility(env, false, false)
	}

	// Glued prose after @Alice / @王明 MUST stay eligible (NEVER falsely swallowed as trivial_ack).
	mustStayEligible := []string{
		"收到，@Alice请帮忙把预发回滚一下。",
		"@Alice今天先别发版，好的",
		"@王明 请帮我看下这个回填方案",
		"@王明今天先别发版，好的",
		"收到 @Alice请帮忙确认",
	}
	for _, draft := range mustStayEligible {
		env := visiblewrite.NewEnvelope(pol, draft)
		if eligible, reason := CheckEligibility(env, false, false); !eligible {
			t.Errorf("CheckEligibility(%q) = (false, %s), want eligible=true", draft, reason)
		}
	}

	// Valid bounded @Alice / @王明 + short ack still skips cleanly.
	for _, draft := range []string{
		"@Alice 收到",
		"@Alice，收到，谢谢",
		"@王明 收到",
		"收到 @王明",
		`<at id="1">İ</at> 收到`,
	} {
		env := visiblewrite.NewEnvelope(pol, draft)
		if eligible, reason := CheckEligibility(env, false, false); eligible || reason != "trivial_ack" {
			t.Errorf("CheckEligibility(%q) = (%v, %s), want (false, trivial_ack)", draft, eligible, reason)
		}
	}
}

func TestVerbatimSignalRequiresSendOrRewriteContext(t *testing.T) {
	pol := visiblewrite.ResolvePolicy("message_send", nil, true)
	for _, ask := range []string{
		"keep retry cap as is",
		"check what was logged verbatim in stderr",
		"leave the timeout as-is and report back",
		"确认是否原样保留旧接口返回值",
	} {
		env := visiblewrite.NewEnvelope(pol, "当前重试上限先维持现状，稍后发压测结果。", visiblewrite.WithAsk(ask))
		if eligible, reason := CheckEligibility(env, false, false); !eligible {
			t.Errorf("normal engineering ask %q falsely skipped as %s", ask, reason)
		}
	}
	for _, ask := range []string{
		"please send verbatim",
		"forward this as-is to the group",
		"keep the draft as is",
		"原样发送给群里",
		"不要改写，按原文发",
	} {
		env := visiblewrite.NewEnvelope(pol, "当前重试上限先维持现状，稍后发压测结果。", visiblewrite.WithAsk(ask))
		if eligible, reason := CheckEligibility(env, false, false); eligible || reason != "verbatim_requested" {
			t.Errorf("verbatim ask %q = (%v, %s), want (false, verbatim_requested)", ask, eligible, reason)
		}
	}
}

func TestResolveEffectivePurposeExcludesGroupPastTenseFYIsAndTightensDecisionAsk(t *testing.T) {
	pol := visiblewrite.ResolvePolicy("message_send", nil, true)
	group6 := BuildContextPack("draft", visiblewrite.PrivacyExternalShared, "acct-1", nil, nil, nil, WithIsGroup(true), WithRecipientCount(6))

	// 6 realistic 5+-person group FYI announcements MUST stay quiet (never trigger Group Review Contract).
	fyiDrafts := []string{
		"各位，昨天的架构方案已评审通过，今天开始研发，请知悉。",
		"大家，发布方案审批通过了，无需再审批，谢谢。",
		"已通过审批，请查收会议纪要。",
		"We finished the review yesterday, please note the rollout starts Monday.",
		"FYI everyone, the spec was approved — no need to review again.",
		"昨天已经评审完了，今天同步一下结论，不需要再拍板。",
		"Please note: the design review finished yesterday and we merged.",
	}
	for _, draft := range fyiDrafts {
		env := visiblewrite.NewEnvelope(pol, draft)
		if p := ResolveEffectivePurpose(env); p.Valid() {
			t.Errorf("FYI %q falsely resolved purpose=%q", draft, p)
		}
		if GroupReviewRequired(env, group6) {
			t.Errorf("FYI %q falsely triggered GroupReviewRequired", draft)
		}
	}

	// Vague non-decision filler MUST be flagged MissingDecisionAsk=true; concrete imperatives MUST pass.
	reviewEnv := visiblewrite.NewEnvelope(pol, "方案写完了请看下", visiblewrite.WithIntent(visiblewrite.NewCommunicationIntent(visiblewrite.PurposeReview)))
	vagueCases := []string{
		"Scheme is ready, let me know if you have any comments or questions.",
		"方案已发群里，有问题或者建议随时沟通。",
		"方案已更新，大家确认下方案。",
		"经内部对齐我们决定先延后一周，同步大家。",
	}
	for _, txt := range vagueCases {
		rep := EvaluateGroupReview(txt, reviewEnv, group6)
		if !rep.MissingDecisionAsk() {
			t.Errorf("vague text %q should have MissingDecisionAsk=true, got %+v", txt, rep)
		}
	}
	concreteCases := []string{
		"Please confirm the rollback threshold before Friday 18:00.",
		"Please sign off on the 24h backfill window.",
		"请确认回滚阈值与灰度窗口，周五 18:00 前反馈。",
	}
	for _, txt := range concreteCases {
		rep := EvaluateGroupReview(txt, reviewEnv, group6)
		if rep.MissingDecisionAsk() {
			t.Errorf("concrete decision text %q should have MissingDecisionAsk=false, got %+v", txt, rep)
		}
	}
}
