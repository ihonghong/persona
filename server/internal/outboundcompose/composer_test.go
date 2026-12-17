package outboundcompose

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/visiblewrite"
)

type stubCompleter struct {
	fn func(ctx context.Context, req CompletionRequest) (CompletionResponse, error)
}

func (s stubCompleter) Complete(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
	return s.fn(ctx, req)
}

type recordingSink struct {
	mu       sync.Mutex
	outcomes []ComposeOutcome
}

func (r *recordingSink) RecordComposeOutcome(o ComposeOutcome) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.outcomes = append(r.outcomes, o)
}

func newTestEnvelope(draft string, opts ...visiblewrite.EnvelopeOption) visiblewrite.Envelope {
	base := []visiblewrite.EnvelopeOption{
		visiblewrite.WithChannel(visiblewrite.ChannelIM),
		visiblewrite.WithOrigin(visiblewrite.OriginMain),
		visiblewrite.WithPrivacyScope(visiblewrite.PrivacyInternalWorkspace),
		visiblewrite.WithTarget(visiblewrite.NewPayloadTarget(
			visiblewrite.ChannelIM,
			"chat-eng-1",
			visiblewrite.WithTargetAccountScope("acct-work"),
		)),
	}
	base = append(base, opts...)
	return visiblewrite.NewEnvelope(
		visiblewrite.NewToolPolicy("message_send", visiblewrite.AudienceHumanExternal),
		draft,
		base...,
	)
}

func TestBuildPromptPureEnglishNoBeConciseNoVoiceLint(t *testing.T) {
	env := newTestEnvelope(
		"这里走了钳零收，SyncWorker 在 retry_limit=0 时直接返回。",
		visiblewrite.WithAsk("请确认今天是否合入"),
		visiblewrite.WithMentions([]visiblewrite.MentionRef{
			visiblewrite.NewMentionRef("ou_123", "Alex", ""),
		}),
	)
	prep := visiblewrite.PrepareEnvelope(env)
	pack := BuildContextPack(
		env.Draft(),
		visiblewrite.PrivacyInternalWorkspace,
		"acct-work",
		[]ContextSnippet{
			NewContextSnippet(SourceTodoNotes, "钳零收：当配额为负数时按0封顶并提前结束", visiblewrite.PrivacyInternalWorkspace, "acct-work", visiblewrite.ProvenanceAgent),
		},
		nil,
		nil,
	)

	for _, reg := range []visiblewrite.AudienceRegister{visiblewrite.RegisterEngineer, visiblewrite.RegisterExecutive} {
		packReg := BuildContextPack(
			env.Draft(),
			visiblewrite.PrivacyInternalWorkspace,
			"acct-work",
			pack.Snippets(),
			nil,
			nil,
			WithContextAudienceRegister(reg),
		)
		sys, usr := BuildPrompt(prep, env, packReg)
		for _, r := range sys {
			if unicode.Is(unicode.Han, r) {
				t.Fatalf("register=%s: system prompt contains CJK rune %q", reg, r)
			}
		}
		lowerSys := strings.ToLower(sys)
		if strings.Contains(lowerSys, "be concise") {
			t.Fatalf("system prompt must never contain 'be concise': %s", sys)
		}
		if strings.Contains(lowerSys, "voicelint") || strings.Contains(strings.ToLower(usr), "voicelint") {
			t.Fatal("composer prompt must never feed voicelint diagnostics")
		}
		if !strings.Contains(usr, "INTERNAL_SHORTHAND_TO_EXPAND") || !strings.Contains(usr, "钳零收") {
			t.Fatalf("expected dialect hit in user prompt, got:\n%s", usr)
		}
	}
}

func TestCheckEligibilitySkipsIneligibleCases(t *testing.T) {
	cases := []struct {
		name       string
		env        visiblewrite.Envelope
		verbatim   bool
		userEdited bool
		want       bool
	}{
		{
			name: "normal external draft is eligible",
			env:  newTestEnvelope("SyncWorker 已修复重试边界，请帮忙看下回归结果。"),
			want: true,
		},
		{
			name: "owner internal audience skipped",
			env: visiblewrite.NewEnvelope(
				visiblewrite.NewToolPolicy("personal_note", visiblewrite.AudienceOwnerInternal),
				"note to self about SyncWorker",
				visiblewrite.WithChannel(visiblewrite.ChannelIM),
				visiblewrite.WithOrigin(visiblewrite.OriginMain),
				visiblewrite.WithPrivacyScope(visiblewrite.PrivacyOwnerPrivate),
				visiblewrite.WithTarget(visiblewrite.NewPayloadTarget(
					visiblewrite.ChannelIM,
					"self",
					visiblewrite.WithTargetAccountScope("acct-work"),
				)),
			),
			want: false,
		},
		{
			name:       "user-edited revision skipped (I2)",
			env:        newTestEnvelope("SyncWorker 已修复重试边界，请帮忙看下回归结果。"),
			userEdited: true,
			want:       false,
		},
		{
			name:     "explicit verbatim request skipped",
			env:      newTestEnvelope("SyncWorker 已修复重试边界，请帮忙看下回归结果。"),
			verbatim: true,
			want:     false,
		},
		{
			name: "trivial Chinese ack skipped",
			env:  newTestEnvelope("收到！"),
			want: false,
		},
		{
			name: "trivial English ack skipped",
			env:  newTestEnvelope("LGTM."),
			want: false,
		},
		{
			name: "short question is NOT a trivial ack",
			env:  newTestEnvelope("收到吗？"),
			want: true,
		},
		{
			name: "pure fenced code block skipped",
			env:  newTestEnvelope("```go\nfunc main() { panic(1) }\n```"),
			want: false,
		},
		{
			name: "raw log/stack dump skipped",
			env:  newTestEnvelope("2026-06-01 10:00:01 ERROR worker failed\n2026-06-01 10:00:02 ERROR retry exhausted\n2026-06-01 10:00:03 FATAL exit status 1"),
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := CheckEligibility(tc.env, tc.verbatim, tc.userEdited)
			if got != tc.want {
				t.Fatalf("CheckEligibility() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDynamicMaxTokensClamping(t *testing.T) {
	if got := DynamicMaxTokens("hi"); got != MinMaxTokens {
		t.Fatalf("short draft max_tokens = %d, want %d", got, MinMaxTokens)
	}
	med := strings.Repeat("需要说明一下系统升级后的兼容性验证情况。", 20)
	gotMed := DynamicMaxTokens(med)
	if gotMed <= MinMaxTokens || gotMed >= MaxMaxTokens {
		t.Fatalf("medium draft max_tokens = %d, expected strictly between %d and %d", gotMed, MinMaxTokens, MaxMaxTokens)
	}
	if got := DynamicMaxTokens(strings.Repeat("长文本测试内容", 1000)); got != MaxMaxTokens {
		t.Fatalf("huge draft max_tokens = %d, want %d", got, MaxMaxTokens)
	}
}

func TestComposerHappyPathEngineerAndExecutiveAndSlotRendering(t *testing.T) {
	var capturedReq CompletionRequest
	comp := NewComposer(stubCompleter{
		fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
			capturedReq = req
			return NewCompletionResponse("⟦r1⟧，当配额为负数时 SyncWorker 会按 0 封顶并提前结束，详见 ⟦r2⟧。", "test-model-v1", 80, 35), nil
		},
	})

	env := newTestEnvelope(
		`<at user_id="ou_100">Lin</at> 这里走了钳零收，SyncWorker 行为见 https://docs.example.org/spec`,
		visiblewrite.WithMentions([]visiblewrite.MentionRef{
			visiblewrite.NewMentionRef("ou_100", "Lin", `<at user_id="ou_100">Lin</at>`),
		}),
		visiblewrite.WithLinks([]string{"https://docs.example.org/spec"}),
	)
	pack := BuildContextPack(
		env.Draft(),
		visiblewrite.PrivacyInternalWorkspace,
		"acct-work",
		[]ContextSnippet{
			NewContextSnippet(SourceTodoNotes, "钳零收：当配额为负数时按0封顶并提前结束", visiblewrite.PrivacyInternalWorkspace, "acct-work", visiblewrite.ProvenanceAgent),
		},
		nil,
		nil,
	)

	res := comp.Compose(context.Background(), env, pack, WithComposeMode(ModeEnforce))
	if !res.Composed() || res.UsedBaseline() {
		t.Fatalf("expected composed result, got outcome=%s fallback=%s guard=%v",
			res.Outcome().Kind(), res.Outcome().FallbackReason(), res.Outcome().GuardCodes())
	}
	if !capturedReq.DisableThinking() {
		t.Fatal("expected DisableThinking=true")
	}
	if capturedReq.Temperature() != DefaultTemperature {
		t.Fatalf("expected temperature=%v, got %v", DefaultTemperature, capturedReq.Temperature())
	}
	if !strings.Contains(res.FinalText(), "@Lin") || strings.Contains(res.FinalText(), "<at ") {
		t.Fatalf("expected clean rendered mention @Lin (no raw <at> tag) in FinalText, got %q", res.FinalText())
	}
	if !strings.Contains(res.FinalText(), "https://docs.example.org/spec") {
		t.Fatalf("expected rendered link in FinalText, got %q", res.FinalText())
	}
	if res.DialectResidual() || res.Outcome().OutputDialectCount() != 0 {
		t.Fatalf("expected dialect resolved cleanly, got residual=%v count=%d", res.DialectResidual(), res.Outcome().OutputDialectCount())
	}

	// Executive register allows dropping internal code symbol without inventing new ones.
	execComp := NewComposer(stubCompleter{
		fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
			return NewCompletionResponse("目前配额校验已修复，异常负值不会再阻塞主流程。", "test-model-v1", 50, 25), nil
		},
	})
	execEnv := newTestEnvelope(
		"SyncWorker 的 quota_guard 已修复负值阻塞问题。",
		visiblewrite.WithAudienceRegister(visiblewrite.RegisterExecutive),
	)
	execPack := BuildContextPack(execEnv.Draft(), visiblewrite.PrivacyInternalWorkspace, "acct-work", nil, nil, nil, WithContextAudienceRegister(visiblewrite.RegisterExecutive))
	execRes := execComp.Compose(context.Background(), execEnv, execPack)
	if !execRes.Composed() {
		t.Fatalf("executive register drop of code symbol should pass guard; got outcome=%s guard=%v", execRes.Outcome().Kind(), execRes.Outcome().GuardCodes())
	}
}

func TestComposerFallbacksGuardLengthTimeoutErrorEmptyCircuitAndUnconfigured(t *testing.T) {
	baseEnv := newTestEnvelope("SyncWorker 已修复 retry_limit=0 导致的死循环问题。")
	pack := BuildContextPack(baseEnv.Draft(), visiblewrite.PrivacyInternalWorkspace, "acct-work", nil, nil, nil)

	// 1. Guard failure: mutated ASCII symbol -> deterministic baseline.
	t.Run("guard_mutated_ascii", func(t *testing.T) {
		c := NewComposer(stubCompleter{fn: func(context.Context, CompletionRequest) (CompletionResponse, error) {
			return NewCompletionResponse("SyncWorkr 已修复 retry_limit=0 问题。", "m1", 10, 10), nil
		}})
		res := c.Compose(context.Background(), baseEnv, pack)
		if res.Composed() || !res.UsedBaseline() || res.Outcome().Kind() != OutcomeFallbackGuard {
			t.Fatalf("expected OutcomeFallbackGuard, got %s", res.Outcome().Kind())
		}
		if res.FinalText() != res.BaselineBody() {
			t.Fatalf("FinalText != BaselineBody")
		}
	})

	// 2. Guard failure: Engineer register dropped required ASCII symbol.
	t.Run("guard_engineer_dropped_symbol", func(t *testing.T) {
		c := NewComposer(stubCompleter{fn: func(context.Context, CompletionRequest) (CompletionResponse, error) {
			return NewCompletionResponse("同步服务已修复死循环问题。", "m1", 10, 10), nil
		}})
		res := c.Compose(context.Background(), baseEnv, pack)
		if res.Outcome().Kind() != OutcomeFallbackGuard {
			t.Fatalf("expected OutcomeFallbackGuard when Engineer drops SyncWorker, got %s", res.Outcome().Kind())
		}
	})

	// 3. Length budget failure -> deterministic baseline.
	t.Run("length_budget_fallback", func(t *testing.T) {
		c := NewComposer(stubCompleter{fn: func(context.Context, CompletionRequest) (CompletionResponse, error) {
			return NewCompletionResponse("SyncWorker 已修复 retry_limit=0 导致的死循环问题。"+strings.Repeat("这是一段非常冗长的官僚套话和多余过渡说明。", 25), "m1", 10, 200), nil
		}})
		res := c.Compose(context.Background(), baseEnv, pack)
		if res.Outcome().Kind() != OutcomeFallbackLengthBudget || res.Outcome().FallbackReason() != FallbackLengthBudget {
			t.Fatalf("expected OutcomeFallbackLengthBudget, got %s/%s", res.Outcome().Kind(), res.Outcome().FallbackReason())
		}
	})

	// 4. Timeout fallback with 0 retries (I5).
	t.Run("timeout_zero_retries", func(t *testing.T) {
		var calls atomic.Int32
		c := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
			calls.Add(1)
			return CompletionResponse{}, context.DeadlineExceeded
		}})
		res := c.Compose(context.Background(), baseEnv, pack)
		if calls.Load() != 1 {
			t.Fatalf("expected exactly 1 call (0 retries), got %d", calls.Load())
		}
		if res.Outcome().Kind() != OutcomeFallbackTimeout || !res.UsedBaseline() {
			t.Fatalf("expected OutcomeFallbackTimeout, got %s", res.Outcome().Kind())
		}
	})

	// 5. Provider error & empty output.
	t.Run("provider_error_and_empty", func(t *testing.T) {
		cErr := NewComposer(stubCompleter{fn: func(context.Context, CompletionRequest) (CompletionResponse, error) {
			return CompletionResponse{}, errors.New("upstream 503")
		}})
		resErr := cErr.Compose(context.Background(), baseEnv, pack)
		if resErr.Outcome().Kind() != OutcomeFallbackError || resErr.Outcome().FallbackReason() != FallbackProviderError {
			t.Fatalf("got %s/%s, want fallback_error/provider_error", resErr.Outcome().Kind(), resErr.Outcome().FallbackReason())
		}

		cEmpty := NewComposer(stubCompleter{fn: func(context.Context, CompletionRequest) (CompletionResponse, error) {
			return NewCompletionResponse("   \n ", "m1", 5, 0), nil
		}})
		resEmpty := cEmpty.Compose(context.Background(), baseEnv, pack)
		if resEmpty.Outcome().Kind() != OutcomeFallbackError || resEmpty.Outcome().FallbackReason() != FallbackEmptyOutput {
			t.Fatalf("got %s/%s, want fallback_error/empty_output", resEmpty.Outcome().Kind(), resEmpty.Outcome().FallbackReason())
		}
	})

	// 6. Unconfigured model skips cleanly without tripping circuit breaker.
	t.Run("unconfigured_does_not_trip_breaker", func(t *testing.T) {
		cb := NewCircuitBreaker(WithCircuitMinSamples(2))
		c := NewComposer(stubCompleter{fn: func(context.Context, CompletionRequest) (CompletionResponse, error) {
			return CompletionResponse{}, ErrModelUnconfigured
		}}, WithCircuitBreaker(cb))
		for i := 0; i < 4; i++ {
			res := c.Compose(context.Background(), baseEnv, pack)
			if res.Outcome().Kind() != OutcomeSkippedUnconfigured {
				t.Fatalf("step %d: got %s, want skipped_unconfigured", i, res.Outcome().Kind())
			}
		}
		if cb.Snapshot().Open() {
			t.Fatal("unconfigured model must not open circuit breaker")
		}
	})

	// 7. Circuit-open fallback skips Completer immediately.
	t.Run("circuit_open_skips_completer", func(t *testing.T) {
		var calls atomic.Int32
		cb := NewCircuitBreaker(WithCircuitMinSamples(2))
		cb.RecordFallback(false)
		cb.RecordFallback(false)
		c := NewComposer(stubCompleter{fn: func(context.Context, CompletionRequest) (CompletionResponse, error) {
			calls.Add(1)
			return NewCompletionResponse("SyncWorker 已修复 retry_limit=0 导致的死循环问题。", "m1", 10, 10), nil
		}}, WithCircuitBreaker(cb))
		res := c.Compose(context.Background(), baseEnv, pack)
		if calls.Load() != 0 {
			t.Fatalf("completer was called %d times while circuit open", calls.Load())
		}
		if res.Outcome().Kind() != OutcomeFallbackCircuitOpen || !res.Outcome().CircuitOpen() {
			t.Fatalf("expected OutcomeFallbackCircuitOpen, got %s", res.Outcome().Kind())
		}
	})
}

func TestComposerResidualDialectFailOpenTelemetry(t *testing.T) {
	// Even if the model keeps the dialect term, valid output is NOT rejected — it records DialectResidual=true.
	c := NewComposer(stubCompleter{fn: func(context.Context, CompletionRequest) (CompletionResponse, error) {
		return NewCompletionResponse("本次回放仍然命中了钳零收，已同步相关进展。", "m1", 20, 20), nil
	}})
	env := newTestEnvelope("本次回放命中了钳零收，先同步一下进展。")
	pack := BuildContextPack(
		env.Draft(),
		visiblewrite.PrivacyInternalWorkspace,
		"acct-work",
		[]ContextSnippet{
			NewContextSnippet(SourceTodoNotes, "钳零收：当配额小于0时按0封顶", visiblewrite.PrivacyInternalWorkspace, "acct-work", visiblewrite.ProvenanceAgent),
		},
		nil,
		nil,
	)
	res := c.Compose(context.Background(), env, pack)
	if !res.Composed() {
		t.Fatalf("residual dialect must fail open (still composed), got %s", res.Outcome().Kind())
	}
	if !res.DialectResidual() || !res.Outcome().DialectResidual() || res.Outcome().OutputDialectCount() != 1 {
		t.Fatalf("expected DialectResidual=true & OutputDialectCount=1, got %v / %d", res.DialectResidual(), res.Outcome().OutputDialectCount())
	}
}

func TestComposerDedupAtMostOnceAndCrossScopeIsolation(t *testing.T) {
	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})

	c := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
		n := calls.Add(1)
		if n == 1 {
			close(started)
			<-release
		}
		return NewCompletionResponse("SyncWorker 已修复重试逻辑。", "m1", 10, 10), nil
	}})

	envA := newTestEnvelope(
		"SyncWorker 修好了重试逻辑。",
		visiblewrite.WithActionID("act-dedup-1"),
		visiblewrite.WithRevision(1),
	)
	packA := BuildContextPack(envA.Draft(), visiblewrite.PrivacyInternalWorkspace, "acct-work", nil, nil, nil)

	// Launch two concurrent Compose calls with identical ActionID+Revision+Scope+Account.
	var wg sync.WaitGroup
	results := make([]ComposeResult, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		results[0] = c.Compose(context.Background(), envA, packA)
	}()
	<-started
	go func() {
		defer wg.Done()
		results[1] = c.Compose(context.Background(), envA, packA)
	}()
	close(release)
	wg.Wait()

	if calls.Load() != 1 {
		t.Fatalf("expected exactly 1 model call across concurrent same-action compose, got %d", calls.Load())
	}
	if results[0].FinalText() != results[1].FinalText() {
		t.Fatalf("concurrent dedup returned divergent text: %q vs %q", results[0].FinalText(), results[1].FinalText())
	}
	// Third sequential call hits dedup cache without calling model.
	res3 := c.Compose(context.Background(), envA, packA)
	if calls.Load() != 1 || res3.Outcome().Kind() != OutcomeDeduplicated {
		t.Fatalf("expected cached dedup hit with 1 total call, got calls=%d outcome=%s", calls.Load(), res3.Outcome().Kind())
	}

	// Same ActionID+Revision on a DIFFERENT AccountScope MUST NOT reuse cached result (I6).
	envOtherAcct := visiblewrite.NewEnvelope(
		visiblewrite.NewToolPolicy("message_send", visiblewrite.AudienceHumanExternal),
		"SyncWorker 修好了重试逻辑。",
		visiblewrite.WithChannel(visiblewrite.ChannelIM),
		visiblewrite.WithOrigin(visiblewrite.OriginMain),
		visiblewrite.WithPrivacyScope(visiblewrite.PrivacyInternalWorkspace),
		visiblewrite.WithTarget(visiblewrite.NewPayloadTarget(
			visiblewrite.ChannelIM,
			"chat-eng-1",
			visiblewrite.WithTargetAccountScope("acct-other"),
		)),
		visiblewrite.WithActionID("act-dedup-1"),
		visiblewrite.WithRevision(1),
	)
	packOther := BuildContextPack(envOtherAcct.Draft(), visiblewrite.PrivacyInternalWorkspace, "acct-other", nil, nil, nil)
	_ = c.Compose(context.Background(), envOtherAcct, packOther)
	if calls.Load() != 2 {
		t.Fatalf("cross-account cache reuse violation: expected 2 calls, got %d", calls.Load())
	}

	// Same ActionID+Revision on a DIFFERENT PrivacyScope MUST NOT reuse cached result (I6).
	envOtherScope := visiblewrite.NewEnvelope(
		visiblewrite.NewToolPolicy("message_send", visiblewrite.AudienceHumanExternal),
		"SyncWorker 修好了重试逻辑。",
		visiblewrite.WithChannel(visiblewrite.ChannelIM),
		visiblewrite.WithOrigin(visiblewrite.OriginMain),
		visiblewrite.WithPrivacyScope(visiblewrite.PrivacyExternalShared),
		visiblewrite.WithTarget(visiblewrite.NewPayloadTarget(
			visiblewrite.ChannelIM,
			"chat-eng-1",
			visiblewrite.WithTargetAccountScope("acct-work"),
		)),
		visiblewrite.WithActionID("act-dedup-1"),
		visiblewrite.WithRevision(1),
	)
	packExt := BuildContextPack(envOtherScope.Draft(), visiblewrite.PrivacyExternalShared, "acct-work", nil, nil, nil)
	_ = c.Compose(context.Background(), envOtherScope, packExt)
	if calls.Load() != 3 {
		t.Fatalf("cross-scope cache reuse violation: expected 3 calls, got %d", calls.Load())
	}

	// Same ActionID+Revision on a DIFFERENT mode (shadow vs enforce) MUST NOT reuse cached result.
	resShadow := c.Compose(context.Background(), envA, packA, WithComposeMode(ModeShadow))
	if calls.Load() != 4 || resShadow.Outcome().Mode() != ModeShadow {
		t.Fatalf("cross-mode cache reuse or stale mode telemetry: calls=%d mode=%s", calls.Load(), resShadow.Outcome().Mode())
	}
}

func TestComposerPanicRecoveryReleasesProbeAndFailsOpenForWaiters(t *testing.T) {
	t.Run("half-open probe panic releases probeInFlight via defer", func(t *testing.T) {
		now := time.Date(2026, 6, 1, 16, 0, 0, 0, time.UTC)
		cb := NewCircuitBreaker(
			WithCircuitClock(func() time.Time { return now }),
			WithCircuitMinSamples(2),
			WithCircuitCooldown(60*time.Second),
		)
		cb.RecordFallback(false)
		cb.RecordFallback(false)
		now = now.Add(61 * time.Second)

		panicking := NewComposer(
			stubCompleter{fn: func(context.Context, CompletionRequest) (CompletionResponse, error) {
				panic("simulated provider panic")
			}},
			WithCircuitBreaker(cb),
			WithClock(func() time.Time { return now }),
		)
		env := newTestEnvelope("SyncWorker 已修复重试边界问题。")
		pack := BuildContextPack(env.Draft(), visiblewrite.PrivacyInternalWorkspace, "acct-work", nil, nil, nil)

		func() {
			defer func() { _ = recover() }()
			_ = panicking.Compose(context.Background(), env, pack)
		}()

		// Probe panic must have recorded probe fallback (re-opening cleanly) rather than deadlocking probeInFlight forever.
		if snap := cb.Snapshot(); !snap.Open() || snap.HalfOpen() {
			t.Fatalf("expected circuit re-opened after probe panic, got %+v", snap)
		}
		now = now.Add(61 * time.Second)
		allowed, probe := cb.Allow()
		if !allowed || !probe {
			t.Fatalf("half-open probe deadlocked after panic: allowed=%v probe=%v", allowed, probe)
		}
	})

	t.Run("in-flight dedup leader panic yields baseline fallback to waiters (I4)", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		c := NewComposer(stubCompleter{fn: func(context.Context, CompletionRequest) (CompletionResponse, error) {
			close(started)
			<-release
			panic("leader boom")
		}})
		env := newTestEnvelope(
			"SyncWorker 修好了边界条件，请确认。",
			visiblewrite.WithActionID("act-panic-wait"),
			visiblewrite.WithRevision(1),
		)
		pack := BuildContextPack(env.Draft(), visiblewrite.PrivacyInternalWorkspace, "acct-work", nil, nil, nil)
		wantBaseline := visiblewrite.PrepareEnvelope(env).BaselineBody()

		var waiterRes ComposeResult
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			defer func() { _ = recover() }()
			_ = c.Compose(context.Background(), env, pack)
		}()
		<-started
		go func() {
			defer wg.Done()
			waiterRes = c.Compose(context.Background(), env, pack)
		}()
		// Ensure waiter registers on inFlight before leader panics (no time.Sleep).
		wantKey := DedupKey("acct-work", visiblewrite.PrivacyInternalWorkspace, "act-panic-wait", 1, PolicyVersionV1, "", ModeEnforce, env.Policy().Format(), visiblewrite.RegisterEngineer, visiblewrite.PrepareEnvelope(env).DraftPayloadHash())
		for {
			c.dedupMu.Lock()
			call := c.inFlight[wantKey]
			ready := call != nil && call.waiters >= 1
			c.dedupMu.Unlock()
			if ready {
				break
			}
			runtime.Gosched()
		}
		close(release)
		wg.Wait()

		if waiterRes.FinalText() != wantBaseline || !waiterRes.UsedBaseline() {
			t.Fatalf("waiter after leader panic did not fail open to baseline: final=%q want=%q usedBaseline=%v",
				waiterRes.FinalText(), wantBaseline, waiterRes.UsedBaseline())
		}
	})
}

func TestComposerIntegrityGuardClosesFourBypassVectors(t *testing.T) {
	t.Run("rejects silent mention drop and abnormal slot repetition", func(t *testing.T) {
		env := newTestEnvelope(
			"请 @alice 确认 SyncWorker 变更。",
			visiblewrite.WithMentions([]visiblewrite.MentionRef{
				visiblewrite.NewMentionRef("ou_1", "Alice", "@alice"),
			}),
		)
		pack := BuildContextPack(env.Draft(), visiblewrite.PrivacyInternalWorkspace, "acct-work", nil, nil, nil)

		// Silent drop of ⟦r1⟧
		dropComp := NewComposer(stubCompleter{fn: func(context.Context, CompletionRequest) (CompletionResponse, error) {
			return NewCompletionResponse("请确认 SyncWorker 变更。", "m1", 10, 10), nil
		}})
		if res := dropComp.Compose(context.Background(), env, pack); res.Composed() || res.Outcome().Kind() != OutcomeFallbackGuard {
			t.Fatalf("silent mention drop must fail guard: composed=%v kind=%s", res.Composed(), res.Outcome().Kind())
		}

		// Abnormal slot repetition (⟦r1⟧ repeated 5 times)
		repComp := NewComposer(stubCompleter{fn: func(context.Context, CompletionRequest) (CompletionResponse, error) {
			return NewCompletionResponse("请 ⟦r1⟧ ⟦r1⟧ ⟦r1⟧ ⟦r1⟧ ⟦r1⟧ 确认 SyncWorker 变更。", "m1", 10, 10), nil
		}})
		if res := repComp.Compose(context.Background(), env, pack); res.Composed() || res.Outcome().Kind() != OutcomeFallbackGuard {
			t.Fatalf("abnormal slot repetition must fail guard: composed=%v kind=%s", res.Composed(), res.Outcome().Kind())
		}
	})

	t.Run("rejects newly introduced fenced code block", func(t *testing.T) {
		env := newTestEnvelope("SyncWorker 已修复重试边界，请确认。")
		pack := BuildContextPack(env.Draft(), visiblewrite.PrivacyInternalWorkspace, "acct-work", nil, nil, nil)
		comp := NewComposer(stubCompleter{fn: func(context.Context, CompletionRequest) (CompletionResponse, error) {
			return NewCompletionResponse("```\nSyncWorker 已修复重试边界，请确认。\n```", "m1", 10, 10), nil
		}})
		if res := comp.Compose(context.Background(), env, pack); res.Composed() || res.Outcome().Kind() != OutcomeFallbackGuard {
			t.Fatalf("unexpected code fence must fail guard: composed=%v kind=%s", res.Composed(), res.Outcome().Kind())
		}
	})

	t.Run("rejects newly introduced invisible BiDi or C0 control chars", func(t *testing.T) {
		env := newTestEnvelope("SyncWorker 已修复重试边界，请确认。")
		pack := BuildContextPack(env.Draft(), visiblewrite.PrivacyInternalWorkspace, "acct-work", nil, nil, nil)
		for _, bad := range []string{
			"SyncWorker \u202e已修复重试边界，请确认。",
			"SyncWorker \u200b已修复重试边界，请确认。",
			"SyncWorker \x07已修复重试边界，请确认。",
		} {
			comp := NewComposer(stubCompleter{fn: func(context.Context, CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(bad, "m1", 10, 10), nil
			}})
			if res := comp.Compose(context.Background(), env, pack); res.Composed() || res.Outcome().Kind() != OutcomeFallbackGuard {
				t.Fatalf("invisible/control rune %q must fail guard: composed=%v kind=%s", bad, res.Composed(), res.Outcome().Kind())
			}
		}
	})

	t.Run("baseline fallback reports exact 10000 length_ratio_bp and rejects mismatched pack scope", func(t *testing.T) {
		env := visiblewrite.NewEnvelope(
			visiblewrite.NewToolPolicy("message_send", visiblewrite.AudienceHumanExternal),
			"请 @alice 查看 SyncWorker 结果。",
			visiblewrite.WithChannel(visiblewrite.ChannelIM),
			visiblewrite.WithOrigin(visiblewrite.OriginMain),
			visiblewrite.WithPrivacyScope(visiblewrite.PrivacyExternalShared),
			visiblewrite.WithTarget(visiblewrite.NewPayloadTarget(
				visiblewrite.ChannelIM,
				"chat-ext",
				visiblewrite.WithTargetAccountScope("acct-ext"),
			)),
			visiblewrite.WithMentions([]visiblewrite.MentionRef{
				visiblewrite.NewMentionRef("ou_1", "Alice With Long Display Name", "@alice"),
			}),
		)
		// Deliberately pass a pack built for InternalWorkspace / acct-work with a secret snippet.
		mismatchedPack := BuildContextPack(
			env.Draft(),
			visiblewrite.PrivacyInternalWorkspace,
			"acct-work",
			[]ContextSnippet{
				NewContextSnippet(SourceTodoNotes, "SECRET_INTERNAL_ONLY_999 钳零收：按0封顶", visiblewrite.PrivacyInternalWorkspace, "acct-work", visiblewrite.ProvenanceAgent),
			},
			nil,
			nil,
		)
		var seenUser string
		comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
			seenUser = req.User()
			return CompletionResponse{}, errors.New("provider error")
		}})
		res := comp.Compose(context.Background(), env, mismatchedPack)
		if strings.Contains(seenUser, "SECRET_INTERNAL_ONLY_999") {
			t.Fatalf("mismatched ContextPack leaked internal snippet into prompt:\n%s", seenUser)
		}
		if res.Outcome().LengthRatioBP() != 10000 {
			t.Fatalf("baseline fallback LengthRatioBP = %d, want 10000", res.Outcome().LengthRatioBP())
		}
	})

	t.Run("does not cache transient unconfigured or circuit-open outcomes", func(t *testing.T) {
		var calls atomic.Int32
		comp := NewComposer(stubCompleter{fn: func(context.Context, CompletionRequest) (CompletionResponse, error) {
			if calls.Add(1) == 1 {
				return CompletionResponse{}, ErrModelUnconfigured
			}
			return NewCompletionResponse("SyncWorker 已修复重试边界。", "m1", 10, 10), nil
		}})
		env := newTestEnvelope(
			"SyncWorker 修好了重试边界。",
			visiblewrite.WithActionID("act-transient-1"),
			visiblewrite.WithRevision(1),
		)
		pack := BuildContextPack(env.Draft(), visiblewrite.PrivacyInternalWorkspace, "acct-work", nil, nil, nil)
		res1 := comp.Compose(context.Background(), env, pack)
		if res1.Outcome().Kind() != OutcomeSkippedUnconfigured {
			t.Fatalf("first call kind = %s, want skipped_unconfigured", res1.Outcome().Kind())
		}
		res2 := comp.Compose(context.Background(), env, pack)
		if !res2.Composed() || calls.Load() != 2 {
			t.Fatalf("second call after unconfigured should retry (not hit dedup cache): composed=%v calls=%d kind=%s",
				res2.Composed(), calls.Load(), res2.Outcome().Kind())
		}
	})

	t.Run("markdown blockquotes are eligible and multiple links get distinct safe labels", func(t *testing.T) {
		quoteDraft := "> 上周讨论过这个方案\n> 我们需要同步状态\n> 今天确认是否合入\n请帮忙看下。"
		env := newTestEnvelope(
			quoteDraft,
			visiblewrite.WithLinks([]string{
				"https://docs.example.org/specs/airlock-pr2?token=secret",
				"https://code.example.org/pulls/33444",
			}),
		)
		if ok, reason := CheckEligibility(env, false, false); !ok {
			t.Fatalf("markdown blockquote draft falsely marked ineligible: %s", reason)
		}
		prep := visiblewrite.PrepareEnvelope(env)
		pack := BuildContextPack(env.Draft(), visiblewrite.PrivacyInternalWorkspace, "acct-work", nil, nil, nil)
		_, usr := BuildPrompt(prep, env, pack)
		if !strings.Contains(usr, "docs.example.org") || !strings.Contains(usr, "code.example.org") {
			t.Fatalf("expected distinct safe link labels in prompt, got:\n%s", usr)
		}
		if strings.Contains(usr, "token=secret") {
			t.Fatalf("query secret leaked into safe link label:\n%s", usr)
		}
	})

	t.Run("HTML format URLs with query ampersands pass link retention when HTML-escaped", func(t *testing.T) {
		queryURL := "https://docs.example.org/view?a=1&b=2"
		env := visiblewrite.NewEnvelope(
			visiblewrite.NewToolPolicy("mail_send", visiblewrite.AudienceHumanExternal, visiblewrite.WithFormat(visiblewrite.FormatHTML)),
			"请查看 "+queryURL+" 并确认 SyncWorker 状态。",
			visiblewrite.WithChannel(visiblewrite.ChannelEmail),
			visiblewrite.WithOrigin(visiblewrite.OriginMain),
			visiblewrite.WithPrivacyScope(visiblewrite.PrivacyExternalShared),
			visiblewrite.WithTarget(visiblewrite.NewPayloadTarget(visiblewrite.ChannelEmail, "a@example.org", visiblewrite.WithTargetAccountScope("acct-work"))),
			visiblewrite.WithLinks([]string{queryURL}),
		)
		pack := BuildContextPack(env.Draft(), visiblewrite.PrivacyExternalShared, "acct-work", nil, nil, nil)
		comp := NewComposer(stubCompleter{fn: func(context.Context, CompletionRequest) (CompletionResponse, error) {
			return NewCompletionResponse("请查看 ⟦r1⟧ 并确认 SyncWorker 状态。", "m1", 10, 10), nil
		}})
		res := comp.Compose(context.Background(), env, pack)
		if !res.Composed() {
			t.Fatalf("HTML-escaped query URL should pass retention guard: kind=%s guard=%v", res.Outcome().Kind(), res.Outcome().GuardCodes())
		}
	})
}
