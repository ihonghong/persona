package outboundcompose

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/visiblewrite"
)

type stubDocBriefCompleter struct {
	fn    func(ctx context.Context, req CompletionRequest) (CompletionResponse, error)
	calls atomic.Int32
	last  CompletionRequest
	mu    sync.Mutex
}

func (s *stubDocBriefCompleter) Complete(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
	s.calls.Add(1)
	s.mu.Lock()
	s.last = req
	s.mu.Unlock()
	if s.fn != nil {
		return s.fn(ctx, req)
	}
	return NewCompletionResponse("", "stub-model", 10, 10), nil
}

type captureDocBriefSink struct {
	mu       sync.Mutex
	outcomes []DocBriefOutcome
}

func (s *captureDocBriefSink) RecordDocBriefOutcome(o DocBriefOutcome) {
	s.mu.Lock()
	s.outcomes = append(s.outcomes, o)
	s.mu.Unlock()
}

func makeProposalDocEnvelope(purpose visiblewrite.IntentPurpose, rawBody string, opts ...visiblewrite.EnvelopeOption) visiblewrite.Envelope {
	pol := visiblewrite.NewToolPolicy("doc_write", visiblewrite.AudienceHumanExternal, visiblewrite.WithFormat(visiblewrite.FormatMarkdown))
	baseOpts := []visiblewrite.EnvelopeOption{
		visiblewrite.WithActionID("doc_act_1"),
		visiblewrite.WithRevision(1),
		visiblewrite.WithChannel(visiblewrite.ChannelDoc),
		visiblewrite.WithOrigin(visiblewrite.OriginMain),
		visiblewrite.WithPrivacyScope(visiblewrite.PrivacyExternalShared),
		visiblewrite.WithTarget(visiblewrite.NewPayloadTarget(visiblewrite.ChannelDoc, "doc_abc", visiblewrite.WithTargetAccountScope("acct-a"))),
		visiblewrite.WithAsk("Please sign off on rollout window and retry cap"),
	}
	if purpose.Valid() {
		baseOpts = append(baseOpts, visiblewrite.WithIntent(visiblewrite.NewCommunicationIntent(purpose)))
	}
	baseOpts = append(baseOpts, opts...)
	return visiblewrite.NewEnvelope(pol, rawBody, baseOpts...)
}

const sampleValidChineseBrief = `## 决策摘要

### 问题与背景
当前夜间结算对账任务在高峰时段会出现延迟与部分单据积压，导致次日财务核算无法按时闭环。本次方案将夜间对账链路切换为分片重试架构，避免单个异常批次拖慢整体出账进度，并统一补齐监控告警。

### 现状与已完成
已完成核心分片调度改造并在预发环境连续验证三天，异常批次隔离和幂等重放均已跑通；历史存量数据迁移脚本也已准备就绪，当前待确认上线窗口与回滚策略。

### 待拍板事项
- 问题：是否开启七天双写灰度？选项：开启七天双写对比或直接切换。建议与理由：建议开启七天双写，因为可以逐日比对新旧账务差异并降低切换风险。错选代价：若直接切换，发现口径偏差时人工回补成本高。
- 问题：是否下线旧版导出接口？选项：保留一个月或随本次下线。建议与理由：文档暂未提供明确理由与错选代价，请评审时补充确认。

### 可跳过章节
如仅做上线拍板，可跳过「分片表结构变更明细」「历史数据回填脚本参数」与「压测日志附录」三个技术实现章节。`

const sampleProposalRawBody = "# 结算对账改造方案\r\n\r\n" +
	"## 背景\r\n" +
	"本次改造解决 73829104 与 Chain 1 在夜间高峰期的对账积压问题，保障次日财务核算按时闭环。\r\n\r\n" +
	"## 现状与已完成\r\n" +
	"已完成核心分片调度改造，在预发环境验证三天，历史迁移脚本已就绪。\r\n\r\n" +
	"## 待拍板\r\n" +
	"- 是否开启七天双写灰度：建议开启，因为可比对新旧差异，否则回滚代价高。\r\n" +
	"- 确认是否下线旧版导出接口。\r\n\r\n" +
	"## 分片表结构变更明细\r\n" +
	"详细字段说明与索引定义...\r\n"

func TestDocOperationClosedEnum(t *testing.T) {
	for _, op := range AllDocOperations() {
		if !op.Valid() || op.String() == "" {
			t.Fatalf("invalid DocOperation %+v", op)
		}
		parsed, ok := ParseDocOperation(op.String())
		if !ok || parsed != op {
			t.Fatalf("ParseDocOperation(%q) = (%v, %v)", op.String(), parsed, ok)
		}
		raw, err := json.Marshal(op)
		if err != nil {
			t.Fatalf("marshal %q: %v", op.String(), err)
		}
		var dec DocOperation
		if err := json.Unmarshal(raw, &dec); err != nil || dec != op {
			t.Fatalf("unmarshal %q: (%v, %v)", op.String(), dec, err)
		}
	}
	if _, ok := ParseDocOperation("unknown"); ok {
		t.Fatal("expected unknown DocOperation to fail parsing")
	}
}

func TestCheckDocBriefEligibilityStrictGate(t *testing.T) {
	body := sampleProposalRawBody

	// Eligible: external + doc + proposal_review + new / full_draft.
	env := makeProposalDocEnvelope(visiblewrite.PurposeProposalReview, body)
	for _, op := range []DocOperation{DocOpNew, DocOpFullDraft} {
		if ok, reason := CheckDocBriefEligibility(env, op, body, false, false); !ok {
			t.Fatalf("expected %s to be eligible, got rejected: %s", op, reason)
		}
	}

	// 100% bypassed operations: partial_edit, block_replace, meeting_notes, table, raw_dump, invalid.
	for _, op := range []DocOperation{DocOpPartialEdit, DocOpBlockReplace, DocOpMeetingNotes, DocOpTable, DocOpRawDump, {}} {
		if ok, _ := CheckDocBriefEligibility(env, op, body, false, false); ok {
			t.Fatalf("expected op %q to be 100%% bypassed", op)
		}
	}

	// Non-proposal_review purposes MUST be bypassed.
	for _, p := range []visiblewrite.IntentPurpose{{}, visiblewrite.PurposeInform, visiblewrite.PurposeAsk, visiblewrite.PurposeReview, visiblewrite.PurposeSignoff} {
		e := makeProposalDocEnvelope(p, body)
		if ok, _ := CheckDocBriefEligibility(e, DocOpNew, body, false, false); ok {
			t.Fatalf("expected purpose %q to be bypassed", p)
		}
	}

	// Non-doc channel & internal audience bypassed.
	imEnv := makeProposalDocEnvelope(visiblewrite.PurposeProposalReview, body, visiblewrite.WithChannel(visiblewrite.ChannelIM))
	if ok, _ := CheckDocBriefEligibility(imEnv, DocOpNew, body, false, false); ok {
		t.Fatal("expected non-doc channel to be bypassed")
	}
	internalPol := visiblewrite.NewToolPolicy("doc_write", visiblewrite.AudienceOwnerInternal)
	internalEnv := visiblewrite.NewEnvelope(internalPol, body, visiblewrite.WithChannel(visiblewrite.ChannelDoc), visiblewrite.WithIntent(visiblewrite.NewCommunicationIntent(visiblewrite.PurposeProposalReview)))
	if ok, _ := CheckDocBriefEligibility(internalEnv, DocOpNew, body, false, false); ok {
		t.Fatal("expected non-external audience to be bypassed")
	}

	// PrivacyOwnerPrivate MUST be rejected fail-closed (never enter external brief prompt).
	privEnv := makeProposalDocEnvelope(visiblewrite.PurposeProposalReview, body, visiblewrite.WithPrivacyScope(visiblewrite.PrivacyOwnerPrivate))
	if ok, reason := CheckDocBriefEligibility(privEnv, DocOpNew, body, false, false); ok || reason != "owner_private_scope" {
		t.Fatalf("expected owner_private_scope bypass, got (%v, %q)", ok, reason)
	}

	// Proposal doc containing an embedded ```go code snippet MUST remain eligible (P0-1)!
	docWithCode := body + "\n## 接口示例\n```go\nfunc ReconcileShard(id string) error {\n\treturn nil\n}\n```\n"
	if ok, reason := CheckDocBriefEligibility(env, DocOpNew, docWithCode, false, false); !ok {
		t.Fatalf("expected proposal doc with embedded code block to be eligible, got rejected: %s", reason)
	}

	// Verbatim / userEdited / raw code block / table-dominated / idempotent already-present markers bypassed.
	if ok, _ := CheckDocBriefEligibility(env, DocOpNew, body, true, false); ok {
		t.Fatal("expected verbatim to be bypassed")
	}
	if ok, _ := CheckDocBriefEligibility(env, DocOpNew, body, false, true); ok {
		t.Fatal("expected userEdited to be bypassed")
	}
	tableDoc := "| A | B |\n| --- | --- |\n| 1 | 2 |\n| 3 | 4 |\n| 5 | 6 |\n"
	if ok, reason := CheckDocBriefEligibility(env, DocOpNew, tableDoc, false, false); ok || reason != "table_dominated" {
		t.Fatalf("expected table-dominated bypass, got (%v, %q)", ok, reason)
	}
	codeDoc := "```go\npackage main\nfunc main() {}\n```"
	if ok, reason := CheckDocBriefEligibility(env, DocOpNew, codeDoc, false, false); ok || reason != "raw_code_block" {
		t.Fatalf("expected raw_code_block bypass, got (%v, %q)", ok, reason)
	}
	for _, existing := range []string{
		DocBriefMarker + "\n## 决策摘要\n...\n\n---\n\n" + body,
		"\n## 决策摘要\n已存在\n\n" + body,
		"# Title\n## Decision Brief\nAlready present\n",
		"---\ntitle: Settlement Proposal\nowner: finance\nstatus: draft\n---\n\n## 决策简报\n已有摘要\n\n" + body,
		"---\ntitle: Rollout\n---\n## 意思決定ブリーフ\n既存\n\n" + body,
	} {
		if ok, reason := CheckDocBriefEligibility(env, DocOpFullDraft, existing, false, false); ok || reason != "already_has_decision_brief" {
			t.Fatalf("expected idempotent bypass for existing brief, got (%v, %q)", ok, reason)
		}
	}
}

func TestComposeDecisionBriefEnforcePreservesBodyByteForByteAndShadowNeverMutates(t *testing.T) {
	sink := &captureDocBriefSink{}
	comp := &stubDocBriefCompleter{
		fn: func(_ context.Context, req CompletionRequest) (CompletionResponse, error) {
			if !req.DisableThinking() {
				t.Errorf("expected disableThinking=true")
			}
			if req.MaxTokens() != DocBriefMaxTokens {
				t.Errorf("MaxTokens = %d, want %d", req.MaxTokens(), DocBriefMaxTokens)
			}
			if req.Temperature() != DefaultTemperature {
				t.Errorf("Temperature = %v, want %v", req.Temperature(), DefaultTemperature)
			}
			if !strings.Contains(req.User(), "PRECHECK_CONSTRAINTS:") {
				t.Errorf("expected PRECHECK_CONSTRAINTS injected into user prompt:\n%s", req.User())
			}
			return NewCompletionResponse(sampleValidChineseBrief, "demo-model", 200, 350), nil
		},
	}
	gen := NewDocBriefGenerator(comp, WithDocBriefTelemetrySink(sink))
	env := makeProposalDocEnvelope(visiblewrite.PurposeProposalReview, sampleProposalRawBody)
	pack := BuildContextPack(sampleProposalRawBody, visiblewrite.PrivacyExternalShared, "acct-a", nil, nil, nil, WithContextAudienceRegister(visiblewrite.RegisterExecutive))
	precheck := PrecheckProposalDoc(sampleProposalRawBody, nil, nil, time.Now().UTC())

	// 1. ModeOff: zero LLM calls, byte-for-byte untouched.
	offRes := gen.ComposeDecisionBrief(context.Background(), env, DocOpNew, sampleProposalRawBody, pack, precheck, WithDocBriefMode(ModeOff))
	if offRes.Inserted() || offRes.FinalDoc() != sampleProposalRawBody || comp.calls.Load() != 0 {
		t.Fatalf("ModeOff mutated doc or called LLM: inserted=%v calls=%d", offRes.Inserted(), comp.calls.Load())
	}

	// 2. ModeShadow: calls LLM + validates + records telemetry, ALWAYS returns byte-for-byte untouched rawBody.
	shadowRes := gen.ComposeDecisionBrief(context.Background(), env, DocOpNew, sampleProposalRawBody, pack, precheck, WithDocBriefMode(ModeShadow))
	if shadowRes.Inserted() || shadowRes.FinalDoc() != sampleProposalRawBody {
		t.Fatalf("ModeShadow must NEVER mutate rawBody: inserted=%v", shadowRes.Inserted())
	}
	if shadowRes.BriefText() == "" || shadowRes.Outcome().Kind() != OutcomeComposed || shadowRes.Outcome().Mode() != ModeShadow {
		t.Fatalf("ModeShadow outcome unexpected: brief=%d kind=%s mode=%s", len(shadowRes.BriefText()), shadowRes.Outcome().Kind(), shadowRes.Outcome().Mode())
	}

	// 3. ModeEnforce: prepends marker + brief + separator above 100% byte-for-byte untouched rawBody (CRLF preserved!).
	enfRes := gen.ComposeDecisionBrief(context.Background(), env, DocOpNew, sampleProposalRawBody, pack, precheck, WithDocBriefMode(ModeEnforce))
	if !enfRes.Inserted() || enfRes.Outcome().Kind() != OutcomeComposed {
		t.Fatalf("ModeEnforce failed: inserted=%v outcome=%+v", enfRes.Inserted(), enfRes.Outcome())
	}
	if !strings.HasPrefix(enfRes.FinalDoc(), DocBriefMarker+"\n") {
		t.Fatalf("ModeEnforce missing marker prefix")
	}
	if !strings.HasSuffix(enfRes.FinalDoc(), "\n\n---\n\n"+sampleProposalRawBody) {
		t.Fatalf("ModeEnforce mutated rawBody bytes (CRLF or content changed)!")
	}

	// 4. Scoped dedup: second identical enforce call does NOT hit LLM again (I3).
	callsBefore := comp.calls.Load()
	dupRes := gen.ComposeDecisionBrief(context.Background(), env, DocOpNew, sampleProposalRawBody, pack, precheck, WithDocBriefMode(ModeEnforce))
	if comp.calls.Load() != callsBefore || dupRes.Outcome().Kind() != OutcomeDeduplicated || dupRes.FinalDoc() != enfRes.FinalDoc() {
		t.Fatalf("dedup failed: calls=%d->%d kind=%s", callsBefore, comp.calls.Load(), dupRes.Outcome().Kind())
	}

	// 5. Cross-account scope isolation (I6): different accountScope MUST NOT reuse acct-a dedup cache!
	envB := makeProposalDocEnvelope(visiblewrite.PurposeProposalReview, sampleProposalRawBody,
		visiblewrite.WithTarget(visiblewrite.NewPayloadTarget(visiblewrite.ChannelDoc, "doc_abc", visiblewrite.WithTargetAccountScope("acct-b"))),
	)
	_ = gen.ComposeDecisionBrief(context.Background(), envB, DocOpNew, sampleProposalRawBody, pack, precheck, WithDocBriefMode(ModeEnforce))
	if comp.calls.Load() != callsBefore+1 {
		t.Fatalf("cross-account call reused dedup cache! calls=%d want %d", comp.calls.Load(), callsBefore+1)
	}

	// 6. Zero-PII telemetry verification: marshaled JSON must contain zero doc prose, URLs, or bare IDs.
	rawJSON, err := json.Marshal(enfRes.Outcome())
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"73829104", "结算对账", "Chain 1", "acct-a", "doc_act_1"} {
		if strings.Contains(string(rawJSON), forbidden) {
			t.Fatalf("DocBriefOutcome leaked raw content %q in JSON: %s", forbidden, string(rawJSON))
		}
	}
}

func TestComposeDecisionBriefPostGuardsFailOpenToUntouchedBody(t *testing.T) {
	env := makeProposalDocEnvelope(visiblewrite.PurposeProposalReview, sampleProposalRawBody)
	pack := BuildContextPack(sampleProposalRawBody, visiblewrite.PrivacyExternalShared, "acct-a", nil, nil, nil)
	precheck := PrecheckProposalDoc(sampleProposalRawBody, nil, nil, time.Now().UTC())

	cases := []struct {
		name      string
		candidate string
		wantKind  OutcomeKind
		wantGuard string
	}{
		{
			name:      "too_short",
			candidate: "## 决策摘要\n### 问题\n短。\n### 现状\n好。\n### 待拍板\n选项A，建议A，理由好。\n### 可跳过\n无。",
			wantKind:  OutcomeFallbackLengthBudget,
			wantGuard: "brief_too_short",
		},
		{
			name:      "too_long",
			candidate: sampleValidChineseBrief + strings.Repeat("补充说明文字。", 160),
			wantKind:  OutcomeFallbackLengthBudget,
			wantGuard: "brief_too_long",
		},
		{
			name:      "missing_section_4",
			candidate: strings.Split(sampleValidChineseBrief, "### 可跳过章节")[0] + "补充一段足够长度的业务背景说明确保字符数超过三百字符下限用于专门验证四章节结构门禁生效。",
			wantKind:  OutcomeFallbackGuard,
			wantGuard: "missing_brief_sections",
		},
		{
			name:      "invented_long_numeric_id",
			candidate: strings.Replace(sampleValidChineseBrief, "异常批次隔离", "异常批次 99887766 隔离", 1),
			wantKind:  OutcomeFallbackGuard,
			wantGuard: "ascii_symbol_mutated",
		},
		{
			name:      "echoed_flagged_bare_id_in_section_1",
			candidate: strings.Replace(sampleValidChineseBrief, "当前夜间结算对账任务", "当前夜间结算对账任务 73829104 ", 1),
			wantKind:  OutcomeFallbackGuard,
			wantGuard: "bare_id_echoed_in_section_1",
		},
		{
			name:      "invented_url",
			candidate: strings.Replace(sampleValidChineseBrief, "监控告警。", "监控告警，详见 https://evil.example.com/p。", 1),
			wantKind:  OutcomeFallbackGuard,
			wantGuard: "unauthorized_free_text_url",
		},
		{
			name:      "invented_raw_at_tag",
			candidate: strings.Replace(sampleValidChineseBrief, "请评审时补充确认。", `请 <at user_id="ou_evil">Evil</at> 补充确认。`, 1),
			wantKind:  OutcomeFallbackGuard,
			wantGuard: "raw_native_tag",
		},
		{
			name:      "invented_code_fence",
			candidate: sampleValidChineseBrief + "\n```\ncode\n```",
			wantKind:  OutcomeFallbackGuard,
			wantGuard: "unexpected_code_fence",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			comp := &stubDocBriefCompleter{
				fn: func(context.Context, CompletionRequest) (CompletionResponse, error) {
					return NewCompletionResponse(tc.candidate, "stub-model", 50, 150), nil
				},
			}
			gen := NewDocBriefGenerator(comp)
			res := gen.ComposeDecisionBrief(context.Background(), env, DocOpNew, sampleProposalRawBody, pack, precheck, WithDocBriefMode(ModeEnforce))
			if res.Inserted() || res.FinalDoc() != sampleProposalRawBody {
				t.Fatalf("guard %s failed to preserve untouched rawBody! inserted=%v", tc.name, res.Inserted())
			}
			if res.Outcome().Kind() != tc.wantKind {
				t.Fatalf("guard %s kind = %s, want %s (guards=%v)", tc.name, res.Outcome().Kind(), tc.wantKind, res.Outcome().GuardCodes())
			}
			if !slices.Contains(res.Outcome().GuardCodes(), tc.wantGuard) {
				t.Fatalf("guard %s codes = %v, want %q", tc.name, res.Outcome().GuardCodes(), tc.wantGuard)
			}
		})
	}
}

func TestDocBriefCircuitBreakerIsolatedFromIMComposer(t *testing.T) {
	// Independent breakers: tripping DocBriefGenerator's breaker MUST NOT affect IM Composer's breaker.
	imComp := NewComposer(&stubDocBriefCompleter{
		fn: func(context.Context, CompletionRequest) (CompletionResponse, error) {
			return NewCompletionResponse("fixed", "m", 1, 1), nil
		},
	})
	docErrComp := &stubDocBriefCompleter{
		fn: func(context.Context, CompletionRequest) (CompletionResponse, error) {
			return CompletionResponse{}, errors.New("provider 503")
		},
	}
	docGen := NewDocBriefGenerator(docErrComp, WithDocBriefCircuitBreaker(NewCircuitBreaker(WithCircuitMinSamples(3))))

	pack := BuildContextPack(sampleProposalRawBody, visiblewrite.PrivacyExternalShared, "acct-a", nil, nil, nil)
	precheck := PrecheckProposalDoc(sampleProposalRawBody, nil, nil, time.Now().UTC())
	for i := 0; i < 4; i++ {
		env := makeProposalDocEnvelope(visiblewrite.PurposeProposalReview, sampleProposalRawBody, visiblewrite.WithActionID("doc_fail_"+string(rune('a'+i))))
		res := docGen.ComposeDecisionBrief(context.Background(), env, DocOpNew, sampleProposalRawBody, pack, precheck, WithDocBriefMode(ModeEnforce))
		if res.FinalDoc() != sampleProposalRawBody || res.Inserted() {
			t.Fatalf("iter %d should fail open", i)
		}
	}
	if !docGen.CircuitBreaker().Snapshot().Open() {
		t.Fatal("expected doc brief circuit breaker to trip open after consecutive failures")
	}
	if imComp.CircuitBreaker().Snapshot().Open() {
		t.Fatal("doc brief circuit failures must NEVER trip IM/Inbox Composer circuit breaker")
	}
}

func TestBuildDocBriefExcerptBoundedSinglePass(t *testing.T) {
	huge := "# Huge Proposal\n\n## Background\n" +
		strings.Repeat("Business overview sentence describing reconciliation backlog. ", 200) +
		"\n## Architecture Details\n" +
		strings.Repeat("Deep technical table and migration details. ", 500) +
		"\n## 待拍板\n- 是否开启 7 天双写灰度：因为回滚代价高。\n\n" +
		"## Appendix\n" +
		strings.Repeat("Closing operational checklist entry. ", 150)

	excerpt, truncated := BuildDocBriefExcerpt(huge, DocBriefMaxInputRunes)
	if !truncated {
		t.Fatal("expected huge doc to be truncated into bounded single-pass excerpt")
	}
	if n := utf8.RuneCountInString(excerpt); n > DocBriefMaxInputRunes {
		t.Fatalf("excerpt rune count %d exceeded cap %d", n, DocBriefMaxInputRunes)
	}
	for _, mustKeep := range []string{"# Huge Proposal", "## 待拍板", "是否开启 7 天双写灰度"} {
		if !strings.Contains(excerpt, mustKeep) {
			t.Fatalf("bounded excerpt lost critical section %q", mustKeep)
		}
	}
}

func TestComposeDecisionBriefPass1HardeningRegressions(t *testing.T) {
	t.Run("embedded_code_block_proposal_succeeds_and_preserves_body", func(t *testing.T) {
		rawWithCode := sampleProposalRawBody + "\r\n## 接口示例\r\n```go\r\nfunc ReconcileShard(batchID string) error {\r\n\treturn nil\r\n}\r\n```\r\n"
		comp := &stubDocBriefCompleter{
			fn: func(context.Context, CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(sampleValidChineseBrief, "stub-model", 100, 200), nil
			},
		}
		gen := NewDocBriefGenerator(comp)
		env := makeProposalDocEnvelope(visiblewrite.PurposeProposalReview, rawWithCode)
		pack := BuildContextPack(rawWithCode, visiblewrite.PrivacyExternalShared, "acct-a", nil, nil, nil)
		precheck := PrecheckProposalDoc(rawWithCode, nil, nil, time.Now().UTC())

		res := gen.ComposeDecisionBrief(context.Background(), env, DocOpNew, rawWithCode, pack, precheck, WithDocBriefMode(ModeEnforce))
		if !res.Inserted() || res.Outcome().Kind() != OutcomeComposed {
			t.Fatalf("expected embedded-code proposal to succeed, got inserted=%v kind=%s guards=%v", res.Inserted(), res.Outcome().Kind(), res.Outcome().GuardCodes())
		}
		if !strings.HasSuffix(res.FinalDoc(), "\n\n---\n\n"+rawWithCode) {
			t.Fatal("rawBody with embedded code block was not preserved byte-for-byte")
		}
	})

	t.Run("zero_value_and_nil_generator_never_panic", func(t *testing.T) {
		env := makeProposalDocEnvelope(visiblewrite.PurposeProposalReview, sampleProposalRawBody)
		pack := BuildContextPack(sampleProposalRawBody, visiblewrite.PrivacyExternalShared, "acct-a", nil, nil, nil)
		precheck := PrecheckProposalDoc(sampleProposalRawBody, nil, nil, time.Now().UTC())

		var nilGen *DocBriefGenerator
		if nilGen.CircuitBreaker() != nil {
			t.Fatal("expected nil CircuitBreaker on nil generator")
		}
		resNil := nilGen.ComposeDecisionBrief(context.Background(), env, DocOpNew, sampleProposalRawBody, pack, precheck, WithDocBriefMode(ModeEnforce))
		if resNil.Inserted() || resNil.FinalDoc() != sampleProposalRawBody || resNil.Outcome().Kind() != OutcomeSkippedUnconfigured {
			t.Fatalf("unexpected nil generator result: inserted=%v kind=%s", resNil.Inserted(), resNil.Outcome().Kind())
		}

		zeroGen := &DocBriefGenerator{}
		if zeroGen.CircuitBreaker() == nil {
			t.Fatal("expected lazy breaker on zero-value generator")
		}
		resZero := zeroGen.ComposeDecisionBrief(context.Background(), env, DocOpNew, sampleProposalRawBody, pack, precheck, WithDocBriefMode(ModeEnforce))
		if resZero.Inserted() || resZero.FinalDoc() != sampleProposalRawBody || resZero.Outcome().Kind() != OutcomeSkippedUnconfigured {
			t.Fatalf("unexpected zero-value generator result: inserted=%v kind=%s", resZero.Inserted(), resZero.Outcome().Kind())
		}
	})

	t.Run("dedup_key_sensitive_to_precheck_register_title_ask_and_snippets", func(t *testing.T) {
		packA := BuildContextPack(sampleProposalRawBody, visiblewrite.PrivacyExternalShared, "acct-a", []ContextSnippet{
			NewContextSnippet(SourceThreadHistory, "Finance requested 7d dual-write.", visiblewrite.PrivacyExternalShared, "acct-a", visiblewrite.ProvenanceHuman),
		}, nil, nil)
		packB := BuildContextPack(sampleProposalRawBody, visiblewrite.PrivacyExternalShared, "acct-a", []ContextSnippet{
			NewContextSnippet(SourceThreadHistory, "Finance approved direct cutover.", visiblewrite.PrivacyExternalShared, "acct-a", visiblewrite.ProvenanceHuman),
		}, nil, nil)
		now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
		freshRec := NewDocWriteRecord("feishu:docx/a", now.Add(-24*time.Hour), "r1", visiblewrite.ProvenanceAgent, "doc")
		staleRec := NewDocWriteRecord("feishu:docx/a", now.Add(-10*24*time.Hour), "r1", visiblewrite.ProvenanceAgent, "doc")
		preFresh := PrecheckProposalDoc(sampleProposalRawBody, nil, &freshRec, now)
		preStale := PrecheckProposalDoc(sampleProposalRawBody, nil, &staleRec, now)

		base := DocBriefDedupKey("acct-a", visiblewrite.PrivacyExternalShared, "act1", 1, DocBriefPolicyVersionV1, "m1", ModeEnforce, sampleProposalRawBody, visiblewrite.RegisterExecutive, "Title A", "Ask A", preFresh, packA)
		variants := map[string]string{
			"precheck_stale": DocBriefDedupKey("acct-a", visiblewrite.PrivacyExternalShared, "act1", 1, DocBriefPolicyVersionV1, "m1", ModeEnforce, sampleProposalRawBody, visiblewrite.RegisterExecutive, "Title A", "Ask A", preStale, packA),
			"register":       DocBriefDedupKey("acct-a", visiblewrite.PrivacyExternalShared, "act1", 1, DocBriefPolicyVersionV1, "m1", ModeEnforce, sampleProposalRawBody, visiblewrite.RegisterEngineer, "Title A", "Ask A", preFresh, packA),
			"title":          DocBriefDedupKey("acct-a", visiblewrite.PrivacyExternalShared, "act1", 1, DocBriefPolicyVersionV1, "m1", ModeEnforce, sampleProposalRawBody, visiblewrite.RegisterExecutive, "Title B", "Ask A", preFresh, packA),
			"ask":            DocBriefDedupKey("acct-a", visiblewrite.PrivacyExternalShared, "act1", 1, DocBriefPolicyVersionV1, "m1", ModeEnforce, sampleProposalRawBody, visiblewrite.RegisterExecutive, "Title A", "Ask B", preFresh, packA),
			"pack_snippets":  DocBriefDedupKey("acct-a", visiblewrite.PrivacyExternalShared, "act1", 1, DocBriefPolicyVersionV1, "m1", ModeEnforce, sampleProposalRawBody, visiblewrite.RegisterExecutive, "Title A", "Ask A", preFresh, packB),
		}
		for name, got := range variants {
			if got == base {
				t.Fatalf("DocBriefDedupKey failed to differentiate on %s", name)
			}
		}
	})

	t.Run("section_parser_hardening_subheadings_preamble_leaks_extra_sections_and_slots", func(t *testing.T) {
		env := makeProposalDocEnvelope(visiblewrite.PurposeProposalReview, sampleProposalRawBody,
			visiblewrite.WithAsk("Please sign off on RetryCapV3"),
		)
		pack := BuildContextPack(sampleProposalRawBody, visiblewrite.PrivacyExternalShared, "acct-a", nil, nil, nil)
		precheck := PrecheckProposalDoc(sampleProposalRawBody, nil, nil, time.Now().UTC())

		// 1. #### subheadings inside Section 3 + ASCII symbol from docTitle/ask MUST PASS!
		briefWithSubheadings := strings.Replace(sampleValidChineseBrief,
			"### 待拍板事项\n- 问题：是否开启七天双写灰度？",
			"### 待拍板事项\n#### 决策一：双写灰度与 RolloutWindowV2 及 RetryCapV3\n- 问题：是否开启七天双写灰度？",
			1,
		)
		compOK := &stubDocBriefCompleter{
			fn: func(context.Context, CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(briefWithSubheadings, "stub-model", 100, 200), nil
			},
		}
		genOK := NewDocBriefGenerator(compOK)
		resOK := genOK.ComposeDecisionBrief(context.Background(), env, DocOpNew, sampleProposalRawBody, pack, precheck, WithDocBriefMode(ModeEnforce), WithDocBriefTitle("RolloutWindowV2 方案"))
		if !resOK.Inserted() {
			t.Fatalf("expected #### subheadings + title/ask symbols to pass, got guards=%v", resOK.Outcome().GuardCodes())
		}

		// 2. Reject preamble leak, banner/heading bare-ID leak, extra section 5, trivial section 4, and unrendered slot.
		badCases := []struct {
			name      string
			candidate string
			wantGuard string
		}{
			{
				name:      "preamble_leak_before_section_1",
				candidate: "关于 73829104 的说明：\n\n" + sampleValidChineseBrief,
				wantGuard: "unexpected_brief_preamble",
			},
			{
				name:      "banner_echoes_bare_id",
				candidate: strings.Replace(sampleValidChineseBrief, "## 决策摘要", "## 决策摘要 73829104", 1),
				wantGuard: "bare_id_echoed_in_section_1",
			},
			{
				name:      "section1_heading_echoes_bare_id",
				candidate: strings.Replace(sampleValidChineseBrief, "### 问题与背景", "### 问题与背景 73829104", 1),
				wantGuard: "bare_id_echoed_in_section_1",
			},
			{
				name:      "extra_section_5",
				candidate: sampleValidChineseBrief + "\n\n### 附录补充\n这里是一段多余的第五章节内容用于验证严格四章节结构限制。",
				wantGuard: "extra_brief_sections",
			},
			{
				name:      "trivial_section_4",
				candidate: strings.Split(sampleValidChineseBrief, "### 可跳过章节")[0] + "### 可跳过章节\n无。",
				wantGuard: "empty_brief_section_4",
			},
			{
				name:      "unrendered_slot_placeholder",
				candidate: strings.Replace(sampleValidChineseBrief, "监控告警。", "监控告警 ⟦r1⟧。", 1),
				wantGuard: "unrendered_slot_placeholder",
			},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				comp := &stubDocBriefCompleter{
					fn: func(context.Context, CompletionRequest) (CompletionResponse, error) {
						return NewCompletionResponse(tc.candidate, "stub-model", 50, 150), nil
					},
				}
				gen := NewDocBriefGenerator(comp)
				res := gen.ComposeDecisionBrief(context.Background(), env, DocOpNew, sampleProposalRawBody, pack, precheck, WithDocBriefMode(ModeEnforce))
				if res.Inserted() || res.FinalDoc() != sampleProposalRawBody {
					t.Fatalf("%s must fail open to untouched rawBody", tc.name)
				}
				if !slices.Contains(res.Outcome().GuardCodes(), tc.wantGuard) {
					t.Fatalf("%s guards = %v, want %q", tc.name, res.Outcome().GuardCodes(), tc.wantGuard)
				}
			})
		}
	})

	t.Run("japanese_decision_brief_passes_all_guards", func(t *testing.T) {
		jaRaw := "# 夜間決済照合アーキテクチャ刷新案\n\n" +
			"## 背景\n夜間決済照合ジョブが高負荷時間帯に遅延し、翌営業日の財務締め処理に影響が出ている。シャーディング再試行構成へ移行し監視を統一する。\n\n" +
			"## 現状\n中核スケジュール改修とステージング環境での三日間検証が完了し、移行スクリプトも準備済み。\n\n" +
			"## 意思決定事項\n- 七日間の二重書き込み検証を実施するか：差分検知できるため推奨、直接切替は復旧コストが高い。\n\n" +
			"## 付録\nテーブル定義と負荷試験ログ。\n"
		jaBrief := "## 意思決定ブリーフ\n\n" +
			"### 課題と背景\n" +
			"現在の夜間決済照合ジョブは高負荷時間帯に遅延や一部データの滞留が発生しており、翌営業日の財務締め処理を圧迫しています。本提案ではシャーディング再試行構成へ刷新し、異常バッチの隔離と監視アラートの統一を行います。\n\n" +
			"### 現状と完了事項\n" +
			"中核のシャード制御改修およびステージング環境での三日間連続検証が完了し、異常バッチ隔離と冪等リプレイの動作を確認済みです。既存データ移行スクリプトも準備完了しており、残るは切替窓口と旧出力の扱いです。\n\n" +
			"### 意思決定事項\n" +
			"- 七日間の二重書き込み検証を実施するか。選択肢：七日間の二重書き込み比較または直接切替。推奨と根拠：七日間の二重書き込みを推奨、日次で新旧差分を検証でき障害リスクを抑えられるため。誤った場合のコスト：直接切替で差異が出た場合の手動復旧負荷が高い。\n\n" +
			"### スキップ可能なセクション\n" +
			"承認判断のみを行う場合は、付録のテーブル詳細定義および負荷試験ログのセクションはスキップ可能です。"

		comp := &stubDocBriefCompleter{
			fn: func(context.Context, CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(jaBrief, "stub-model", 100, 220), nil
			},
		}
		gen := NewDocBriefGenerator(comp)
		env := makeProposalDocEnvelope(visiblewrite.PurposeProposalReview, jaRaw, visiblewrite.WithAsk("切替方針の承認をお願いします"))
		pack := BuildContextPack(jaRaw, visiblewrite.PrivacyExternalShared, "acct-a", nil, nil, nil)
		precheck := PrecheckProposalDoc(jaRaw, nil, nil, time.Now().UTC())

		res := gen.ComposeDecisionBrief(context.Background(), env, DocOpNew, jaRaw, pack, precheck, WithDocBriefMode(ModeEnforce))
		if !res.Inserted() || res.Outcome().Kind() != OutcomeComposed {
			t.Fatalf("Japanese brief failed: inserted=%v kind=%s guards=%v", res.Inserted(), res.Outcome().Kind(), res.Outcome().GuardCodes())
		}
		if !strings.HasSuffix(res.FinalDoc(), "\n\n---\n\n"+jaRaw) {
			t.Fatal("Japanese rawBody not preserved byte-for-byte")
		}
	})
}
