package outboundcomposeadapt

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

func TestRunAsyncDetachedInFlightPublishSingleCardDedup(t *testing.T) {
	host := newStubHost(t)
	host.mode = outboundcompose.ModeEnforce

	releaseModel := make(chan struct{})
	var modelCalls, onOwnedCalls, publishCalls atomic.Int32
	publishedCh := make(chan FrozenPublishResult, 4)

	comp := NewWithCompleter(host, funcCompleter{
		fn: func(ctx context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
			modelCalls.Add(1)
			<-releaseModel
			return outboundcompose.NewCompletionResponse("SyncWorker 已修复重试边界，请确认。", "compose-v1", 20, 15), nil
		},
	})

	req1 := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:send-1", "ix_card_1", "scope-dedup-1",
		"larkcli", "oc_group_1", "", "Eng Group",
		"SyncWorker 修好了重试边界，请确认。", "确认合入",
		visiblewrite.IntentPurpose{}, false, "thread_ref_1", nil, "", false, "lark:user",
		outboundcompose.ModeEnforce,
	)
	req2 := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:send-1", "ix_card_2", "scope-dedup-1",
		"larkcli", "oc_group_1", "", "Eng Group",
		"SyncWorker 修好了重试边界，请确认。", "确认合入",
		visiblewrite.IntentPurpose{}, false, "thread_ref_1", nil, "", false, "lark:user",
		outboundcompose.ModeEnforce,
	)

	// Launch first request (blocks in completer until releaseModel closes).
	cardID1, dedup1, err1 := comp.RunAsyncDetachedDeduplicated(req1, func(id string) error {
		onOwnedCalls.Add(1)
		return nil
	}, func(_ context.Context, res FrozenPublishResult) {
		publishCalls.Add(1)
		publishedCh <- res
	})
	if err1 != nil || dedup1 || cardID1 != "ix_card_1" {
		t.Fatalf("first call = (%q, %v, %v), want (ix_card_1, false, nil)", cardID1, dedup1, err1)
	}

	// Concurrent retried calls sharing dedupScope MUST return the exact same cardID1 without
	// invoking onOwned, spawning duplicate goroutines, or publishing duplicate cards (Invariant I3).
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, dedup, err := comp.RunAsyncDetachedDeduplicated(req2, func(string) error {
				onOwnedCalls.Add(1)
				return nil
			}, func(_ context.Context, res FrozenPublishResult) {
				publishCalls.Add(1)
				publishedCh <- res
			})
			if err != nil || !dedup || id != "ix_card_1" {
				t.Errorf("concurrent retry = (%q, %v, %v), want (ix_card_1, true, nil)", id, dedup, err)
			}
		}()
	}
	wg.Wait()

	close(releaseModel)
	select {
	case res := <-publishedCh:
		if res.PendingActionID() != "ix_card_1" || !res.Composed() || res.CanonicalPayloadHash() == "" {
			t.Fatalf("unexpected frozen publish result: %+v", res)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for single publishFn invocation")
	}

	if onOwnedCalls.Load() != 1 || modelCalls.Load() != 1 || publishCalls.Load() != 1 {
		t.Fatalf("invariant I3 violated: onOwned=%d modelCalls=%d publishCalls=%d (want 1/1/1)",
			onOwnedCalls.Load(), modelCalls.Load(), publishCalls.Load())
	}

	// Verify onOwned failure cleanly releases inFlightPublish reservation so a retry succeeds.
	failReq := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:send-2", "ix_card_fail", "scope-fail-release",
		"larkcli", "oc_group_1", "", "Eng Group",
		"SyncWorker 修好了重试边界，请确认。", "", visiblewrite.IntentPurpose{}, false, "", nil, "", false, "lark:user",
		outboundcompose.ModeEnforce,
	)
	if _, _, err := comp.RunAsyncDetachedDeduplicated(failReq, func(string) error {
		return errors.New("journal write failed")
	}, func(context.Context, FrozenPublishResult) {}); err == nil {
		t.Fatal("expected onOwned error to propagate")
	}
	done2 := make(chan FrozenPublishResult, 1)
	id2, dedup2, err2 := comp.RunAsyncDetachedDeduplicated(failReq, func(string) error { return nil }, func(_ context.Context, res FrozenPublishResult) {
		done2 <- res
	})
	if err2 != nil || dedup2 || id2 != "ix_card_fail" {
		t.Fatalf("retry after onOwned failure = (%q, %v, %v), want (ix_card_fail, false, nil)", id2, dedup2, err2)
	}
	<-done2
}

func TestComposeInboxReplyDeadlineFailClosedAndGroupReviewPropagation(t *testing.T) {
	now := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
	st, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &kb.Engine{Store: st}
	// Group chat with 6 members triggers Group Review Contract without any live RPC!
	if err := st.PutChat(&kb.Chat{
		ID: kb.ChatID("lark", "oc_review_group_6"), Source: "lark", SourceID: "oc_review_group_6",
		Kind: "group", Name: "Arch Review",
		People: []string{"p1", "p2", "p3", "p4", "p5", "p6"}, Projects: []string{"secret-proj"}, Created: now,
	}); err != nil {
		t.Fatal(err)
	}
	_ = st.PutProject(&kb.Project{Slug: "secret-proj", Name: "Secret Proj", Kind: "short", Status: "active", Created: now, Updated: now})
	_ = st.PutSummary(kb.KindProject, "secret-proj", "# Secret\n\nINTERNAL_WORKSPACE_SECRET_99\n")

	host := newStubHost(t)
	host.mode = outboundcompose.ModeEnforce
	host.kbEng = eng
	host.todoCtx = NewTodoContext("todo_1", "Internal", "INTERNAL_TODO_SECRET_99", "secret-proj", false)
	host.hasTodo = true

	var gotDeadline time.Duration
	var gotReq outboundcompose.CompletionRequest
	comp := NewWithCompleter(host, funcCompleter{
		fn: func(ctx context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
			if dl, ok := ctx.Deadline(); ok {
				gotDeadline = time.Until(dl)
			}
			gotReq = req
			// Return vague review message (missing decision ask) while preserving @Alice mention.
			return outboundcompose.NewCompletionResponse("⟦r1⟧ 方案初稿已经整理好，发群里大家看下。", "compose-v1", 30, 20), nil
		},
	}, WithClock(func() time.Time { return now }))

	snap := NewInboxShadowSnapshot(
		"item-review-1", "lark", "acct-work", "Arch Review", "大家都在等回填方案",
		"m1", "s1", "todo_1", "oc_review_group_6", true,
		"", "", "", "", "", 3, "@Alice 方案写好了，大家看下方案。", "",
	).WithMentions([]connectorwire.InboxMention{{ID: "ou_alice", Name: "Alice"}})

	frozen := comp.ComposeInboxReply(context.Background(), snap)
	if !frozen.Composed() || frozen.UsedBaseline() {
		t.Fatalf("expected composed Inbox reply, got outcome=%s fallback=%s guards=%v",
			frozen.Outcome().Kind(), frozen.Outcome().FallbackReason(), frozen.Outcome().GuardCodes())
	}
	if !strings.Contains(frozen.FinalText(), "@Alice") {
		t.Fatalf("expected @Alice mention preserved in FinalText, got %q", frozen.FinalText())
	}
	if gotDeadline < 20*time.Second || gotDeadline > outboundcompose.DefaultInboxDeadline+time.Second {
		t.Fatalf("ComposeInboxReply deadline = %v, want bounded ~30s", gotDeadline)
	}
	// Fail-closed PrivacyExternalShared: internal workspace snippets MUST be stripped!
	combinedPrompt := gotReq.System() + "\n" + gotReq.User()
	for _, secret := range []string{"INTERNAL_WORKSPACE_SECRET_99", "INTERNAL_TODO_SECRET_99"} {
		if strings.Contains(combinedPrompt, secret) {
			t.Fatalf("ComposeInboxReply leaked workspace snippet %q into prompt:\n%s", secret, combinedPrompt)
		}
	}
	// Group Review Contract propagated on FrozenPublishResult (non-blocking missing decision ask).
	if !frozen.GroupReview().Required() || !frozen.GroupReview().MissingDecisionAsk() {
		t.Fatalf("expected GroupReview Required=true and MissingDecisionAsk=true, got %+v", frozen.GroupReview())
	}
	if !frozen.Outcome().GroupReviewApplied() || !frozen.Outcome().GroupReviewMissingDecision() {
		t.Fatalf("expected telemetry group review booleans set, got applied=%v missing=%v",
			frozen.Outcome().GroupReviewApplied(), frozen.Outcome().GroupReviewMissingDecision())
	}
}

func TestMessageSendComposeEligibleExcludesSelfChatAndFailsClosed(t *testing.T) {
	now := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
	st, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_ = st.PutPerson(&kb.Person{ID: "p_self", Source: "lark", SourceID: "u_self", Name: "Alice", Status: "self"})
	_ = st.PutPerson(&kb.Person{ID: "p_bob", Source: "lark", SourceID: "u_bob", Name: "Bob", Status: "active"})
	_ = st.PutChat(&kb.Chat{ID: kb.ChatID("lark", "oc_self_dm"), Source: "lark", SourceID: "oc_self_dm", Kind: "dm", Name: "Notes", People: []string{"p_self"}, Created: now})
	_ = st.PutChat(&kb.Chat{ID: kb.ChatID("lark", "oc_bob_dm"), Source: "lark", SourceID: "oc_bob_dm", Kind: "dm", Name: "Bob", People: []string{"p_self", "p_bob"}, Created: now})
	_ = st.PutChat(&kb.Chat{ID: kb.ChatID("lark", "oc_bot_room"), Source: "lark", SourceID: "oc_bot_room", Kind: "bot", Name: "Helper", Created: now})

	host := newStubHost(t)
	host.kbEng = &kb.Engine{Store: st}
	comp := NewWithCompleter(host, nil)

	userProto := []proto.SenderOption{{Key: "lark:user", Identity: "user"}}
	selfDMOpt := []assistantwire.InboxOutboundOption{{
		Key: "lark:user", Connector: "lark", Identity: connectorwire.OutboundIdentityUser,
		ChatScope: connectorwire.OutboundChatScopeOwnerDM, Label: "Me (Alice)", ResolvedName: "Alice",
	}}
	fileHelperOpt := []assistantwire.InboxOutboundOption{{
		Key: "lark:user", Connector: "lark", Identity: connectorwire.OutboundIdentityUser,
		ChatScope: connectorwire.OutboundChatScopeOwnerDM, Label: "Me (Alice)", ResolvedName: "文件传输助手",
	}}
	bobDMOpt := []assistantwire.InboxOutboundOption{{
		Key: "lark:user", Connector: "lark", Identity: connectorwire.OutboundIdentityUser,
		ChatScope: connectorwire.OutboundChatScopeOwnerDM, Label: "Me (Alice)", ResolvedName: "Bob",
	}}
	groupOpt := []assistantwire.InboxOutboundOption{{
		Key: "lark:user", Connector: "lark", Identity: connectorwire.OutboundIdentityUser,
		ChatScope: connectorwire.OutboundChatScopeGroup, Label: "Me (Alice)", ResolvedName: "Team",
	}}

	if ok, _ := MessageSendShadowEligible("user", userProto, selfDMOpt, "lark:user", false); ok {
		t.Fatal("self-chat OwnerDM (Me (Alice) -> Alice) must be excluded")
	}
	if ok, _ := MessageSendShadowEligible("user", userProto, fileHelperOpt, "lark:user", false); ok {
		t.Fatal("file helper self-chat must be excluded")
	}
	if ok, _ := comp.MessageSendComposeEligible("user", userProto, nil, "", false, "lark", "oc_self_dm", "Notes", "Alice"); ok {
		t.Fatal("KB self-only DM must be excluded")
	}
	if ok, _ := comp.MessageSendComposeEligible("user", userProto, nil, "", false, "lark", "oc_bot_room", "Helper", "Alice"); ok {
		t.Fatal("KB bot chat must be excluded")
	}
	if ok, _ := comp.MessageSendComposeEligible("user", userProto, nil, "", false, "lark", "self", "", "Alice"); ok {
		t.Fatal("explicit target=self must be excluded")
	}
	if ok, internalWS := comp.MessageSendComposeEligible("user", userProto, bobDMOpt, "lark:user", false, "lark", "oc_bob_dm", "Bob", "Alice"); !ok || internalWS {
		t.Fatalf("normal 1:1 DM with Bob = (%v, %v), want (true, false)", ok, internalWS)
	}
	if ok, internalWS := comp.MessageSendComposeEligible("user", userProto, groupOpt, "lark:user", false, "lark", "oc_team_1", "Team", "Alice"); !ok || internalWS {
		t.Fatalf("Lark group = (%v, %v), want (true, false)", ok, internalWS)
	}

	// Disabled larkcli:bot default with an enabled personal user option falls through to Airlock
	// compose while keeping active enabled bot and self-chat/bot-only cases excluded.
	disabledBotWithUserProto := []proto.SenderOption{
		{Key: "larkcli:bot", Connector: "larkcli", Identity: proto.OutboundIdentityBot, Disabled: true},
		{Key: "plugone:user", Connector: "plugone", Identity: proto.OutboundIdentityUser},
	}
	disabledBotWithUserPrep := []assistantwire.InboxOutboundOption{
		{Key: "larkcli:bot", Connector: "larkcli", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup, Disabled: true},
		{Key: "plugone:user", Connector: "plugone", Identity: connectorwire.OutboundIdentityUser, ChatScope: connectorwire.OutboundChatScopeGroup, Label: "Me (Alice)", ResolvedName: "Team"},
	}
	if ok, internalWS := MessageSendShadowEligible("bot", disabledBotWithUserProto, disabledBotWithUserPrep, "larkcli:bot", false); !ok || internalWS {
		t.Fatalf("disabled bot default + enabled user group = (%v, %v), want (true, false)", ok, internalWS)
	}
	disabledBotWithSelfPrep := []assistantwire.InboxOutboundOption{
		{Key: "larkcli:bot", Connector: "larkcli", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup, Disabled: true},
		{Key: "plugone:user", Connector: "plugone", Identity: connectorwire.OutboundIdentityUser, ChatScope: connectorwire.OutboundChatScopeOwnerDM, Label: "Me (Alice)", ResolvedName: "Alice"},
	}
	if ok, _ := MessageSendShadowEligible("bot", disabledBotWithUserProto, disabledBotWithSelfPrep, "larkcli:bot", false); ok {
		t.Fatal("disabled bot default + self-chat user option must be excluded")
	}
	enabledBotWithUserProto := []proto.SenderOption{
		{Key: "larkcli:bot", Connector: "larkcli", Identity: proto.OutboundIdentityBot},
		{Key: "plugone:user", Connector: "plugone", Identity: proto.OutboundIdentityUser},
	}
	enabledBotWithUserPrep := []assistantwire.InboxOutboundOption{
		{Key: "larkcli:bot", Connector: "larkcli", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup},
		{Key: "plugone:user", Connector: "plugone", Identity: connectorwire.OutboundIdentityUser, ChatScope: connectorwire.OutboundChatScopeGroup, Label: "Me (Alice)", ResolvedName: "Team"},
	}
	if ok, _ := MessageSendShadowEligible("bot", enabledBotWithUserProto, enabledBotWithUserPrep, "larkcli:bot", false); ok {
		t.Fatal("active enabled bot default must remain excluded even when a user option also exists")
	}
	disabledBotOnlyOtherBotPrep := []assistantwire.InboxOutboundOption{
		{Key: "larkcli:bot", Connector: "larkcli", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup, Disabled: true},
		{Key: "other:bot", Connector: "other", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup},
	}
	if ok, _ := MessageSendShadowEligible("user", userProto, disabledBotOnlyOtherBotPrep, "larkcli:bot", false); ok {
		t.Fatal("disabled bot default with only another bot option must be excluded")
	}
	if ok, _ := MessageSendShadowEligible("user", userProto, nil, "larkcli:bot", false); ok {
		t.Fatal("legacy nil prepOptions with bot defaultSender must remain excluded")
	}
	// Gap A: identity="user" with bot-only prepOptions and empty defaultSender must NOT run user-voice compose.
	botOnlyPrep := []assistantwire.InboxOutboundOption{
		{Key: "other:bot", Connector: "other", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup},
	}
	if ok, _ := MessageSendShadowEligible("user", userProto, botOnlyPrep, "", false); ok {
		t.Fatal("identity=user with bot-only prepOptions and empty defaultSender must be excluded")
	}
	// Gap B: BotDM / self-chat metadata on a disabled option must NOT be lost when another enabled option has unknown scope.
	disabledBotDMWithUnknownUserPrep := []assistantwire.InboxOutboundOption{
		{Key: "larkcli:bot", Connector: "larkcli", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeBotDM, Disabled: true},
		{Key: "plugone:user", Connector: "plugone", Identity: connectorwire.OutboundIdentityUser, ChatScope: connectorwire.OutboundChatScopeUnknown, Label: "Me (Alice)", ResolvedName: "Helper"},
	}
	if ok, _ := MessageSendShadowEligible("bot", disabledBotWithUserProto, disabledBotDMWithUnknownUserPrep, "larkcli:bot", false); ok {
		t.Fatal("disabled BotDM option alongside unknown-scope user option must be excluded")
	}
	disabledSelfWithUnknownUserPrep := []assistantwire.InboxOutboundOption{
		{Key: "lark:user", Connector: "lark", Identity: connectorwire.OutboundIdentityUser, ChatScope: connectorwire.OutboundChatScopeOwnerDM, Label: "Me (Alice)", ResolvedName: "Alice", Disabled: true},
		{Key: "plugone:user", Connector: "plugone", Identity: connectorwire.OutboundIdentityUser, ChatScope: connectorwire.OutboundChatScopeUnknown, Label: "Me (Alice)", ResolvedName: "Notes"},
	}
	if ok, _ := MessageSendShadowEligible("user", userProto, disabledSelfWithUnknownUserPrep, "plugone:user", false); ok {
		t.Fatal("disabled self-chat option alongside unknown-scope user option must be excluded")
	}
}

func TestComposeSyncOneShotAndDialectResidualPropagation(t *testing.T) {
	host := newStubHost(t)
	host.mode = outboundcompose.ModeEnforce
	host.todoCtx = NewTodoContext("todo_1", "Sync", "钳零收：当配额为负数时按 0 封顶", "", false)
	host.hasTodo = true

	comp := NewWithCompleter(host, funcCompleter{
		fn: func(ctx context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
			// Intentionally keep the dialect term so residual flag propagates on FrozenPublishResult.
			return outboundcompose.NewCompletionResponse("SyncWorker 这里仍然保留了钳零收逻辑，请确认。", "compose-v1", 20, 20), nil
		},
	})

	req := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:oneshot-1", "ix_oneshot_1", "scope-oneshot-1",
		"larkcli", "oc_group_1", "", "Eng",
		"SyncWorker 命中钳零收，请确认。", "确认合入",
		visiblewrite.PurposeAsk, false, "thread_9", nil, "", false, "lark:user",
		outboundcompose.ModeEnforce,
	)
	// Supply an in-scope explicit snippet so dialect detection hits on external_shared too.
	ctxReq := NewContextRequest(
		"m1", "s1", "larkcli", "oc_group_1", visiblewrite.PrivacyExternalShared,
		"SyncWorker 命中钳零收，请确认。",
		WithExplicitSnippets([]outboundcompose.ContextSnippet{
			outboundcompose.NewContextSnippet(
				outboundcompose.SourceExplicitContext,
				"钳零收：当配额为负数时按 0 封顶",
				visiblewrite.PrivacyExternalShared,
				"",
				visiblewrite.ProvenanceAgent,
			),
		}),
	)
	reqWithSnip := NewAsyncPublishRequest(
		req.ActionID(), req.Envelope(), ctxReq,
		WithAsyncCardID(req.CardID()),
		WithAsyncMode(outboundcompose.ModeEnforce),
		WithAsyncDeadline(outboundcompose.DefaultIMDeadline),
	)
	frozen := comp.ComposeSync(context.Background(), reqWithSnip)
	if !frozen.Composed() || !frozen.HasDialectResidual() || frozen.DialectResidualCount() == 0 {
		t.Fatalf("expected composed with dialect residual propagated, got composed=%v residual=%v count=%d",
			frozen.Composed(), frozen.HasDialectResidual(), frozen.DialectResidualCount())
	}
}

func TestRunAsyncDetachedDeduplicatedPanicCleanupFallbackActionIDAndOnAbort(t *testing.T) {
	host := newStubHost(t)
	host.mode = outboundcompose.ModeEnforce

	// 1. Panic inside onOwned MUST clean inFlightPublish and unblock any concurrent waiter without deadlocking.
	onOwnedEntered := make(chan struct{})
	releasePanic := make(chan struct{})
	comp := NewWithCompleter(host, funcCompleter{
		fn: func(ctx context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
			return outboundcompose.NewCompletionResponse("已整理回填方案，请确认。", "m1", 10, 10), nil
		},
	})
	env := testEnvelope("act-panic-dedup", "整理好了看下")
	ctxReq := NewContextRequest("m1", "s1", "larkcli", "oc_group_1", visiblewrite.PrivacyExternalShared, env.Draft())
	// Empty dedupScope MUST fall back to req.Envelope().ActionID() ("act-panic-dedup").
	reqA := NewAsyncPublishRequest("act-panic-dedup", env, ctxReq, WithAsyncCardID("ix_panic_a"), WithAsyncMode(outboundcompose.ModeEnforce))
	reqB := NewAsyncPublishRequest("act-panic-dedup", env, ctxReq, WithAsyncCardID("ix_panic_b"), WithAsyncMode(outboundcompose.ModeEnforce))

	panicDone := make(chan any, 1)
	go func() {
		defer func() { panicDone <- recover() }()
		_, _, _ = comp.RunAsyncDetachedDeduplicated(reqA, func(string) error {
			close(onOwnedEntered)
			<-releasePanic
			panic("simulated onOwned panic")
		}, func(context.Context, FrozenPublishResult) {})
	}()

	<-onOwnedEntered
	waiterDone := make(chan string, 1)
	pubDone := make(chan FrozenPublishResult, 1)
	go func() {
		id, deduped, err := comp.RunAsyncDetachedDeduplicated(reqB, func(string) error { return nil }, func(_ context.Context, res FrozenPublishResult) {
			pubDone <- res
		})
		if err != nil || deduped {
			waiterDone <- "unexpected:" + id
			return
		}
		waiterDone <- id
	}()

	// Give waiter a moment to attach to existing.ready, then trigger onOwned panic.
	runtimeYield()
	close(releasePanic)
	if r := <-panicDone; r == nil {
		t.Fatal("expected onOwned panic to propagate to panicking caller")
	}
	select {
	case id := <-waiterDone:
		if id != "ix_panic_b" {
			t.Fatalf("waiter after onOwned panic got %q, want ix_panic_b", id)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("concurrent waiter deadlocked after onOwned panic")
	}
	select {
	case <-pubDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for waiter publish after onOwned panic recovery")
	}

	// 2. Empty dedupScope falls back to ActionID and deduplicates concurrent callers.
	blockModel := make(chan struct{})
	modelStarted := make(chan struct{})
	comp2 := NewWithCompleter(host, funcCompleter{
		fn: func(ctx context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
			select {
			case <-modelStarted:
			default:
				close(modelStarted)
			}
			<-blockModel
			return outboundcompose.NewCompletionResponse("已整理回填方案，请确认。", "m1", 10, 10), nil
		},
	})
	env2 := testEnvelope("act-fallback-id", "整理好了看下")
	pubCh := make(chan FrozenPublishResult, 2)
	id1, dedup1, err1 := comp2.RunAsyncDetachedDeduplicated(
		NewAsyncPublishRequest("act-fallback-id", env2, ctxReq, WithAsyncCardID("ix_fb_1"), WithAsyncMode(outboundcompose.ModeEnforce)),
		nil,
		func(_ context.Context, res FrozenPublishResult) { pubCh <- res },
	)
	if err1 != nil || dedup1 || id1 != "ix_fb_1" {
		t.Fatalf("first call = (%q, %v, %v), want (ix_fb_1, false, nil)", id1, dedup1, err1)
	}
	<-modelStarted
	id2, dedup2, err2 := comp2.RunAsyncDetachedDeduplicated(
		NewAsyncPublishRequest("act-fallback-id", env2, ctxReq, WithAsyncCardID("ix_fb_2"), WithAsyncMode(outboundcompose.ModeEnforce)),
		nil,
		func(_ context.Context, res FrozenPublishResult) { pubCh <- res },
	)
	if err2 != nil || !dedup2 || id2 != "ix_fb_1" {
		t.Fatalf("empty dedupScope fallback to ActionID failed: (%q, %v, %v), want (ix_fb_1, true, nil)", id2, dedup2, err2)
	}
	close(blockModel)
	select {
	case <-pubCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for deduped publish")
	}

	// 3. Worker publishFn panic MUST release inFlightPublish AND invoke onAbort.
	abortCalled := make(chan struct{}, 1)
	reqPanicPub := NewAsyncPublishRequest(
		"act-worker-panic", testEnvelope("act-worker-panic", "整理好了看下"), ctxReq,
		WithAsyncCardID("ix_wp_1"), WithAsyncDedupScope("scope-wp-1"), WithAsyncMode(outboundcompose.ModeEnforce),
		WithAsyncOnAbort(func(context.Context) { abortCalled <- struct{}{} }),
	)
	_, _, err := comp.RunAsyncDetachedDeduplicated(reqPanicPub, nil, func(context.Context, FrozenPublishResult) {
		panic("simulated publishFn panic")
	})
	if err != nil {
		t.Fatalf("RunAsyncDetachedDeduplicated returned %v", err)
	}
	select {
	case <-abortCalled:
	case <-time.After(3 * time.Second):
		t.Fatal("expected onAbort callback after publishFn panic")
	}
	// Verify inFlightPublish reservation was released cleanly (a subsequent call is NOT deduplicated).
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		comp.inFlightMu.Lock()
		_, stillActive := comp.inFlightPublish["scope-wp-1"]
		comp.inFlightMu.Unlock()
		if !stillActive {
			break
		}
		runtimeYield()
	}
	comp.inFlightMu.Lock()
	_, stillActive := comp.inFlightPublish["scope-wp-1"]
	comp.inFlightMu.Unlock()
	if stillActive {
		t.Fatal("inFlightPublish entry leaked after worker publishFn panic")
	}
}

func TestFrozenPublishResultEffectiveAnnotationsOnRejectedComposition(t *testing.T) {
	host := newStubHost(t)
	host.mode = outboundcompose.ModeEnforce
	// Baseline HAS a clear decision question ("?"), while composed draft omits the decision ask
	// AND retains dialect -> when caller post-validation rejects composed output (applied=false),
	// EffectiveAnnotations(false) MUST reflect baseline (missingDecisionAsk=false), NOT the rejected draft!
	comp := NewWithCompleter(host, funcCompleter{
		fn: func(ctx context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
			return outboundcompose.NewCompletionResponse("方案初稿已同步给大家看下。", "m1", 15, 15), nil
		},
	})
	pol := visiblewrite.ResolvePolicy("message_send", nil, true)
	env := visiblewrite.NewEnvelope(
		pol,
		"请评审方案：是否保留旧接口？",
		visiblewrite.WithActionID("act-eff-1"),
		visiblewrite.WithChannel(visiblewrite.ChannelIM),
		visiblewrite.WithPrivacyScope(visiblewrite.PrivacyExternalShared),
		visiblewrite.WithIntent(visiblewrite.NewCommunicationIntent(visiblewrite.PurposeReview)),
	)
	ctxReq := NewContextRequest(
		"m1", "s1", "larkcli", "oc_eng_big", visiblewrite.PrivacyExternalShared, env.Draft(),
		WithConversationShape(6, true),
	)
	frozen := comp.ComposeSync(context.Background(), NewAsyncPublishRequest("act-eff-1", env, ctxReq, WithAsyncMode(outboundcompose.ModeEnforce)))
	if !frozen.Composed() || !frozen.GroupReview().MissingDecisionAsk() {
		t.Fatalf("expected composed draft missing decision ask, got composed=%v gr=%+v", frozen.Composed(), frozen.GroupReview())
	}
	if missingApplied, _ := frozen.EffectiveAnnotations(true); !missingApplied {
		t.Fatal("EffectiveAnnotations(true) should report composed draft's MissingDecisionAsk=true")
	}
	if missingRejected, dialectRejected := frozen.EffectiveAnnotations(false); missingRejected || dialectRejected {
		t.Fatalf("EffectiveAnnotations(false) leaked rejected composed annotations onto fallback baseline: missing=%v dialect=%v", missingRejected, dialectRejected)
	}
}
